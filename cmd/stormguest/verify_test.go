package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pingqiu/sw-test-runner/packs/v3block/stormguest"
)

// The final verify judges only a ledger its supervisor ended: the same
// directory and records without the end record judge nothing (exit 1),
// while a snapshot window's verify needs no end (the guest may still run).
func TestFinalVerifyNeedsTheEndRecord(t *testing.T) {
	const size = stormguest.BlockSize
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, stormguest.BlockFile), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(recs ...stormguest.Record) string {
		p := filepath.Join(t.TempDir(), "v1.jsonl")
		var b []byte
		for _, r := range recs {
			j, _ := json.Marshal(r)
			b = append(append(b, j...), '\n')
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	create := stormguest.Record{Kind: stormguest.KindCreate, Path: stormguest.BlockFile, Len: size, SHA: stormguest.ZeroFileSHA(size), Start: 1, Ack: 2}
	ended := write(create, stormguest.Record{Kind: stormguest.KindEnd, Op: stormguest.EndExited, Start: 3})
	open := write(create)
	if code := verify([]string{"--dir", dir, "--ledger", ended}); code != exitOK {
		t.Fatalf("an ended ledger: exit %d", code)
	}
	if code := verify([]string{"--dir", dir, "--ledger", open}); code != exitFailed {
		t.Fatalf("a ledger with no end record: exit %d, want %d (nothing judged)", code, exitFailed)
	}
	if code := verify([]string{"--dir", dir, "--ledger", open, "--invoke", "5", "--complete", "6"}); code != exitOK {
		t.Fatalf("a window over a running guest's ledger: exit %d", code)
	}
}
