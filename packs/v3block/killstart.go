package v3block

// v3_op_kill_starting (T5 K1, K3): a process the runner stopped is started
// again with its recorded command line and SIGKILLed while it starts: its
// BINARY running, its start work begun, before it answers. The kill counts
// as the cell only when, at the kill, /proc/PID/exe is the product's binary
// (not a shell), the process had begun its start work, and the port it
// serves on (the blockmaster's listen port, a holder's NVMe/TCP port) was
// not held.
//
// How, with no race on the launch and no hook in the binary: the process is
// launched through the ownership script's spawn (its pid owned) as a shell
// that stops itself before it execs the command line; that only gives the
// runner the exec moment, never the cell's success. Seen stopped (state T,
// the owned start time), it is let go (SIGCONT) and then stopped (SIGSTOP)
// at an observed point, by one host-side script:
//   - blockmaster (mode exe): its start is too short to catch by any
//     product state, so at the first observation at which /proc/PID/exe is
//     the product's binary;
//   - a holder (mode status): its start is long and observable (open and
//     recover the store, wait for the lease, attach, serve), so when its
//     status endpoint answers FrontendPrimaryReady false (still starting:
//     core/host/volume/status_server.go NotReadyReason) while the NVMe/TCP
//     port is not held, the form ruled for the long restart step.
// Stopped, it is observed again: state, exe, the port, its open store files
// (fds under the store: --authority-store, --durable-root) and the store
// files changed since the launch (newer than a marker written before the
// SIGCONT). Then SIGKILL. An attempt is a miss, said so in misses, when the
// binary never ran (killed before its exec: stopped_before_exec, coverage),
// it held the port, it was not stopped at the observation, a holder's status
// did not show it starting, or a blockmaster touched nothing (no store file
// open, none changed). Every attempt a miss: unknown with not_exercised (the
// cell NOT EXERCISED on this machine; C0 reads it as coverage). Recorded as
// the kill it is (verb kill, Env.Kill, args signal KILL, during start): ok
// with what the process had done at the kill; refused when nothing was
// started. Afterwards the process is the runner's killed one, so v3_op_swap
// / v3_op_restart_holder start it again (the page's "If a step is
// interrupted": start it again).
//
// Params: process (blockmaster or blockvolume:<i>), attempts (5),
// catch_seconds (30: the bound of one attempt's observation).

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// killStartPort is the port p serves on: the blockmaster's listen port, a
// holder's NVMe/TCP port (it listens there once it serves the guest).
func killStartPort(p *faultProc, e opEnv) string {
	if p.vol == nil {
		return portOf(e.master)
	}
	if p.vol.Cur < 0 || p.vol.Cur >= len(p.vol.Hosts) {
		return ""
	}
	return portOf(p.vol.Hosts[p.vol.Cur].NVMe)
}

// portHeld reads whether anything listens on port: (held, why); why is
// set when the listeners could not be read.
func portHeld(ctx context.Context, node runner, port string) (bool, string) {
	out, stderr, code, err := node.Run(ctx, fmt.Sprintf("ss -Hltn %s", shellQuote("sport = :"+port)))
	if err != nil || code != 0 {
		return false, fmt.Sprintf("the listeners of port %s are unreadable (exit %d): %s", port, code, firstLine(stderr))
	}
	return strings.TrimSpace(out) != "", ""
}

// killStartStop is the launched shell: it stops itself, and only the
// runner's SIGCONT lets it exec the command line ($0 is the launch name).
const killStartStop = `kill -STOP $$; exec "$@"`

// killStartStopBound bounds the wait to see the launched shell stopped (a
// test shortens it).
var killStartStopBound = 10 * time.Second

