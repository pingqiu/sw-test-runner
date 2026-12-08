package v3block

// The holder's last-exit record, read by the unit when it relaunches a
// holder that exited by itself (supervise): the product writes it at its
// exit decision (cmd/blockvolume/last_exit.go) to
// <durable root>/.last-exit-<hex(sha256(volume id)[:16])>.json. The
// unit_restart record carries the reason only when the record names the
// exited process (its facts.pid is the pid that exited) and its code is the
// exit status the launch wrapper wrote, with a reason the product
// registered (it writes "unregistered" otherwise): then reason,
// reason_source last_exit_record and last_exit (code, reason, pid,
// decided_at). Anything else leaves no reason and says why
// (reason_unknown): nothing infers a reason. The product's final stderr
// line carries the same JSON, but a log is never read to decide. The file
// is not synced by the product: a missing one after a crash is no record,
// not a reason.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
)

// lastExitFile is the record's path for the holder launched with argv
// (--durable-root, --volume-id), or "" when the product writes none there.
func lastExitFile(argv []string) string {
	root, vol := argvFlag(argv, "--durable-root"), argvFlag(argv, "--volume-id")
	if root == "" || vol == "" || vol == "." || vol == ".." || strings.ContainsAny(vol, "/\\") {
		return ""
	}
	d := sha256.Sum256([]byte(vol))
	return path.Join(root, ".last-exit-"+hex.EncodeToString(d[:16])+".json")
}

// lastExitCmd prints the record file (at most 64 KiB) or "none". It reads only.
func lastExitCmd(file string) string {
	return fmt.Sprintf(`if [ -f %[1]s ]; then head -c 65536 %[1]s; else echo none; fi`, shellQuote(file))
}

type lastExitRecord struct {
	Version   int    `json:"version"`
	Code      *int   `json:"code"`
	Reason    string `json:"reason"`
	DecidedAt string `json:"decided_at"`
	Facts     struct {
		PID int `json:"pid"`
	} `json:"facts"`
}

// parseLastExit reads lastExitCmd's output for the holder pid that exited
// with status: the unit_restart fields (see the file comment).
func parseLastExit(out, pid string, status int) map[string]any {
	want, err := strconv.Atoi(pid)
	if err != nil {
		return map[string]any{"reason_unknown": fmt.Sprintf("the exited pid %q is not a number", pid)}
	}
	no := func(why string) map[string]any { return map[string]any{"reason_unknown": "last-exit record: " + why} }
	text := strings.TrimSpace(out)
	if text == "" || text == "none" {
		return no("none")
	}
	var r lastExitRecord
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		return no("does not parse")
	}
	switch {
	case r.Version != 1:
		return no(fmt.Sprintf("version %d", r.Version))
	case r.Facts.PID != want:
		return no(fmt.Sprintf("names pid %d, not the exited %d (an earlier exit's)", r.Facts.PID, want))
	case r.Code == nil:
		return no("no code")
	case *r.Code != status:
		return no(fmt.Sprintf("code %d, not the exit status %d", *r.Code, status))
	case r.Reason == "" || r.Reason == "unregistered":
		return no(fmt.Sprintf("reason %q is not a registered reason", r.Reason))
	}
	return map[string]any{"reason": r.Reason, "reason_source": "last_exit_record",
		"last_exit": map[string]any{"code": *r.Code, "reason": r.Reason, "pid": r.Facts.PID, "decided_at": r.DecidedAt}}
}
