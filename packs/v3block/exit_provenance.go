package v3block

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const lastExitSnapshotMissing = "missing"

// holderExitWitness belongs to one verified non-zombie PID and start
// time on one boot. LiveFrom is sampled before the most recent successful /proc read.
// FirstWall and Baseline identify the first observed state of its exit file.
type holderExitWitness struct {
	PID, PIDStart    string
	Boot             string
	ExecutableSHA256 string
	LiveFrom         int64
	FirstWall        int64
	Baseline         string
}

const exitEvidenceLookup = `
import hashlib
import os
import stat
import sys
import time

def sidecar(path):
    parent, name = os.path.split(path)
    directory = os.open(parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        try:
            fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=directory)
        except FileNotFoundError:
            return b"missing\n"
        with os.fdopen(fd, "rb") as entry:
            if not stat.S_ISREG(os.fstat(entry.fileno()).st_mode):
                raise ValueError("last-exit record is not a regular file")
            return b"present\n" + entry.read(65537)
    finally:
        os.close(directory)

def proc_fields(path):
    with open(path, "rb") as proc:
        data = proc.read(4097)
    _, delimiter, fields = data.rpartition(b") ")
    fields = fields.split()
    if len(data) > 4096 or not delimiter or len(fields) < 20 or not fields[19].isdigit():
        raise ValueError("invalid proc stat")
    return fields[0], fields[19]

def executable_sha256(path, start):
    exe = os.path.join(os.path.dirname(path), "exe")
    try:
        with open(exe, "rb") as binary:
            original = os.fstat(binary.fileno())
            digest = hashlib.sha256()
            for chunk in iter(lambda: binary.read(1 << 20), b""):
                digest.update(chunk)
            state, current_start = proc_fields(path)
            current = os.stat(exe)
            if current_start != start or state in (b"Z", b"X", b"x") or not os.path.samestat(original, current):
                return b""
            return digest.hexdigest().encode()
    except (OSError, ValueError):
        return b""

def process(path, start, record):
    try:
        state, tick = proc_fields(path)
    except FileNotFoundError:
        return b"absent\n"
    if state in (b"Z", b"X", b"x"):
        return b"absent\n"
    identity = b"start " + tick + b"\n"
    if record and tick == start.encode():
        now = time.time_ns()
        try:
            evidence = sidecar(record)
        except (OSError, ValueError):
            return identity
        return identity + str(now).encode() + b"\nsha256 " + executable_sha256(path, tick) + b"\n" + evidence
    return identity

def boot():
    with open("/proc/sys/kernel/random/boot_id", "rb") as identity:
        return identity.read(128).strip()

mode, *args = sys.argv[1:]
try:
    before = boot()
    result = process(*args) if mode == "process" else sidecar(*args)
    if not before or boot() != before:
        raise ValueError("boot changed during lookup")
    sys.stdout.buffer.write(b"boot " + before + b"\n" + result)
except (OSError, ValueError) as error:
    print(error, file=sys.stderr)
    sys.exit(3)
`

func exitEvidenceCmd(args ...string) string {
	return "python3 -I -c " + shellQuote(exitEvidenceLookup) + " " + strings.Join(quoteAll(args), " ")
}

var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func splitExitEvidence(out string) (bootID, evidence string) {
	first, rest, _ := strings.Cut(out, "\n")
	if id, ok := strings.CutPrefix(first, "boot "); ok && bootIDPattern.MatchString(id) {
		return id, rest
	}
	return "", out
}

