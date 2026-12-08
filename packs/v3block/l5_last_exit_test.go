package v3block

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestHolderLastExitUsesTerminalRecordForTheRecordedProcess(t *testing.T) {
	for _, test := range []struct {
		name, record, want string
	}{
		{"current", `{"version":1,"code":75,"reason":"lease_expired","facts":{"volume_id":"v001","pid":4242}}`, "lease_expired"},
		{"stale pid", `{"version":1,"code":75,"reason":"lease_expired","facts":{"volume_id":"v001","pid":4241}}`, ""},
		{"other volume", `{"version":1,"code":75,"reason":"lease_expired","facts":{"volume_id":"v002","pid":4242}}`, ""},
		{"different status", `{"version":1,"code":78,"reason":"superseded","facts":{"volume_id":"v001","pid":4242}}`, ""},
		{"unsupported schema", `{"version":2,"code":75,"reason":"lease_expired","facts":{"volume_id":"v001","pid":4242}}`, ""},
		{"missing record", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			log := "ordinary stderr\n"
			if test.record != "" {
				log += fmt.Sprintf("blockvolume: exiting status=75 reason=ignored record=%s\n", test.record)
			}
			if got := holderLastExitReason(log, "v001", "4242", 75); got != test.want {
				t.Fatalf("reason = %q, want %q", got, test.want)
			}
		})
	}
}

type lastExitLogNode struct {
	command string
}

func (n *lastExitLogNode) Run(_ context.Context, command string) (string, string, int, error) {
	n.command = command
	return `blockvolume: exiting status=75 reason=lease_expired record={"version":1,"code":75,"reason":"lease_expired","facts":{"volume_id":"v001","pid":4242}}`, "", 0, nil
}

func TestHolderLastExitReadsOnlyItsLaunchLog(t *testing.T) {
	node := &lastExitLogNode{}
	got := readHolderLastExit(t.Context(), node, "/run dir/holder.4242.exit", "v001", "4242", 75)
	if got != "lease_expired" || !strings.Contains(node.command, "tail -c") ||
		!strings.Contains(node.command, "'/run dir/holder.4242'") || strings.Contains(node.command, ".exit") {
		t.Fatalf("reason=%q command=%q", got, node.command)
	}
}

func (n *lastExitLogNode) RunRoot(ctx context.Context, command string) (string, string, int, error) {
	return n.Run(ctx, command)
}
