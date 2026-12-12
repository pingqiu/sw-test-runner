package v3block

// v3_op_cpu_profile: a CPU profile of a volume's holder (product/actions.json
// lists it as an exception). The holder, started with --cpu-profile-dir DIR
// (the attach's holder_cpu_profile_dir), toggles a CPU profile on SIGUSR1:
// the first starts one into DIR/blockvolume-<pid>-<n>.pprof, the next stops
// it and writes it out (cmd/blockvolume/cpuprofile.go, cpuprofile_unix.go).
//
// The signal goes to the holder's recorded identity only (its pid, checked
// against its recorded start time in the same shell as the kill,
// declared.SignalCmd), never to a process found by a pattern. Its answer is
// read from the directory, never from a log:
//
//   start  ok when a profile file of that pid appears that was not there
//          before the signal (its path recorded);
//   stop   ok when the file the start found is a complete gzip stream (a
//          pprof profile is gzip-compressed; the stream is closed only when
//          the profile is written out), its path and size recorded;
//   refused  nothing was sent: the holder's command line has no
//          --cpu-profile-dir (Go's default for an unhandled SIGUSR1 ends
//          the process), no holder identity is recorded or it is not
//          running, a start while a profile runs (the signal would stop it),
//          a stop with none started on this holder, or any start or stop
//          while an earlier signal's effect is not settled (below);
//   unknown  otherwise (the signal not known sent, no new file, the profile
//          not complete within wait_seconds); the state is then kept as
//          starting or stopping, never guessed.
//
// The holder toggles: a second SIGUSR1 after a start that was delivered
// stops the profile. So once a signal may have been delivered, its state is
// kept, bound to the holder's identity (pid and start), until the directory
// settles it; never a guess:
//
//   starting  a start was sent, or may have been (no answer), and its file
//             is not seen yet. A later step first looks again: one new file
//             of the pid makes it running; otherwise it stays starting and
//             any further start or stop is refused, nothing sent (a blind
//             second signal could stop a profile that started late).
//   running   the start's file was seen.
//   stopping  a stop was sent, or may have been, and its file is not seen as
//             a complete gzip stream yet. A later step first looks again: a
//             complete file settles it (no profile runs); otherwise it stays
//             stopping and any further start or stop is refused.
//
// A signal known not sent (the pid gone, or its identity unreadable) leaves
// the state as it was. A record of another identity (the holder restarted)
// is stale: that process and its profile are gone, and it is ignored. What a
// step reconciled is recorded in its result ("reconciled").
//
// Params: volume, phase (start or stop), wait_seconds (10). Recorded as an
// operation of the environment (verb cpu_profile, Env.CpuProfile) on the
// volume.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

func init() {
	// No model action: a diagnostic of the holder process, the
	// environment's as a kill is.
	opIDs["cpu_profile"] = "Env.CpuProfile"
}

// cpuProfileKey is the volume's record of the profile its holder runs.
const cpuProfileKey = "cpu_profile"

// The states of a holder's profile (see above).
const (
	profStarting = "starting"
	profRunning  = "running"
	profStopping = "stopping"
)

type cpuProfileRun struct {
	PID   string `json:"pid"`
	Start string `json:"start"`
	State string `json:"state"`
	// Path is the profile file (running, stopping).
	Path string `json:"path,omitempty"`
	// Before are the pid's profile files before a start's signal (starting).
	Before []string `json:"before,omitempty"`
}

// profileDirOf is the --cpu-profile-dir a command line passes ("" when none).
func profileDirOf(argv []string) string {
	for i, a := range argv {
		for _, f := range []string{"--cpu-profile-dir", "-cpu-profile-dir"} {
			if a == f {
				if i+1 < len(argv) {
					return argv[i+1]
				}
				return ""
			}
			if v, ok := strings.CutPrefix(a, f+"="); ok {
				return v
			}
		}
	}
	return ""
}

