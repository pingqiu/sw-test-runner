package v3block

// The expected outcome class of each generated operation (soak condition
// V2): every operation the random run proposes carries Params["expect_row"],
// the id of the product rule row in product/expectations.json that gives
// its class, set when it is proposed. The expect param (refused) is derived
// from the row, never set by hand. The typed actions record expect_row in
// the invoke args as they record expect (declared.ExpectRowParam), so the
// verdict reads the expectation from the history and never reconstructs it.
//
// One function per proposal path names the row (ordinaryRow, negativeRow,
// forcedRow; the tail, the sweep, the observations and the fault follow-ups
// name theirs at their one site each), and withRow applies it. A path
// without a row is a generator defect: withRow panics, and the tests run
// every path over a seed corpus.

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

//go:embed product/expectations.json
var expectationsJSON []byte

// expectRow is one row of product/expectations.json (the fields the
// generator needs; the table carries the rest for the verdict).
type expectRow struct {
	ID       string   `json:"id"`
	Action   []string `json:"action"`
	Expect   string   `json:"expect"`
	Codes    []string `json:"codes"`
	Limit    string   `json:"limit"`
	Proposed *bool    `json:"proposed"`
	Why      string   `json:"why"`
}

func (r expectRow) proposed() bool { return r.Proposed == nil || *r.Proposed }

// expectParam is the expect param the row gives a proposal: refused for a
// refusal, with or without a documented effect; none otherwise (a random
// run never declares not_ok).
func (r expectRow) expectParam() string {
	if r.Expect == "refused" || r.Expect == "refused_effect" {
		return tr.OutcomeRefused
	}
	return ""
}

// expectRows is the table by id; negRows the negatives' rows by the
// operations.json limit name they probe.
var expectRows, negRows = mustExpectations(expectationsJSON)

