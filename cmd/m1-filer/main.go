// Command m1-filer measures one weed filer's metadata cost at many objects,
// through the product's own client (M1 of the measurement plan): the
// seaweed-block module's chunkstore.DialSWFS (the filer, over gRPC, and the
// volume server, through its Blobs), its BCatalog and LayoutStore, and its
// layout package. It never writes filer HTTP or gRPC of its own and never
// reads a log to decide anything: every operation is a product call, typed
// ok / refused / unknown from the product's answer, timed alone and with
// its Filer / Blobs sub-calls (a wrapper around the product's interfaces).
//
// Two halves. The files without a build line are product-free: flags,
// phases, the history, statistics, the environment record; the runner
// module builds and tests them. The files with "//go:build ignore" (the
// port's implementation, the timing wrappers, the outcome typing, the key
// names, and their tests) import the product: scenarios/m1/build-m1filer.sh
// compiles both halves inside the run's PRODUCT_SRC checkout and records its
// commit (productSHA). A runner build has no product: only env and evict.
//
// One invocation runs one phase and appends to the history (JSON lines):
//
//	ready    create volume 0 and its chunk 0, retried until the store answers
//	probe    read volume 0's HEAD, retried until the filer answers (read only)
//	fill     create chunks up to the cumulative --target, resumable
//	measure  lookup, HEAD conditional update and list at the current --n
//	delete   delete volume --volume through the product's volume delete
//	env      the environment record alone (also written around every phase)
//	evict    drop the filer store's files from the page cache (Linux; the
//	         filer stopped): the cold point's first step
//
// Volumes are created with layout.CreateVolume (BCatalog.CreateVolume)
// directly, no blockmaster, as ruled; the delete's master authority is
// therefore the driver's noMaster (no lease can exist).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const productModule = "github.com/seaweedfs/seaweed-block"

type config struct {
	phase, filerGRPC, base, history, seed, point, productLog string
	perVol, target, n, sample                                int64
	c, lookups, updatesVol, staleEvery, listPages, listFull  int
	concs                                                    []int
	volume                                                   int
	checkCold                                                bool
	randSeed                                                 uint64
	timeout, deleteBound, readyBound, rateEvery              time.Duration
	envSrc                                                   envSources
}

