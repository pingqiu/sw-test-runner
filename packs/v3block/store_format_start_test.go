package v3block

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type versionFake struct {
	out  string
	code int
	err  error
	runs int
}

func (f *versionFake) Run(_ context.Context, cmd string) (string, string, int, error) {
	f.runs++
	if !strings.HasSuffix(cmd, " -version") {
		return "", "", 1, errors.New("unexpected command " + cmd)
	}
	return f.out, "", f.code, f.err
}

func (f *versionFake) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return f.Run(ctx, cmd)
}

// Every daemon start checks the binary's -version against the run's
// SW_STORE_FORMAT, however the binary was built: a lab build must say its
// format, v1.1 needs the format marker, v1.0 refuses it, and a binary that
// cannot answer starts only when no format is asked.
func TestStartStoreFormat(t *testing.T) {
	const (
		cap = "blockvolume revision=1 modified=false LAB BUILD(swblock_lab_bigvol)"
		v11 = "blockvolume revision=1 modified=false LAB BUILD(swblock_lab_bigvol) LAB BUILD(swblock_v11_format)"
		rel = "blockvolume revision=1 modified=false"
	)
	n := 0
	check := func(out string, code int, err error, format string) (string, error) {
		n++ // a fresh binary path per case: no cached answer
		return checkStoreFormat(context.Background(), &versionFake{out: out + "\n", code: code, err: err}, "host", "/bin/bv"+strings.Repeat("x", n), format)
	}
	for name, c := range map[string]struct {
		out, format string
		code        int
		err         error
		want        string
	}{
		"v1.1 build, v1.1 asked":        {out: v11, format: "v1.1", want: v11},
		"format-only build, v1.1 asked": {out: "x LAB BUILD(swblock_v11_format)", format: "v1.1", want: "x LAB BUILD(swblock_v11_format)"},
		"cap build, v1.0 asked":         {out: cap, format: "v1.0", want: cap},
		"release build, nothing asked":  {out: rel, want: rel},
		"a stand-in that cannot answer": {code: 2, want: versionUnreadable},
	} {
		got, err := check(c.out, c.code, c.err, c.format)
		if err != nil || got != c.want {
			t.Errorf("green, %s: %q %v", name, got, err)
		}
	}
	for name, c := range map[string]struct {
		out, format string
		code        int
		err         error
		diag        string
	}{
		"cap build, nothing asked (the silent v1.0 path)": {out: cap, diag: "is a lab build"},
		"format build, nothing asked":                     {out: v11, diag: "is a lab build"},
		"v1.1 asked of a cap-only build":                  {out: cap, format: "v1.1", diag: "is not built for it"},
		"v1.1 asked of a release build":                   {out: rel, format: "v1.1", diag: "is not built for it"},
		"v1.0 asked of a v1.1 build":                      {out: v11, format: "v1.0", diag: "built for the draft v1.1 format"},
		"v1.1 asked, -version fails":                      {code: 2, format: "v1.1", diag: "did not answer"},
		"v1.1 asked, -version cannot run":                 {err: errors.New("no such file"), format: "v1.1", diag: "did not answer"},
		"not a format":                                    {out: rel, format: "v2", diag: "v1.1, v1.0 or empty"},
	} {
		if _, err := check(c.out, c.code, c.err, c.format); err == nil || !strings.Contains(err.Error(), c.diag) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.diag)
		}
	}
	// One -version read per binary and format in a run.
	f := &versionFake{out: v11 + "\n"}
	for i := 0; i < 3; i++ {
		if _, err := checkStoreFormat(context.Background(), f, "host", "/bin/once", "v1.1"); err != nil {
			t.Fatal(err)
		}
	}
	if f.runs != 1 {
		t.Errorf("-version read %d times for one binary, want 1", f.runs)
	}
}

// The declared engine's starts go through the same check (the pack's
// executor carries it): a blockvolume or blockmaster launch reads -version
// and an undeclared lab build is refused before anything launches; any
// other process is not read.
func TestDeclaredStartsCheckTheStoreFormat(t *testing.T) {
	if blockActions.BeforeStart == nil {
		t.Fatal("the pack's declared executor has no BeforeStart: its daemon starts are unchecked")
	}
	t.Setenv(storeFormatEnv, "")
	lab := &versionFake{out: "blockvolume revision=1 LAB BUILD(swblock_lab_bigvol)\n"}
	if _, err := daemonStoreFormat(context.Background(), lab, []string{"/w/declared-a/blockvolume", "-master", "m"}); err == nil || !strings.Contains(err.Error(), "is a lab build") {
		t.Errorf("an undeclared lab blockvolume: %v", err)
	}
	master := &versionFake{out: "blockmaster revision=1 LAB BUILD(swblock_lab_bigvol)\n"}
	if _, err := daemonStoreFormat(context.Background(), master, []string{"/w/declared-b/blockmaster"}); err == nil {
		t.Error("an undeclared lab blockmaster started")
	}
	other := &versionFake{}
	if v, err := daemonStoreFormat(context.Background(), other, []string{"/usr/bin/weed", "server"}); err != nil || v != nil || other.runs != 0 {
		t.Errorf("another process was checked: %v %v (%d reads)", v, err, other.runs)
	}
	rel := &versionFake{out: "blockvolume revision=1\n"}
	if v, err := daemonStoreFormat(context.Background(), rel, []string{"/w/declared-c/blockvolume"}); err != nil || v != nil {
		t.Errorf("a release blockvolume in a run with no format: %v %v (want started, nothing recorded)", v, err)
	}
	t.Setenv(storeFormatEnv, "v1.1")
	v11 := &versionFake{out: "blockvolume revision=1 LAB BUILD(swblock_lab_bigvol) LAB BUILD(swblock_v11_format)\n"}
	if v, err := daemonStoreFormat(context.Background(), v11, []string{"/w/declared-d/blockvolume"}); err != nil || v["store_format"] != "v1.1" || !strings.Contains(v["version"], "swblock_v11_format") {
		t.Errorf("a v1.1 run's blockvolume: %v %v (want started with the format and version recorded)", v, err)
	}
}
