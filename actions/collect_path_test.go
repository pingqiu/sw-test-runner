package actions

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/infra"
)

func TestCollectPathFile(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "source.txt")
	if err := os.WriteFile(src, []byte("hello"), 0644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	dest := filepath.Join(tmp, "artifacts")

	node := &infra.Node{IsNative: true}
	actionPath := src
	if runtime.GOOS == "windows" {
		node = &infra.Node{IsLocal: true}
		actionPath = infra.ToWSLPath(src)
	}

	actx := &tr.ActionContext{
		Nodes: map[string]tr.NodeRunner{
			"local": node,
		},
		Vars: map[string]string{"artifacts_dir": dest},
		Log:  func(string, ...interface{}) {},
	}

	out, err := collectPath(context.Background(), actx, tr.Action{
		Action: "collect_path",
		Node:   "local",
		Params: map[string]string{"path": actionPath, "name": "copied.txt"},
	})
	if err != nil {
		t.Fatalf("collectPath: %v", err)
	}
	got := filepath.Join(dest, "copied.txt")
	if out["value"] != got {
		t.Fatalf("value: got %q want %q", out["value"], got)
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatalf("read collected: %v", err)
	}
	if string(data) != "hello" {
		t.Fatalf("collected data: got %q", string(data))
	}
}

func TestCollectPathDirectoryArchiveCommandToleratesFileChangedWarning(t *testing.T) {
	cmd := collectPathTarCommand("/tmp/archive.tgz", "/tmp", "phase")
	for _, want := range []string{
		"file changed as we read it",
		`[ -s /tmp/archive.tgz ]`,
		`exit 0`,
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("tar command missing %q:\n%s", want, cmd)
		}
	}
}

func TestCollectPathDirectoryArchives(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "phase")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "run.log"), []byte("pass"), 0644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	dest := filepath.Join(tmp, "artifacts")

	node := &infra.Node{IsNative: true}
	actionPath := srcDir
	if runtime.GOOS == "windows" {
		node = &infra.Node{IsLocal: true}
		actionPath = infra.ToWSLPath(srcDir)
	}

	actx := &tr.ActionContext{
		Nodes: map[string]tr.NodeRunner{
			"local": node,
		},
		Vars: map[string]string{"artifacts_dir": dest},
		Log:  func(string, ...interface{}) {},
	}

	out, err := collectPath(context.Background(), actx, tr.Action{
		Action: "collect_path",
		Node:   "local",
		Params: map[string]string{"path": actionPath, "name": "phase"},
	})
	if err != nil {
		t.Fatalf("collectPath: %v", err)
	}
	got := filepath.Join(dest, "phase.tgz")
	if out["value"] != got {
		t.Fatalf("value: got %q want %q", out["value"], got)
	}
	st, err := os.Stat(got)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if st.Size() == 0 {
		t.Fatalf("archive is empty")
	}
}

// A directory above max_bytes is refused before any archive is written (a run directory can hold a volume's data,
// which must never be archived into the node's /tmp); one within the bound is still collected, and a bad bound is a
// usage error.
func TestCollectPathRefusesADirectoryAboveItsBound(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "vol")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "data"), make([]byte, 256<<10), 0644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmp, "artifacts")
	node := &infra.Node{IsNative: true}
	actionPath := srcDir
	if runtime.GOOS == "windows" {
		node = &infra.Node{IsLocal: true}
		actionPath = infra.ToWSLPath(srcDir)
	}
	actx := &tr.ActionContext{Nodes: map[string]tr.NodeRunner{"local": node}, Vars: map[string]string{"artifacts_dir": dest},
		Log: func(string, ...interface{}) {}}
	run := func(max string) (map[string]string, error) {
		p := map[string]string{"path": actionPath, "name": "vol"}
		if max != "" {
			p["max_bytes"] = max
		}
		return collectPath(context.Background(), actx, tr.Action{Action: "collect_path", Node: "local", Params: p})
	}
	if _, err := run("65536"); err == nil || !strings.Contains(err.Error(), "refusing to archive") {
		t.Fatalf("a 256 KiB directory under a 64 KiB bound: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "vol.tgz")); !os.IsNotExist(err) {
		t.Fatalf("an archive was written for a refused directory: %v", err)
	}
	for _, bad := range []string{"0", "-1", "x", "1.5"} {
		if _, err := run(bad); err == nil || !strings.Contains(err.Error(), "max_bytes") {
			t.Fatalf("max_bytes %q: %v", bad, err)
		}
	}
	if out, err := run(""); err != nil || out["value"] != filepath.Join(dest, "vol.tgz") {
		t.Fatalf("within the default bound: %v %v", out, err)
	}
}

// A sparse file is counted at its logical size, what tar would read: a 3 GiB sparse file with almost nothing
// allocated is refused under the default 2 GiB bound, and no archive is written.
func TestCollectPathCountsASparseFileAtItsLogicalSize(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "vol")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(srcDir, "volume.dat"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(3 << 30); err != nil {
		t.Fatal(err)
	}
	f.Close()
	dest := filepath.Join(tmp, "artifacts")
	node := &infra.Node{IsNative: true}
	actionPath := srcDir
	if runtime.GOOS == "windows" {
		node = &infra.Node{IsLocal: true}
		actionPath = infra.ToWSLPath(srcDir)
	}
	actx := &tr.ActionContext{Nodes: map[string]tr.NodeRunner{"local": node}, Vars: map[string]string{"artifacts_dir": dest},
		Log: func(string, ...interface{}) {}}
	_, err = collectPath(context.Background(), actx, tr.Action{Action: "collect_path", Node: "local",
		Params: map[string]string{"path": actionPath, "name": "vol"}})
	if err == nil || !strings.Contains(err.Error(), "refusing to archive") {
		t.Fatalf("a 3 GiB sparse file under the 2 GiB default: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "vol.tgz")); !os.IsNotExist(err) {
		t.Fatalf("an archive was written for a refused directory: %v", err)
	}
}

// The size answer is exactly one non-negative integer that fits an int64; anything else refuses.
func TestParseCollectSize(t *testing.T) {
	if v, err := parseCollectSize("4096\n"); err != nil || v != 4096 {
		t.Fatalf("%d %v", v, err)
	}
	for _, bad := range []string{"", "\n", "-5", "12 34", "99999999999999999999", "1.5", "x"} {
		if _, err := parseCollectSize(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
