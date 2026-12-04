package stormguest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FS is what the guest does to its file system; every call it makes goes
// through it, so a test can see their order.
type FS interface {
	Create(name string) (File, error) // create or truncate, write-only
	OpenRW(name string) (File, error) // open an existing file read-write
	Rename(oldName, newName string) error
	Remove(name string) error
	MkdirAll(dir string) error
	SyncDir(dir string) error
}

// File is an open file of the guest.
type File interface {
	Write(p []byte) (int, error)
	WriteAt(p []byte, off int64) (int, error)
	Truncate(size int64) error
	Sync() error
	Close() error
}

// OSFS is the guest's real file system, rooted at Dir.
type OSFS struct{ Dir string }

func (o OSFS) path(name string) string { return filepath.Join(o.Dir, name) }

func (o OSFS) Create(name string) (File, error) {
	return os.OpenFile(o.path(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
}
func (o OSFS) OpenRW(name string) (File, error) { return os.OpenFile(o.path(name), os.O_RDWR, 0) }
func (o OSFS) Rename(a, b string) error         { return os.Rename(o.path(a), o.path(b)) }
func (o OSFS) Remove(name string) error         { return os.Remove(o.path(name)) }
func (o OSFS) MkdirAll(dir string) error        { return os.MkdirAll(o.path(dir), 0o755) }
func (o OSFS) SyncDir(dir string) error {
	d, err := os.Open(o.path(dir))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// MaxBlockBytes bounds the block file (64 GiB).
const MaxBlockBytes = 64 << 30

// MaxDuration bounds a run's duration (a week): every deadline built on it
// stays representable.
const MaxDuration = 7 * 24 * time.Hour

// Rates are zero (none) or within [MinRate, MaxRate] per second: the interval
// between two operations is then a representable duration.
const (
	MinRate = 1e-3
	MaxRate = 1e6
)

// Config is one guest run.
type Config struct {
	Volume     string        // names the volume in every block's content
	Seed       int64         // the same seed, the same offsets, paths and sizes
	Duration   time.Duration // how long new operations start
	Ops        int           // if > 0, each worker also stops after this many operations (tests)
	BlockIOPS  float64       // block writes per second (0: none)
	FileOPS    float64       // file operations per second (0: none)
	BlockBytes int64         // the block file's size, a multiple of BlockSize
	Dirs       int           // the file tree's directories
	MaxFiles   int           // paths the file work draws from
	Now        func() int64  // wall-clock ns (tests replace it)
}

// Check refuses a configuration before the guest touches anything.
func (c Config) Check() error {
	switch {
	case c.Volume == "":
		return errors.New("no volume name")
	case c.Duration <= 0 || c.Duration > MaxDuration:
		return fmt.Errorf("duration %v must be positive, at most %v", c.Duration, MaxDuration)
	case c.Ops < 0:
		return fmt.Errorf("ops %d", c.Ops)
	case !validRate(c.BlockIOPS) || !validRate(c.FileOPS):
		return fmt.Errorf("rates %v and %v must each be zero or within [%v, %v]", c.BlockIOPS, c.FileOPS, MinRate, MaxRate)
	case c.BlockIOPS == 0 && c.FileOPS == 0:
		return errors.New("both rates are zero: no workload")
	case c.BlockBytes <= 0 || c.BlockBytes%BlockSize != 0 || c.BlockBytes > MaxBlockBytes:
		return fmt.Errorf("block file size %d is not a positive multiple of %d up to %d", c.BlockBytes, BlockSize, int64(MaxBlockBytes))
	case c.Dirs <= 0 || c.MaxFiles <= 0 || c.Dirs > 100000 || c.MaxFiles > 10000000:
		return fmt.Errorf("dirs %d and max files %d must be positive (at most 1e5 and 1e7)", c.Dirs, c.MaxFiles)
	}
	return nil
}

func validRate(r float64) bool { return r == 0 || (!math.IsNaN(r) && r >= MinRate && r <= MaxRate) }

func (c Config) now() int64 {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now().UnixNano()
}

// ErrInterrupted is a run its caller ended before the planned duration.
var ErrInterrupted = errors.New("interrupted before the planned duration")

// ErrNoWork is a run whose duration passed without one operation: a workload
// that never ran is not a finished one.
var ErrNoWork = errors.New("no operation ran within the duration")

// Run initializes the guest's directory, then runs its workload for Duration
// (the clock starts after initialization) until its last operations
// returned. An operation that fails ends the run with its error (recorded as
// failed); a run its caller cancels ends with ErrInterrupted; a run with no
// operation ends with ErrNoWork. Run does not bound an operation that never
// returns: its supervisor does (the guest's lifetime, initialization
// included, is a process the supervisor kills and reaps).
func Run(ctx context.Context, fs FS, led *Ledger, cfg Config) error {
	if err := cfg.Check(); err != nil {
		return err
	}
	// The block file exists, at its size, before any block write: its zero
	// blocks are what a never-written block holds.
	start := cfg.now()
	if err := createBlockFile(fs, cfg); err != nil {
		return err
	}
	if err := led.Append(Record{Kind: KindCreate, Path: BlockFile, Len: cfg.BlockBytes, SHA: ZeroFileSHA(cfg.BlockBytes), Start: start, Ack: cfg.now()}); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ErrInterrupted
	}
	end := time.Now().Add(cfg.Duration)
	g := &guest{fs: fs, led: led, cfg: cfg, exists: map[string]bool{}}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	finished := make([]bool, 2) // a worker that stopped at the end or its op count
	worker := func(w int, rate float64, op func(r *rand.Rand, seq int) error, seed int64) {
		defer wg.Done()
		if rate <= 0 {
			finished[w] = true
			return
		}
		r := rand.New(rand.NewSource(seed))
		every := time.Duration(float64(time.Second) / rate)
		next := time.Now()
		for seq := 0; ; seq++ {
			// Wait for the next tick, never past the end of the workload.
			wait := time.Until(next)
			if left := time.Until(end); wait > left {
				wait = left
			}
			if wait > 0 {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(wait):
				}
			}
			if runCtx.Err() != nil {
				return
			}
			if !time.Now().Before(end) || (cfg.Ops > 0 && seq >= cfg.Ops) {
				finished[w] = true
				return
			}
			if err := op(r, seq); err != nil {
				errs <- err
				cancel()
				return
			}
			next = next.Add(every)
		}
	}
	wg.Add(2)
	go worker(0, cfg.BlockIOPS, g.blockWrite, cfg.Seed*2+1)
	go worker(1, cfg.FileOPS, g.fileOp, cfg.Seed*2+2)
	wg.Wait()
	select {
	case err := <-errs:
		return err
	default:
	}
	if !finished[0] || !finished[1] {
		return ErrInterrupted
	}
	if g.ops() == 0 {
		return ErrNoWork
	}
	return nil
}

func createBlockFile(fs FS, cfg Config) error {
	f, err := fs.Create(BlockFile)
	if err != nil {
		return err
	}
	if err := f.Truncate(cfg.BlockBytes); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	for i := 0; i < cfg.Dirs; i++ {
		if err := fs.MkdirAll(dirName(i)); err != nil {
			return err
		}
	}
	return fs.SyncDir(".")
}

type guest struct {
	fs     FS
	led    *Ledger
	cfg    Config
	mu     sync.Mutex
	id     int64
	exists map[string]bool // the file work's paths that exist (the guest is their only writer)
}

// ops is how many operations began (each takes the next ID).
func (g *guest) ops() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.id
}