func parseFlags(args []string, stderr io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet("m1-filer", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.phase, "phase", "", "ready | probe | fill | measure | delete | env | evict")
	fs.StringVar(&c.filerGRPC, "filer-grpc", "", "the filer's gRPC address, host:port")
	fs.StringVar(&c.base, "base", "/m1", "the chunk store's base directory in the filer")
	fs.StringVar(&c.history, "history", "", "the history file (JSON lines), appended")
	fs.StringVar(&c.seed, "seed", "", "the run's seed: volume ids derive from it (a resumed fill uses the same)")
	fs.StringVar(&c.point, "point", "", "this measurement's label (for example n1000000, cold, postdelete-0m)")
	fs.StringVar(&c.productLog, "product-log", "", "where the product's own log lines go (default: stderr)")
	fs.Int64Var(&c.perVol, "per-volume", 4194304, "chunks per volume (the product's cap at 4 MiB chunks: 4194304)")
	fs.Int64Var(&c.target, "target", 0, "fill: the cumulative chunk count to reach")
	fs.Int64Var(&c.n, "n", 0, "measure: the cumulative chunk count the fill reached")
	fs.Int64Var(&c.sample, "create-sample", 100000, "fill: the step's last creates kept raw (inv and cpl)")
	fs.IntVar(&c.c, "c", 64, "fill: concurrency")
	concs := fs.String("concs", "1,64", "measure: the lookup and HEAD update concurrencies")
	fs.IntVar(&c.lookups, "lookups", 100000, "measure: uniform random lookups per concurrency")
	fs.IntVar(&c.updatesVol, "updates-per-volume", 10000, "measure: HEAD updates per live volume per concurrency")
	fs.IntVar(&c.staleEvery, "stale-every", 1000, "measure: at c = 1 every n-th HEAD update is sent stale (must be refused)")
	fs.IntVar(&c.listPages, "list-pages", 1000, "measure: random first pages of 1000")
	fs.IntVar(&c.listFull, "list-full", 100, "measure: full-shard listings")
	fs.IntVar(&c.volume, "volume", 0, "delete: the volume index to delete")
	fs.BoolVar(&c.checkCold, "check-cold", false, "measure: read the store's page-cache residency first and type the point (cold, or cold_not_cold above 5%)")
	fs.Uint64Var(&c.randSeed, "rand-seed", 1, "measure: the key draw's seed (recorded)")
	fs.DurationVar(&c.timeout, "timeout", 12*time.Hour, "the phase's bound")
	fs.DurationVar(&c.deleteBound, "delete-bound", 120*time.Second, "delete: a sweep's no-progress window (the product CLI's --timeout default)")
	fs.DurationVar(&c.readyBound, "ready-bound", 120*time.Second, "ready: how long the store may take to answer")
	fs.DurationVar(&c.rateEvery, "rate-every", 10*time.Second, "fill and delete: progress record interval")
	fs.StringVar(&c.envSrc.weed, "weed", "", "env: the weed binary (its version is recorded)")
	fs.IntVar(&c.envSrc.filerPID, "filer-pid", 0, "env: the filer's pid (/proc RSS, CPU, cgroup)")
	fs.StringVar(&c.envSrc.filerMetrics, "filer-metrics", "", "env: the filer's metrics address (its store label)")
	fs.StringVar(&c.envSrc.storeDir, "filer-store-dir", "", "env: the filer's store directory (disk use); evict: its files")
	fs.IntVar(&c.envSrc.volumePID, "volume-pid", 0, "env: the volume server's pid (memory, recorded only)")
	fs.StringVar(&c.envSrc.volumeHTTP, "volume-http", "", "env: the volume server's HTTP address (needle count, recorded only)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	for _, f := range strings.Split(*concs, ",") {
		v, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || v < 1 {
			return c, fmt.Errorf("--concs %q: each a positive integer", *concs)
		}
		c.concs = append(c.concs, v)
	}
	if c.history == "" || c.seed == "" {
		return c, errors.New("--history and --seed are required")
	}
	switch c.phase {
	case "ready", "probe", "fill", "measure", "delete":
		if c.filerGRPC == "" {
			return c, fmt.Errorf("--phase %s needs --filer-grpc", c.phase)
		}
	case "env", "evict":
	default:
		return c, fmt.Errorf("--phase %q: ready, probe, fill, measure, delete, env or evict", c.phase)
	}
	return c, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "m1-filer:", err)
		return 2
	}
	if cfg.productLog != "" {
		f, err := os.OpenFile(cfg.productLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintln(stderr, "m1-filer:", err)
			return 2
		}
		defer f.Close()
		log.SetOutput(f)
	}
	h, err := openHistory(cfg.history)
	if err != nil {
		fmt.Fprintln(stderr, "m1-filer:", err)
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx, cancelT := context.WithTimeout(ctx, cfg.timeout)
	defer cancelT()
	h.put(runRecord(cfg, args, h.inv))
	err = runPhase(ctx, cfg, h)
	// The invocation's end, last: without it (a crash, a kill) the
	// invocation is incomplete and the table judges nothing of it.
	h.put(endRec{K: "end", Inv: h.inv, Phase: cfg.phase, Point: cfg.point, OK: err == nil, Err: errText(err)})
	if cerr := h.close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Fprintln(stderr, "m1-filer:", err)
		return 1
	}
	return 0
}

