package v3block

// v3_op_identity_probe (T8 G3b on one machine without the relay): shows that
// the holder-host identity check is live, not assumed. Host 0's server id is
// presented from the wrong address: host 0's own recorded command line (its
// server id, its node certificate, the same master) started in the ROOT
// namespace, where its calls reach the master from the veth's root end, not
// from host 0's registered address. The master must refuse it wrong_host
// (core/host/master/server_host_identity.go:79-97, INV-AUTH-HOLDER-IDENTITY-
// 001); the holder shows the refusal as its master wait, reason "identity
// refused: wrong_host" (core/host/volume/status_server.go:222-228), or its
// log names it.
//
// The probe never shares anything with host 0's holder: its data, ctrl,
// status and NVMe listeners move to the given spare loopback ports, its
// durable root and lock directory to a scratch directory under the run's
// root, and it needs no external NVMe bind. It is started through the run's
// ledger first (ownedLaunch), stopped by its recorded identity, and the
// scratch directory removed before the action returns.
// Params: volume (host 0's, served by host 0), ports (four spare ports:
// data ctrl status nvme), wait_seconds (60). One observe "identity_probe":
// {volume, server, from, pid, start, reason, detail, source}; the value is
// ok only when wrong_host was seen, refused for any other answer (another
// refusal, admitted, exited without it), unknown when nothing could be read.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

// probeArgv is host 0's command line moved off host 0: each listener on
// 127.0.0.1 at the given port (data, ctrl, status, nvme), the durable root
// and lock directory under scratch, no external NVMe bind. Every flag it
// moves must be there once.
func probeArgv(argv []string, ports []string, scratch string) ([]string, error) {
	if len(ports) != 4 {
		return nil, fmt.Errorf("ports: four (data ctrl status nvme), got %d", len(ports))
	}
	for _, p := range ports {
		if n, err := strconv.Atoi(p); err != nil || n <= 0 || n >= 32768 {
			return nil, fmt.Errorf("port %q: a number below 32768", p)
		}
	}
	set := map[string]string{"--data-addr": "127.0.0.1:" + ports[0], "--ctrl-addr": "127.0.0.1:" + ports[1],
		"--status-addr": "127.0.0.1:" + ports[2], "--nvme-listen": "127.0.0.1:" + ports[3],
		"--durable-root": scratch + "/root", "--volume-lock-dir-test-only": scratch + "/locks"}
	seen := map[string]int{}
	var out []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--allow-external-nvme-bind" {
			continue
		}
		if v, ok := set[a]; ok {
			if i+1 >= len(argv) {
				return nil, fmt.Errorf("%s has no value", a)
			}
			seen[a]++
			out = append(out, a, v)
			i++
			continue
		}
		out = append(out, a)
	}
	for f := range set {
		if f != "--volume-lock-dir-test-only" && seen[f] != 1 {
			return nil, fmt.Errorf("host 0's command line has %s %d times, not once", f, seen[f])
		}
	}
	return out, nil
}