// waitStopped waits until the process (pid, start) is stopped (state T),
// observed from its /proc stat, within bound: the state it last read, and
// why when the stat was unreadable or the pid another process.
func waitStopped(ctx context.Context, node runner, pid, start string, bound time.Duration) (string, string) {
	cmd := fmt.Sprintf(`state_at_start=$(cat /proc/%s/stat 2>/dev/null) || { echo absent; exit 0; }; s=${state_at_start##*) }; set -- $s; echo "$1 ${20}"`, pid)
	state, why := "", ""
	for end := time.Now().Add(bound); ; {
		out, stderr, code, err := node.Run(ctx, cmd)
		f := strings.Fields(strings.TrimSpace(out))
		switch {
		case err != nil || code != 0:
			state, why = "", fmt.Sprintf("stat unreadable (exit %d): %s", code, firstLine(stderr))
		case len(f) == 1 && f[0] == "absent":
			return "", "the pid is gone"
		case len(f) != 2:
			state, why = "", fmt.Sprintf("stat unparsed: %q", out)
		case f[1] != start:
			return "", "the pid is another process now"
		default:
			state, why = f[0], ""
			if state == "T" {
				return state, ""
			}
		}
		if time.Now().After(end) || !pause(ctx, 50*time.Millisecond) {
			return state, why
		}
	}
}

// argvFlag is the value after flag in argv, or "".
func argvFlag(argv []string, flag string) string {
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			return argv[i+1]
		}
		if v, ok := strings.CutPrefix(a, flag+"="); ok {
			return v
		}
	}
	return ""
}

// killStartCatchCmd is the host-side script of one attempt: it writes the
// marker, lets the stopped shell go, stops the process at the mode's
// observation (or at the bound), then prints what it observes of it,
// key=value per line: trigger, binary, state, start, exe, port_held (true,
// false, or unreadable when ss fails: never read as free),
// store_fds, store_changed. It never kills. Every signal it sends (the
// SIGCONT, each SIGSTOP, the one at the bound) goes only after the pid is
// checked to still have the expected start time want; on a changed or
// unreadable identity it sends nothing (trigger identity_changed, or why
// before the SIGCONT). The SIGCONT goes to a stopped process, which cannot
// exit before it; a SIGSTOP goes right after the check.
//
// A holder's status answer counts only from the launched process: the
// listener of the status port (sport) must be that pid (ss -p) right before
// and right after the request; a foreign listener stops the catch with
// trigger status_foreign, an unreadable one with status_owner_unreadable,
// and none yet keeps it polling.
//
// Every catch also keeps the run's catch ledger, stoplog (WORK/log/
// catch-stops; empty: none): "begin catch=PID@START target=PID@START" when
// it starts, "stop catch=... target=... at=NS" right before each SIGSTOP it
// sends (the intent), "stopped catch=... target=... at=NS" once that SIGSTOP
// went (the receipt; a failed one is trigger stop_failed), "end catch=..."
// when it exits, so a stall watch can tell a stop
// the harness sent (and which catches were alive) from one it did not.
func killStartCatchCmd(pid, want, argv0, port, store, mark, mode, url, sport, stoplog string, bound int) string {
	return fmt.Sprintf(`pid=%s; want=%s; port=%s; store=%s; mark=%s; mode=%s; url=%s; sport=%s; bound=%d
owner_state() { o=$(ss -Hltnp "sport = :$sport") || { echo unreadable; return 0; }; case "$o" in "") echo none ;; *"pid=$pid,"*) echo ours ;; *) echo foreign ;; esac; }
same() { st=$(cat "/proc/$pid/stat" 2>/dev/null) || return 1; st=${st##*) }; set -- $st; [ -n "$want" ] && [ "${20:-}" = "$want" ]; }
stoplog=%s
me=$(cat /proc/$$/stat 2>/dev/null); me=${me##*) }; me=$(echo "$me" | awk '{print $20}')
if [ -n "$stoplog" ]; then echo "begin catch=$$@$me target=$pid@$want" >> "$stoplog"; trap 'echo "end catch=$$@$me" >> "$stoplog"' EXIT; fi
stop_as() { if same; then [ -z "$stoplog" ] || echo "stop catch=$$@$me target=$pid@$want at=$(date +%%s%%N)" >> "$stoplog"
  if kill -STOP "$pid"; then [ -z "$stoplog" ] || echo "stopped catch=$$@$me target=$pid@$want at=$(date +%%s%%N)" >> "$stoplog"; trig=$1; else trig=stop_failed; fi
else trig=identity_changed; fi; }
bin=$(readlink -f %s) || { echo continued=0; echo "why=the binary path does not resolve"; exit 0; }
port_state() { o=$(ss -Hltn "sport = :$port") || { echo unreadable; return 0; }; if [ -n "$o" ]; then echo true; else echo false; fi; }
: > "$mark" || { echo continued=0; echo "why=the launch marker was not written"; exit 0; }
same || { echo continued=0; echo "why=the identity changed or is unreadable before the SIGCONT: nothing sent"; exit 0; }
kill -CONT "$pid" || { echo "why=SIGCONT failed"; exit 0; }
echo continued=1
end=$(( $(date +%%s) + bound )); trig=none
while :; do
  e=$(readlink "/proc/$pid/exe" 2>/dev/null) || { trig=gone; break; }
  if [ "$e" = "$bin" ]; then
    if [ "$mode" = exe ]; then stop_as exe; break; fi
    case $(port_state) in
      true) stop_as port_held_first; break ;;
      unreadable) stop_as port_unreadable; break ;;
    esac
    o1=$(owner_state)
    case "$o1" in
      foreign) stop_as status_foreign; break ;;
      unreadable) stop_as status_owner_unreadable; break ;;
    esac
    r=""
    if [ "$o1" = ours ]; then
      r=$(curl -s -m 1 "$url" 2>/dev/null | grep -o '"FrontendPrimaryReady": *[a-z]*' | grep -o '[a-z]*$')
      case $(owner_state) in
        ours) ;;
        foreign) stop_as status_foreign; break ;;
        *) r="" ;;
      esac
    fi
    case "$r" in
      false) stop_as status; break ;;
      true) stop_as ready_first; break ;;
    esac
  fi
  if [ "$(date +%%s)" -ge "$end" ]; then stop_as bound; break; fi
done
echo "trigger=$trig"
echo "binary=$bin"
if s=$(cat "/proc/$pid/stat" 2>/dev/null); then s=${s##*) }; set -- $s; echo "state=$1"; echo "start=${20}"; fi
echo "exe=$(readlink "/proc/$pid/exe" 2>/dev/null)"
echo "port_held=$(port_state)"
echo "store_fds=$(ls -l "/proc/$pid/fd" 2>/dev/null | grep -cF -- "-> $store/")"
echo "store_changed=$(find "$store" -newer "$mark" 2>/dev/null | wc -l)"
`, shellQuote(pid), shellQuote(want), shellQuote(port), shellQuote(store), shellQuote(mark), mode, shellQuote(url), shellQuote(sport), bound, shellQuote(stoplog), shellQuote(argv0))
}

