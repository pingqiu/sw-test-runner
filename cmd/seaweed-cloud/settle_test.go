package main

import (
	"encoding/json"
	"testing"
)

const settleRG = "/subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/rg-test"

type testEvent struct {
	op, status, opID, corr, resource, at string
}

func activityLog(t *testing.T, events ...testEvent) []byte {
	t.Helper()
	var out []map[string]any
	for _, e := range events {
		out = append(out, map[string]any{
			"category":       map[string]string{"value": "Administrative"},
			"operationName":  map[string]string{"value": e.op},
			"status":         map[string]string{"value": e.status},
			"operationId":    e.opID,
			"correlationId":  e.corr,
			"resourceId":     settleRG + e.resource,
			"eventTimestamp": e.at,
		})
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The VM's own write and delete, both terminal: every case below differs
// only in the network operation that follows them.
var vmLifecycle = []testEvent{
	{"Microsoft.Compute/virtualMachines/write", "Succeeded", "op-vm-w", "corr-a", "/providers/Microsoft.Compute/virtualMachines/node1", "2026-11-30T05:40:00Z"},
	{"Microsoft.Compute/virtualMachines/delete", "Succeeded", "op-vm-d", "corr-d", "/providers/Microsoft.Compute/virtualMachines/node1", "2026-11-30T05:57:50Z"},
}

const nsg = "/providers/Microsoft.Network/networkSecurityGroups/nsg"

// An asynchronous Azure operation logs Started and Accepted under the request's
// operation ID, and its completion under another operation ID with the same
// correlation ID (observed on a destroy: subnets/write, networkSecurityGroups/
// delete). The completion settles the Accepted request; a request without one,
// or a completion of another correlation or before the request, does not.
func TestSettleAsyncOperationCompletesUnderAnotherOperationID(t *testing.T) {
	const del = "Microsoft.Network/networkSecurityGroups/delete"
	for _, c := range []struct {
		name string
		tail []testEvent
		want string
	}{
		{"completion under another operation ID, same correlation", []testEvent{
			{del, "Started", "op-1", "corr-d", nsg, "2026-11-30T05:57:58.6Z"},
			{del, "Accepted", "op-1", "corr-d", nsg, "2026-11-30T05:57:58.9Z"},
			{del, "Succeeded", "op-2", "corr-d", nsg, "2026-11-30T05:58:00.8Z"},
		}, "SETTLED-CLEAN"},
		{"no completion: still pending", []testEvent{
			{del, "Started", "op-1", "corr-d", nsg, "2026-11-30T05:57:58.6Z"},
			{del, "Accepted", "op-1", "corr-d", nsg, "2026-11-30T05:57:58.9Z"},
		}, "UNKNOWN"},
		{"completion of another correlation", []testEvent{
			{del, "Accepted", "op-1", "corr-d", nsg, "2026-11-30T05:57:58.9Z"},
			{del, "Succeeded", "op-2", "corr-x", nsg, "2026-11-30T05:58:00.8Z"},
		}, "UNKNOWN"},
		{"completion before the request", []testEvent{
			{del, "Succeeded", "op-2", "corr-d", nsg, "2026-11-30T05:57:58.0Z"},
			{del, "Accepted", "op-1", "corr-d", nsg, "2026-11-30T05:57:58.9Z"},
		}, "UNKNOWN"},
		{"completion of another resource", []testEvent{
			{del, "Accepted", "op-1", "corr-d", nsg, "2026-11-30T05:57:58.9Z"},
			{del, "Succeeded", "op-2", "corr-d", nsg + "-other", "2026-11-30T05:58:00.8Z"},
		}, "UNKNOWN"},
		{"completion without a correlation ID", []testEvent{
			{del, "Accepted", "op-1", "", nsg, "2026-11-30T05:57:58.9Z"},
			{del, "Succeeded", "op-2", "", nsg, "2026-11-30T05:58:00.8Z"},
		}, "UNKNOWN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := [3][]byte{activityLog(t, append(append([]testEvent{}, vmLifecycle...), c.tail...)...), []byte("[]"), []byte("[]")}
			code, _, reason := classifySettlement(raw, "rg-test", "node1", "")
			if code != c.want {
				t.Fatalf("code %s (%s), want %s", code, reason, c.want)
			}
		})
	}
}

const osDisk = "/providers/Microsoft.Compute/disks/node1-os"

// A VM create writes its OS disk implicitly: the activity log shows that
// disk write Accepted with no completion of its own (observed on a
// destroyed run). A later successful delete of the same disk settles that
// write; a pending write with no later delete, a failed delete, or a delete
// before the write does not.
func TestSettlePendingWriteSupersededByLaterDelete(t *testing.T) {
	const w, d = "Microsoft.Compute/disks/write", "Microsoft.Compute/disks/delete"
	write := testEvent{w, "Accepted", "op-dw", "corr-vm", osDisk, "2026-11-30T05:56:34Z"}
	for _, c := range []struct {
		name string
		tail []testEvent
		want string
	}{
		{"later successful delete of the disk", []testEvent{write,
			{d, "Accepted", "op-dd", "corr-del", osDisk, "2026-11-30T05:57:41Z"},
			{d, "Succeeded", "op-dd2", "corr-del", osDisk, "2026-11-30T05:57:57Z"},
		}, "SETTLED-CLEAN"},
		{"no later delete", []testEvent{write}, "UNKNOWN"},
		{"the later delete failed", []testEvent{write,
			{d, "Failed", "op-dd", "corr-del", osDisk, "2026-11-30T05:57:57Z"},
		}, "UNKNOWN"},
		{"the delete came before the write", []testEvent{
			{d, "Succeeded", "op-dd", "corr-del", osDisk, "2026-11-30T05:56:00Z"}, write,
		}, "UNKNOWN"},
		{"another disk was deleted", []testEvent{write,
			{d, "Succeeded", "op-dd", "corr-del", osDisk + "-other", "2026-11-30T05:57:57Z"},
		}, "UNKNOWN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := [3][]byte{activityLog(t, append(append([]testEvent{}, vmLifecycle...), c.tail...)...), []byte("[]"), []byte("[]")}
			code, _, reason := classifySettlement(raw, "rg-test", "node1", "")
			if code != c.want {
				t.Fatalf("code %s (%s), want %s", code, reason, c.want)
			}
		})
	}
}
