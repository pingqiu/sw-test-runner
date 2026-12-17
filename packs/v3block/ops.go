package v3block

// Typed operations (runner spec S1): one action per operator operation, on
// ONE volume. Each calls the operator surface (sw-block; where the CLI has no
// command, the master call it makes, through v3ctl), maps the answer to ok /
// refused / unknown (outcome.go), and RECORDS invoke and complete in the run's
// history. An action decides nothing about the product: it returns an error
// only when it cannot record (no history, bad parameters). A refused or
// unknown operation is a history fact; the checkers judge it after the run.
//
// The `op` of each record is the Module.Action id of the model-to-code trace
// that commits the operation (opIDs); the scenario loops for many volumes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

// opIDs: verb -> the Module.Action recorded as op.
var opIDs = map[string]string{
	"create":          "VolumeCreate.MarkReady",
	"attach":          "HolderInterface.Start",
	"write":           "HolderInterface.Write",
	"fill":            "HolderInterface.Write", // V0's bulk write: one block per chunk in one guest call (actions.json v3_op_fill)
	"read":            "Guest.Read",            // a read changes no state; no model has an action for it
	"flush":           "Guest.Flush",           // the guest's fsync of the device; no model has an action for it yet
	"snapshot":        "SnapshotRemoval.Commit",
	"snapshot_delete": "SnapshotRemoval.DeleteSnap",
	"restore":         "RestoreTarget.CreateHead",
	"release":         "RestoreTarget.OpRelease",
	"stop":            "HolderInterface.StopCommit",
	"move":            "MoveAdmission.IssueClean",
	"delete":          "MoveAdmission.DelMark",
	"cut":             "HolderInterface.Commit", // a holder's cut (.github/model-code-trace.tsv: core/storage/chunk_layer.go)
	// a retention pass deletes each expired snapshot by the automatic snapshot delete (Head.RetireSnapshot,
	// .github/model-code-trace.tsv: core/frontend/chunkstore/layout/snapshots.go)
	"retain": "SnapshotRemoval.DeleteSnap",
	// the volume's retention policy (its RETENTION entry); no model has an action for it
	"retain_policy": "Retention.SetPolicy",
}

// opEnv is the configuration every operation shares, from params or vars.
type opEnv struct {
	bin, master, filer, chunkPath, root, client string
	// The run's ownership (m0-own.sh): its script, work directory and token.
	ownScript, work, owner string
	// tlsDir holds the run's certificates for blockmaster's mutual TLS (the
	// runner's client pair and the CA); "" for a plaintext master.
	tlsDir string
	// expect is the step's declared outcome ("refused"), recorded in its
	// invocation so the checkers know which refusal the scenario expected.
	// Per step, never per verb: any other refusal still fails the run.
	expect   string
	lockDirs bool
	// expectRow is the generated operation's rule row (expect_row),
	// recorded in its invocation as it is.
	expectRow string
	// The action's runner deadline (actions.json) and the guest's NVMe
	// connect options.
	deadline time.Duration
	connect  guestConnect
	// node is the bounded node, for the abandoned-child watcher.
	node runner
	// connectMismatch is set when a connect's effective values differ from
	// the declared ones: the operation then fails the run.
	connectMismatch *string
	// lastReadback is the latest connect read-back of this operation.
	lastReadback *map[string]any
}

func (e opEnv) cli() string   { return e.bin + "/sw-block" }
func (e opEnv) v3ctl() string { return e.bin + "/v3ctl" }

// cliEnv is the shell prefix that gives sw-block and v3ctl the runner's
// client certificate for blockmaster's mutual TLS (SW_BLOCK_TLS_CERT, _KEY,
// _CA: cmd/sw-block/failover.go:28, docs/operator-guide.md:222-223
// at the pin; v3ctl dials as the CLI does), from tls_dir's runner.crt,
// runner.key and ca.crt; "" when tls_dir is unset (a plaintext master).
func (e opEnv) cliEnv() string {
	if e.tlsDir == "" {
		return ""
	}
	return "env " + strings.Join(quoteAll([]string{"SW_BLOCK_TLS_CERT=" + e.tlsDir + "/runner.crt", "SW_BLOCK_TLS_KEY=" + e.tlsDir + "/runner.key", "SW_BLOCK_TLS_CA=" + e.tlsDir + "/ca.crt"}), " ") + " "
}

// opVolume is the runner's own state of one volume between operations: where
// it may be served and by which process. It is not a judgment of anything.
type opVolume struct {
	Name        string             `json:"name"`
	NQN         string             `json:"nqn"`
	LayoutID    string             `json:"layout_id,omitempty"`
	Hosts       []vsHost           `json:"hosts"`
	Cur         int                `json:"cur"`
	PID         string             `json:"pid,omitempty"`
	PIDStart    string             `json:"pid_start,omitempty"` // with PID, the holder's identity
	ExitWitness *holderExitWitness `json:"exit_witness,omitempty"`
	Epoch       uint64             `json:"epoch,omitempty"`
	Written     map[string]bool    `json:"written,omitempty"` // lbas a write was attempted on
	Extra       map[string]string  `json:"extra,omitempty"`
}

// vsHost is one simulated host of a volume: its server id and endpoints.
type vsHost struct {
	Server string `json:"server"`
	Data   string `json:"data"`
	Ctrl   string `json:"ctrl"`
	Status string `json:"status"`
	NVMe   string `json:"nvme"`
	// Netns, when set, is the network namespace this host lives in (T8's
	// host 0): its holder and the runner's reads of its status endpoint run
	// inside it (hostNode); data, ctrl and NVMe are on the namespace's
	// address, status on its loopback. The guest stays in the root
	// namespace and dials the NVMe address through the veth.
	Netns string `json:"netns,omitempty"`
	// Master, when set, is the master address this host's holder dials
	// instead of config.master: for T8's host 0, the run's TCP relay on the
	// veth's root end (blockmaster stays on the root's loopback).
	Master string `json:"master,omitempty"`
	// Peer, when set, is the address the master sees this host's calls come
	// from when it is not its data address: through the relay, 127.0.0.1.
	// The cluster spec registers it as the node's addr beside data_addr
	// and ctrl_addr, so the holder-host identity check
	// (INV-AUTH-HOLDER-IDENTITY-001: core/host/master/server_host_identity.go,
	// the registry's data, ctrl and plain addresses) admits host 0's calls;
	// that check is therefore not exercised in such a run.
	Peer string `json:"peer,omitempty"`
	// Node, when set, is the scenario node this host is (v3_op_spec
	// slot_nodes): the actions on the volume while this host holds it (or,
	// for an attach, will hold it) run on that node, and its data and ctrl
	// endpoints are on that node's address (slot_addrs). Empty: the action's own node.
	Node string `json:"node,omitempty"`
}

