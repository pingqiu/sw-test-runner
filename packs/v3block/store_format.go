package v3block

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// The store format a lab run is for, checked at every daemon start the pack
// makes, however the binary was built (build-bins.sh, prebuild.sh, a
// scenario's own go build, a GOFLAGS-tagged build): the runner's
// SW_STORE_FORMAT environment is v1.1, v1.0, empty, or by-build (below).
// Before blockmaster or blockvolume starts, the pack reads the binary's
// -version:
//   - a lab build (any "LAB BUILD(" marker) refuses to start unless
//     SW_STORE_FORMAT says its format;
//   - v1.1 needs the draft format's marker LAB BUILD(swblock_v11_format);
//     v1.0 refuses it;
//   - a binary that cannot answer -version (a failed, empty or cancelled
//     read) does not start: nothing proves it is not a lab build. Only a
//     test's stand-in daemon may start that way (testAllowUnreadableVersion).
//
// An upgrade run launches the binaries of two builds (a release build and a
// lab build) from one directory, so no one format admits both. There
// SW_STORE_FORMAT=by-build: each launched binary is checked against the
// format of the build it belongs to, found by its sha256 among the run's
// build directories (config builds; each with its SHA256SUMS and, from
// build-bins.sh, store.format: v1.1, v1.0, or absent or empty for a release
// build), the same mapping that names a launched process's build
// (declared.ExeBuild, BuildStep; here declared.FileBuilds, before the
// launch). A binary in no build directory, a hash two builds list with
// different formats, a store.format that is not a format, or a run that
// names no builds: not started. Its start records store_format (that
// build's format), store_format_build (its directory) and version, a
// release build's included.
//
// The version is read on every launch (never cached by path: a binary can be
// replaced in place, as an upgrade's swap does). Every daemon launch of the
// pack goes through it: v3_start_*, the declared engine's starts
// (BeforeStart), the many-volume attach, the master restart and the kill
// start. The start's result carries store_format and version for a run that
// asked a format or started a lab build, so the run's history records them.
const (
	storeFormatEnv    = "SW_STORE_FORMAT"
	storeFormatBuild  = "by-build"
	storeFormatFile   = "store.format"
	buildsVar         = "builds"
	labMarker         = "LAB BUILD("
	v11FormatMarker   = "LAB BUILD(swblock_v11_format)"
	versionUnreadable = "unreadable"
)

type versionRunner interface {
	Run(ctx context.Context, cmd string) (string, string, int, error)
}

// testAllowUnreadableVersion lets a test's stand-in daemon, which answers no
// -version, start in a run that asks no format. Set only by tests.
var testAllowUnreadableVersion bool

// checkStoreFormat reads bin's -version on r and checks it against format
// (see above). It returns the version line (versionUnreadable for a test's
// stand-in).
func checkStoreFormat(ctx context.Context, r versionRunner, bin, format string) (string, error) {
	switch format {
	case "", "v1.0", "v1.1":
	default:
		return "", fmt.Errorf("%s=%q: v1.1, v1.0 or empty (or %s, a run of two builds)", storeFormatEnv, format, storeFormatBuild)
	}
	stdout, stderr, code, err := r.Run(ctx, shellQuote(bin)+" -version")
	version := strings.TrimSpace(strings.SplitN(stdout+"\n", "\n", 2)[0])
	if err == nil {
		err = ctx.Err()
	}
	if err != nil || code != 0 || version == "" {
		if format != "" || !testAllowUnreadableVersion || ctx.Err() != nil {
			return "", fmt.Errorf("%s -version did not answer (exit %d, %v): %s: nothing proves it is not a lab build, not started", bin, code, err, strings.TrimSpace(stderr))
		}
		version = versionUnreadable
	}
	lab := strings.Contains(version, labMarker)
	v11 := strings.Contains(version, v11FormatMarker)
	switch {
	case lab && format == "":
		return "", fmt.Errorf("%s is a lab build (%q): set %s=v1.1 (built with swblock_v11_format) or v1.0 for this run", bin, version, storeFormatEnv)
	case format == "v1.1" && !v11:
		return "", fmt.Errorf("%s=v1.1, but %s is not built for it (%q): build with -tags ...,swblock_v11_format", storeFormatEnv, bin, version)
	case format == "v1.0" && v11:
		return "", fmt.Errorf("%s=v1.0, but %s is built for the draft v1.1 format (%q)", storeFormatEnv, bin, version)
	}
	return version, nil
}

