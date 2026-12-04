package stormguest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// orderFS is the real file system under a directory, logging every call that
// can acknowledge a write (fsync of a file or a directory) and every ledger
// append, in order.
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

// orderWriter logs each ledger line as it is appended.
type orderWriter struct{ fs orderFS }

func (w orderWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		var r Record
		if json.Unmarshal([]byte(line), &r) == nil {
			w.fs.note(fmt.Sprintf("ledger %s %s %d", r.Kind, r.Path, r.Off))
		}
	}
	return len(p), nil
}

func quickConfig(dir string) Config {
	// A fixed operation count, not a time: a loaded machine runs fewer
	// operations per second, never fewer operations.
	return Config{Volume: "v1", Seed: 7, Duration: 5 * time.Minute, Ops: 60, BlockIOPS: 1000, FileOPS: 500,
		BlockBytes: 64 * BlockSize, Dirs: 3, MaxFiles: 12, StuckAfter: 10 * time.Second}
}

// A ledger record follows its own operation and then the fsync that
// acknowledged it: a block record follows the write at its offset, then the
// block file's fsync; a file or removal record follows the rename or removal
// of its path, then its directory's fsync. A record written before that would
// claim a write the volume never acknowledged.
func TestALedgerRecordFollowsItsAcknowledgingFsync(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	var events []string
	fs := orderFS{testFS{OSFS{dir}}, &mu, &events}
	if err := Run(context.Background(), fs, NewLedger(orderWriter{fs}), quickConfig(dir)); err != nil {
		t.Fatal(err)
	}
	blocks, files := 0, 0
	// The two workers interleave, but each one's calls are sequential: the
	// newest operation event of a record's worker must be its own operation,
	// with its acknowledging fsync after it.
	check := func(i int, op func(string) bool, own, ack string) {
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
				return
			}
		}
		t.Fatalf("record %q has no operation before it", events[i])
	}
	isBlockOp := func(e string) bool { return strings.HasPrefix(e, "write "+BlockFile+" ") }
	isFileOp := func(e string) bool { return strings.HasPrefix(e, "rename ") || strings.HasPrefix(e, "remove ") }
	for i, e := range events {
		f := strings.Fields(e)
		if f[0] != "ledger" || f[2] == BlockFile && f[1] == KindFile {
			continue
		}
		switch f[1] {
		case KindBlock:
			blocks++
			check(i, isBlockOp, "write "+BlockFile+" "+f[3], "sync "+BlockFile)
		case KindFile:
			files++
			check(i, isFileOp, "rename "+f[2], "syncdir "+filepath.Dir(f[2]))
		case KindDelete:
			files++
			check(i, isFileOp, "remove "+f[2], "syncdir "+filepath.Dir(f[2]))
		}
	}
	if blocks < 20 || files < 10 {
		t.Fatalf("only %d block and %d file records: the run did too little to judge", blocks, files)
	}
}

func runGuest(t *testing.T, cfg Config) (string, []Record) {
	t.Helper()
	dir := t.TempDir()
	ledger := filepath.Join(t.TempDir(), "v1.jsonl")
	led, err := CreateLedger(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), testFS{OSFS{dir}}, led, cfg); err != nil {
		t.Fatal(err)
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadLedger(ledger)
	if err != nil {
		t.Fatal(err)
	}
	return dir, recs
}