func observeHolderExitIdentity(ctx context.Context, node runner, v *opVolume, argv []string, now func() int64) (state, bootID string) {
	if !digits.MatchString(v.PID) || !digits.MatchString(v.PIDStart) {
		return procUnreadable, ""
	}
	witness := v.ExitWitness
	if witness == nil || witness.PID != v.PID || witness.PIDStart != v.PIDStart {
		witness = &holderExitWitness{PID: v.PID, PIDStart: v.PIDStart}
	}
	// A zombie still has a /proc stat entry. Its presence gives no lower
	// bound on the exit. Confirm the exact start tick and a live state.
	file := ""
	if witness.Baseline == "" {
		file = lastExitFile(argv)
	}
	from := now()
	out, _, code, err := node.Run(ctx, exitEvidenceCmd("process", "/proc/"+v.PID+"/stat", v.PIDStart, file))
	if err != nil || code != 0 {
		return procUnreadable, ""
	}
	bootID, evidence := splitExitEvidence(out)
	identity, extra, _ := strings.Cut(evidence, "\n")
	if identity == "absent" {
		return procGone, bootID
	}
	start, ok := strings.CutPrefix(identity, "start ")
	if !ok || !digits.MatchString(start) {
		return procUnreadable, ""
	}
	if start != v.PIDStart {
		return procGone, bootID
	}
	if witness.Boot != bootID {
		witness = &holderExitWitness{PID: v.PID, PIDStart: v.PIDStart, Boot: bootID}
	}
	witness.LiveFrom = from
	if witness.Baseline == "" {
		wall, baseline, _ := strings.Cut(extra, "\n")
		executableDigest := ""
		stampLine, fileState, _ := strings.Cut(baseline, "\n")
		if stamp, ok := strings.CutPrefix(stampLine, "sha256 "); ok {
			baseline = fileState
			if executableSHA256.MatchString(stamp) {
				executableDigest = stamp
			}
		}
		if stamp, err := strconv.ParseInt(wall, 10, 64); err == nil && stamp > 0 {
			if digest := exitRecordFingerprint(baseline); digest != "" {
				witness.FirstWall, witness.Baseline, witness.ExecutableSHA256 = stamp, digest, executableDigest
			}
		}
	}
	v.ExitWitness = witness
	return procRunning, bootID
}

// v3OpHolderLiveness refreshes the exit bracket using the holder's own
// process identity. It runs without the master and never restarts a holder.
func v3OpHolderLiveness(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, fmt.Errorf("v3_op_holder_liveness: no history")
	}
	volumes := strings.Fields(requireParam(act, actx, "volumes"))
	if len(volumes) == 0 {
		return nil, fmt.Errorf("v3_op_holder_liveness: volumes are required")
	}
	deadline, err := runnerDeadline("v3_op_holder_liveness", act.Params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, err
	}
	for _, name := range volumes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		v, err := loadVolume(actx, name)
		if err != nil {
			return nil, err
		}
		record := tr.HistoryRecord{Client: "runner", Verb: "holder_liveness", Volume: name}
		state := procUnreadable
		var argv []string
		if held(v) && json.Unmarshal([]byte(v.Extra["launch_argv"]), &argv) == nil && len(argv) > 0 {
			previous := v.ExitWitness
			var boot string
			state, boot = observeHolderExitIdentity(ctx, node, v, argv, actx.History.Now)
			if state == procRunning {
				if boot == "" || (previous != nil && previous.Boot != "" && previous.Boot != boot) {
					state = procUnreadable
				} else {
					saveVolume(actx, v)
					record.FromNs = v.ExitWitness.LiveFrom
				}
			}
		}
		record.Result = map[string]any{"state": state, "pid": v.PID, "pid_start": v.PIDStart}
		if err := actx.History.Observe(tr.HistoryObserve, record); err != nil {
			return nil, err
		}
	}
	return nil, ctx.Err()
}

func exitRecordFingerprint(raw string) string {
	if strings.TrimSpace(raw) == lastExitSnapshotMissing {
		return lastExitSnapshotMissing
	}
	record, ok := strings.CutPrefix(raw, "present\n")
	if !ok || strings.TrimSpace(record) == "" || len(record) > 65536 {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(record))))
}

func readIncarnationLastExit(ctx context.Context, node runner, v *opVolume, argv []string, status int, exitWall int64, goneBoot, holderSHA string, registry func() map[string]int) map[string]any {
	file := lastExitFile(argv)
	if file == "" {
		return lastExitUnconfirmed("unproven", "the holder's last-exit path is unknown")
	}
	out, _, code, err := node.Run(ctx, exitEvidenceCmd("sidecar", file))
	if err != nil || code != 0 {
		return lastExitUnconfirmed("unproven", "the last-exit file could not be read")
	}
	boot, evidence := splitExitEvidence(out)
	if boot == "" || boot != goneBoot {
		return lastExitUnconfirmed("unproven", "the last-exit lookup did not establish the exit observation's boot")
	}
	if w := v.ExitWitness; w != nil && w.Boot != boot {
		return lastExitUnconfirmed("unproven", "the holder was observed live on a different boot")
	}
	return incarnationLastExit(evidence, v, status, exitWall, boot, holderSHA, registry)
}

func lastExitUnconfirmed(state, detail string) map[string]any {
	return map[string]any{"reason_state": state, "reason_unknown": detail}
}