// hostNode is the node host h is on (its slot's node with slot_nodes,
// else node), inside h's network namespace when h lives in one: the
// commands that address h's own endpoints (its status and NVMe listeners,
// its listener table, its launch) run on h's host and must not cross the
// namespace's link.
func hostNode(actx *tr.ActionContext, node runner, h vsHost) runner {
	return inHostNetns(slotRunner(actx, node, h), h)
}

// inHostNetns is node inside h's namespace, if h has one: node is already
// h's node.
func inHostNetns(node runner, h vsHost) runner {
	n, err := declared.InNetns(node, h.Netns)
	if err != nil {
		return node // a name v3_op_spec refused; never reached
	}
	return n
}

// slotRunner is the node host h is on: its slot's node (vsHost.Node, a
// two-node spec), else node. A slot node the scenario cannot give answers
// every command with that error, so a read never falls back to another
// host's processes.
func slotRunner(actx *tr.ActionContext, node runner, h vsHost) runner {
	if h.Node == "" {
		return node
	}
	n, err := opNode(actx, h.Node)
	if err != nil {
		return refusingRunner{fmt.Errorf("slot node %q: %w", h.Node, err)}
	}
	return n
}

// refusingRunner answers every command with err.
type refusingRunner struct{ err error }

func (r refusingRunner) Run(context.Context, string) (string, string, int, error) {
	return "", "", 0, r.err
}

func (r refusingRunner) RunRoot(context.Context, string) (string, string, int, error) {
	return "", "", 0, r.err
}

// cutSpecVar is set by v3_op_spec when it placed host 0 in a namespace:
// the run has the T8 topology, and every holder has a host label.
const cutSpecVar = "v3op_cut_netns"

// hostLabel is the ONE name of the host a volume's current holder runs on,
// in a run with the T8 topology (checks.json net_cut): "host0" for a holder
// in the namespace, "host1" for one in the root namespace; "" in a run
// without the topology. Writes, reads, snapshots, cuts and observations
// record it (args.host, result.host): it names the HOLDER's host, never the
// guest's (the guest stays in the root namespace).
func hostLabel(actx *tr.ActionContext, v *opVolume) string {
	if v.Cur < 0 || v.Cur >= len(v.Hosts) {
		return ""
	}
	return hostLabelOf(actx, v.Hosts[v.Cur])
}

// hostLabelOf is the name of the host h lives on, as hostLabel names the
// current holder's: "host0" in the namespace, "host1" in the root
// namespace, "" in a run without the T8 topology.
func hostLabelOf(actx *tr.ActionContext, h vsHost) string {
	if h.Netns != "" {
		return "host0"
	}
	if actx != nil && actx.Vars[cutSpecVar] != "" {
		return "host1"
	}
	return ""
}

func volVar(name string) string { return "v3op_vol_" + name }

// writtenVar holds a volume's written lbas apart from the rest of its
// state: a guest write records the lbas it attempts, the unit's relaunch of
// the holder records its new identity, and in one parallel phase (the
// master restart at scale: writes beside the restart whose supervision
// relaunches fenced holders) each step's copy of the run's vars must carry
// only its own fact, so the two settle (the engine fails a phase on a var
// two steps set to different values).
func writtenVar(name string) string { return "v3op_written_" + name }

func loadVolume(actx *tr.ActionContext, name string) (*opVolume, error) {
	raw := actx.Vars[volVar(name)]
	if raw == "" {
		return nil, fmt.Errorf("volume %q is not in the spec (run v3_op_spec first)", name)
	}
	var v opVolume
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, fmt.Errorf("volume %q state: %w", name, err)
	}
	if w := actx.Vars[writtenVar(name)]; w != "" {
		var lbas []string
		if err := json.Unmarshal([]byte(w), &lbas); err != nil {
			return nil, fmt.Errorf("volume %q written lbas: %w", name, err)
		}
		if v.Written == nil {
			v.Written = map[string]bool{}
		}
		for _, l := range lbas {
			v.Written[l] = true
		}
	}
	return &v, nil
}

func saveVolume(actx *tr.ActionContext, v *opVolume) {
	rest := *v
	rest.Written = nil
	b, _ := json.Marshal(rest)
	actx.Vars[volVar(v.Name)] = string(b)
	if len(v.Written) == 0 && actx.Vars[writtenVar(v.Name)] == "" {
		return
	}
	lbas := make([]string, 0, len(v.Written))
	for l := range v.Written {
		lbas = append(lbas, l)
	}
	sort.Strings(lbas)
	w, _ := json.Marshal(lbas)
	actx.Vars[writtenVar(v.Name)] = string(w)
}

var varRef = regexp.MustCompile(`\{\{\s*(\w+)\s*\}\}`)

// opParam is a param, else a var; a var's value may name other vars
// ({{ work }}/bin in the scenario's env), which the engine leaves as they are
// in vars, so they are expanded here (bounded; an unknown name stays).
func opParam(act tr.Action, actx *tr.ActionContext, k string) string {
	v := requireParam(act, actx, k)
	for i := 0; i < 4 && strings.Contains(v, "{{"); i++ {
		v = varRef.ReplaceAllStringFunc(v, func(m string) string {
			if x, ok := actx.Vars[varRef.FindStringSubmatch(m)[1]]; ok {
				return x
			}
			return m
		})
	}
	return v
}

// opBegin reads the shared configuration and the volume, and refuses to run
// without a history to record into.
func opBegin(actx *tr.ActionContext, act tr.Action, name string) (runner, opEnv, *opVolume, error) {
	node, e, err := opConfig(actx, act, name)
	if err != nil {
		return nil, opEnv{}, nil, err
	}
	vol := requireParam(act, actx, "volume")
	if vol == "" {
		return nil, opEnv{}, nil, fmt.Errorf("%s: volume is required", name)
	}
	v, err := loadVolume(actx, vol)
	if err != nil {
		return nil, opEnv{}, nil, fmt.Errorf("%s: %w", name, err)
	}
	return node, e, v, nil
}

