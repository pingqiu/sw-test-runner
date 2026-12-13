package stormguest

import (
	"bytes"
	"context"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// EndLedger cuts an unterminated last line (a guest killed mid-append) before
// the end record, so the complete records stay readable and the ledger ends;
// a ledger with its whole last line keeps every byte.
func TestEndLedgerCutsATornTailThenEnds(t *testing.T) {
	create := Record{Kind: KindCreate, Path: BlockFile, Len: 8192, SHA: ZeroFileSHA(8192), Start: 1, Ack: 2}
	h := sha(BlockContent("v1", 1, 0))
	begin := Record{Kind: KindBegin, ID: 1, Op: KindBlock, Path: BlockFile, SHA: h, Start: 3}
	good := ledgerBytes([]Record{create, begin})
	for name, c := range map[string]struct {
		content []byte
		how     string
	}{
		"whole":    {good, EndExited},
		"torn":     {append(append([]byte{}, good...), `{"k":"block","id":1,"p":"blo`...), EndKilled},
		"one byte": {append(append([]byte{}, good...), '{'), EndKilled},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "v1.jsonl")
			if err := os.WriteFile(p, c.content, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := EndLedger(p, c.how, 9); err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(p)
			if !bytes.HasPrefix(b, good) {
				t.Fatalf("the complete records changed: %q", b)
			}
			recs, err := ParseLedger(b)
			if err != nil || len(recs) != 3 || !Ended(recs) || recs[2].Op != c.how {
				t.Fatalf("%d records, ended %v, %v: %q", len(recs), Ended(recs), err, b)
			}
		})
	}
	if err := EndLedger(filepath.Join(t.TempDir(), "x"), "gone", 9); err == nil {
		t.Fatal("an end of no known kind was written")
	}
}

// symlinkOrSkip makes a symlink, or skips where the platform refuses one.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

// Verify never follows a symlink inside the image: a file, a parent
// directory or the block file pointing outside, at bytes that match the
// ledger, is a finding, never a pass.
func TestVerifyDoesNotFollowSymlinksOutOfTheImage(t *testing.T) {
	const size = 2 * BlockSize
	data := []byte("the acknowledged content")
	block := BlockContent("v1", 1, 0)
	recs := []Record{{Kind: KindCreate, Path: BlockFile, Len: size, SHA: ZeroFileSHA(size), Start: 1, Ack: 2},
		{Kind: KindBegin, ID: 1, Op: KindFile, Path: "d000/f00001", SHA: sha(data), Start: 3},
		{Kind: KindFile, ID: 1, Path: "d000/f00001", SHA: sha(data), Start: 3, Ack: 4},
		{Kind: KindBegin, ID: 2, Op: KindBlock, Path: BlockFile, SHA: sha(block), Start: 5},
		{Kind: KindBlock, ID: 2, Path: BlockFile, SHA: sha(block), Start: 5, Ack: 6}}
	outside := t.TempDir() // the same bytes, outside the image
	os.MkdirAll(filepath.Join(outside, "d000"), 0o755)
	os.WriteFile(filepath.Join(outside, "d000", "f00001"), data, 0o644)
	full := make([]byte, size)
	copy(full, block)
	os.WriteFile(filepath.Join(outside, BlockFile), full, 0o644)
	image := func(t *testing.T) string {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, BlockFile), full, 0o644)
		os.MkdirAll(filepath.Join(dir, "d000"), 0o755)
		os.WriteFile(filepath.Join(dir, "d000", "f00001"), data, 0o644)
		return dir
	}
	if res, err := Verify(image(t), recs, nil); err != nil || len(res.Findings) != 0 {
		t.Fatalf("the real image: %+v %v", res, err)
	}
	for name, c := range map[string]struct {
		got  string // what the finding says is there
		swap func(t *testing.T, dir string)
	}{
		"a file": {"a symlink at d000/f00001", func(t *testing.T, dir string) {
			os.Remove(filepath.Join(dir, "d000", "f00001"))
			symlinkOrSkip(t, filepath.Join(outside, "d000", "f00001"), filepath.Join(dir, "d000", "f00001"))
		}},
		"a parent directory": {"a symlink at d000", func(t *testing.T, dir string) {
			os.RemoveAll(filepath.Join(dir, "d000"))
			symlinkOrSkip(t, filepath.Join(outside, "d000"), filepath.Join(dir, "d000"))
		}},
		"the block file": {"a symlink at block.dat", func(t *testing.T, dir string) {
			os.Remove(filepath.Join(dir, BlockFile))
			symlinkOrSkip(t, filepath.Join(outside, BlockFile), filepath.Join(dir, BlockFile))
		}},
		"a directory where the file was": {"not a regular file", func(t *testing.T, dir string) {
			os.Remove(filepath.Join(dir, "d000", "f00001"))
			os.MkdirAll(filepath.Join(dir, "d000", "f00001"), 0o755)
		}},
		"a file where a parent was": {"not a directory at d000", func(t *testing.T, dir string) {
			os.RemoveAll(filepath.Join(dir, "d000"))
			os.WriteFile(filepath.Join(dir, "d000"), data, 0o644)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := image(t)
			c.swap(t, dir)
			res, err := Verify(dir, recs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Findings) != 1 || !strings.HasPrefix(res.Findings[0].Got, c.got) {
				t.Fatalf("findings %+v, want one saying %q", res.Findings, c.got)
			}
		})
	}
}

