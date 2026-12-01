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
//          a stop with none started on this holder;
//   unknown  otherwise (the signal not known sent, no new file, the profile
//          not complete within wait_seconds).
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

type cpuProfileRun struct {
	PID   string `json:"pid"`
	Start string `json:"start"`
	Path  string `json:"path"`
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
	return recordBounded(ctx, actx, e, "cpu_profile", v.Name, args, func(ctx context.Context) (string, map[string]any) {
		refused := func(detail string) (string, map[string]any) {
			return tr.OutcomeRefused, map[string]any{"detail": detail}
		}
		running := run != nil && run.PID == pid && run.Start == start
		switch {
		case dir == "":
			return refused("the holder's command line has no --cpu-profile-dir (an unhandled SIGUSR1 ends it): nothing sent")
		case !digits.MatchString(pid) || !digits.MatchString(start):
			return refused("no holder identity recorded: nothing sent")
		case v.Extra["killed_pid"] == pid:
			return refused("the holder (pid " + pid + ") was stopped by the runner: nothing sent")
		case phase == "start" && running:
			return refused("a profile already runs (" + run.Path + "): a SIGUSR1 would stop it: nothing sent")
		case phase == "stop" && !running:
			return refused("no profile started on this holder (pid " + pid + "): nothing sent")
		}
		res := map[string]any{"pid": pid, "pid_start": start}
		var before map[string]int64
		if phase == "start" {
			var why string
			if before, why = profileFiles(ctx, node, dir, pid); why != "" {
				res["detail"] = why + ": nothing sent"
				return tr.OutcomeRefused, res
			}
		}
		stdout, stderr, code, err := node.Run(ctx, declared.SignalCmd("/proc", pid, start, "USR1"))
		out := strings.TrimSpace(stdout)
		switch {
		case err == nil && code == 0 && out == "gone":
			res["detail"] = "the holder (pid " + pid + ") is not running: nothing sent"
			return tr.OutcomeRefused, res
		case err == nil && code == 3:
			res["detail"] = "the holder's identity could not be read: nothing sent"
			return tr.OutcomeRefused, res
		case err != nil || code != 0 || !strings.HasPrefix(out, "sent "):
			res["detail"] = fmt.Sprintf("SIGUSR1 not known sent (exit %d): %s", code, firstLine(stderr))
			return tr.OutcomeUnknown, res
		}
		end := time.Now().Add(wait)
		if phase == "start" {
			for {
				now, why := profileFiles(ctx, node, dir, pid)
				var fresh []string
				for n := range now {
					if _, ok := before[n]; !ok {
						fresh = append(fresh, n)
					}
				}
				sort.Strings(fresh)
				switch {
				case why == "" && len(fresh) == 1:
					path := dir + "/" + fresh[0]
					b, _ := json.Marshal(cpuProfileRun{PID: pid, Start: start, Path: path})
					if v.Extra == nil {
						v.Extra = map[string]string{}
					}
					v.Extra[cpuProfileKey] = string(b)
					saveVolume(actx, v)
					res["path"] = path
					return tr.OutcomeOK, res
				case why == "" && len(fresh) > 1:
					res["detail"] = "more than one new profile file: " + strings.Join(fresh, ", ")
					return tr.OutcomeUnknown, res
				}
				if time.Now().After(end) || !declared.Pause(ctx, 200*time.Millisecond) {
					res["detail"] = fmt.Sprintf("no new profile file of pid %s in %s within %s %s", pid, dir, wait, why)
					return tr.OutcomeUnknown, res
				}
			}
		}
		// The signal was sent: whatever the file shows, no profile is known
		// to run any more.
		delete(v.Extra, cpuProfileKey)
		saveVolume(actx, v)
		res["path"] = run.Path
		for {
			o, se, c, err := node.Run(ctx, fmt.Sprintf("gzip -t -- %[1]s && stat -c %%s -- %[1]s", shellQuote(run.Path)))
			if size, perr := strconv.ParseInt(strings.TrimSpace(o), 10, 64); err == nil && c == 0 && perr == nil && size > 0 {
				res["size_bytes"] = size
				return tr.OutcomeOK, res
			}
			if time.Now().After(end) || !declared.Pause(ctx, 200*time.Millisecond) {
				res["detail"] = fmt.Sprintf("the profile %s is not a complete gzip stream within %s (exit %d): %s", run.Path, wait, c, firstLine(se))
				return tr.OutcomeUnknown, res
			}
		}
	})
}