// profileFiles lists the profile files of pid in dir: name -> size.
func profileFiles(ctx context.Context, node runner, dir, pid string) (map[string]int64, string) {
	cmd := fmt.Sprintf(`d=%s; [ -d "$d" ] || { echo "not a directory: $d" >&2; exit 3; }; for f in "$d"/blockvolume-%s-*.pprof; do [ -f "$f" ] || continue; printf '%%s %%s\n' "${f##*/}" "$(stat -c %%s -- "$f")"; done`,
		shellQuote(dir), pid)
	stdout, stderr, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return nil, fmt.Sprintf("profile directory unreadable (exit %d): %s", code, firstLine(stderr))
	}
	out := map[string]int64{}
	for _, l := range strings.Split(stdout, "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		n, perr := strconv.ParseInt(f[len(f)-1], 10, 64)
		if len(f) != 2 || perr != nil {
			return nil, "profile directory listing malformed: " + firstLine(l)
		}
		out[f[0]] = n
	}
	return out, ""
}

// freshProfile is the one profile file of pid in dir not among before
// ("" with why when none or more than one is seen, or the listing failed).
func freshProfile(ctx context.Context, node runner, dir, pid string, before []string) (string, string) {
	now, why := profileFiles(ctx, node, dir, pid)
	if why != "" {
		return "", why
	}
	var fresh []string
	for n := range now {
		if !contains(before, n) {
			fresh = append(fresh, n)
		}
	}
	sort.Strings(fresh)
	switch len(fresh) {
	case 0:
		return "", "no new profile file of pid " + pid + " in " + dir
	case 1:
		return dir + "/" + fresh[0], ""
	}
	return "", "more than one new profile file: " + strings.Join(fresh, ", ")
}

// completeProfile is the size of path when it is a complete gzip stream of
// more than 0 bytes (0 with why otherwise).
func completeProfile(ctx context.Context, node runner, path string) (int64, string) {
	o, se, c, err := node.Run(ctx, fmt.Sprintf("gzip -t -- %[1]s && stat -c %%s -- %[1]s", shellQuote(path)))
	if size, perr := strconv.ParseInt(strings.TrimSpace(o), 10, 64); err == nil && c == 0 && perr == nil && size > 0 {
		return size, ""
	}
	return 0, fmt.Sprintf("the profile %s is not a complete gzip stream (exit %d): %s", path, c, firstLine(se))
}

