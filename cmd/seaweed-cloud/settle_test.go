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

// A VM create writes its OS disk implicitly: the activity log shows that disk
// write Started and Accepted with no completion of its own, while the VM
// write of the same correlation completes (observed on a destroyed run). The
// VM's success shows its OS disk was written, and a later successful delete
// of that disk settles the pending write. A disk write whose correlation has
// no succeeded VM write, any other kind of pending write, a failed or earlier
// delete, or a delete of another disk does not.
func TestSettleImplicitOSDiskWriteOfASucceededVMCreate(t *testing.T) {
	const w, d = "Microsoft.Compute/disks/write", "Microsoft.Compute/disks/delete"
	const vmRes = "/providers/Microsoft.Compute/virtualMachines/node1"
	vmCreate := []testEvent{
		{"Microsoft.Compute/virtualMachines/write", "Accepted", "op-vw", "corr-create", vmRes, "2026-11-30T05:56:33Z"},
		{"Microsoft.Compute/virtualMachines/write", "Succeeded", "op-vw2", "corr-create", vmRes, "2026-11-30T05:56:47Z"},
	}
	diskWrite := testEvent{w, "Accepted", "op-dw", "corr-create", osDisk, "2026-11-30T05:56:34Z"}
	diskDelete := []testEvent{
		{d, "Accepted", "op-dd", "corr-del", osDisk, "2026-11-30T05:57:41Z"},
		{d, "Succeeded", "op-dd2", "corr-del", osDisk, "2026-11-30T05:57:57Z"},
	}
	join := func(parts ...[]testEvent) []testEvent {
		var out []testEvent
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	nic := "/providers/Microsoft.Network/networkInterfaces/nic"
	for _, c := range []struct {
		name string
		tail []testEvent
		want string
	}{
		{"VM create succeeded, the disk deleted later", join(vmCreate, []testEvent{diskWrite}, diskDelete), "SETTLED-CLEAN"},
		{"no later delete", join(vmCreate, []testEvent{diskWrite}), "UNKNOWN"},
		{"the later delete failed", join(vmCreate, []testEvent{diskWrite, {d, "Failed", "op-dd", "corr-del", osDisk, "2026-11-30T05:57:57Z"}}), "UNKNOWN"},
		{"the delete came before the write", join(vmCreate, []testEvent{{d, "Succeeded", "op-dd", "corr-del", osDisk, "2026-11-30T05:56:00Z"}, diskWrite}), "UNKNOWN"},
		{"another disk was deleted", join(vmCreate, []testEvent{diskWrite, {d, "Succeeded", "op-dd", "corr-del", osDisk + "-other", "2026-11-30T05:57:57Z"}}), "UNKNOWN"},
		{"no succeeded VM write in the disk write's correlation", join([]testEvent{diskWrite}, diskDelete), "UNKNOWN"},
		{"the succeeded VM write is another VM's", join([]testEvent{
			{"Microsoft.Compute/virtualMachines/write", "Succeeded", "op-vw2", "corr-create", "/providers/Microsoft.Compute/virtualMachines/node2", "2026-11-30T05:56:47Z"},
		}, []testEvent{diskWrite}, diskDelete), "UNKNOWN"},
		{"a data disk, not the VM's OS disk", join(vmCreate, []testEvent{
			{w, "Accepted", "op-dw", "corr-create", "/providers/Microsoft.Compute/disks/node1-data", "2026-11-30T05:56:34Z"},
			{d, "Succeeded", "op-dd2", "corr-del", "/providers/Microsoft.Compute/disks/node1-data", "2026-11-30T05:57:57Z"},
		}), "UNKNOWN"},
		{"the VM write succeeded before the disk write's last pending event", join([]testEvent{
			{w, "Started", "op-dw", "corr-create", osDisk, "2026-11-30T05:56:30Z"},
			{"Microsoft.Compute/virtualMachines/write", "Succeeded", "op-vw2", "corr-create", vmRes, "2026-11-30T05:56:31Z"},
			{w, "Accepted", "op-dw", "corr-create", osDisk, "2026-11-30T05:56:32Z"},
		}, diskDelete), "UNKNOWN"},
		{"the disk delete came before the VM write succeeded", join([]testEvent{
			diskWrite,
			{d, "Succeeded", "op-dd2", "corr-del", osDisk, "2026-11-30T05:56:40Z"},
			{"Microsoft.Compute/virtualMachines/write", "Succeeded", "op-vw2", "corr-create", vmRes, "2026-11-30T05:56:47Z"},
		}), "UNKNOWN"},
		{"a pending write of another kind, deleted later", []testEvent{
			{"Microsoft.Network/networkInterfaces/write", "Accepted", "op-nw", "corr-create", nic, "2026-11-30T05:56:30Z"},
			{"Microsoft.Network/networkInterfaces/delete", "Succeeded", "op-nd", "corr-del", nic, "2026-11-30T05:57:54Z"},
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

// A correlation ID names an umbrella action, not one operation: one
// correlation can hold several requests of the same operation on the same
// resource (observed: two subnet writes of one create). Each request needs a
// completion of its own; requests and completions must alternate in time
// (each completion after its request, before the next request), otherwise
// the pairing is ambiguous and the result is UNKNOWN.
func TestSettleEachRequestNeedsItsOwnCompletion(t *testing.T) {
	const op = "Microsoft.Network/virtualNetworks/subnets/write"
	const subnet = "/providers/Microsoft.Network/virtualNetworks/vnet/subnets/nodes"
	ev := func(status, id, at string) testEvent { return testEvent{op, status, id, "corr-c", subnet, at} }
	r1 := []testEvent{ev("Started", "op-1", "2026-11-30T05:56:18.507Z"), ev("Accepted", "op-1", "2026-11-30T05:56:18.616Z")}
	c1 := ev("Succeeded", "op-2", "2026-11-30T05:56:19.710Z")
	r2 := []testEvent{ev("Started", "op-3", "2026-11-30T05:56:24.487Z"), ev("Accepted", "op-3", "2026-11-30T05:56:24.612Z")}
	c2 := ev("Succeeded", "op-4", "2026-11-30T05:56:25.547Z")
	both := append(append(append(append([]testEvent{}, r1...), c1), r2...), c2)
	shuffled := []testEvent{c2, r2[1], c1, r1[0], r2[0], r1[1]}
	for _, c := range []struct {
		name   string
		events []testEvent
		want   string
	}{
		{"two requests, each completed", both, "SETTLED-CLEAN"},
		{"the same, events shuffled", shuffled, "SETTLED-CLEAN"},
		{"the first completion missing", append(append(append([]testEvent{}, r1...), r2...), c2), "UNKNOWN"},
		{"overlapping requests", []testEvent{
			ev("Accepted", "op-1", "2026-11-30T05:56:18.6Z"), ev("Accepted", "op-3", "2026-11-30T05:56:18.7Z"),
			ev("Succeeded", "op-2", "2026-11-30T05:56:19.7Z"), ev("Succeeded", "op-4", "2026-11-30T05:56:19.8Z"),
		}, "UNKNOWN"},
		{"one completion before both requests end", []testEvent{
			ev("Accepted", "op-1", "2026-11-30T05:56:18.6Z"), ev("Succeeded", "op-2", "2026-11-30T05:56:19.7Z"),
			ev("Accepted", "op-3", "2026-11-30T05:56:24.6Z"),
		}, "UNKNOWN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := [3][]byte{activityLog(t, append(append([]testEvent{}, vmLifecycle...), c.events...)...), []byte("[]"), []byte("[]")}
			code, _, reason := classifySettlement(raw, "rg-test", "node1", "")
			if code != c.want {
				t.Fatalf("code %s (%s), want %s", code, reason, c.want)
			}
		})
	}
}