// killStartFacts parses the catch script's key=value lines.
func killStartFacts(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}

func v3OpKillStarting(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_kill_starting")
	if err != nil {
		return nil, err
	}
	process := optionalParam(act, "process")
	attempts := actions.ParseInt(optionalParam(act, "attempts"), 5)
	catch := actions.ParseInt(optionalParam(act, "catch_seconds"), 30)
	p, why := resolveProc(ctx, actx, node, e, process)
	args := p.args(process)
	args["signal"], args["during"] = "KILL", "start"
	return recordBounded(ctx, actx, e, "kill", "", args, func(ctx context.Context) (string, map[string]any) {
		switch {
		case why != "":
			return tr.OutcomeRefused, map[string]any{"detail": why}
		case p.PID == "" || p.KilledPID != p.PID:
			return tr.OutcomeRefused, map[string]any{"detail": process + " was not stopped by the runner: nothing started"}
		case len(p.Argv) == 0:
			return tr.OutcomeRefused, map[string]any{"detail": "the stopped process's command line is unknown: nothing started"}
		case e.ownScript == "" || e.work == "" || e.owner == "":
			return tr.OutcomeRefused, map[string]any{"detail": "no ownership script, work directory or owner configured: nothing started"}
		case attempts < 1 || catch < 1:
			return tr.OutcomeRefused, map[string]any{"detail": "attempts and catch_seconds must be at least 1: nothing started"}
		}
		port := killStartPort(p, e)
		if port == "" {
			return tr.OutcomeRefused, map[string]any{"detail": "no port known for " + process + ": nothing started"}
		}
		base, mode, url, sport, store := "blockmaster", "exe", "", "", argvFlag(p.Argv, "--authority-store")
		if p.vol != nil {
			base, mode, store = "blockvolume-"+p.vol.Name, "status", argvFlag(p.Argv, "--durable-root")
			if p.vol.Cur >= 0 && p.vol.Cur < len(p.vol.Hosts) && p.vol.Hosts[p.vol.Cur].Status != "" {
				url = "http://" + p.vol.Hosts[p.vol.Cur].Status + "/status?volume=" + p.vol.Name
				sport = portOf(p.vol.Hosts[p.vol.Cur].Status)
			}
		}
		if store == "" || (mode == "status" && (url == "" || sport == "")) {
			return tr.OutcomeRefused, map[string]any{"detail": "no store path in " + process + "'s command line, or no status address: nothing started"}
		}
		res := map[string]any{"port": port, "mode": mode}
		var misses []string
		// Per attempt, what C5 needs to know whether a launch could have run
		// as the product and answered (a master renewing leases inside an
		// outage): let go (continued), its port at the kill, the kill certain.
		var tried []map[string]any
		for n := 1; n <= attempts; n++ {
			if held, why := portHeld(ctx, node, port); why != "" || held {
				res["detail"] = fmt.Sprintf("port %s is held before the start (%s): nothing started", port, why)
				if n == 1 {
					return tr.OutcomeRefused, res
				}
				res["misses"] = misses
				return tr.OutcomeUnknown, res
			}
			// The store format the run asked, against the binary this attempt
			// launches, read again for every attempt (store_format.go): a binary
			// replaced between attempts is checked before its launch.
			storeFormat, version, ferr := startStoreFormat(ctx, node, p.Argv[0])
			if ferr != nil {
				res["detail"] = fmt.Sprintf("attempt %d: %s: nothing started", n, ferr.Error())
				if n == 1 {
					return tr.OutcomeRefused, res
				}
				res["misses"] = misses
				return tr.OutcomeUnknown, res
			}
			checked := storeFormatValues(storeFormat, version)
			for k, v := range checked {
				res[k] = v
			}
			name := fmt.Sprintf("%s-killstart%d", base, n)
			// No port after --: the spawn returns as soon as the process runs.
			// It runs as a shell stopped before its exec.
			stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("bash %s spawn %s %s %s -- sh -c %s %s %s", shellQuote(e.ownScript), shellQuote(e.work), shellQuote(e.owner),
				name, shellQuote(killStartStop), name, strings.Join(quoteAll(p.Argv), " ")))
			pid := strings.TrimSpace(stdout)
			if err != nil || code != 0 || !digits.MatchString(pid) {
				res["detail"] = fmt.Sprintf("spawn exit %d: %s", code, firstLine(stderr))
				res["misses"] = misses
				tried = append(tried, withStoreFormat(map[string]any{"attempt": n, "spawn_failed": true, "killed": false}, checked))
				res["attempts"] = tried
				if n == 1 {
					return tr.OutcomeRefused, res
				}
				return tr.OutcomeUnknown, res
			}
			start, st := procStart(ctx, node, pid)
			facts := map[string]string{}
			miss := ""
			// Whether the launch was let go (SIGCONT sent): false only on an
			// authoritative path (the catch never ran, so nothing sent it, or
			// the catch printed continued=0 on a path that exits before the
			// SIGCONT, its run complete); true on continued=1; otherwise
			// unknown (nil): a catch whose output is missing or failed may
			// have sent it, and C5 then counts the launch as able to renew.
			var continued any = false
			switch stopped, swhy := waitStopped(ctx, node, pid, start, killStartStopBound); {
			case st != procRunning:
				miss = fmt.Sprintf("pid %s: identity %s at the launch", pid, st)
			case stopped != "T":
				miss = fmt.Sprintf("pid %s was not seen stopped before its exec (state %q) %s", pid, stopped, swhy)
			default:
				mark := e.work + "/log/" + name + ".mark"
				out, cerr, ccode, err := node.Run(ctx, killStartCatchCmd(pid, start, p.Argv[0], port, store, mark, mode, url, sport, e.work+"/log/catch-stops", catch))
				facts = killStartFacts(out)
				switch {
				case facts["continued"] == "1":
					continued = true
				case facts["continued"] == "0" && err == nil && ccode == 0:
					continued = false
				default:
					continued = nil
				}
				if err != nil || ccode != 0 || facts["why"] != "" {
					miss = fmt.Sprintf("pid %s: the observation failed (exit %d): %s %s", pid, ccode, facts["why"], firstLine(cerr))
				}
			}
			out, _, kcode, kerr := node.Run(ctx, killCmd("/proc", pid, start))
			sent := kerr == nil && kcode == 0 && strings.HasPrefix(strings.TrimSpace(out), "sent ")
			gone := waitGone(ctx, node, pid, start, 10*time.Second)
			p.PID, p.Start, p.KilledPID = pid, start, pid
			p.save(actx)
			res["pid"], res["pid_start"], res["attempt"] = pid, start, n
			// stopped: the catch's own SIGSTOP went and the process was then seen
			// stopped (state T): the harness's stop, as a stall's class reads it.
			stoppedByCatch := facts["state"] == "T" && facts["trigger"] != "" && facts["trigger"] != "identity_changed" && facts["trigger"] != "gone" && facts["trigger"] != "stop_failed" && facts["trigger"] != "none"
			tried = append(tried, withStoreFormat(map[string]any{"attempt": n, "pid": pid, "start": start, "continued": continued, "port_held": facts["port_held"], "killed": sent && gone == "", "stopped": stoppedByCatch}, checked))
			res["attempts"] = tried
			if !sent || gone != "" {
				res["detail"] = fmt.Sprintf("attempt %d: SIGKILL of pid %s not certain (sent %v, %s)", n, pid, sent, gone)
				res["misses"] = misses
				return tr.OutcomeUnknown, res
			}
			fds, _ := strconv.Atoi(facts["store_fds"])
			changed, _ := strconv.Atoi(facts["store_changed"])
			seen := fmt.Sprintf("trigger %s, state %s, exe %s, port held %s, store fds %d, store files changed %d", facts["trigger"], facts["state"], facts["exe"], facts["port_held"], fds, changed)
			if miss == "" {
				switch {
				case facts["trigger"] == "identity_changed":
					miss = "its identity changed or became unreadable at a signal: nothing sent"
				case facts["trigger"] == "gone" || facts["start"] != start:
					miss = "it exited, or the pid is another process"
				case facts["state"] != "T":
					miss = "not stopped at the observation"
				case facts["exe"] != facts["binary"] || facts["binary"] == "":
					miss = "killed before its exec (stopped_before_exec): the binary never ran"
				case facts["port_held"] == "unreadable":
					miss = "the listeners of port " + port + " were unreadable: not credited"
				case facts["port_held"] != "false":
					miss = "it held port " + port + ": it may have answered"
				case facts["trigger"] == "status_foreign":
					miss = "a process other than the launched one answers on its status port: not credited"
				case mode == "status" && facts["trigger"] != "status":
					miss = "its status did not show it starting"
				case mode == "exe" && fds == 0 && changed == 0:
					miss = "it touched nothing: no store file open, none changed"
				}
			}
			if miss != "" {
				misses = append(misses, fmt.Sprintf("attempt %d: %s (%s)", n, miss, seen))
				continue
			}
			res["port_held"], res["stopped_after_exec"], res["exe"], res["trigger"] = false, true, facts["exe"], facts["trigger"]
			res["store_fds"], res["store_changed"], res["misses"] = fds, changed, misses
			return tr.OutcomeOK, res
		}
		res["detail"] = fmt.Sprintf("no attempt of %d caught %s with its binary running, its start begun and port %s free: the cell NOT EXERCISED on this machine", attempts, process, port)
		res["misses"], res["not_exercised"] = misses, true
		return tr.OutcomeUnknown, res
	})
}
