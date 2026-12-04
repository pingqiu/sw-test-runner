// stormguest is the storm's guest on one mounted volume (packs/v3block/stormguest).
//
//	stormguest run    --dir D --ledger L --volume V [--seed --duration --block-iops --file-ops --block-mib --dirs --max-files --stuck-after]
//	stormguest verify --dir D --ledger L [--invoke NS --complete NS]
//
// run exits 0 when every operation was acknowledged, 1 otherwise (the ledger
// still holds what was). verify prints its result as JSON and exits 0 when the
// directory holds every acknowledged write, 3 on a finding, 1 when it could
// not check.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pingqiu/sw-test-runner/packs/v3block/stormguest"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: stormguest run|verify ...")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run":
		os.Exit(run(os.Args[2:]))
	case "verify":
		os.Exit(verify(os.Args[2:]))
	default:
		fmt.Fprintf(os.Stderr, "stormguest: unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func run(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	dir := fs.String("dir", "", "the guest's directory on the mounted volume")
	ledger := fs.String("ledger", "", "the ledger file to create, on the host's own disk")
	cfg := stormguest.Config{}
	fs.StringVar(&cfg.Volume, "volume", "", "the volume's name (in every block's content)")
	fs.Int64Var(&cfg.Seed, "seed", 1, "the run's seed")
	fs.DurationVar(&cfg.Duration, "duration", time.Minute, "how long new operations start")
	fs.Float64Var(&cfg.BlockIOPS, "block-iops", 20, "4 KiB block writes per second, each fsynced")
	fs.Float64Var(&cfg.FileOPS, "file-ops", 5, "file replacements or removals per second")
	blockMiB := fs.Int64("block-mib", 256, "the block file's size in MiB")
	fs.IntVar(&cfg.Dirs, "dirs", 20, "directories of the file tree")
	fs.IntVar(&cfg.MaxFiles, "max-files", 2000, "paths the file work draws from")
	fs.DurationVar(&cfg.StuckAfter, "stuck-after", time.Minute, "an operation running this long past the end is recorded stuck")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || *ledger == "" || cfg.Volume == "" {
		fmt.Fprintln(os.Stderr, "stormguest run: --dir, --ledger and --volume are required")
		return 2
	}
	cfg.BlockBytes = *blockMiB << 20
	led, err := stormguest.CreateLedger(*ledger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	runErr := stormguest.Run(ctx, stormguest.OSFS{Dir: *dir}, led, cfg)
	if err := led.Close(); err != nil && runErr == nil {
		runErr = err
	}
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", runErr)
		return 1
	}
	return 0
}

func verify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	dir := fs.String("dir", "", "the directory to check (the volume, or a restore of it, mounted)")
	ledger := fs.String("ledger", "", "the guest's ledger")
	invoke := fs.Int64("invoke", 0, "a snapshot's window start (wall-clock ns); 0: the final state")
	complete := fs.Int64("complete", 0, "a snapshot's window end (wall-clock ns)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || *ledger == "" || (*invoke == 0) != (*complete == 0) || *complete < *invoke {
		fmt.Fprintln(os.Stderr, "stormguest verify: --dir and --ledger are required; --invoke and --complete go together, invoke <= complete")
		return 2
	}
	recs, err := stormguest.ReadLedger(*ledger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest verify: %v\n", err)
		return 1
	}
	var w *stormguest.Window
	if *invoke != 0 {
		w = &stormguest.Window{Invoke: *invoke, Complete: *complete}
	}
	res, err := stormguest.Verify(*dir, recs, w)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest verify: %v\n", err)
		return 1
	}
	b, _ := json.Marshal(res)
	fmt.Println(string(b))
	if len(res.Findings) != 0 {
		return 3
	}
	return 0
}