func v3OpIdentityProbe(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_identity_probe")
	if err != nil {
		return nil, err
	}
	name := optionalParam(act, "volume")
	wait := time.Duration(actions.ParseInt(optionalParam(act, "wait_seconds"), 60)) * time.Second
	v, err := loadVolume(actx, name)
	if err != nil {
		return nil, fmt.Errorf("v3_op_identity_probe: %w", err)
	}
	if v.Cur != 0 || len(v.Hosts) == 0 || v.Hosts[0].Netns == "" {
		return nil, fmt.Errorf("v3_op_identity_probe: volume %s is not served by host 0 in its namespace", name)
	}
	var argv []string
	if json.Unmarshal([]byte(v.Extra["launch_argv"]), &argv) != nil || len(argv) == 0 {
		return nil, fmt.Errorf("v3_op_identity_probe: host 0's command line is not recorded")
	}
	ports := strings.Fields(optionalParam(act, "ports"))
	scratch := fmt.Sprintf("%s/identity-probe.%d", e.root, time.Now().UnixNano())
	pargv, err := probeArgv(argv, ports, scratch)
	if err != nil {
		return nil, fmt.Errorf("v3_op_identity_probe: %w", err)
	}
	h := v.Hosts[0]
	res := map[string]any{"volume": name, "server": h.Server, "from": "the root namespace"}
	record := func(value string) (map[string]string, error) {
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "identity_probe", Volume: name, Result: res}); err != nil {
			return nil, err
		}
		actx.Log("  identity_probe(%s): %s %v", name, value, res["reason"])
		return map[string]string{"value": value}, nil
	}
	if _, stderr, code, err := node.Run(ctx, "mkdir -p "+shellQuote(scratch+"/root")+" "+shellQuote(scratch+"/locks")); err != nil || code != 0 {
		return nil, fmt.Errorf("v3_op_identity_probe: scratch %s: %s", scratch, firstLine(stderr))
	}
	defer node.Run(context.WithoutCancel(ctx), "rm -rf -- "+shellQuote(scratch))
	logPath := scratch + "/probe.log"
	pid, start, state, _, why := e.ownedLaunch(node, "identity-probe-"+h.Server, pargv, logPath)
	if pid == "" {
		res["detail"] = "the probe did not start: " + why
		return record(tr.OutcomeUnknown)
	}
	res["pid"], res["start"] = pid, start
	if why != "" {
		res["detail"] = why
		return record(tr.OutcomeUnknown)
	}
	if state == procRunning {
		defer func() {
			node.Run(context.WithoutCancel(ctx), declared.SignalCmd("/proc", pid, start, "KILL"))
			_ = declared.WaitGone(context.WithoutCancel(ctx), node, pid, start, 10*time.Second)
		}()
	}
	statusAddr := "127.0.0.1:" + ports[2]
	// The status answer is the probe's only while its status port is held
	// by the probe's own pid with its recorded start, read before and after
	// the request: an unbound port, a foreign listener (a probe that lost
	// its bind would read another process's answer) or an unreadable one
	// is never evidence.
	ownsStatus := func() string {
		if procState(ctx, node, pid, start) != procRunning {
			return "gone"
		}
		held, err := listenerPIDs(ctx, node, []string{ports[2]})
		switch {
		case err != nil:
			return "unreadable"
		case len(held[ports[2]]) == 0:
			return "unbound"
		case contains(held[ports[2]], pid):
			return ""
		}
		return "foreign"
	}
	// The probe's own log (a file of this launch's scratch), only from a
	// read that succeeded.
	readLog := func() (string, bool) {
		out, _, c, err := node.Run(ctx, "tail -n 200 "+shellQuote(logPath))
		return out, err == nil && c == 0
	}
	for end := time.Now().Add(wait); ; {
		if state != procGone {
			switch own := ownsStatus(); own {
			case "":
				st := holderStatusAt(ctx, node, statusAddr, name)
				if ownsStatus() != "" || st["read"] != true {
					break
				}
				if mw, ok := st["master_wait"].(map[string]any); ok {
					reason, _ := mw["reason"].(string)
					res["reason"], res["detail"], res["source"] = reason, mw["detail"], "status"
					if strings.Contains(reason, "wrong_host") {
						return record(tr.OutcomeOK)
					}
					if strings.HasPrefix(reason, "identity refused") {
						return record(tr.OutcomeRefused)
					}
				}
				if st["serving"] == true {
					res["reason"], res["source"] = "admitted: the probe serves", "status"
					return record(tr.OutcomeRefused)
				}
			case "foreign", "unreadable":
				res["status_port"] = own
			}
		}
		if state == procGone || procState(ctx, node, pid, start) == procGone {
			state = procGone
			out, read := readLog()
			res["source"] = "log"
			if !read {
				res["detail"] = "the probe exited and its log could not be read"
				return record(tr.OutcomeUnknown)
			}
			if strings.Contains(out, "wrong_host") {
				res["reason"] = "wrong_host (the probe's log; it exited)"
				return record(tr.OutcomeOK)
			}
			res["reason"], res["detail"] = "exited without a wrong_host refusal", lastLine(out)
			return record(tr.OutcomeRefused)
		}
		if time.Now().After(end) || !declared.Pause(ctx, 500*time.Millisecond) {
			if out, read := readLog(); read && strings.Contains(out, "wrong_host") {
				res["reason"], res["source"] = "wrong_host (the probe's log)", "log"
				return record(tr.OutcomeOK)
			}
			res["detail"] = fmt.Sprintf("no wrong_host refusal from the probe's own status or log within %s", wait)
			if res["reason"] == nil {
				return record(tr.OutcomeUnknown)
			}
			return record(tr.OutcomeRefused)
		}
	}
}

// lastLine is s's last non-empty line.
func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}