func (g *guest) nextID() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.id++
	return g.id
}

// do records the operation's intent, runs it, and records its outcome: the
// acknowledgement only after op returned (its fsyncs done), failed otherwise.
func (g *guest) do(begin Record, op func() error) error {
	begin.Kind, begin.ID, begin.Start = KindBegin, g.nextID(), g.cfg.now()
	if err := g.led.Append(begin); err != nil {
		return err
	}
	out := begin
	out.Op = ""
	if err := op(); err != nil {
		out.Kind = KindFailed
		if aerr := g.led.Append(out); aerr != nil {
			return fmt.Errorf("%w (and its failed record: %v)", err, aerr)
		}
		return err
	}
	out.Kind, out.Ack = begin.Op, g.cfg.now() // the fsync returned: now, and only now, the acknowledgement
	return g.led.Append(out)
}

// blockWrite writes one 4 KiB block at a random aligned offset and fsyncs.
func (g *guest) blockWrite(r *rand.Rand, seq int) error {
	off := r.Int63n(g.cfg.BlockBytes/BlockSize) * BlockSize
	data := BlockContent(g.cfg.Volume, seq, off)
	return g.do(Record{Op: KindBlock, Path: BlockFile, Off: off, SHA: sha(data)}, func() error { return g.writeBlock(data, off) })
}

