package stormguest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// testFS is the real file system, except that Windows refuses to fsync a
// directory: there that call is skipped (the guest runs on Linux).
type testFS struct{ OSFS }

func (o testFS) SyncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return o.OSFS.SyncDir(dir)
}

// orderFS is testFS logging every call that can acknowledge a write (an
// fsync of a file or a directory), every write, rename and removal, and every
// ledger append, in order.
type orderFS struct {
	testFS
	mu  *sync.Mutex
	log *[]string
}

func (o orderFS) note(s string) { o.mu.Lock(); *o.log = append(*o.log, s); o.mu.Unlock() }

type orderFile struct {
	*os.File
	fs   orderFS
	name string
}

func (f orderFile) WriteAt(p []byte, off int64) (int, error) {
	n, err := f.File.WriteAt(p, off)
	f.fs.note(fmt.Sprintf("write %s %d", f.name, off))
	return n, err
}

func (f orderFile) Sync() error {
	err := f.File.Sync()
	f.fs.note("sync " + f.name)
	return err
}

func (o orderFS) Create(name string) (File, error) {
	f, err := os.OpenFile(o.path(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	return orderFile{f, o, name}, nil
}

func (o orderFS) OpenRW(name string) (File, error) {
	f, err := os.OpenFile(o.path(name), os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	return orderFile{f, o, name}, nil
}

func (o orderFS) Rename(a, b string) error {
	err := o.testFS.Rename(a, b)
	o.note("rename " + b)
	return err
}

func (o orderFS) Remove(name string) error {
	err := o.testFS.Remove(name)
	o.note("remove " + name)
	return err
}

func (o orderFS) SyncDir(dir string) error {
	err := o.testFS.SyncDir(dir)
	o.note("syncdir " + dir)
	return err
}

// orderWriter logs each ledger record as it is appended.
type orderWriter struct{ fs orderFS }

func (w orderWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		var r Record
		if json.Unmarshal([]byte(line), &r) == nil {
			w.fs.note(fmt.Sprintf("ledger %s %d %s %d", r.Kind, r.ID, r.Path, r.Off))
		}
	}
	return len(p), nil
}

func quickConfig() Config {
	// A fixed operation count, not a time: a loaded machine runs fewer
	// operations per second, never fewer operations.
	return Config{Volume: "v1", Seed: 7, Duration: 5 * time.Minute, Ops: 60, BlockIOPS: 1000, FileOPS: 500,
		BlockBytes: 64 * BlockSize, Dirs: 3, MaxFiles: 6}
}

// Every operation's intent precedes its first call, and its acknowledgement
// follows its own operation and then the fsync that acknowledged it: a block
// write at its offset then the block file's fsync; a rename or removal of its
// path then its directory's fsync. A record before that would claim a write
// the volume never acknowledged.
func TestALedgerRecordFollowsItsAcknowledgingFsync(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	var events []string
	fs := orderFS{testFS{OSFS{dir}}, &mu, &events}
	if err := Run(context.Background(), fs, NewLedger(orderWriter{fs}), quickConfig()); err != nil {
		t.Fatal(err)
	}
	blocks, files := 0, 0
	begun := map[string]int{} // id -> index of its begin
	// The two workers interleave, but each one's calls are sequential: the
	// newest operation event of a record's worker must be its own operation,
	// with its acknowledging fsync after it, and its begin before that.
	check := func(i int, op func(string) bool, own, ack string, id string) {
		t.Helper()
		synced := false
		for j := i - 1; j >= 0; j-- {
			if events[j] == ack {
				synced = true
			}
			if op(events[j]) {
				if events[j] != own || !synced {
					t.Fatalf("record %q: its worker's newest operation is %q (want %q), fsync after it: %v\n%s", events[i], events[j], own, synced, strings.Join(events[max(0, i-10):i+1], "\n"))
				}
				if b, ok := begun[id]; !ok || b > j {
					t.Fatalf("record %q: its begin is not before its operation (begin at %d, operation at %d)", events[i], b, j)
				}
				return
			}
		}
		t.Fatalf("record %q has no operation before it", events[i])
	}
	isBlockOp := func(e string) bool { return strings.HasPrefix(e, "write "+BlockFile+" ") }
	isFileOp := func(e string) bool { return strings.HasPrefix(e, "rename ") || strings.HasPrefix(e, "remove ") }
	for i, e := range events {
		f := strings.Fields(e)
		if f[0] != "ledger" {
			continue
		}
		switch f[1] {
		case KindBegin:
			begun[f[2]] = i
		case KindBlock:
			blocks++
			check(i, isBlockOp, "write "+BlockFile+" "+f[4], "sync "+BlockFile, f[2])
		case KindFile:
			files++
			check(i, isFileOp, "rename "+f[3], "syncdir "+filepath.ToSlash(filepath.Dir(f[3])), f[2])
		case KindDelete:
			files++
			check(i, isFileOp, "remove "+f[3], "syncdir "+filepath.ToSlash(filepath.Dir(f[3])), f[2])
		}
	}
	if blocks != 60 || files < 30 {
		t.Fatalf("%d block and %d file records: want 60 and at least 30", blocks, files)
	}
}

func runGuest(t *testing.T, cfg Config) (string, []Record) {
	t.Helper()
	dir := t.TempDir()
	var buf bytes.Buffer
	if err := Run(context.Background(), testFS{OSFS{dir}}, NewLedger(&buf), cfg); err != nil {
		t.Fatal(err)
	}
	recs, err := ParseLedger(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return dir, recs
}

// pathEndingWith is a path whose final expectation is exactly v.
func pathEnding(t *testing.T, recs []Record, ok func(e Expectation, p string) bool) string {
	t.Helper()
	e, err := Expected(recs, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Kind == KindFile && ok(e, r.Path) {
			return r.Path
		}
	}
	t.Fatal("no such path: the run did too little to judge")
	return ""
}

func mutate(t *testing.T, path string, off int64, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(b, off); err != nil {
		t.Fatal(err)
	}
}

// Verify finds nothing on the guest's own directory, and a finding for each
// alteration: a written block's bytes, a never-written block's zeros, a
// file's bytes, a file gone, a removed file back.
func TestVerifyFindsEveryAlteredAcknowledgedWrite(t *testing.T) {
	dir, recs := runGuest(t, quickConfig())
	res, err := Verify(dir, recs, nil)
	if err != nil || len(res.Findings) != 0 || res.Blocks != 64 || res.Files == 0 {
		t.Fatalf("the guest's own directory: %+v %v; want no finding over all 64 blocks and some files", res, err)
	}
	e, _ := Expected(recs, nil)
	var written, untouched int64 = -1, -1
	for off := int64(0); off < e.BlockBytes; off += BlockSize {
		if e.Blocks[off] != nil && written < 0 {
			written = off
		}
		if e.Blocks[off] == nil && untouched < 0 {
			untouched = off
		}
	}
	if written < 0 || untouched < 0 {
		t.Fatalf("written %d untouched %d: the run must leave both", written, untouched)
	}
	held := pathEnding(t, recs, func(e Expectation, p string) bool { return len(e.Files[p]) == 1 && !e.Files[p][Absent] })
	for _, c := range []struct {
		name string
		do   func(t *testing.T)
		path string
		off  int64
	}{
		{"a written block's bytes", func(t *testing.T) { mutate(t, filepath.Join(dir, BlockFile), written+100, []byte{'X'}) }, BlockFile, written},
		{"a never-written block's zeros", func(t *testing.T) { mutate(t, filepath.Join(dir, BlockFile), untouched+7, []byte{1}) }, BlockFile, untouched},
		{"a file's bytes", func(t *testing.T) { mutate(t, filepath.Join(dir, filepath.FromSlash(held)), 0, []byte{'#'}) }, held, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.do(t)
			res, err := Verify(dir, recs, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range res.Findings {
				if f.Path == c.path && f.Off == c.off {
					return
				}
			}
			t.Fatalf("no finding for %s at %d: %+v", c.path, c.off, res.Findings)
		})
	}
}

// A path the ledger records as removed must be absent, and a held file must
// be there: a removal with its records verifies clean (the control); the
// file back, or a held file gone, is a finding.
func TestVerifyFindsARemovedFileBackAndAFileGone(t *testing.T) {
	dir, recs := runGuest(t, quickConfig())
	held := pathEnding(t, recs, func(e Expectation, p string) bool { return len(e.Files[p]) == 1 && !e.Files[p][Absent] })
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(held))); err != nil {
		t.Fatal(err)
	}
	if res, _ := Verify(dir, recs, nil); len(res.Findings) != 1 || res.Findings[0].Path != held || res.Findings[0].Got != Absent {
		t.Fatalf("a held file gone: %+v", res.Findings)
	}
	now := time.Now().UnixNano()
	recs = append(recs, Record{Kind: KindBegin, ID: 9999, Op: KindDelete, Path: held, Start: now}, Record{Kind: KindDelete, ID: 9999, Path: held, Start: now, Ack: now + 1})
	if res, err := Verify(dir, recs, nil); err != nil || len(res.Findings) != 0 {
		t.Fatalf("a removal with its records: %+v %v; want no finding", res, err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(held)), []byte("back"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := Verify(dir, recs, nil)
	if len(res.Findings) != 1 || res.Findings[0].Path != held || res.Findings[0].Want[0] != Absent {
		t.Fatalf("the removed file back: %+v; want one finding, want absent", res.Findings)
	}
}

// A snapshot's window: a block acknowledged before Invoke must hold that
// value; one overlapping the window may hold the old or the new value; a
// write started after Complete is not there, and a location first written
// after Complete still holds what it held before (zeros, absent); an intent
// with no outcome that started in the window may have landed.
func TestVerifyAWindowAllowsOnlyWhatTheSnapshotCouldHold(t *testing.T) {
	const size = 4 * BlockSize
	a, b, c, d, u := BlockContent("v1", 1, 0), BlockContent("v1", 2, 0), BlockContent("v1", 3, 0), BlockContent("v1", 4, BlockSize), BlockContent("v1", 5, 2*BlockSize)
	file := []byte("a file first written after the window")
	begin := func(id int64, op, p string, off int64, h string, s int64) Record {
		return Record{Kind: KindBegin, ID: id, Op: op, Path: p, Off: off, SHA: h, Start: s}
	}
	ack := func(r Record, a int64) Record { r.Kind, r.Op, r.Ack = r.Op, "", a; return r }
	b1, b2, b3 := begin(1, KindBlock, BlockFile, 0, sha(a), 10), begin(2, KindBlock, BlockFile, 0, sha(b), 95), begin(3, KindBlock, BlockFile, 0, sha(c), 250)
	b4 := begin(4, KindBlock, BlockFile, BlockSize, sha(d), 260)   // a first write after the window
	b5 := begin(5, KindFile, "d000/f00001", 0, sha(file), 270)     // a file created after the window
	b6 := begin(6, KindBlock, BlockFile, 2*BlockSize, sha(u), 150) // started in the window, no outcome
	recs := []Record{{Kind: KindCreate, Path: BlockFile, Len: size, SHA: ZeroFileSHA(size), Start: 1, Ack: 2},
		b1, ack(b1, 20), b2, ack(b2, 105), b3, ack(b3, 255), b4, ack(b4, 265), b5, ack(b5, 280), b6}
	if _, err := ParseLedger(ledgerBytes(recs)); err != nil {
		t.Fatalf("the window's ledger is not valid: %v", err)
	}
	w := &Window{Invoke: 100, Complete: 200}
	for _, c := range []struct {
		name  string
		setup func(dir string)
		ok    bool
	}{
		{"the value acknowledged before", func(dir string) { mutate(t, filepath.Join(dir, BlockFile), 0, a) }, true},
		{"the overlapping value", func(dir string) { mutate(t, filepath.Join(dir, BlockFile), 0, b) }, true},
		{"a value written after", func(dir string) { mutate(t, filepath.Join(dir, BlockFile), 0, c) }, false},
		{"zero where a value was acknowledged before", func(dir string) {}, false},
		{"a first write after the window present", func(dir string) {
			mutate(t, filepath.Join(dir, BlockFile), 0, a)
			mutate(t, filepath.Join(dir, BlockFile), BlockSize, d)
		}, false},
		{"a file created after the window present", func(dir string) {
			mutate(t, filepath.Join(dir, BlockFile), 0, a)
			os.MkdirAll(filepath.Join(dir, "d000"), 0o755)
			os.WriteFile(filepath.Join(dir, "d000", "f00001"), file, 0o644)
		}, false},
		{"the unresolved intent's value", func(dir string) {
			mutate(t, filepath.Join(dir, BlockFile), 0, a)
			mutate(t, filepath.Join(dir, BlockFile), 2*BlockSize, u)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, BlockFile), make([]byte, size), 0o644); err != nil {
				t.Fatal(err)
			}
			c.setup(dir)
			res, err := Verify(dir, recs, w)
			if err != nil {
				t.Fatal(err)
			}
			if (len(res.Findings) == 0) != c.ok {
				t.Fatalf("findings %+v; want ok=%v", res.Findings, c.ok)
			}
		})
	}
}

func ledgerBytes(recs []Record) []byte {
	var b bytes.Buffer
	for _, r := range recs {
		j, _ := json.Marshal(r)
		b.Write(j)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// The ledger is read whole or not at all: only a last line without its
// newline is dropped. A complete line that is malformed, of an unknown kind,
// out of order, without a hash it must carry, or not matching its intent is an
// error, never a shorter ledger.
func TestParseLedgerRefusesAnyInvalidCompleteRecord(t *testing.T) {
	create := Record{Kind: KindCreate, Path: BlockFile, Len: 8192, SHA: ZeroFileSHA(8192), Start: 1, Ack: 2}
	h := sha(BlockContent("v1", 1, 0))
	begin := Record{Kind: KindBegin, ID: 1, Op: KindBlock, Path: BlockFile, Off: 0, SHA: h, Start: 3}
	acked := Record{Kind: KindBlock, ID: 1, Path: BlockFile, Off: 0, SHA: h, Start: 3, Ack: 4}
	good := ledgerBytes([]Record{create, begin, acked})
	if recs, err := ParseLedger(good); err != nil || len(recs) != 3 {
		t.Fatalf("a good ledger: %d records, %v", len(recs), err)
	}
	if recs, err := ParseLedger(append(append([]byte{}, good...), []byte(`{"k":"begin","id":2`)...)); err != nil || len(recs) != 3 {
		t.Fatalf("an unterminated tail: %d records, %v; want it dropped", len(recs), err)
	}
	mod := func(f func(r *Record)) []byte { r := acked; f(&r); return ledgerBytes([]Record{create, begin, r}) }
	// after is the good ledger with text after its last record, on its line.
	after := func(text string) []byte {
		return append(bytes.TrimSuffix(append([]byte{}, good...), []byte("\n")), []byte(text+"\n")...)
	}
	for name, bad := range map[string][]byte{
		"a malformed complete last line":     append(append([]byte{}, good...), []byte("{\"k\":\"block\"\n")...),
		"an unknown kind":                    mod(func(r *Record) { r.Kind = "blocks" }),
		"an unknown field":                   bytes.Replace(good, []byte(`"k":"block"`), []byte(`"k":"block","x":1`), 1),
		"an acknowledgement without begin":   mod(func(r *Record) { r.ID = 7 }),
		"a hash that does not match":         mod(func(r *Record) { r.SHA = ZeroBlockSHA }),
		"an acknowledgement before start":    mod(func(r *Record) { r.Ack = 2 }),
		"a begin without its hash":           ledgerBytes([]Record{create, {Kind: KindBegin, ID: 1, Op: KindBlock, Path: BlockFile, Start: 3}}),
		"an unaligned offset":                ledgerBytes([]Record{create, {Kind: KindBegin, ID: 1, Op: KindBlock, Path: BlockFile, Off: 100, SHA: h, Start: 3}}),
		"a path outside the directory":       ledgerBytes([]Record{create, {Kind: KindBegin, ID: 1, Op: KindFile, Path: "../x", SHA: h, Start: 3}}),
		"no create record first":             ledgerBytes([]Record{begin, acked}),
		"a second create record":             ledgerBytes([]Record{create, create}),
		"a block at the file's end":          ledgerBytes([]Record{create, {Kind: KindBegin, ID: 1, Op: KindBlock, Path: BlockFile, Off: 8192, SHA: h, Start: 3}}),
		"a block past the file's end":        ledgerBytes([]Record{create, {Kind: KindBegin, ID: 1, Op: KindBlock, Path: BlockFile, Off: 1 << 40, SHA: h, Start: 3}}),
		"a block file past the maximum":      ledgerBytes([]Record{{Kind: KindCreate, Path: BlockFile, Len: MaxBlockBytes + BlockSize, SHA: create.SHA, Start: 1, Ack: 2}}),
		"a completed operation's ID again":   ledgerBytes([]Record{create, begin, acked, begin, acked}),
		"a closing brace after the record":   after("}"),
		"a closing bracket after the record": after("]"),
		"junk after the record":              after(" x"),
		"a second record on the line":        after(`{"k":"killed","s":5}`),
		"a record after the end":             ledgerBytes([]Record{create, {Kind: KindEnd, Op: EndExited, Start: 5}, begin}),
		"an end of no known kind":            ledgerBytes([]Record{create, {Kind: KindEnd, Op: "gone", Start: 5}}),
	} {
		t.Run(name, func(t *testing.T) {
			if recs, err := ParseLedger(bad); err == nil {
				t.Fatalf("read as %d records", len(recs))
			}
		})
	}
}

// Low rates never hold the guest past its duration (a wait is bounded by the
// workload's end), and the run finishes as planned.
func TestALowRateRunEndsAtItsDuration(t *testing.T) {
	cfg := quickConfig()
	cfg.Ops, cfg.Duration, cfg.BlockIOPS, cfg.FileOPS = 0, 300*time.Millisecond, 0.001, 0.001
	start := time.Now()
	var buf bytes.Buffer
	if err := Run(context.Background(), testFS{OSFS{t.TempDir()}}, NewLedger(&buf), cfg); err != nil {
		t.Fatalf("a low-rate run: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("a 300 ms run took %v", d)
	}
}

// A run its caller cancels before the planned duration is interrupted, never
// a success.
func TestACancelledRunIsInterrupted(t *testing.T) {
	cfg := quickConfig()
	cfg.Ops, cfg.Duration, cfg.BlockIOPS, cfg.FileOPS = 0, time.Minute, 50, 10
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	var buf bytes.Buffer
	if err := Run(ctx, testFS{OSFS{t.TempDir()}}, NewLedger(&buf), cfg); err != ErrInterrupted {
		t.Fatalf("a cancelled run: %v, want ErrInterrupted", err)
	}
	if _, err := ParseLedger(buf.Bytes()); err != nil {
		t.Fatalf("the interrupted run's ledger: %v", err)
	}
}

// A configuration that cannot run is refused before anything is written.
func TestConfigCheckRefusesBeforeAnyWrite(t *testing.T) {
	for name, f := range map[string]func(c *Config){
		"zero duration":     func(c *Config) { c.Duration = 0 },
		"negative duration": func(c *Config) { c.Duration = -time.Second },
		"NaN rate":          func(c *Config) { c.BlockIOPS = math.NaN() },
		"infinite rate":     func(c *Config) { c.FileOPS = math.Inf(1) },
		"negative rate":     func(c *Config) { c.BlockIOPS = -1 },
		"no work":           func(c *Config) { c.BlockIOPS, c.FileOPS = 0, 0 },
		"unaligned size":    func(c *Config) { c.BlockBytes = 4097 },
		"oversized":         func(c *Config) { c.BlockBytes = MaxBlockBytes + BlockSize },
		"no directories":    func(c *Config) { c.Dirs = 0 },
		"no volume":         func(c *Config) { c.Volume = "" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := quickConfig()
			f(&cfg)
			dir := t.TempDir()
			var buf bytes.Buffer
			if err := Run(context.Background(), testFS{OSFS{dir}}, NewLedger(&buf), cfg); err == nil {
				t.Fatal("ran")
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 || buf.Len() != 0 {
				t.Fatalf("wrote %d entries and %d ledger bytes before refusing", len(entries), buf.Len())
			}
		})
	}
}
