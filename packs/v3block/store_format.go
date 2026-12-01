package v3block

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/pingqiu/sw-test-runner/declared"
)

// The store format a lab run is for, checked at every daemon start the pack
// makes, however the binary was built (build-bins.sh, prebuild.sh, a
// scenario's own go build, a GOFLAGS-tagged build): the runner's
// SW_STORE_FORMAT environment is v1.1, v1.0 or empty. Before blockmaster or
// blockvolume starts, the pack reads the binary's -version:
//   - a lab build (any "LAB BUILD(" marker) refuses to start unless
//     SW_STORE_FORMAT says its format;
//   - v1.1 needs the draft format's marker LAB BUILD(swblock_v11_format);
//     v1.0 refuses it;
//   - a binary that cannot answer -version starts only when no format is
//     asked (a stand-in in a test; every product build answers).
//
// The start's result carries store_format and version, so the run's history
// records them.
const (
	storeFormatEnv    = "SW_STORE_FORMAT"
	labMarker         = "LAB BUILD("
	v11FormatMarker   = "LAB BUILD(swblock_v11_format)"
	versionUnreadable = "unreadable"
)

type versionRunner interface {
	Run(ctx context.Context, cmd string) (string, string, int, error)
}

var storeFormatChecked sync.Map // node + "\x00" + bin + "\x00" + format -> version line

// checkStoreFormat reads bin's -version on r and checks it against format
// (see above). It returns the version line, or versionUnreadable.
func checkStoreFormat(ctx context.Context, r versionRunner, nodeName, bin, format string) (string, error) {
	switch format {
	case "", "v1.0", "v1.1":
	default:
		return "", fmt.Errorf("%s=%q: v1.1, v1.0 or empty", storeFormatEnv, format)
	}
	key := nodeName + "\x00" + bin + "\x00" + format
	if v, ok := storeFormatChecked.Load(key); ok {
		return v.(string), nil
	}
	stdout, stderr, code, err := r.Run(ctx, shellQuote(bin)+" -version")
	version := strings.TrimSpace(strings.SplitN(stdout+"\n", "\n", 2)[0])
	if err != nil || code != 0 || version == "" {
		if format != "" {
			return "", fmt.Errorf("%s=%s, but %s -version did not answer (exit %d, %v): %s", storeFormatEnv, format, bin, code, err, strings.TrimSpace(stderr))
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
	storeFormatChecked.Store(key, version)
	return version, nil
}

// startStoreFormat is checkStoreFormat with the run's SW_STORE_FORMAT.
func startStoreFormat(ctx context.Context, r versionRunner, nodeName, bin string) (string, string, error) {
	format := os.Getenv(storeFormatEnv)
	v, err := checkStoreFormat(ctx, r, nodeName, bin, format)
	return format, v, err
}

// daemonStoreFormat is the declared engine's BeforeStart: a blockmaster or
// blockvolume launch is checked as the pack's own starts are; any other
// process starts unchecked.
func daemonStoreFormat(ctx context.Context, node declared.Runner, argv []string) (map[string]string, error) {
	if len(argv) == 0 {
		return nil, nil
	}
	switch path.Base(argv[0]) {
	case "blockmaster", "blockvolume":
	default:
		return nil, nil
	}
	format, version, err := startStoreFormat(ctx, node, fmt.Sprintf("%p", node), argv[0])
	if err != nil {
		return nil, err
	}
	return storeFormatValues(format, version), nil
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