// opConfig is opBegin without a volume: the node and the shared configuration,
// for the operations on a process rather than a volume (faults.go).
func opConfig(actx *tr.ActionContext, act tr.Action, name string) (runner, opEnv, error) {
	if actx.History == nil {
		return nil, opEnv{}, fmt.Errorf("%s: no history (typed operations run only with a run bundle)", name)
	}
	inner, err := opNode(actx, act.Node)
	if err != nil {
		return nil, opEnv{}, fmt.Errorf("%s: %w", name, err)
	}
	deadline, err := runnerDeadline(name, act.Params)
	if err != nil {
		return nil, opEnv{}, err
	}
	conn, err := selectConnect(opParam(act, actx, guest.Connect.SelectVar))
	if err != nil {
		return nil, opEnv{}, fmt.Errorf("%s: %w", name, err)
	}
	node := boundedNode{inner: inner, bound: deadline}
	e := opEnv{bin: opParam(act, actx, "bin_dir"), master: opParam(act, actx, "master"), filer: opParam(act, actx, "filer"),
		chunkPath: opParam(act, actx, "chunk_path"), root: opParam(act, actx, "root"), client: opParam(act, actx, "client"),
		lockDirs: opParam(act, actx, "lock_dirs_test_only") == "true", expect: optionalParam(act, "expect"),
		expectRow: optionalParam(act, declared.ExpectRowParam),
		ownScript: opParam(act, actx, "own_script"), work: opParam(act, actx, "work"), owner: opParam(act, actx, "owner"),
		tlsDir: opParam(act, actx, "tls_dir")}
	if e.expect != "" && e.expect != tr.OutcomeRefused {
		return nil, opEnv{}, fmt.Errorf("%s: expect %q; a step may declare only %q", name, e.expect, tr.OutcomeRefused)
	}
	for _, f := range []string{e.bin, e.master, e.filer, e.chunkPath, e.root, e.client} {
		if strings.Contains(f, "{{") {
			return nil, opEnv{}, fmt.Errorf("%s: unresolved configuration %q", name, f)
		}
	}
	if e.client == "" {
		e.client = "c1"
	}
	if e.bin == "" || e.master == "" || e.filer == "" || e.chunkPath == "" || e.root == "" {
		return nil, opEnv{}, fmt.Errorf("%s: bin_dir, master, filer, chunk_path and root are required (params or vars)", name)
	}
	e.deadline, e.connect, e.node = deadline, conn, node
	return node, e, nil
}

// recordBounded runs one operation between its invoke and complete
// records, under the action's runner deadline (e.deadline): do gets a
// context that ends at it. An operation that has not answered ok by then is
// completed unknown, "timeout after <n>s", its last detail kept as
// detail_at_deadline; any process abandoned on the way is in its result.
// The runner never waits past the deadline on the product: every command
// goes through the bounded node, and every wait loop ends with the context.
func recordBounded(ctx context.Context, actx *tr.ActionContext, e opEnv, verb, vol string, args map[string]any, do func(context.Context) (string, map[string]any)) (map[string]string, error) {
	if e.expect != "" {
		if args == nil {
			args = map[string]any{}
		}
		args["expect"] = e.expect
	}
	if e.expectRow != "" {
		if args == nil {
			args = map[string]any{}
		}
		args[declared.ExpectRowParam] = e.expectRow
	}
	if err := declared.Check(ctx, e.node, actx.History, false); err != nil {
		return nil, err
	}
	seq, err := actx.History.InvokeCtx(ctx, tr.HistoryRecord{Client: e.client, Actor: actx.Actor, Op: opIDs[verb], Verb: verb, Volume: vol, Args: args})
	if err != nil {
		return nil, err
	}
	octx, cancel := context.WithTimeout(declared.WithOp(ctx, declared.OpRef{History: actx.History, Seq: seq, Volume: vol, Node: e.node}), e.deadline)
	outcome, result := do(octx)
	timedOut := octx.Err() == context.DeadlineExceeded && ctx.Err() == nil
	cancel()
	if timedOut && outcome != tr.OutcomeOK {
		if result == nil {
			result = map[string]any{}
		}
		if d, ok := result["detail"]; ok {
			result["detail_at_deadline"] = d
		}
		result["detail"] = fmt.Sprintf("timeout after %ds", int(e.deadline/time.Second))
		outcome = tr.OutcomeUnknown
	}
	if err := actx.History.Complete(seq, outcome, result); err != nil {
		return nil, err
	}
	actx.Log("  v3_op_%s(%s): %s", verb, vol, outcome)
	return map[string]string{"value": outcome}, nil
}

// pause waits d, or less when ctx ends; false when ctx has ended.
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return ctx.Err() == nil
	}
}

func fail(detail string) (string, map[string]any) {
	return tr.OutcomeUnknown, map[string]any{"detail": detail}
}

func fromChunk(op opPath, stdout string, code int, result map[string]any) (string, map[string]any) {
	r, d := chunkOutcome(op, stdout, code)
	if result == nil {
		result = map[string]any{}
	}
	if d != "" {
		result["detail"] = d
	}
	return r, result
}

// v3HistoryEnd closes the run's history now, writing its end record, so a
// later phase of the same run (the checkers) judges a history that says it is
// whole. Every record after it is refused; the CLI's own close at the end of
// the run is then a no-op.
func v3HistoryEnd(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_history_end: no history (typed operations run only with a run bundle)")
	}
	// The run's end: every abandoned child still watched is recorded, gone
	// or alive.
	var node declared.Runner
	if n, err := opNode(actx, act.Node); err == nil {
		node = n
	}
	if err := declared.Check(ctx, node, actx.History, true); err != nil {
		return nil, fmt.Errorf("v3_history_end: %w", err)
	}
	// The run's answer counts per verb (attempts, and each error code's
	// answers: a snapshot's head_conflicts per snapshot attempted).
	counts, line := snapshotConflicts(declared.Counts(actx.History))
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "answer_counts", Result: counts}); err != nil {
		return nil, fmt.Errorf("v3_history_end: %w", err)
	}
	actx.Log("%s", line)
	if actx.Bundle != nil && actx.Bundle.Dir != "" {
		b, _ := json.MarshalIndent(counts, "", "  ")
		if err := os.WriteFile(filepath.Join(actx.Bundle.Dir, "answer-counts.json"), append(b, byte(10)), 0o644); err != nil {
			return nil, fmt.Errorf("v3_history_end: answer-counts.json: %w", err)
		}
	}
	open := actx.History.Open()
	if err := actx.History.Close(); err != nil {
		return nil, fmt.Errorf("v3_history_end: %w", err)
	}
	actx.Log("  v3_history_end: %s closed, %d invocations open", actx.History.Path(), open)
	return map[string]string{"value": strconv.Itoa(open)}, nil
}

