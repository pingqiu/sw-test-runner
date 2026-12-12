package v3block

// The block side of the M2 seeded fault schedule. The schedule itself (a
// pure function of seed, ops, processes, rate and restart bound, and its
// checker) is generic: randomrun.NewFaultSchedule and CheckFaultSchedule.
// The block names the processes a schedule may kill: the master and the
// volume servers (so the master and a volume server are never down
// together: one process down at a time).

import (
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/pingqiu/sw-test-runner/randomrun"
)

//go:embed product/checks.json
var checksJSON []byte

// outageFacts are the product facts a short master outage needs, from
// product/checks.json: the master (the fault target whose role is master)
// and the short-outage bound (master_outage.max_seconds, with its cite).
type outageFacts struct {
	master     string
	maxSeconds int
}

func readOutageFacts(b []byte) (outageFacts, bool) {
	var c struct {
		MasterOutage *struct {
			MaxSeconds int    `json:"max_seconds"`
			Cite       string `json:"cite"`
		} `json:"master_outage"`
		FaultTargets []struct {
			Name string `json:"name"`
			Role string `json:"role"`
		} `json:"fault_targets"`
	}
	if json.Unmarshal(b, &c) != nil || c.MasterOutage == nil || c.MasterOutage.MaxSeconds <= 0 || c.MasterOutage.Cite == "" {
		return outageFacts{}, false
	}
	f := outageFacts{maxSeconds: c.MasterOutage.MaxSeconds}
	for _, t := range c.FaultTargets {
		if t.Role == "master" {
			f.master = t.Name
		}
	}
	return f, f.master != "" && ValidFaultProcess(f.master)
}

var genOutage, genOutageOK = readOutageFacts(checksJSON)

// netCutFacts are a generated net cut's bounds: the span bound (the
// documented guest connect's ctrl_loss_tmo, actions.json guest.connect
// default, minus the heal's wait: checks.json recovery regrant +
// start_wait), the barrier (regrant) and the fail-safe above both (by 60 s:
// m0-own.sh cut requires fail-safe > max cut + barrier). The span is a
// lower-side bound: the kernel removes the controller no earlier than
// ctrl_loss_tmo after it lost the target (N x reconnect_delay, N =
// ceil(ctrl_loss_tmo / reconnect_delay)), so the detection, per-attempt and
// runner overheads of the upper-side window (declared.go
// killedTargetWindow) are left out: each only lengthens the time to the
// removal. The declared ctrl_loss_tmo is the kernel's: the attach's
// readback fails the run on any mismatch.
type netCutFacts struct{ spanSeconds, barrierSeconds, failsafeSeconds, servingSeconds int }

func readNetCutFacts(checks, desc []byte) (netCutFacts, bool) {
	var c struct {
		Recovery []struct {
			Term    string `json:"term"`
			Seconds int    `json:"seconds"`
		} `json:"recovery"`
	}
	var n struct {
		NetCut struct {
			ServingBoundSeconds int `json:"serving_bound_seconds"`
		} `json:"net_cut"`
	}
	var a struct {
		Guest struct {
			Connect struct {
				Default struct {
					Options map[string]int `json:"options"`
				} `json:"default"`
			} `json:"connect"`
		} `json:"guest"`
	}
	if json.Unmarshal(checks, &c) != nil || json.Unmarshal(desc, &a) != nil || json.Unmarshal(checks, &n) != nil {
		return netCutFacts{}, false
	}
	terms := map[string]int{}
	for _, r := range c.Recovery {
		terms[r.Term] = r.Seconds
	}
	tmo := a.Guest.Connect.Default.Options["ctrl_loss_tmo"]
	f := netCutFacts{spanSeconds: tmo - terms["regrant"] - terms["start_wait"], barrierSeconds: terms["regrant"]}
	f.failsafeSeconds = f.spanSeconds + f.barrierSeconds + 60
	// The fence: a cut-off holder serves at most this long after its last
	// renewal, at or before the cut (checks.json net_cut).
	f.servingSeconds = n.NetCut.ServingBoundSeconds
	return f, tmo > 0 && terms["regrant"] > 0 && terms["start_wait"] > 0 && f.spanSeconds > 0 && f.servingSeconds > 0
}

var genNetCut, genNetCutOK = readNetCutFacts(checksJSON, actionsJSON)

// DefaultRestartWithin is the default bound, in operations, between a kill
// and the restart of the same process.
const DefaultRestartWithin = randomrun.DefaultRestartWithin

// Fault event actions.
const (
	FaultKill    = randomrun.FaultKill
	FaultRestart = randomrun.FaultRestart
)

// FaultEvent is one scheduled process fault; FaultSchedule a run's schedule.
type (
	FaultEvent    = randomrun.FaultEvent
	FaultSchedule = randomrun.FaultSchedule
)

// ValidFaultProcess says whether p names a process the fault actions know:
// "blockmaster" or "blockvolume:<i>".
func ValidFaultProcess(p string) bool {
	if p == "blockmaster" {
		return true
	}
	n, ok := strings.CutPrefix(p, "blockvolume:")
	if !ok || n == "" {
		return false
	}
	i, err := strconv.Atoi(n)
	return err == nil && i >= 0 && strconv.Itoa(i) == n
}

// NewFaultSchedule derives the schedule over block processes.
func NewFaultSchedule(seed uint64, ops int, processes []string, rate float64, within int) (FaultSchedule, error) {
	return randomrun.NewFaultSchedule(seed, ops, processes, rate, within, ValidFaultProcess)
}

// CheckFaultSchedule judges a schedule over block processes.
func CheckFaultSchedule(events []FaultEvent, ops, within int) error {
	return randomrun.CheckFaultSchedule(events, ops, within, ValidFaultProcess)
}
