package v3block

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
)

const lastExitSnapshotMissing = "missing"

// holderExitWitness belongs to one verified non-zombie PID and start
// time. LiveFrom is sampled before the most recent successful /proc read.
// FirstWall and Baseline identify the first observed state of its exit file.
type holderExitWitness struct {
	PID, PIDStart string
	LiveFrom      int64
	FirstWall     int64
	Baseline      string
}

func lastExitRecordPath(argv []string) string {
	root, vol := argvFlag(argv, "--durable-root"), argvFlag(argv, "--volume-id")
	if root == "" || vol == "" || vol == "." || vol == ".." || strings.ContainsAny(vol, "/\\") {
		return ""
	}
	d := sha256.Sum256([]byte(vol))
	return path.Join(root, ".last-exit-"+hex.EncodeToString(d[:16])+".json")
}

func exitFilePresentCmd(file string) string {
	return fmt.Sprintf(`if [ ! -r %[1]s ] || [ ! -x %[1]s ]; then exit 3; fi; if [ ! -e %[2]s ] && [ ! -L %[2]s ]; then echo missing; else printf 'present\n'; head -c 65537 -- %[2]s; fi`,
		shellQuote(path.Dir(file)), shellQuote(file))
}

func observeHolderExitIdentity(ctx context.Context, node runner, v *opVolume, argv []string, now func() int64) string {
	if !digits.MatchString(v.PID) || !digits.MatchString(v.PIDStart) {
		return procUnreadable
	}
	witness := v.ExitWitness
	if witness == nil || witness.PID != v.PID || witness.PIDStart != v.PIDStart {
		witness = &holderExitWitness{PID: v.PID, PIDStart: v.PIDStart}
	}
	// A zombie still has a /proc stat entry. Its presence gives no lower
	// bound on the exit. Confirm the exact start tick and a live state.
	command := fmt.Sprintf(`p=/proc/%s/stat; if [ ! -e "$p" ]; then echo absent; exit 0; fi; s=$(cat "$p") || exit 3; s=${s##*) }; set -- $s; [ -n "${20}" ] || exit 3; case "$1" in Z|X|x) echo absent; exit 0;; esac; printf 'start %%s\n' "${20}"`, v.PID)
	if file := lastExitRecordPath(argv); witness.Baseline == "" && file != "" {
		// The first sample adds a remote wall stamp and the existing
		// record's bytes. If this record raced the sample it becomes
		// the baseline and cannot later be mistaken for a fresh record.
		command += fmt.Sprintf(`; [ "${20}" = %s ] || exit 0; date +%%s%%N || exit 3; %s`, shellQuote(v.PIDStart), exitFilePresentCmd(file))
	}
	from := now()
	out, _, code, err := node.Run(ctx, command)
	if err != nil || code != 0 {
		return procUnreadable
	}
	identity, extra, _ := strings.Cut(out, "\n")
	if identity == "absent" {
		return procGone
	}
	start, ok := strings.CutPrefix(identity, "start ")
	if !ok || !digits.MatchString(start) {
		return procUnreadable
	}
	if start != v.PIDStart {
		return procGone
	}
	witness.LiveFrom = from
	if witness.Baseline == "" {
		wall, baseline, _ := strings.Cut(extra, "\n")
		if stamp, err := strconv.ParseInt(wall, 10, 64); err == nil && stamp > 0 {
			if digest := exitRecordFingerprint(baseline); digest != "" {
				witness.FirstWall, witness.Baseline = stamp, digest
			}
		}
	}
	v.ExitWitness = witness
	return procRunning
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

func readIncarnationLastExit(ctx context.Context, node runner, v *opVolume, argv []string, status int, exitWall int64) map[string]any {
	file := lastExitRecordPath(argv)
	if file == "" {
		return lastExitUnconfirmed("missing", "the holder has no last-exit file")
	}
	out, _, code, err := node.Run(ctx, exitFilePresentCmd(file))
	if err != nil || code != 0 {
		return lastExitUnconfirmed("unproven", "the last-exit file could not be read")
	}
	return incarnationLastExit(out, v, status, exitWall)
}

func lastExitUnconfirmed(state, detail string) map[string]any {
	return map[string]any{"reason_state": state, "reason_unknown": detail}
}

func incarnationLastExit(raw string, v *opVolume, status int, exitWall int64) map[string]any {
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
	if witness == nil || witness.PID != v.PID || witness.PIDStart != v.PIDStart ||
		witness.FirstWall <= 0 || witness.Baseline == "" || exitWall <= 0 {
		return lastExitUnconfirmed("unproven", "no first live sample of the exited incarnation")
	}
	decided := record.DecidedAt.UnixNano()
	if digest == witness.Baseline || decided < witness.FirstWall || decided > exitWall {
		return lastExitUnconfirmed("contradictory", "last-exit record predates the incarnation sample or falls after wait")
	}
	return map[string]any{"reason": record.Reason, "reason_source": "last_exit_record", "reason_state": "proven",
		"last_exit": map[string]any{"code": status, "reason": record.Reason, "pid": record.Facts.PID,
			"pid_start": witness.PIDStart, "decided_at": record.DecidedAt}}
}