// v3OpSpec writes the cluster spec for the named volumes: each gets two hosts
// (a-<v> first, b-<v> a move target) and a placement on its first host, with
// no size, so the volume is created later by a timed CreateVolume call (or a
// restore). Params: volumes (space separated), spec_path, base_port (20000),
// nqn_prefix; slot_nodes and slot_addrs (two each: slot a, slot b) put the
// two hosts on two scenario nodes (placeOnNodes). It records nothing: it is
// the run's setup.
func v3OpSpec(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_op_spec: %w", err)
	}
	names := strings.Fields(requireParam(act, actx, "volumes"))
	path := requireParam(act, actx, "spec_path")
	if len(names) == 0 || path == "" {
		return nil, errors.New("v3_op_spec: volumes and spec_path are required")
	}
	base := actions.ParseInt(optionalParam(act, "base_port"), 20000)
	nqn := optionalParam(act, "nqn_prefix")
	if nqn == "" {
		nqn = "nqn.2026-11.io.seaweedfs:op-"
	}
	vs, err := specVolumes(names, base, nqn)
	if err != nil {
		return nil, fmt.Errorf("v3_op_spec: %w", err)
	}
	slotNodes, slotAddrs := strings.Fields(optionalParam(act, "slot_nodes")), strings.Fields(optionalParam(act, "slot_addrs"))
	if (len(slotNodes) > 0 || len(slotAddrs) > 0) && optionalParam(act, "cut_volumes") != "" {
		return nil, errors.New("v3_op_spec: slot_nodes and cut_volumes do not combine (a slot on another node is not a namespace of this one)")
	}
	known := map[string]bool{}
	for n := range actx.Nodes {
		known[n] = true
	}
	if err := placeOnNodes(vs, slotNodes, slotAddrs, known); err != nil {
		return nil, fmt.Errorf("v3_op_spec: %w", err)
	}
	if err := placeInNetns(vs, strings.Fields(optionalParam(act, "cut_volumes")), optionalParam(act, "cut_netns"), optionalParam(act, "cut_addr"), optionalParam(act, "cut_master")); err != nil {
		return nil, fmt.Errorf("v3_op_spec: %w", err)
	}
	if err := groupMaster(vs, strings.Fields(optionalParam(act, "cut_volumes")), strings.Fields(optionalParam(act, "cut_volumes_b")), optionalParam(act, "cut_master_b")); err != nil {
		return nil, fmt.Errorf("v3_op_spec: %w", err)
	}
	if off, err := cutRelayOff(optionalParam(act, "cut_relay")); err != nil {
		return nil, fmt.Errorf("v3_op_spec: %w", err)
	} else if off && optionalParam(act, "cut_volumes") != "" {
		registerByPeer(vs, optionalParam(act, "cut_master"))
	}
	if optionalParam(act, "cut_volumes") != "" {
		actx.Vars[cutSpecVar] = optionalParam(act, "cut_netns")
	}
	for _, v := range vs {
		saveVolume(actx, v)
	}
	// The spec's order: blockvolume:<i> of the process faults is volume i here.
	actx.Vars[specOrderVar] = strings.Join(names, " ")
	text := specText(vs)
	// L-3's synthetic holders (synthetic_count, synthetic_addr,
	// synthetic_base_port), after the real volumes: renewal.go.
	syn, err := syntheticParams(act)
	if err != nil {
		return nil, fmt.Errorf("v3_op_spec: %w", err)
	}
	if syn != nil {
		if text, err = withSynthetic(text, syn); err != nil {
			return nil, fmt.Errorf("v3_op_spec: %w", err)
		}
	}
	for _, cmd := range specWriteCmds(path, text) {
		if _, stderr, code, err := node.Run(ctx, cmd); err != nil || code != 0 {
			return nil, fmt.Errorf("v3_op_spec: write %s: %s %v", path, firstLine(stderr), err)
		}
	}
	return map[string]string{"value": strconv.Itoa(len(names))}, nil
}

// specPiece is the most spec text one command carries: a command is one
// argument of bash -c, which the kernel bounds at 128 KiB (MAX_ARG_STRLEN);
// the spec of 999 volumes is about 270 KB.
const specPiece = 64 << 10

// specWriteCmds writes text to path in pieces of whole lines, each one
// command under the kernel's bound on one argument: the first creates
// path.part, the others append to it, and the last renames it over path,
// so path is the whole spec or what it was before.
func specWriteCmds(path, text string) []string {
	part := path + ".part"
	var cmds []string
	for first := true; first || text != ""; first = false {
		n := len(text)
		if n > specPiece {
			n = strings.LastIndexByte(text[:specPiece], '\n') + 1
			if n <= 0 {
				n = specPiece
			}
		}
		op := ">>"
		if first {
			op = ">"
		}
		cmd := fmt.Sprintf("cat %s %s <<'V3OP_SPEC_EOF'\n%sV3OP_SPEC_EOF\n", op, shellQuote(part), text[:n])
		if first {
			cmd = fmt.Sprintf("mkdir -p %s && ", shellQuote(dirOf(path))) + cmd
		}
		cmds = append(cmds, cmd)
		text = text[n:]
	}
	return append(cmds, fmt.Sprintf("mv -f %s %s", shellQuote(part), shellQuote(path)))
}

// specText is the cluster spec of vs: every host a node (data_addr,
// ctrl_addr, and addr when the master sees its calls from another address:
// Peer), every volume placed on its first host.
func specText(vs []*opVolume) string {
	var nodes, vols strings.Builder
	for _, v := range vs {
		for _, h := range v.Hosts {
			fmt.Fprintf(&nodes, "  - server_id: %s\n    data_addr: %s\n    ctrl_addr: %s\n", h.Server, h.Data, h.Ctrl)
			if h.Peer != "" {
				fmt.Fprintf(&nodes, "    addr: %s\n", h.Peer)
			}
		}
		fmt.Fprintf(&vols, "  - id: %s\n    replication_factor: 1\n    placements:\n      - server_id: %s\n        replica_id: r1\n", v.Name, v.Hosts[0].Server)
	}
	return "nodes:\n" + nodes.String() + "volumes:\n" + vols.String()
}