func incarnationLastExit(raw string, v *opVolume, status int, exitWall int64, boot, holderSHA string, registry func() map[string]int) map[string]any {
	digest := exitRecordFingerprint(raw)
	if digest == lastExitSnapshotMissing {
		return lastExitUnconfirmed("missing", "no last-exit record")
	}
	var record struct {
		Version   int       `json:"version"`
		Code      *int      `json:"code"`
		Reason    string    `json:"reason"`
		DecidedAt time.Time `json:"decided_at"`
		Facts     struct {
			PID      int    `json:"pid"`
			VolumeID string `json:"volume_id"`
		} `json:"facts"`
	}
	_, payload, _ := strings.Cut(raw, "\n")
	if digest == "" || json.Unmarshal([]byte(payload), &record) != nil {
		return lastExitUnconfirmed("contradictory", "malformed last-exit record")
	}
	if record.Version != 1 || record.Code == nil || *record.Code != status || record.Reason == "" ||
		record.Reason == "unregistered" || record.Facts.VolumeID != v.Name || record.Facts.PID <= 0 ||
		strconv.Itoa(record.Facts.PID) != v.PID || record.DecidedAt.IsZero() {
		return lastExitUnconfirmed("contradictory", "last-exit record disagrees with the exited holder")
	}
	witness := v.ExitWitness
	if witness == nil || boot == "" || witness.Boot != boot || witness.PID != v.PID || witness.PIDStart != v.PIDStart ||
		witness.FirstWall <= 0 || witness.Baseline == "" || exitWall <= 0 {
		return lastExitUnconfirmed("unproven", "no first live sample of the exited incarnation")
	}
	decided := record.DecidedAt.UnixNano()
	if digest == witness.Baseline || decided < witness.FirstWall || decided > exitWall {
		return lastExitUnconfirmed("contradictory", "last-exit record predates the incarnation sample or falls after wait")
	}
	if witness.ExecutableSHA256 == "" || witness.ExecutableSHA256 != holderSHA {
		return lastExitUnconfirmed("unproven", "the exited holder executable does not match the recorded build digest")
	}
	reasons := registry()
	if reasons == nil {
		return lastExitUnconfirmed("unproven", "the exited build's reason registry is unavailable")
	}
	if class, registered := reasons[record.Reason]; !registered || class != status {
		return lastExitUnconfirmed("contradictory", "the exited build's registry does not register this reason for the status")
	}
	return map[string]any{"reason": record.Reason, "reason_source": "last_exit_record", "reason_state": "proven",
		"last_exit": map[string]any{"code": status, "reason": record.Reason, "pid": record.Facts.PID,
			"pid_start": witness.PIDStart, "boot_id": boot, "executable_sha256": witness.ExecutableSHA256, "decided_at": record.DecidedAt}}
}

func readHolderExitRegistry(ctx context.Context, node runner, src, commit string) map[string]int {
	if src == "" || !sessionCommitID.MatchString(commit) {
		return nil
	}
	out, _, status, err := node.Run(ctx, "git -C "+shellQuote(src)+" show "+shellQuote(commit+":./cmd/blockvolume/last_exit.go"))
	if status != 0 || err != nil {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), "last_exit.go", out, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	for _, declaration := range file.Decls {
		if gen, ok := declaration.(*ast.GenDecl); ok && gen.Tok == token.VAR {
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				if len(value.Names) == 1 && value.Names[0].Name == "holderExitReasons" && len(value.Values) == 1 {
					return parseHolderExitRegistry(value.Values[0])
				}
			}
		}
	}
	return nil
}

func parseHolderExitRegistry(expr ast.Expr) map[string]int {
	literal, ok := expr.(*ast.CompositeLit)
	if !ok || len(literal.Elts) == 0 {
		return nil
	}
	reasons := make(map[string]int, len(literal.Elts))
	for _, entry := range literal.Elts {
		pair, ok := entry.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		key, keyOK := pair.Key.(*ast.BasicLit)
		value, valueOK := pair.Value.(*ast.BasicLit)
		if !keyOK || key.Kind != token.STRING || !valueOK || value.Kind != token.INT {
			return nil
		}
		reason, reasonErr := strconv.Unquote(key.Value)
		status, statusErr := strconv.Atoi(value.Value)
		if reasonErr != nil || statusErr != nil {
			return nil
		}
		reasons[reason] = status
	}
	return reasons
}
