package stormguest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

// Config is one guest run.
type Config struct {
	Volume     string        // names the volume in every block's content
	Seed       int64         // the run's seed: the same seed, the same offsets, paths and sizes
	Duration   time.Duration // how long new operations start
	Ops        int           // if > 0, each worker also stops after this many operations (tests)
	BlockIOPS  float64       // block writes per second (0: none)
	FileOPS    float64       // file operations per second (0: none)
	BlockBytes int64         // the block file's size, a multiple of BlockSize
	Dirs       int           // the file tree's directories
	MaxFiles   int           // paths the file work draws from
	StuckAfter time.Duration // an operation still running this long after Duration is recorded stuck
	Now        func() int64  // wall-clock ns (tests replace it)
}

func (c Config) now() int64 {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now().UnixNano()
}

// Run runs the guest until Duration has passed and its last operations
// returned. An operation that fails ends the run with its error; it is
// recorded as failed (what it attempted may or may not be there), never as
// acknowledged. One still running StuckAfter past Duration is recorded as
// stuck and ends the run with an error.
func Run(ctx context.Context, fs FS, led *Ledger, cfg Config) error {
	if cfg.BlockBytes <= 0 || cfg.BlockBytes%BlockSize != 0 {
		return fmt.Errorf("block file size %d is not a positive multiple of %d", cfg.BlockBytes, BlockSize)
	}
	if cfg.Dirs <= 0 || cfg.MaxFiles <= 0 {
		return fmt.Errorf("dirs %d and max files %d must be positive", cfg.Dirs, cfg.MaxFiles)
	}
	// The block file exists, at its size, before any block write: its zero
	// blocks are what a never-written block holds.
	start := cfg.now()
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
	if err := fs.SyncDir("."); err != nil {
		return err
	}
	if err := led.Append(Record{Kind: KindFile, Path: BlockFile, Len: cfg.BlockBytes, SHA: ZeroFileSHA(cfg.BlockBytes), Start: start, Ack: cfg.now()}); err != nil {
		return err
	}

	g := &guest{fs: fs, led: led, cfg: cfg, inflight: map[int]Record{}}
	end := time.Now().Add(cfg.Duration)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	worker := func(rate float64, op func(r *rand.Rand, seq int) error, seed int64) {
		defer wg.Done()
		if rate <= 0 {
			return
		}
		r := rand.New(rand.NewSource(seed))
		every := time.Duration(float64(time.Second) / rate)
		next := time.Now()
		for seq := 0; ; seq++ {
			if wait := time.Until(next); wait > 0 {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(wait):
				}
			}
			if !time.Now().Before(end) || runCtx.Err() != nil || (cfg.Ops > 0 && seq >= cfg.Ops) {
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
	go worker(cfg.BlockIOPS, g.blockWrite, cfg.Seed*2+1)
	go worker(cfg.FileOPS, g.fileOp, cfg.Seed*2+2)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Until(end) + cfg.StuckAfter):
		return g.stuck()
	}
	select {
	case err := <-errs:
		return err
	default:
		return nil
	}
}

type guest struct {
	fs       FS
	led      *Ledger
	cfg      Config
	mu       sync.Mutex
	inflight map[int]Record // per worker, the operation running now
	next     int
}

func (g *guest) begin(r Record) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.next++
	g.inflight[g.next] = r
	return g.next
}

func (g *guest) end(id int) {
	g.mu.Lock()
	delete(g.inflight, id)
	g.mu.Unlock()
}

// failed records an operation that returned an error: what it attempted
// may or may not have reached the volume.
func (g *guest) failed(r Record, err error) error {
	if aerr := g.led.Append(Record{Kind: KindFailed, Op: r.Kind, Path: r.Path, Off: r.Off, SHA: r.SHA, Start: r.Start}); aerr != nil {
		return fmt.Errorf("%w (and its failed record: %v)", err, aerr)
	}
	return err
}

// stuck records every operation still running and fails the run.
func (g *guest) stuck() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.inflight {
		_ = g.led.Append(Record{Kind: KindStuck, Op: r.Kind, Path: r.Path, Off: r.Off, SHA: r.SHA, Start: r.Start})
	}
	return fmt.Errorf("%d operation(s) still running %v after the run's end", len(g.inflight), g.cfg.StuckAfter)
}

// blockWrite writes one 4 KiB block at a random aligned offset and fsyncs.
func (g *guest) blockWrite(r *rand.Rand, seq int) error {
	off := r.Int63n(g.cfg.BlockBytes/BlockSize) * BlockSize
	data := BlockContent(g.cfg.Volume, seq, off)
	rec := Record{Kind: KindBlock, Path: BlockFile, Off: off, SHA: sha(data), Start: g.cfg.now()}
	id := g.begin(rec)
	defer g.end(id)
	if err := g.writeBlock(data, off); err != nil {
		return g.failed(rec, err)
	}
	rec.Ack = g.cfg.now() // the fsync returned: now, and only now, the record
	return g.led.Append(rec)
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
// (the directory fsynced), about one removal in five.
func (g *guest) fileOp(r *rand.Rand, seq int) error {
	idx := r.Intn(g.cfg.MaxFiles)
	dir := dirName(idx % g.cfg.Dirs)
	path := filepath.Join(dir, fmt.Sprintf("f%05d", idx))
	if r.Intn(5) == 0 {
		rec := Record{Kind: KindDelete, Path: path, Start: g.cfg.now()}
		id := g.begin(rec)
		defer g.end(id)
		if err := g.fs.Remove(path); err != nil {
			if os.IsNotExist(err) {
				return nil // nothing there: no operation, no record
			}
			return g.failed(rec, fmt.Errorf("remove %s: %w", path, err))
		}
		if err := g.fs.SyncDir(dir); err != nil {
			return g.failed(rec, fmt.Errorf("fsync %s after removing %s: %w", dir, path, err))
		}
		rec.Ack = g.cfg.now()
		return g.led.Append(rec)
	}
	size := 4096 + r.Intn(60*1024+1)
	data := make([]byte, size)
	r.Read(data)
	copy(data, fmt.Sprintf("%s|%d|%s|", g.cfg.Volume, seq, path))
	rec := Record{Kind: KindFile, Path: path, SHA: sha(data), Start: g.cfg.now()}
	id := g.begin(rec)
	defer g.end(id)
	if err := g.replaceFile(dir, path, data); err != nil {
		return g.failed(rec, err)
	}
	rec.Ack = g.cfg.now()
	return g.led.Append(rec)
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