// placeInNetns puts the first host (host 0) of each volume named in cut
// into network namespace ns: its data, ctrl and NVMe listeners on the
// namespace's address addr (the master and the guest, both in the root
// namespace, reach them through the veth), its status listener on the
// namespace's own loopback (the runner reads it inside), each on its own
// port. Its holder dials the master at master (the run's TCP relay on the
// veth's root end, since blockmaster stays on the root's loopback), and the
// cluster spec registers it with the relay's address too (Peer, 127.0.0.1),
// the address its calls reach the master from. No cut volumes: nothing
// changes. Params of v3_op_spec: cut_volumes, cut_netns, cut_addr,
// cut_master.
func placeInNetns(vs []*opVolume, cut []string, ns, addr, master string) error {
	if len(cut) == 0 {
		return nil
	}
	if _, err := declared.InNetns(nil, ns); err != nil || ns == "" {
		return fmt.Errorf("cut_netns %q", ns)
	}
	if ip := net.ParseIP(addr); ip == nil || ip.To4() == nil {
		return fmt.Errorf("cut_addr %q is not an IPv4 address", addr)
	}
	if mh, mp, err := net.SplitHostPort(master); err != nil || mp == "" || net.ParseIP(mh) == nil || net.ParseIP(mh).To4() == nil || net.ParseIP(mh).IsLoopback() {
		return fmt.Errorf("cut_master %q is not an IPv4 host:port outside loopback (the relay on the veth's root end)", master)
	}
	byName := map[string]*opVolume{}
	for _, v := range vs {
		byName[v.Name] = v
	}
	for _, n := range cut {
		v := byName[n]
		if v == nil {
			return fmt.Errorf("cut volume %q is not a volume of the spec", n)
		}
		h := &v.Hosts[0]
		// NVMe on the namespace's address too: the guest connects from the
		// root namespace through the veth, and so does the kernel's reconnect
		// after a holder restart (it runs from init_net, never from the
		// namespace a connect was made in).
		h.Data, h.Ctrl, h.NVMe, h.Netns = addr+":"+portOf(h.Data), addr+":"+portOf(h.Ctrl), addr+":"+portOf(h.NVMe), ns
		h.Master, h.Peer = master, "127.0.0.1:"+portOf(h.Data)
	}
	return nil
}

// groupMaster points group B's holders at their own relay (v3_op_spec
// cut_volumes_b, cut_master_b: v3_run_plan's cut_group_b and cut_master_b,
// the failover cell's second group): host 0 of each volume of groupB, every
// one of them a cut volume already placed in the namespace, dials master in
// place of cut_master. Neither given: nothing changes; one without the
// other is refused.
func groupMaster(vs []*opVolume, cut, groupB []string, master string) error {
	if len(groupB) == 0 && master == "" {
		return nil
	}
	if len(groupB) == 0 || master == "" {
		return fmt.Errorf("cut_volumes_b %q and cut_master_b %q: both or neither", strings.Join(groupB, " "), master)
	}
	if mh, mp, err := net.SplitHostPort(master); err != nil || mp == "" || net.ParseIP(mh) == nil || net.ParseIP(mh).To4() == nil || net.ParseIP(mh).IsLoopback() {
		return fmt.Errorf("cut_master_b %q is not an IPv4 host:port outside loopback (group B's relay on the veth's root end)", master)
	}
	byName := map[string]*opVolume{}
	for _, v := range vs {
		byName[v.Name] = v
	}
	for _, n := range groupB {
		if !slices.Contains(cut, n) || byName[n] == nil {
			return fmt.Errorf("cut_volumes_b: %q is not one of cut_volumes", n)
		}
		byName[n].Hosts[0].Master = master
	}
	return nil
}

// cutRelayOff reads v3_op_spec's cut_relay: "" or "true" (the relay, the
// default), "false" (none); anything else is refused.
func cutRelayOff(v string) (bool, error) {
	switch v {
	case "", "true":
		return false, nil
	case "false":
		return true, nil
	}
	return false, fmt.Errorf("cut_relay %q: true (the default) or false", v)
}

// registerByPeer is the spec without the relay (cut_relay false: a
// blockmaster under mutual TLS listens on the veth's root end, master): each
// host is registered by the address its calls reach the master from, as the
// holder-host identity check compares it (core/host/master/
// server_host_identity.go:79-97, the host part of the call's peer against the
// registered data, ctrl and plain addresses). Host 0, in the namespace, dials
// from its own address (its data address): no plain address. A host in the
// root namespace dials from the veth's root end: registered with addr there
// (its listeners stay on loopback). Called after placeInNetns, which
// checked master.
func registerByPeer(vs []*opVolume, master string) {
	root, _, _ := net.SplitHostPort(master)
	for _, v := range vs {
		for i := range v.Hosts {
			h := &v.Hosts[i]
			if h.Netns != "" {
				h.Peer = ""
			} else {
				h.Peer = root + ":" + portOf(h.Data)
			}
		}
	}
}

