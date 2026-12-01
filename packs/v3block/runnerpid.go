package v3block

import (
	"os"
	"runtime"
	"strconv"

	"github.com/pingqiu/sw-test-runner/infra"
)

// runnerPIDOn is this runner's pid when its commands run on the sampled host in the runner's own pid space (native
// mode, or local mode on Linux), so the host sampler can attribute the runner tree's CPU; "" otherwise (over ssh, or
// through wsl from Windows, the runner is not a process on that host).
func runnerPIDOn(node setRunner) string {
	n, ok := node.(*infra.Node)
	if !ok || runtime.GOOS != "linux" || !(n.IsNative || n.IsLocal) {
		return ""
	}
	return strconv.Itoa(os.Getpid())
}