func mustExpectations(b []byte) (map[string]expectRow, map[string]string) {
	var f struct {
		Rows []expectRow `json:"rows"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		panic("v3block: product/expectations.json: " + err.Error())
	}
	rows, neg := map[string]expectRow{}, map[string]string{}
	for _, r := range f.Rows {
		if _, dup := rows[r.ID]; dup || r.ID == "" || len(r.Action) == 0 || r.Expect == "" {
			panic(fmt.Sprintf("v3block: product/expectations.json: row %q repeated, or without action or expect", r.ID))
		}
		if !r.proposed() && r.Why == "" {
			panic("v3block: product/expectations.json: row " + r.ID + " not proposed, without why")
		}
		rows[r.ID] = r
		if r.Limit != "" && r.proposed() && strings.HasPrefix(r.ID, "neg.") {
			l := genLimit(r.Limit)
			if neg[l.Name] != "" {
				panic("v3block: product/expectations.json: two negative rows probe " + r.Limit)
			}
			neg[l.Name] = r.ID
		}
	}
	return rows, neg
}

// withRow sets o's row and the expect param the row gives.
func withRow(o GenOp, id string) GenOp {
	r, ok := expectRows[id]
	if !ok || !r.proposed() {
		panic(fmt.Sprintf("v3block: %s %v: no proposed expectation row %q", o.Action, o.Params, id))
	}
	if verb := strings.TrimPrefix(o.Action, "v3_op_"); !slices.Contains(r.Action, verb) {
		panic(fmt.Sprintf("v3block: %s under expectation row %s of %v", o.Action, id, r.Action))
	}
	if o.Params == nil {
		o.Params = map[string]string{}
	}
	o.Params[declared.ExpectRowParam] = id
	if e := r.expectParam(); e != "" {
		o.Params["expect"] = e
	} else {
		delete(o.Params, "expect")
	}
	return o
}

// row sets o's row, as withRow, for a proposal of Ordinary or Negatives,
// once the row's situation holds on the model (rowSituation): a proposal
// outside its row's situation, or a row of these paths without one, is a
// generator defect and panics, so the seed corpus catches it in tests and
// the verdict never reads it as a product FAIL.
func (m *blockModel) row(o GenOp, id string) GenOp {
	holds, ok := rowSituation[id]
	if !ok {
		panic(fmt.Sprintf("v3block: expectation row %q has no situation predicate", id))
	}
	if v := m.vols[o.Volume]; v == nil || !holds(m, v, o) {
		panic(fmt.Sprintf("v3block: %s %v outside the situation of expectation row %s", o.Action, o.Params, id))
	}
	return withRow(o, id)
}

// rowSituation is each Ordinary and Negatives row's situation
// (product/expectations.json "situation"), over the model: v is the
// operation's volume.
var rowSituation = map[string]func(m *blockModel, v *genVol, o GenOp) bool{
	"create.fresh":   func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stUnborn },
	"attach.created": func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stCreated && !v.held[v.host] },
	"attach.moved":   func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stMoved && !v.held[v.host] },
	"delete.free": func(m *blockModel, v *genVol, o GenOp) bool {
		return m.free(v) && (v.state == stCreated || v.state == stMoved || (v.state == stStopped && v.leaseLapsed))
	},
	"delete.rerun": func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stReserved && m.free(v) },
	"write.attached": func(m *blockModel, v *genVol, o GenOp) bool {
		return v.state == stServing && !v.fenced && o.Params["io_seconds"] == ""
	},
	"write.fence_probe": func(m *blockModel, v *genVol, o GenOp) bool {
		return v.state == stServing && !v.fenced && o.Params["io_seconds"] != "" && m.cutOpen && m.cutVols[v.name]
	},
	"read.attached": func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stServing && !v.fenced },
	// Snapshots named in HEAD: the model's acknowledged ones (an unknown
	// snapshot takes the volume out).
	"snapshot.under_cap": func(m *blockModel, v *genVol, o GenOp) bool {
		return v.state == stServing && len(v.snaps) < MaxSnapshots
	},
	"snapdel.free": func(m *blockModel, v *genVol, o GenOp) bool {
		return liveFreeSnap(m, v, o.Params["name"]) && !m.intentWindow(v)
	},
	"snapdel.intent_pending": func(m *blockModel, v *genVol, o GenOp) bool {
		return liveFreeSnap(m, v, o.Params["name"]) && m.intentWindow(v)
	},
	"restore.fresh": func(m *blockModel, v *genVol, o GenOp) bool {
		t := m.vols[o.Params["target_volume"]]
		return v.source == "" && liveFreeSnap(m, v, o.Params["snapshot"]) && t != nil && t.state == stUnborn
	},
	"stop.clean": func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stServing && v.unresolved == 0 },
	"move.free": func(m *blockModel, v *genVol, o GenOp) bool {
		return v.state == stServing && v.source == "" && m.free(v)
	},
	"neg.create_deleted":  func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stDeleted },
	"neg.delete_attached": func(m *blockModel, v *genVol, o GenOp) bool { return v.state == stServing },
	"neg.eleventh_snapshot": func(m *blockModel, v *genVol, o GenOp) bool {
		return v.state == stServing && len(v.snaps) >= MaxSnapshots
	},
	"neg.restore_existing": func(m *blockModel, v *genVol, o GenOp) bool {
		t := m.vols[o.Params["target_volume"]]
		return v.source == "" && slices.Contains(v.snaps, o.Params["snapshot"]) && t != nil &&
			slices.Contains([]string{stCreated, stServing, stStopped, stMoved, stBound}, t.state)
	},
	"neg.restore_from_target": func(m *blockModel, v *genVol, o GenOp) bool {
		t := m.vols[o.Params["target_volume"]]
		return v.source != "" && slices.Contains(v.snaps, o.Params["snapshot"]) && t != nil && t.state == stUnborn
	},
	"neg.delete_source": func(m *blockModel, v *genVol, o GenOp) bool {
		return v.state == stStopped && len(v.targets) > 0 && v.leaseLapsed
	},
	"neg.snapdel_dependent": func(m *blockModel, v *genVol, o GenOp) bool { return v.targets[o.Params["name"]] != "" },
	"neg.release_live": func(m *blockModel, v *genVol, o GenOp) bool {
		t := m.vols[o.Params["target_volume"]]
		return t != nil && slices.Contains(slices.Collect(maps.Values(v.targets)), t.name) && t.inherited && !t.rewrote
	},
}

// liveFreeSnap: v serves and s is one of its live snapshots with no live
// or pending dependent.
func liveFreeSnap(m *blockModel, v *genVol, s string) bool {
	return v.state == stServing && slices.Contains(v.snaps, s) && m.snapFree(v, s)
}

// ordinaryRow is the row of an ordinary proposal (Ordinary), by its action
// and its volume's state.
func (m *blockModel) ordinaryRow(o GenOp) string {
	v := m.vols[o.Volume]
	switch o.Action {
	case "v3_op_create":
		return "create.fresh"
	case "v3_op_attach":
		if v.state == stMoved {
			return "attach.moved"
		}
		return "attach.created"
	case "v3_op_delete":
		if v.state == stReserved {
			return "delete.rerun"
		}
		return "delete.free"
	case "v3_op_write":
		if o.Params["io_seconds"] != "" {
			return "write.fence_probe"
		}
		return "write.attached"
	case "v3_op_read":
		return "read.attached"
	case "v3_op_snapshot":
		return "snapshot.under_cap"
	case "v3_op_snapshot_delete":
		if m.intentWindow(v) {
			return "snapdel.intent_pending"
		}
		return "snapdel.free"
	case "v3_op_restore":
		return "restore.fresh"
	case "v3_op_stop":
		return "stop.clean"
	case "v3_op_move":
		return "move.free"
	}
	return ""
}

// intentWindow says a snapshot delete on v now may meet the delete intent
// its last ok snapshot delete left pending: no drawn operation was learnt
// since (forced ones only: the observation before the delete, owed reads),
// and the product's cleaning settles the intent after the delete answers
// (through the holder it cleans right after such a delete). The generator
// cannot see the pending list itself, so the row allows the ok at once
// (cleaning already done) as well as busy answers within the bound.
func (m *blockModel) intentWindow(v *genVol) bool {
	return v.intentAt > 0 && v.intentAt == m.drawn
}

// negativeRow is the row of a negative (Negatives), by the limit it probes.
func negativeRow(limit string) string { return negRows[limit] }

// forcedRow is the row of a forced step, by its reason (Forced) and action:
// the steps owed after a learnt outcome, the readbacks, the pair windows
// and the release probe, the lease looks.
func forcedRow(o GenOp) string {
	switch o.Forced {
	case "release":
		return "forced.release_owed"
	case "pair-attach":
		return "forced.pair_attach"
	case "inherited":
		return "forced.read_inherited"
	case "attach-check", "readback":
		return "forced.read_check"
	case "pair":
		return "pair.io"
	case "lease":
		return "observe.lease"
	case "intent-retry":
		return "snapdel.intent_pending"
	case "intent-pass":
		return "observe.intent_pass"
	case "tail":
		if o.Action == "v3_op_observe" {
			return "observe.tail"
		}
		return "forced.read_check"
	case "probe":
		switch o.Action {
		case "v3_op_delete":
			return "probe.delete_source"
		case "v3_op_release":
			return negativeRow(limReleaseLive)
		}
		return "probe.stop"
	}
	return ""
}

// busyAnswer says o's completion answered a busy code: layout_busy or
// queue_full (outcomes.json: typed, retryable), read from the history's
// completion record (answerCode), never from its text.
func (m *blockModel) busyAnswer(o GenOp) bool {
	if m.answerCode == nil {
		return false
	}
	c := m.answerCode(o.No, strings.TrimPrefix(o.Action, "v3_op_"), o.Volume)
	return c == "layout_busy" || c == "queue_full"
}

// The bound of row snapdel.intent_pending: a pending-intent snapshot
// delete still answering busy (layout_busy, queue_full) after
// intentPassBound cleaning passes, or the run's intent span (intent_window_seconds, default defaultIntentWindow) after its first busy
// answer, is a stuck intent, not the environment. A pass is the holder's
// own count of completed maintenance passes (maintenance.passesOk on its
// /status/durable, v3_op_maintenance), the loop that consumes the delete
// intent (core/frontend/chunkstore/layout_remote.go Clean resumes it page
// by page) and that the holder kicks after each snapshot delete
// (core/host/volume/chunk_control.go DeleteSnapshot, KickMaintenance).
// The holder is looked at every intentPassLookEvery until a pass newer
// than the busy answer shows.
const intentPassBound = 3

const defaultIntentWindow = 600 * time.Second

const intentPassLookEvery = 5 * time.Second

// wallNow is the model's time (now, the wall clock when unset).
func (m *blockModel) wallNow() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// intentBusyAnswer takes a busy answer of v's pending-intent delete of
// snapshot name: within the bound it owes one look at the holder's
// cleaning passes (the re-issue follows a pass, intentPass) and says true;
// past it, it clears the intent and says false (a stuck intent: the volume
// leaves the run).
func (m *blockModel) intentBusyAnswer(v *genVol, name string) bool {
	now := m.wallNow()
	if v.intentBusy == 0 {
		v.intentFirst, v.intentPasses = now, 0
	}
	v.intentBusy++
	v.intentName = name
	if v.intentPasses >= intentPassBound || now.Sub(v.intentFirst) >= m.intentSpanOr() {
		v.intentReset()
		return false
	}
	v.intentBase, v.intentAwait, v.intentNext = -1, true, now
	m.due = append(m.due, forced(op("v3_op_maintenance", v.name), "intent-pass"))
	return true
}

// intentPass reads one look at v's holder (a v3_op_maintenance record):
// its first readable passesOk after the busy answer is the base; a later
// one above it counts the passes between and owes the re-issue. Until
// then the look repeats every intentPassLookEvery; with no pass inside
// the window (none readable either: a holder that reports no maintenance)
// the intent is stuck and the volume leaves the run.
func (m *blockModel) intentPass(v *genVol, r tr.HistoryRecord) {
	v.intentLooked = false
	now := m.wallNow()
	mt, _ := r.Result["maintenance"].(map[string]any)
	f, ok := mt["passesOk"].(float64)
	n := int64(f)
	switch {
	case ok && mt["present"] == true && v.intentBase >= 0 && n > v.intentBase:
		v.intentPasses += n - v.intentBase
		v.intentAwait = false
		m.due = append(m.due, forced(op("v3_op_snapshot_delete", v.name, "name", v.intentName), "intent-retry"))
		return
	case ok && mt["present"] == true && v.intentBase < 0:
		v.intentBase = n
	}
	if now.Sub(v.intentFirst) >= m.intentSpanOr() {
		v.intentReset()
		v.state = stUnknown
		return
	}
	v.intentNext = now.Add(intentPassLookEvery)
	m.due = append(m.due, forced(op("v3_op_maintenance", v.name), "intent-pass"))
}

// intentUnread takes each intent-pass look that answered with no record
// read after it (the step wrote none) as a look with nothing readable, so
// the looks go on until a pass or the window, in the volumes' name order.
func (m *blockModel) intentUnread() {
	for _, n := range slices.Sorted(maps.Keys(m.vols)) {
		if v := m.vols[n]; v.intentAwait && v.intentLooked {
			m.intentPass(v, tr.HistoryRecord{})
		}
	}
}

// intentSpanOr is the run's window, defaultIntentWindow when unset.
func (m *blockModel) intentSpanOr() time.Duration {
	if m.intentSpan > 0 {
		return m.intentSpan
	}
	return defaultIntentWindow
}

// intentReset clears v's pending-intent retry.
func (v *genVol) intentReset() {
	v.intentBusy, v.intentName, v.intentPasses, v.intentBase, v.intentAwait = 0, "", 0, -1, false
	v.intentFirst, v.intentNext = time.Time{}, time.Time{}
}

// forced sets o's reason and the row it gives.
func forced(o GenOp, reason string) GenOp {
	o.Forced = reason
	return withRow(o, forcedRow(o))
}