// placeOnNodes puts slot i (0: a-<v>, the first host; 1: b-<v>, the move
// target) of every volume on scenario node nodes[i]: its data and ctrl
// listeners on that node's address addrs[i] at their own ports, so a move or
// a failover crosses two hosts. Status and NVMe stay on the node's loopback
// (no external-bind flag; their readers run on the node). known is the scenario's node
// set. No nodes: nothing changes (every endpoint stays on 127.0.0.1).
// Params of v3_op_spec: slot_nodes, slot_addrs.
func placeOnNodes(vs []*opVolume, nodes, addrs []string, known map[string]bool) error {
	if len(nodes) == 0 && len(addrs) == 0 {
		return nil
	}
	if len(nodes) != 2 || len(addrs) != 2 {
		return fmt.Errorf("slot_nodes %q and slot_addrs %q must each name two slots (a, then b)", strings.Join(nodes, " "), strings.Join(addrs, " "))
	}
	for i := range nodes {
		if !known[nodes[i]] {
			return fmt.Errorf("slot_nodes: %q is not a node of the scenario", nodes[i])
		}
		if ip := net.ParseIP(addrs[i]); ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() {
			return fmt.Errorf("slot_addrs: %q is not an IPv4 address another host can reach", addrs[i])
		}
	}
	if nodes[0] == nodes[1] || addrs[0] == addrs[1] {
		return fmt.Errorf("slot_nodes %q / slot_addrs %q: the two slots must be two hosts", strings.Join(nodes, " "), strings.Join(addrs, " "))
	}
	for _, v := range vs {
		for i := range v.Hosts {
			h := &v.Hosts[i]
			a := addrs[i]
			// Only the cross-host surfaces move. Status and NVMe stay on
			// the slot node's loopback, which the holder binds without an
			// external-bind flag: every action that reads them runs on
			// that node (driven), the guest connect included.
			h.Data, h.Ctrl = a+":"+portOf(h.Data), a+":"+portOf(h.Ctrl)
			h.Node = nodes[i]
		}
	}
	return nil
}