func runPhase(ctx context.Context, cfg config, h *history) error {
	h.put(readEnv(ctx, cfg.envSrc, h.inv, cfg.phase, cfg.point, "before"))
	defer func() { h.put(readEnv(context.Background(), cfg.envSrc, h.inv, cfg.phase, cfg.point, "after")) }()
	switch cfg.phase {
	case "env":
		return nil
	case "evict":
		return evict(cfg.envSrc.storeDir, h)
	}
	if openProduct == nil {
		return errors.New("built without the product: build with scenarios/m1/build-m1filer.sh against PRODUCT_SRC")
	}
	p, closeP, err := openProduct(cfg)
	if err != nil {
		return err
	}
	defer closeP()
	d, err := newDriver(h, p, cfg.perVol)
	if err != nil {
		return err
	}
	switch cfg.phase {
	case "ready":
		return d.ready(ctx, cfg.readyBound)
	case "probe":
		return d.probe(ctx, cfg.point, cfg.readyBound)
	case "fill":
		return d.fill(ctx, fillOpts{point: cfg.point, target: cfg.target, c: cfg.c, sample: cfg.sample, rateNs: cfg.rateEvery.Nanoseconds()})
	case "measure":
		// admitted only on an established fill of this N (its occupancy
		// counted after the fill): a failed fill never claims its target
		if err := h.flush(); err != nil {
			return err
		}
		ok, err := admitted(cfg.history, cfg.n)
		if err != nil || !ok {
			reason := "no established fill of this N in the history"
			if err != nil {
				reason = err.Error()
			}
			h.put(admissionRec{K: "admission", Inv: h.inv, Point: cfg.point, N: cfg.n, Admitted: false, Reason: reason})
			return fmt.Errorf("measure at N=%d not admitted: %s", cfg.n, reason)
		}
		h.put(admissionRec{K: "admission", Inv: h.inv, Point: cfg.point, N: cfg.n, Admitted: true})
		if cfg.checkCold {
			// the cold point's residency, just before its measure: > 5% resident
			// types the point cold_not_cold (the table does not judge it as cold)
			residency(h, cfg.envSrc.storeDir, cfg.point, "before-measure", true)
		}
		return d.measure(ctx, measureOpts{point: cfg.point, n: cfg.n, concs: cfg.concs, lookups: cfg.lookups, updatesVol: cfg.updatesVol,
			staleEvery: cfg.staleEvery, listPages: cfg.listPages, listFull: cfg.listFull, rng: rand.New(rand.NewPCG(cfg.randSeed, 0x6d31))})
	case "delete":
		return d.deleteVolume(ctx, cfg.point, cfg.volume, cfg.deleteBound, cfg.rateEvery.Nanoseconds())
	}
	return nil
}

type endRec struct {
	K     string `json:"k"`
	Inv   int64  `json:"inv"`
	Phase string `json:"phase"`
	Point string `json:"point"`
	OK    bool   `json:"ok"`
	Err   string `json:"err,omitempty"`
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

type runRec struct {
	K       string            `json:"k"`
	Inv     int64             `json:"inv"`
	Phase   string            `json:"phase"`
	Point   string            `json:"point"`
	Args    []string          `json:"args"`
	Product string            `json:"product_module"` // path@version, from the build
	SHA     string            `json:"product_sha"`    // the PRODUCT_SRC commit it was built from
	Go      string            `json:"go"`
	Ops     map[string]string `json:"ops"` // each op name -> the product call
	Notes   []string          `json:"notes"`
}

func runRecord(cfg config, args []string, inv int64) runRec {
	r := runRec{K: "run", Inv: inv, Phase: cfg.phase, Point: cfg.point, Args: args, Product: "not reported", SHA: productSHA, Go: "not reported",
		Ops: map[string]string{
			opCreateVolume: "chunkstore.BCatalog.CreateVolume -> layout.CreateVolume (VOLUME, then HEAD: exclusive CreateEntry, inline)",
			opCreate:       "chunkstore.LayoutStore.Create: Blobs.Put (AssignVolume + needle POST), then CreateEntry o_excl",
			opStat:         "chunkstore.LayoutStore.Stat: LookupDirectoryEntry",
			opReadHead:     "chunkstore.LayoutStore.ReadHead: LookupDirectoryEntry",
			opUpdateHead:   "chunkstore.LayoutStore.UpdateHead(gen, head, commit): UpdateEntry expected_extended {gen, volume}",
			opList:         "chunkstore.LayoutStore.ListChunkCandidates: ListEntries, pages of 1000",
			opDeleteVolume: "chunkstore.BCatalog.DeleteVolume -> layout.DeleteVolume (HEAD deleting, list, DeleteEntry per object, HEAD deleted)",
		},
		Notes: []string{"no blockmaster: volumes by layout.CreateVolume, the delete's authority a stand-in (ruling)"}}
	if bi, ok := debug.ReadBuildInfo(); ok {
		r.Go = bi.GoVersion
		if bi.Main.Path == productModule {
			r.Product = bi.Main.Path + "@" + bi.Main.Version + " (built inside PRODUCT_SRC)"
		}
		for _, m := range bi.Deps {
			if m.Path == productModule {
				r.Product = m.Path + "@" + m.Version
				if m.Replace != nil {
					r.Product += " => " + m.Replace.Path + "@" + m.Replace.Version
				}
			}
		}
	}
	return r
}