func v3OpCpuProfile(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	const name = "v3_op_cpu_profile"
	phase := optionalParam(act, "phase")
	if phase != "start" && phase != "stop" {
		return nil, fmt.Errorf("%s: phase start or stop is required; got %q", name, phase)
	}
	node, e, v, err := opBegin(actx, act, name)
	if err != nil {
		return nil, err
	}
	wait := time.Duration(actions.ParseInt(optionalParam(act, "wait_seconds"), 10)) * time.Second
	var argv []string
	if raw := v.Extra["launch_argv"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &argv); err != nil {
			return nil, fmt.Errorf("%s: the holder's command line: %w", name, err)
		}
	}
	dir := profileDirOf(argv)
	var run *cpuProfileRun
	if raw := v.Extra[cpuProfileKey]; raw != "" {
		run = &cpuProfileRun{}
		if err := json.Unmarshal([]byte(raw), run); err != nil {
			return nil, fmt.Errorf("%s: the profile's record: %w", name, err)
		}
	}
	args := map[string]any{"phase": phase}
	if dir != "" {
		args["dir"] = dir
	}
	pid, start := v.PID, v.PIDStart
	// set records the profile's state (nil: none runs) in the volume.
	set := func(r *cpuProfileRun) {
		if v.Extra == nil {
			v.Extra = map[string]string{}
		}
		if r == nil {
			delete(v.Extra, cpuProfileKey)
		} else {
			b, _ := json.Marshal(r)
			v.Extra[cpuProfileKey] = string(b)
		}
		saveVolume(actx, v)
	}
	return recordBounded(ctx, actx, e, "cpu_profile", v.Name, args, func(ctx context.Context) (string, map[string]any) {
		refused := func(detail string) (string, map[string]any) {
			return tr.OutcomeRefused, map[string]any{"detail": detail}
		}
		switch {
		case dir == "":
			return refused("the holder's command line has no --cpu-profile-dir (an unhandled SIGUSR1 ends it): nothing sent")
		case !digits.MatchString(pid) || !digits.MatchString(start):
			return refused("no holder identity recorded: nothing sent")
		case v.Extra["killed_pid"] == pid:
			return refused("the holder (pid " + pid + ") was stopped by the runner: nothing sent")
		}
		res := map[string]any{"pid": pid, "pid_start": start}
		if run != nil && (run.PID != pid || run.Start != start) {
			res["stale"] = fmt.Sprintf("a %s profile of pid %s (start %s), another holder: ignored", run.State, run.PID, run.Start)
			run = nil
			set(nil)
		}
		// Settle an earlier signal whose effect was not seen, from the directory.
		switch {
		case run != nil && run.State == profStarting:
			if path, _ := freshProfile(ctx, node, dir, pid, run.Before); path != "" {
				run = &cpuProfileRun{PID: pid, Start: start, State: profRunning, Path: path}
				set(run)
				res["reconciled"] = "the earlier start's file is seen: running " + path
			}
		case run != nil && run.State == profStopping:
			if size, why := completeProfile(ctx, node, run.Path); why == "" {
				res["reconciled"] = fmt.Sprintf("the earlier stop's profile is complete: %s, %d bytes; none runs", run.Path, size)
				run = nil
				set(nil)
			}
		}
		state := ""
		if run != nil {
			state = run.State
		}
		if state == "" {
			res["state_before"] = "none"
		} else {
			res["state_before"] = state
		}
		switch {
		case state == profStarting:
			res["detail"] = "an earlier start may have been delivered and its file is not seen: a SIGUSR1 could stop a profile that started late: nothing sent"
			return tr.OutcomeRefused, res
		case state == profStopping:
			res["detail"] = "an earlier stop may have been delivered and its profile " + run.Path + " is not seen complete: nothing sent"
			return tr.OutcomeRefused, res
		case phase == "start" && state == profRunning:
			res["detail"] = "a profile already runs (" + run.Path + "): a SIGUSR1 would stop it: nothing sent"
			return tr.OutcomeRefused, res
		case phase == "stop" && state == "":
			res["detail"] = "no profile started on this holder (pid " + pid + "): nothing sent"
			return tr.OutcomeRefused, res
		}
		prev := run
		var next *cpuProfileRun
		if phase == "start" {
			before, why := profileFiles(ctx, node, dir, pid)
			if why != "" {
				res["detail"] = why + ": nothing sent"
				return tr.OutcomeRefused, res
			}
			names := make([]string, 0, len(before))
			for n := range before {
				names = append(names, n)
			}
			sort.Strings(names)
			next = &cpuProfileRun{PID: pid, Start: start, State: profStarting, Before: names}
		} else {
			next = &cpuProfileRun{PID: pid, Start: start, State: profStopping, Path: prev.Path}
		}
		// The state a delivered signal leaves, kept BEFORE the signal: an
		// answer lost on the way still leaves it.
		set(next)
		stdout, stderr, code, err := node.Run(ctx, declared.SignalCmd("/proc", pid, start, "USR1"))
		out := strings.TrimSpace(stdout)
		switch {
		case err == nil && code == 0 && out == "gone":
			set(prev)
			res["detail"] = "the holder (pid " + pid + ") is not running: nothing sent"
			return tr.OutcomeRefused, res
		case err == nil && code == 3:
			set(prev)
			res["detail"] = "the holder's identity could not be read: nothing sent"
			return tr.OutcomeRefused, res
		case err != nil || code != 0 || !strings.HasPrefix(out, "sent "):
			res["detail"] = fmt.Sprintf("SIGUSR1 not known sent (exit %d): %s; kept as %s until the directory settles it", code, firstLine(stderr), next.State)
			return tr.OutcomeUnknown, res
		}
		end := time.Now().Add(wait)
		for {
			if phase == "start" {
				if path, why := freshProfile(ctx, node, dir, pid, next.Before); path != "" {
					set(&cpuProfileRun{PID: pid, Start: start, State: profRunning, Path: path})
					res["path"] = path
					return tr.OutcomeOK, res
				} else if time.Now().After(end) || !declared.Pause(ctx, 200*time.Millisecond) {
					res["detail"] = fmt.Sprintf("%s within %s; kept as starting until the directory settles it", why, wait)
					return tr.OutcomeUnknown, res
				}
				continue
			}
			res["path"] = next.Path
			if size, why := completeProfile(ctx, node, next.Path); why == "" {
				set(nil)
				res["size_bytes"] = size
				return tr.OutcomeOK, res
			} else if time.Now().After(end) || !declared.Pause(ctx, 200*time.Millisecond) {
				res["detail"] = fmt.Sprintf("%s within %s; kept as stopping until the directory settles it", why, wait)
				return tr.OutcomeUnknown, res
			}
		}
	})
}