// specVolumes lays out the named volumes: volume i (from 0) gets two hosts on
// ports base+(i+1)*10+0..7 (data, ctrl, status, NVMe; first host, then the
// move target) and the NQN nqn+name. So n volumes use base+10..base+10n+7.
func specVolumes(names []string, base int, nqn string) ([]*opVolume, error) {
	var vs []*opVolume
	for i, name := range names {
		if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`).MatchString(name) {
			return nil, fmt.Errorf("volume name %q", name)
		}
		p := func(k int) string { return fmt.Sprintf("127.0.0.1:%d", base+(i+1)*10+k) }
		vs = append(vs, &opVolume{Name: name, NQN: nqn + name, Hosts: []vsHost{
			{Server: "a-" + name, Data: p(0), Ctrl: p(1), Status: p(2), NVMe: p(3)},
			{Server: "b-" + name, Data: p(4), Ctrl: p(5), Status: p(6), NVMe: p(7)},
		}})
	}
	return vs, nil
}

func dirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return "/"
}

func portOf(addr string) string { return declared.PortOf(addr) }

// launchHolder starts blockvolume for v on host h with the command line
// given and credits readiness only to that process, as the declared
// v3_op_attach and v3_op_restart do: the unit's relaunch of a holder that
// exited by itself (faults.go supervise, part of the v3_op_healthy
// exception). Every endpoint of h must be free before the launch; the child
// is identified by its pid and start time and recorded as owned; it is ready
// only while that child runs, its status serves above the recorded epoch (a
// restart: at it or above), AND the status and NVMe listeners are held by
// it; a restart connects the kernel host only when no controller of the
// volume's NQN is left.
func (e opEnv) launchHolder(ctx context.Context, node runner, v *opVolume, h vsHost, argv []string, bound time.Duration, restart bool, dispatched func()) (string, map[string]any) {
	// A host in a namespace: its listeners, its launch and its status inside
	// it; the guest (the scan, the connect, the device) stays in the root
	// namespace and dials the host's NVMe address through the veth.
	// node is h's node already (supervise passes the holder's own, under its
	// session limit).
	guest := node
	node = inHostNetns(node, h)
	ports := []string{portOf(h.Data), portOf(h.Ctrl), portOf(h.Status), portOf(h.NVMe)}
	held, err := listenerPIDs(ctx, node, ports)
	if err != nil {
		return fail("endpoint check: " + err.Error())
	}
	for _, p := range ports {
		if len(held[p]) > 0 {
			return fail(fmt.Sprintf("endpoint :%s already listens (pids %v): blockvolume not started", p, held[p]))
		}
	}
	mk := "mkdir -p " + shellQuote(e.root+"/"+h.Server)
	if e.lockDirs {
		mk += " " + shellQuote(e.root+"/"+h.Server+".locks")
	}
	if _, _, code, err := node.Run(ctx, mk); err != nil || code != 0 {
		return fail("mkdir")
	}
	logPath := fmt.Sprintf("%s/%s.%d.log", e.root, h.Server, time.Now().UnixNano())
	// Through the unit wrapper (faults.go): the holder keeps its own pid, and
	// its exit status lands in a per-launch file.
	// dispatched (if given) marks the launch's dispatch: called here, after
	// the preparation, and again by a runner that holds the command for a
	// session permit when it lets it go, so its last call is the dispatch.
	lctx := ctx
	if dispatched != nil {
		dispatched()
		lctx = atDispatch(ctx, dispatched)
	}
	stdout, stderr, code, err := node.Run(lctx, holderLaunchCmd(argv, logPath))
	pid := strings.TrimSpace(stdout)
	if err != nil || code != 0 || !regexp.MustCompile(`^[0-9]+$`).MatchString(pid) {
		return fail("start: " + firstLine(stderr))
	}
	start, state := procStart(ctx, node, pid)
	res := map[string]any{"pid": pid, "pid_start": start, "log": logPath, "layout_id": v.LayoutID, "guest_connect": e.connect.Label}
	if state != procRunning {
		res["detail"] = "blockvolume exited at once, or its identity could not be read"
		return tr.OutcomeUnknown, res
	}
	v.PID, v.PIDStart = pid, start
	setLaunch(v, argv, logPath)
	if why := e.recordOwned(ctx, node, "blockvolume-"+h.Server, pid); why != "" {
		res["detail"] = why
		return tr.OutcomeUnknown, res
	}
	end := time.Now().Add(bound)
	for {
		switch procState(ctx, node, pid, start) {
		case procGone:
			// Not refused, whatever made it exit. The product's start
			// refusals (moved, deleted, superseded, geometry_mismatch) exit
			// 78, but 78 is "a no-restart outcome; the final log line names
			// the reason" (the product's standalone-deployment guide), not
			// "nothing changed": it is also head_fenced, a fence after the
			// start (cmd/blockvolume/process_exit.go:166-176), and the reason
			// is only in that log line (process_exit.go:118-124). Its exit
			// status (the wrapper's file) is the unit's business: the
			// supervision step in faults.go reads it.
			res["detail"] = "blockvolume exited before serving"
			return tr.OutcomeUnknown, res
		case procRunning:
			if st, ok := readStatus(ctx, node, h.Status, v.Name); ok && st.serving(v.Name) && (st.Epoch > v.Epoch || restart && st.Epoch == v.Epoch) {
				owners, err := listenerPIDs(ctx, node, []string{portOf(h.Status), portOf(h.NVMe)})
				if err == nil && contains(owners[portOf(h.Status)], pid) && contains(owners[portOf(h.NVMe)], pid) {
					v.Epoch, res["epoch"] = st.Epoch, st.Epoch
					connect := true
					if restart {
						state, _, why := nvmeScan(ctx, guest, v.NQN)
						if state == nvmeUnreadable {
							res["detail"] = why
							return tr.OutcomeUnknown, res
						}
						connect = state == nvmeAbsent
					}
					host, port, _ := strings.Cut(h.NVMe, ":")
					if connect {
						if why := nvmeConnect(ctx, guest, host, port, v.NQN, e.connect.Options); why != "" {
							res["detail"] = why
							return tr.OutcomeUnknown, res
						}
					}
					dev, why := deviceOf(ctx, guest, v.NQN, 20*time.Second)
					if why != "" {
						res["detail"] = why
						return tr.OutcomeUnknown, res
					}
					res["device"] = dev
					return tr.OutcomeOK, res
				}
			}
		}
		if time.Now().After(end) {
			res["detail"] = fmt.Sprintf("not serving above epoch %d from its own listeners within %s", v.Epoch, bound)
			return tr.OutcomeUnknown, res
		}
		if !pause(ctx, 250*time.Millisecond) {
			res["detail"] = fmt.Sprintf("not serving above epoch %d from its own listeners by the runner deadline", v.Epoch)
			return tr.OutcomeUnknown, res
		}
	}
}

// recordOwned records a started process with the run's ownership script
// (m0-own.sh record), so the teardown may stop it by its identity. Without an
// ownership script configured nothing is recorded.
// spawnNotRunning is m0-own.sh spawn's refusal of a child that exited before
// it answered, naming the waiter's recorded tuple ("(pid P, start S) is not
// running as launched").
var spawnNotRunning = regexp.MustCompile(`\(pid ([0-9]+), start ([0-9]+)\) is not running as launched`)

// ownedLaunch starts argv through the run's ledger first, as the declared
// launcher does (product/actions.json v3_op_attach launcher; m0-own.sh
// spawn: the waiter, the child's parent, records the child's pid and start
// time in the run's ledger before it publishes the pid, or kills and reaps
// it), in a context of its own bounded by declared.OwnershipBound, never the
// step's deadline: a lost or late answer leaves the child ledger-owned (the
// teardown stops it) or reaped, never untracked. No readiness is required.
//
// The child's identity is the waiter's recorded tuple, never a fresh read:
// its start time is the ledger's line for that pid and name (or the one
// spawn names when the child already exited), then checked against /proc.
// It answers that pid and recorded start, the state (procRunning: /proc
// shows that start; procGone: the pid is gone, or now has another start
// time, a reused pid that is never adopted; its exit file and log are then
// final), the exit file spawn writes (WORK/log/NAME.PID.exit), and why when
// the runner may not use it: no child (pid ""), or a tuple or state that
// cannot be read (pid set: ledger-owned, left to the teardown, never
// signalled). Without the run's ledger (no own_script) it starts nothing.
func (e opEnv) ownedLaunch(node runner, name string, argv []string, logPath string) (pid, start, state, exitFile, why string) {
	if e.ownScript == "" || e.work == "" || e.owner == "" {
		return "", "", "", "", "no run ledger (own_script, work, owner): nothing started"
	}
	octx, cancel := context.WithTimeout(context.Background(), declared.OwnershipBound)
	defer cancel()
	cmd := "bash " + strings.Join(quoteAll(append([]string{e.ownScript, "spawn", e.work, e.owner, name, "--log", logPath, "--"}, argv...)), " ")
	stdout, stderr, code, err := declared.Call(octx, node.Run, cmd)
	if m := spawnNotRunning.FindStringSubmatch(stderr); err == nil && code != 0 && m != nil {
		return m[1], m[2], procGone, e.work + "/log/" + name + "." + m[1] + ".exit", ""
	}
	pid = lastLine(stdout)
	if err != nil || code != 0 || !digits.MatchString(pid) {
		return "", "", "", "", fmt.Sprintf("start (exit %d): %s (the launcher records a child in the run's ledger before it answers, or reaps it: none is left unowned)", code, firstLine(stderr))
	}
	exitFile = e.work + "/log/" + name + "." + pid + ".exit"
	out, _, lcode, lerr := declared.Call(octx, node.Run, fmt.Sprintf("awk -v p=%s -v n=%s '$1 == p && $3 == n { s = $2 } END { print s }' %s",
		pid, shellQuote(name), shellQuote(e.work+"/owned")))
	start = strings.TrimSpace(out)
	if lerr != nil || lcode != 0 || !digits.MatchString(start) {
		return pid, "", procUnreadable, exitFile, "its recorded identity (the ledger's line) could not be read (the launcher recorded it: the teardown stops it)"
	}
	got, st := procStart(octx, node, pid)
	switch {
	case st == procRunning && got == start:
		return pid, start, procRunning, exitFile, ""
	case st == procGone || st == procRunning:
		// gone, or the pid now names another process: never adopted
		return pid, start, procGone, exitFile, ""
	}
	return pid, start, procUnreadable, exitFile, "its identity could not be read (the launcher recorded it in the run's ledger: the teardown stops it)"
}

func (e opEnv) recordOwned(ctx context.Context, node runner, name, pid string) string {
	if e.ownScript == "" {
		return ""
	}
	_, stderr, code, err := node.Run(ctx, fmt.Sprintf("bash %s record %s %s %s %s", shellQuote(e.ownScript), shellQuote(e.work), shellQuote(e.owner), shellQuote(name), pid))
	if err != nil || code != 0 {
		return "recording ownership: " + firstLine(stderr)
	}
	return ""
}

func contains(set []string, v string) bool {
	for _, x := range set {
		if x == v {
			return true
		}
	}
	return false
}

// workspace runs one `sw-block ops workspace` command of vol (the master's
// workspace view: the settle step of faults.go reads its show).
func (e opEnv) workspace(ctx context.Context, node runner, vol string, args ...string) (string, string, int, error) {
	return node.Run(ctx, e.cliEnv()+shellQuote(e.cli())+" ops workspace "+strings.Join(quoteAll(append(args, "--master", e.master, "--volume", vol)), " "))
}

// observeChunkShow records the answer of `ops chunk show`: HEAD's generation,
// epoch, holder and state as "head", and the names of HEAD's snapshots map
// (sorted; empty when HEAD holds none) as "snapshots". The command prints
// the product's decoded HEAD, whose snapshots map is the volume's snapshot
// list. Without a readable HEAD there is no list: "snapshots_error" says why.
func observeChunkShow(res map[string]any, stdout string, code int, err error) {
	if err != nil || code != 0 {
		var eb struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal([]byte(strings.TrimSpace(stdout)), &eb)
		res["show_error"] = map[string]any{"exit": code, "code": eb.Code}
		if err != nil {
			res["snapshots_error"] = fmt.Sprintf("chunk show: %v", err)
		} else {
			res["snapshots_error"] = fmt.Sprintf("chunk show: exit %d code %q", code, eb.Code)
		}
		return
	}
	var body struct {
		Head *struct {
			Gen       uint64
			Epoch     uint64
			Holder    string
			State     string
			Snapshots map[string]json.RawMessage
		} `json:"head"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &body) != nil || body.Head == nil {
		res["head"] = "unreadable"
		res["snapshots_error"] = "chunk show: HEAD unreadable"
		return
	}
	res["head"] = map[string]any{"gen": body.Head.Gen, "epoch": body.Head.Epoch, "holder": body.Head.Holder, "state": body.Head.State}
	names := make([]string, 0, len(body.Head.Snapshots))
	for n := range body.Head.Snapshots {
		names = append(names, n)
	}
	sort.Strings(names)
	res["snapshots"] = names
}