func (g *guest) writeBlock(data []byte, off int64) error {
	f, err := g.fs.OpenRW(BlockFile)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(data, off); err != nil {
		f.Close()
		return fmt.Errorf("block write at %d: %w", off, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("block fsync at %d: %w", off, err)
	}
	return f.Close()
}

// fileOp replaces a file's content in full (written to a temporary name,
// fsynced, renamed over its path, the directory fsynced), or removes a file
// that exists (the directory fsynced), about one removal in five.
func (g *guest) fileOp(r *rand.Rand, seq int) error {
	idx := r.Intn(g.cfg.MaxFiles)
	dir := dirName(idx % g.cfg.Dirs)
	path := dir + "/" + fmt.Sprintf("f%05d", idx)
	if r.Intn(5) == 0 {
		if !g.exists[path] {
			return nil // nothing there: no operation
		}
		err := g.do(Record{Op: KindDelete, Path: path}, func() error {
			if err := g.fs.Remove(path); err != nil {
				return fmt.Errorf("remove %s: %w", path, err)
			}
			if err := g.fs.SyncDir(dir); err != nil {
				return fmt.Errorf("fsync %s after removing %s: %w", dir, path, err)
			}
			return nil
		})
		if err == nil {
			delete(g.exists, path)
		}
		return err
	}
	size := 4096 + r.Intn(60*1024+1)
	data := make([]byte, size)
	r.Read(data)
	copy(data, fmt.Sprintf("%s|%d|%s|", g.cfg.Volume, seq, path))
	err := g.do(Record{Op: KindFile, Path: path, SHA: sha(data)}, func() error { return g.replaceFile(dir, path, data) })
	if err == nil {
		g.exists[path] = true
	}
	return err
}

// replaceFile writes data under a temporary name, fsyncs it, renames it over
// path and fsyncs the directory.
func (g *guest) replaceFile(dir, path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := g.fs.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := g.fs.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s: %w", tmp, err)
	}
	if err := g.fs.SyncDir(dir); err != nil {
		return fmt.Errorf("fsync %s after renaming %s: %w", dir, path, err)
	}
	return nil
}

func dirName(i int) string { return fmt.Sprintf("d%03d", i) }

// BlockContent is the 4 KiB a block write puts down: a tag naming the volume,
// the write and the offset, repeated, so a block read from the wrong volume,
// write or offset cannot match.
func BlockContent(volume string, seq int, off int64) []byte {
	tag := fmt.Sprintf("%s|%d|%d|", volume, seq, off)
	out := make([]byte, 0, BlockSize+len(tag))
	for len(out) < BlockSize {
		out = append(out, tag...)
	}
	return out[:BlockSize]
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ZeroBlockSHA is the sha256 of a zero 4 KiB block.
var ZeroBlockSHA = sha(make([]byte, BlockSize))

// ZeroFileSHA is the sha256 of size zero bytes (the block file as created).
func ZeroFileSHA(size int64) string {
	h := sha256.New()
	zero := make([]byte, 1<<20)
	for size > 0 {
		n := int64(len(zero))
		if size < n {
			n = size
		}
		h.Write(zero[:n])
		size -= n
	}
	return hex.EncodeToString(h.Sum(nil))
}