// startStoreFormat is checkStoreFormat with the run's SW_STORE_FORMAT, or,
// with by-build, with the format of the build bin belongs to among builds
// (the run's build directories). It returns what the start records
// (storeFormatValues; for by-build, also the build's directory).
func startStoreFormat(ctx context.Context, r versionRunner, bin string, builds []string) (map[string]string, error) {
	format := os.Getenv(storeFormatEnv)
	if format != storeFormatBuild {
		v, err := checkStoreFormat(ctx, r, bin, format)
		if err != nil {
			return nil, err
		}
		return storeFormatValues(format, v), nil
	}
	format, dir, err := buildStoreFormat(ctx, r, bin, builds)
	if err != nil {
		return nil, err
	}
	v, err := checkStoreFormat(ctx, r, bin, format)
	if err != nil {
		return nil, fmt.Errorf("%s=%s: %s is of build %s (store format %q): %w", storeFormatEnv, storeFormatBuild, bin, dir, format, err)
	}
	return map[string]string{"store_format": format, "store_format_build": dir, "version": v}, nil
}

// buildStoreFormat is the store format of the build bin belongs to: bin's
// sha256 looked up in every build directory's SHA256SUMS
// (declared.FileBuilds), the format in the matching directory's
// store.format. Refused: no builds, a hash that cannot be read, no match, a
// value that is not a format, two matches that disagree.
func buildStoreFormat(ctx context.Context, r versionRunner, bin string, builds []string) (format, dir string, err error) {
	if len(builds) == 0 {
		return "", "", fmt.Errorf("%s=%s, but the run names no build directories (config %s): the build of %s is not known, not started", storeFormatEnv, storeFormatBuild, buildsVar, bin)
	}
	got, matches, why := declared.FileBuilds(ctx, r.Run, bin, builds, storeFormatFile)
	if why != "" {
		return "", "", fmt.Errorf("%s=%s: %s: its build is not known, not started", storeFormatEnv, storeFormatBuild, why)
	}
	if len(matches) == 0 {
		return "", "", fmt.Errorf("%s=%s, but %s (sha256 %s) is in none of the run's builds %v: its store format is not known, not started", storeFormatEnv, storeFormatBuild, bin, got, builds)
	}
	for i, m := range matches {
		switch m.Value {
		case "", "v1.0", "v1.1":
		default:
			return "", "", fmt.Errorf("%s/%s says %q (v1.1, v1.0 or empty): the store format of %s is not known, not started", m.Dir, storeFormatFile, m.Value, bin)
		}
		if i > 0 && m.Value != matches[0].Value {
			return "", "", fmt.Errorf("%s (sha256 %s) is in build %s (store format %q) and in build %s (store format %q): its store format is ambiguous, not started", bin, got, matches[0].Dir, matches[0].Value, m.Dir, m.Value)
		}
	}
	return matches[0].Value, matches[0].Dir, nil
}

// runBuilds is the run's build directories (config builds), for by-build.
func runBuilds(actx *tr.ActionContext) []string {
	if actx == nil {
		return nil
	}
	return strings.Fields(opParamVars(actx, buildsVar))
}

// daemonStoreFormat is the declared engine's BeforeStart: a blockmaster or
// blockvolume launch is checked as the pack's own starts are; any other
// process starts unchecked.
func daemonStoreFormat(ctx context.Context, actx *tr.ActionContext, node declared.Runner, argv []string) (map[string]string, error) {
	if len(argv) == 0 {
		return nil, nil
	}
	switch path.Base(argv[0]) {
	case "blockmaster", "blockvolume":
	default:
		return nil, nil
	}
	return startStoreFormat(ctx, node, argv[0], runBuilds(actx))
}

// withStoreFormat adds a launch's checked store format and version line (from
// storeFormatValues; none for a release run) to that launch's record.
func withStoreFormat(rec map[string]any, checked map[string]string) map[string]any {
	for k, v := range checked {
		rec[k] = v
	}
	return rec
}

// storeFormatValues is what a start records about its store format: the
// format and the version line when the run asked a format or the binary is a
// lab build; nothing for a release run (its history is unchanged).
func storeFormatValues(format, version string) map[string]string {
	if format == "" && !strings.Contains(version, labMarker) {
		return nil
	}
	return map[string]string{"store_format": format, "version": version}
}