func firstLines(s string, n int) []string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return lines
}

// listDirs lists the names directly under the chunk path that start with
// prefix (one level, through the filer's HTTP listing). A missing chunk path
// is an empty list.
func listDirs(ctx context.Context, node runner, filer, chunkPath, prefix string) ([]string, string) {
	host, gport, ok := strings.Cut(filer, ":")
	gp, err := strconv.Atoi(gport)
	if !ok || err != nil || gp <= 10000 {
		return nil, "filer has no SeaweedFS gRPC port"
	}
	base := fmt.Sprintf("http://%s:%d%s", host, gp-10000, strings.TrimRight(chunkPath, "/"))
	py := `import json,sys,urllib.request,urllib.parse,urllib.error
d,pre=sys.argv[1],sys.argv[2]; out=[]; last=""
while True:
    q=urllib.parse.urlencode({"limit":1000,"lastFileName":last,"namePattern":pre+"*"})
    try:
        r=json.load(urllib.request.urlopen(urllib.request.Request(d+"/?"+q,headers={"Accept":"application/json"}),timeout=10))
    except urllib.error.HTTPError as e:
        if e.code==404 and not last: break
        raise
    es=r.get("Entries") or []
    out+=[e["FullPath"].rsplit("/",1)[1] for e in es]
    if not r.get("ShouldDisplayLoadMore") or not es: break
    last=es[-1]["FullPath"].rsplit("/",1)[1]
print(json.dumps(sorted(n for n in out if n.startswith(pre))))`
	stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("python3 -I -c %s %s %s", shellQuote(py), shellQuote(base), shellQuote(prefix)))
	var dirs []string
	if err != nil || code != 0 || json.Unmarshal([]byte(strings.TrimSpace(stdout)), &dirs) != nil {
		return nil, "listing: " + firstLine(stderr)
	}
	return dirs, ""
}

// listFiles lists every file below the volume's directory through the
// filer's HTTP listing (its port is the gRPC port minus 10000, SeaweedFS's
// convention), as paths relative to that directory. A missing directory is
// an empty list.
func listFiles(ctx context.Context, node runner, filer, chunkPath, dir string) ([]string, string) {
	host, gport, ok := strings.Cut(filer, ":")
	gp, err := strconv.Atoi(gport)
	if !ok || err != nil || gp <= 10000 {
		return nil, "filer has no SeaweedFS gRPC port"
	}
	base := fmt.Sprintf("http://%s:%d%s/%s", host, gp-10000, strings.TrimRight(chunkPath, "/"), dir)
	py := `import json,sys,urllib.request,urllib.parse,urllib.error
root=sys.argv[1]; out=[]
def ls(d,rel):
    last=""
    while True:
        q=urllib.parse.urlencode({"limit":1000,"lastFileName":last})
        try:
            r=json.load(urllib.request.urlopen(urllib.request.Request(d+"/?"+q,headers={"Accept":"application/json"}),timeout=10))
        except urllib.error.HTTPError as e:
            if e.code==404 and not last: return
            raise
        es=r.get("Entries") or []
        for e in es:
            name=e["FullPath"].rsplit("/",1)[1]
            if e.get("Mode",0)&0o20000000000: ls(d+"/"+urllib.parse.quote(name),rel+name+"/")
            else: out.append(rel+name)
        if not r.get("ShouldDisplayLoadMore") or not es: return
        last=es[-1]["FullPath"].rsplit("/",1)[1]
ls(root,"")
print(json.dumps(sorted(out)))`
	stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("python3 -I -c %s %s", shellQuote(py), shellQuote(base)))
	var files []string
	if err != nil || code != 0 || json.Unmarshal([]byte(strings.TrimSpace(stdout)), &files) != nil {
		return nil, "listing: " + firstLine(stderr)
	}
	return files, ""
}

// snapshotConflicts adds the release bar's ratio to the run's answer
// counts, snapshot_head_conflict {conflicts, attempts} (every snapshot
// attempt counts), and returns the summary line the run prints. A run with
// no snapshot attempt says so: it cannot pass the bar silently.
func snapshotConflicts(counts map[string]any) (map[string]any, string) {
	k, n := 0, 0
	if snap, ok := counts["snapshot"].(map[string]any); ok {
		n, _ = snap["attempted"].(int)
		if codes, ok := snap["codes"].(map[string]any); ok {
			k, _ = codes["head_conflict"].(int)
		}
	}
	counts["snapshot_head_conflict"] = map[string]any{"conflicts": k, "attempts": n}
	line := fmt.Sprintf("head_conflict per snapshot attempted: %d/%d", k, n)
	if n == 0 {
		line += " (no snapshot attempted)"
	}
	return counts, line
}