// Rates and durations whose intervals or deadlines cannot be represented are
// refused before anything is written.
func TestConfigCheckRefusesUnrepresentablePacing(t *testing.T) {
	for name, f := range map[string]func(c *Config){
		"a tiny positive rate":   func(c *Config) { c.BlockIOPS = 1e-300 },
		"the smallest float":     func(c *Config) { c.FileOPS = math.SmallestNonzeroFloat64 },
		"just under the minimum": func(c *Config) { c.BlockIOPS = MinRate / 2 },
		"just over the maximum":  func(c *Config) { c.BlockIOPS = MaxRate * 2 },
		"a duration past a week": func(c *Config) { c.Duration = MaxDuration + time.Second },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := quickConfig()
			f(&cfg)
			if err := cfg.Check(); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	for name, f := range map[string]func(c *Config){
		"the minimum rate": func(c *Config) { c.BlockIOPS = MinRate },
		"the maximum rate": func(c *Config) { c.FileOPS = MaxRate },
		"a week":           func(c *Config) { c.Duration = MaxDuration },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := quickConfig()
			f(&cfg)
			if err := cfg.Check(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// slowFS takes init to create the block file.
type slowFS struct {
	testFS
	init time.Duration
}

func (s slowFS) Create(name string) (File, error) {
	if name == BlockFile {
		time.Sleep(s.init)
	}
	return s.testFS.Create(name)
}

// The workload's duration starts after initialization: a slow one does not
// eat it, and the run does its operations.
func TestASlowInitializationKeepsTheWorkload(t *testing.T) {
	cfg := quickConfig()
	cfg.Ops, cfg.Duration, cfg.BlockIOPS, cfg.FileOPS = 0, 300*time.Millisecond, 50, 0
	var buf bytes.Buffer
	if err := Run(context.Background(), slowFS{testFS{OSFS{t.TempDir()}}, 600 * time.Millisecond}, NewLedger(&buf), cfg); err != nil {
		t.Fatalf("a run after a slow initialization: %v", err)
	}
	recs, err := ParseLedger(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	acks := 0
	for _, r := range recs {
		if r.Kind == KindBlock {
			acks++
		}
	}
	if acks < 3 {
		t.Fatalf("%d block writes acknowledged after a slow initialization; want the workload's", acks)
	}
}

// A run whose duration passed with no operation is not a finished run.
func TestARunWithNoOperationIsNotASuccess(t *testing.T) {
	cfg := quickConfig()
	cfg.Ops, cfg.Duration, cfg.BlockIOPS, cfg.FileOPS = 0, 50*time.Millisecond, 0, 1
	// A seed whose first file draw is a removal of a path that does not exist
	// (no operation), and whose next tick is past the duration.
	for cfg.Seed = 1; ; cfg.Seed++ {
		r := rand.New(rand.NewSource(cfg.Seed*2 + 2))
		r.Intn(cfg.MaxFiles)
		if r.Intn(5) == 0 {
			break
		}
	}
	var buf bytes.Buffer
	err := Run(context.Background(), testFS{OSFS{t.TempDir()}}, NewLedger(&buf), cfg)
	if err != ErrNoWork {
		t.Fatalf("a run with no operation: %v, want ErrNoWork (ledger %q)", err, strings.TrimSpace(buf.String()))
	}
}