// A path the ledger records as removed must be absent: removing a file with
// its record verifies clean (the control), and the file back is a finding.
func TestVerifyFindsARemovedFileBack(t *testing.T) {
	dir, recs := runGuest(t, quickConfig(""))
	_, _, files, _ := Expected(recs, nil)
	var path string
	for _, r := range recs {
		if r.Kind == KindFile && r.Path != BlockFile && len(files[r.Path]) == 1 && files[r.Path][r.SHA] {
			path = r.Path
		}
	}
	if path == "" {
		t.Fatal("no path ends holding a file")
	}
	if err := os.Remove(filepath.Join(dir, path)); err != nil {
		t.Fatal(err)
	}
	recs = append(recs, Record{Kind: KindDelete, Path: path, Start: time.Now().UnixNano(), Ack: time.Now().UnixNano()})
	if res, err := Verify(dir, recs, nil); err != nil || len(res.Findings) != 0 {
		t.Fatalf("a removal with its record: %+v %v; want no finding", res, err)
	}
	if err := os.WriteFile(filepath.Join(dir, path), []byte("back"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Verify(dir, recs, nil)
	if err != nil || len(res.Findings) != 1 || res.Findings[0].Path != path || res.Findings[0].Want[0] != Absent {
		t.Fatalf("the removed file back: %+v %v; want one finding for %s, want absent", res, err, path)
	}
}

// Verify finds nothing on the guest's own directory, and a finding for each
// alteration: a block's bytes, a file's bytes, a removed file back, a file gone.
func TestVerifyFindsEveryAlteredAcknowledgedWrite(t *testing.T) {
	dir, recs := runGuest(t, quickConfig(""))
	res, err := Verify(dir, recs, nil)
	if err != nil || len(res.Findings) != 0 || res.Blocks == 0 || res.Files == 0 {
		t.Fatalf("the guest's own directory: %+v %v; want no finding over some blocks and files", res, err)
	}
	var block, file Record
	for _, r := range recs {
		switch {
		case r.Kind == KindBlock:
			block = r
		case r.Kind == KindFile && r.Path != BlockFile:
			file = r
		}
	}
	_, _, files, _ := Expected(recs, nil)
	for _, r := range recs {
		if r.Kind == KindFile && r.Path != BlockFile && files[r.Path][r.SHA] && len(files[r.Path]) == 1 {
			file = r
		}
	}
	if file.Path == "" {
		t.Fatal("no path ends holding a file: the run did too little to judge")
	}
	alter := []struct {
		name string
		do   func(t *testing.T)
		path string
	}{
		{"a block's bytes", func(t *testing.T) {
			f, err := os.OpenFile(filepath.Join(dir, BlockFile), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteAt([]byte{'X'}, block.Off+100); err != nil {
				t.Fatal(err)
			}
		}, BlockFile},
		{"a file's bytes", func(t *testing.T) {
			b, _ := os.ReadFile(filepath.Join(dir, file.Path))
			b[len(b)-1] ^= 1
			if err := os.WriteFile(filepath.Join(dir, file.Path), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}, file.Path},
		{"a file gone", func(t *testing.T) {
			if err := os.Remove(filepath.Join(dir, file.Path)); err != nil {
				t.Fatal(err)
			}
		}, file.Path},
	}
	for _, a := range alter {
		t.Run(a.name, func(t *testing.T) {
			a.do(t)
			res, err := Verify(dir, recs, nil)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, f := range res.Findings {
				found = found || f.Path == a.path
			}
			if !found {
				t.Fatalf("no finding for %s after altering it: %+v", a.path, res.Findings)
			}
		})
	}
}

// A snapshot's window: a block acknowledged before Invoke must hold that
// value; one overlapping the window may hold the old or the new value; a
// write started after Complete is not there; a stuck write's block is not
// judged.
func TestVerifyAWindowAllowsOnlyWhatTheSnapshotCouldHold(t *testing.T) {
	dir := t.TempDir()
	const size = 4 * BlockSize
	if err := os.WriteFile(filepath.Join(dir, BlockFile), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	a, b, c := BlockContent("v1", 1, 0), BlockContent("v1", 2, 0), BlockContent("v1", 3, 0)
	recs := []Record{
		{Kind: KindFile, Path: BlockFile, Len: size, Start: 1, Ack: 2},
		{Kind: KindBlock, Path: BlockFile, Off: 0, SHA: sha(a), Start: 10, Ack: 20},   // before
		{Kind: KindBlock, Path: BlockFile, Off: 0, SHA: sha(b), Start: 95, Ack: 105},  // overlaps [100, 200]
		{Kind: KindBlock, Path: BlockFile, Off: 0, SHA: sha(c), Start: 250, Ack: 260}, // after
		{Kind: KindStuck, Op: KindBlock, Path: BlockFile, Off: BlockSize, Start: 150},
	}
	w := &Window{Invoke: 100, Complete: 200}
	put := func(data []byte) {
		f, err := os.OpenFile(filepath.Join(dir, BlockFile), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteAt(data, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		data []byte
		ok   bool
	}{{"the value acknowledged before", a, true}, {"the overlapping value", b, true}, {"a value written after", c, false}, {"zero", make([]byte, BlockSize), false}} {
		t.Run(c.name, func(t *testing.T) {
			put(c.data)
			res, err := Verify(dir, recs, w)
			if err != nil {
				t.Fatal(err)
			}
			if (len(res.Findings) == 0) != c.ok || res.Skipped != 1 {
				t.Fatalf("findings %+v skipped %d; want ok=%v and the stuck block skipped", res.Findings, res.Skipped, c.ok)
			}
		})
	}
}

// A ledger whose last line was cut short (the guest killed mid-append) reads
// without it; a bad line before the end is an error.
func TestReadLedgerDropsOnlyACutLastLine(t *testing.T) {
	dir := t.TempDir()
	good := `{"k":"block","p":"block.dat","h":"x","s":1,"a":2}` + "\n"
	for _, c := range []struct {
		body string
		n    int
		ok   bool
	}{{good + good + `{"k":"blo`, 2, true}, {good + `{"k":"blo` + "\n" + good, 0, false}} {
		p := filepath.Join(dir, "l.jsonl")
		if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		recs, err := ReadLedger(p)
		if (err == nil) != c.ok || (c.ok && len(recs) != c.n) {
			t.Fatalf("%q: %d records, %v", c.body, len(recs), err)
		}
	}
	var buf bytes.Buffer
	l := NewLedger(&buf)
	if err := l.Append(Record{Kind: KindBlock, Start: 1, Ack: 2}); err != nil || !strings.HasSuffix(buf.String(), "\n") {
		t.Fatalf("append: %q %v", buf.String(), err)
	}
}
