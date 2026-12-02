//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// mincore on Linux: a file just written and read is resident; after
// dropCache (fdatasync, POSIX_FADV_DONTNEED) its residency falls. The
// kernel may keep a page (another mapping), so the control asks for a
// drop, not for zero.
func TestResidencyFallsAfterTheDrop(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(p); err != nil {
		t.Fatal(err)
	}
	files, size, before, err := residencyOf(dir)
	if err != nil || files != 1 || size != 1<<20 {
		t.Fatalf("residency: %d files, %d bytes, %v", files, size, err)
	}
	if _, err := dropCache(p); err != nil {
		t.Fatal(err)
	}
	_, _, after, err := residencyOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if before == 0 || after >= before {
		t.Fatalf("resident %d before the drop, %d after", before, after)
	}
}
