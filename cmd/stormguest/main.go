// stormguest is the storm's guest on one mounted volume (packs/v3block/stormguest).
//
//	stormguest run    --dir D --ledger L --volume V [--seed --duration --block-iops --file-ops --block-mib --dirs --max-files --stuck-after]
//	stormguest verify --dir D --ledger L [--invoke NS --complete NS]
//
// run is a supervisor, bounded from its start by --duration + --stuck-after
// (the guest's initialization included). It refuses a bad configuration, or a
// ledger on the directory's own file system, before anything is written;
// creates the ledger; runs the guest as its own process group, killing and
// reaping that group if it outlives the bound; and once the guest's process
// is reaped, ends the ledger with its end record (an unterminated last line
// cut off first). Its own file system work (the checks, the ledger's creation
// and its end) is bounded too. Exit codes: 0 the planned duration finished;
// 1 an operation failed, or no operation ran; 2 refused; 4 interrupted by a
// signal before the planned duration; 5 killed past its bound and reaped;
// 6 not terminal: the guest was not reaped, or the supervisor's own ledger
// work did not finish in its bound (the ledger has no end record and may
// still change: nothing may judge it as final).
//
// verify prints its result as JSON. Without a window it judges the guest's
// final state, and only from a ledger with its end record. Exit codes: 0 the
// directory holds every acknowledged write; 3 a finding; 1 it could not
// check (an unreadable or invalid ledger, a final verify of a ledger with no
// end record, an unreadable directory).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pingqiu/sw-test-runner/packs/v3block/stormguest"
)

const (
	exitOK          = 0
	exitFailed      = 1
	exitRefused     = 2
	exitFindings    = 3
	exitInterrupted = 4
	exitKilled      = 5
	exitNotTerminal = 6
)

// maxStuckAfter bounds --stuck-after: the supervisor's bound stays
// representable.
const maxStuckAfter = 24 * time.Hour

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: stormguest run|verify ...")
		os.Exit(exitRefused)
	}
	switch os.Args[1] {
	case "run":
		os.Exit(supervise(os.Args[2:]))
	case "run-child":
		os.Exit(child(os.Args[2:]))
	case "verify":
		os.Exit(verify(os.Args[2:]))
	default:
		fmt.Fprintf(os.Stderr, "stormguest: unknown command %q\n", os.Args[1])
		os.Exit(exitRefused)
	}
}

type runFlags struct {
	dir, ledger string
	cfg         stormguest.Config
	stuckAfter  time.Duration
}

func parseRun(name string, args []string) (runFlags, error) {
	var f runFlags
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&f.dir, "dir", "", "the guest's directory on the tested (mounted) file system")
	fs.StringVar(&f.ledger, "ledger", "", "the ledger file, on another file system (the host's own disk)")
	fs.StringVar(&f.cfg.Volume, "volume", "", "the volume's name (in every block's content)")
	fs.Int64Var(&f.cfg.Seed, "seed", 1, "the run's seed")
	fs.DurationVar(&f.cfg.Duration, "duration", time.Minute, "how long new operations start")
	fs.Float64Var(&f.cfg.BlockIOPS, "block-iops", 20, "4 KiB block writes per second, each fsynced")
	fs.Float64Var(&f.cfg.FileOPS, "file-ops", 5, "file replacements or removals per second")
	blockMiB := fs.Int64("block-mib", 256, "the block file's size in MiB")
	fs.IntVar(&f.cfg.Dirs, "dirs", 20, "directories of the file tree")
	fs.IntVar(&f.cfg.MaxFiles, "max-files", 2000, "paths the file work draws from")
	fs.DurationVar(&f.stuckAfter, "stuck-after", time.Minute, "the guest is killed when it runs this long past the duration")
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	if fs.NArg() != 0 {
		return f, fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if *blockMiB <= 0 || *blockMiB > stormguest.MaxBlockBytes>>20 {
		return f, fmt.Errorf("--block-mib %d (1..%d)", *blockMiB, int64(stormguest.MaxBlockBytes>>20))
	}
	f.cfg.BlockBytes = *blockMiB << 20
	if f.dir == "" || f.ledger == "" {
		return f, errors.New("--dir, --ledger and --volume are required")
	}
	if f.stuckAfter <= 0 || f.stuckAfter > maxStuckAfter {
		return f, fmt.Errorf("--stuck-after %v must be positive, at most %v", f.stuckAfter, maxStuckAfter)
	}
	return f, f.cfg.Check()
}

// child is the guest process itself (run by the supervisor).
func child(args []string) int {
	f, err := parseRun("run-child", args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run-child: %v\n", err)
		return exitRefused
	}
	led, err := stormguest.OpenLedger(f.ledger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run-child: %v\n", err)
		return exitFailed
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	runErr := stormguest.Run(ctx, stormguest.OSFS{Dir: f.dir}, led, f.cfg)
	if err := led.Close(); err != nil && runErr == nil {
		runErr = err
	}
	switch {
	case runErr == nil:
		return exitOK
	case errors.Is(runErr, stormguest.ErrInterrupted):
		fmt.Fprintf(os.Stderr, "stormguest: %v\n", runErr)
		return exitInterrupted
	default:
		fmt.Fprintf(os.Stderr, "stormguest: %v\n", runErr)
		return exitFailed
	}
}

func verify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	dir := fs.String("dir", "", "the directory to check (the volume, or a restore of it, mounted)")
	ledger := fs.String("ledger", "", "the guest's ledger")
	invoke := fs.Int64("invoke", 0, "a snapshot's window start (wall-clock ns); 0: the final state")
	complete := fs.Int64("complete", 0, "a snapshot's window end (wall-clock ns)")
	if err := fs.Parse(args); err != nil {
		return exitRefused
	}
	if *dir == "" || *ledger == "" || (*invoke == 0) != (*complete == 0) || *complete < *invoke {
		fmt.Fprintln(os.Stderr, "stormguest verify: --dir and --ledger are required; --invoke and --complete go together, invoke <= complete")
		return exitRefused
	}
	recs, err := stormguest.ReadLedger(*ledger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest verify: %v\n", err)
		return exitFailed
	}
	var w *stormguest.Window
	if *invoke != 0 {
		w = &stormguest.Window{Invoke: *invoke, Complete: *complete}
	} else if !stormguest.Ended(recs) {
		fmt.Fprintln(os.Stderr, "stormguest verify: the ledger has no end record: its guest was not reaped, or its supervisor has not finished; it is not a final state, nothing judged")
		return exitFailed
	}
	res, err := stormguest.Verify(*dir, recs, w)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest verify: %v\n", err)
		return exitFailed
	}
	b, _ := json.Marshal(res)
	fmt.Println(string(b))
	if len(res.Findings) != 0 {
		return exitFindings
	}
	return exitOK
}
