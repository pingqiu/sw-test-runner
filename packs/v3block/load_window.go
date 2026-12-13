package v3block

// The declared fault windows the soak's load waits out (v3_capacity_load
// with settled_as): the product checks' unknown_windows rows (checks.json,
// the rows the checkers' declared_windows reads). A window is a fault the
// history records as a typed fault_apply whose args.fault_key starts with a
// row's fault_key_prefix, from the apply's ok completion to the ok
// completion of a fault_restore of the same key invoked after it. It covers
// the volumes the apply names in the row's subjects_arg (space separated);
// naming none, every volume for a shared_backend row, none for a
// per_volume one. A second apply of a key whose window is open (or whose
// apply is still unanswered) leaves that window open for good: no restore
// closes it, the load keeps holding, and the run's judge FAILs it as never
// closed. The load learns of a window only from those records
// (read from the history's first record as it grows), never from another
// source.
//
// The view also keeps what the load needs to resolve an unknown answer of
// its own after a window: each load volume's write invokes (lba, sha256,
// round), the last known pattern of each of its lbas (an ok write's, or a
// read-back a load_resolve placed), and the reads and observations of its
// volumes recorded since a mark (the resolution's typed observation).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// loadWindowRow is one checks.json unknown_windows row: a declared fault
// window's fault_key prefix, the apply's arg naming its volumes, its scope.
type loadWindowRow struct {
	prefix, subjectsArg, scope string
}

// readLoadWindowRows reads the unknown_windows rows of checks b; a row with
// no prefix, subjects_arg or cite, or a scope other than shared_backend or
// per_volume, is refused. No rows: no window.
func readLoadWindowRows(b []byte) ([]loadWindowRow, error) {
	var c struct {
		Rows []struct {
			Prefix      string `json:"fault_key_prefix"`
			SubjectsArg string `json:"subjects_arg"`
			Scope       string `json:"scope"`
			Cite        string `json:"cite"`
		} `json:"unknown_windows"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("checks.json: %w", err)
	}
	var out []loadWindowRow
	for i, r := range c.Rows {
		if r.Prefix == "" || r.SubjectsArg == "" || r.Cite == "" || (r.Scope != "shared_backend" && r.Scope != "per_volume") {
			return nil, fmt.Errorf("checks.json unknown_windows row %d: a fault_key_prefix, a subjects_arg, a cite and scope shared_backend or per_volume", i)
		}
		out = append(out, loadWindowRow{prefix: r.Prefix, subjectsArg: r.SubjectsArg, scope: r.Scope})
	}
	return out, nil
}

// windowFault is the declared window a fault record's args name: its key and
// the volumes it covers (all: every volume). ok false: no row declares it.
func (v *loadWindowView) windowFault(args map[string]any) (key string, vols map[string]bool, all, ok bool) {
	k, _ := args["fault_key"].(string)
	for _, row := range v.rows {
		if k == "" || !strings.HasPrefix(k, row.prefix) {
			continue
		}
		raw, _ := args[row.subjectsArg].(string)
		vols = map[string]bool{}
		for _, x := range strings.Fields(raw) {
			vols[x] = true
		}
		return k, vols, len(vols) == 0 && row.scope == "shared_backend", true
	}
	return "", nil, false, false
}

// loadZeroSHA is the pattern of an lba no write placed: a fresh volume reads
// zeros (4096-byte blocks, the write's input size).
var loadZeroSHA = func() string {
	s := sha256.Sum256(make([]byte, 4096))
	return hex.EncodeToString(s[:])
}()

// loadWindow is one declared window as the history shows it.
type loadWindow struct {
	key      string
	vols     map[string]bool // the volumes it covers
	all      bool            // every volume (a shared_backend row's apply naming none)
	applySeq uint64          // the fault_apply's invoke
	openSeq  uint64          // its ok completion: the window opens
	closeSeq uint64          // the restore's ok completion: it closes (0: open)
	// restores are the key's restores invoked after the proof, in invoke
	// order: the first of them answered ok ends the window (C0's rule), so
	// a later-invoked one's earlier completion waits for those before it;
	// one answered other than ok closes nothing.
	restores []*loadRestore
	// orphaned: the key was applied again while it was open; no restore
	// closes it (the checkers' declared_windows), it stays open for good.
	orphaned bool
}

func (w *loadWindow) covers(vol string) bool { return w.all || w.vols[vol] }

// loadRestore is a restore of a window's key: its invoke seq and, once
// answered, its completion seq and whether it answered ok.
type loadRestore struct {
	seq, comp uint64
	done, ok  bool
}

// settle closes the window at the first restore, in invoke order, answered
// ok, once every restore invoked before it has answered.
func (w *loadWindow) settle() {
	for _, r := range w.restores {
		if !r.done {
			return
		}
		if r.ok {
			w.closeSeq = r.comp
			return
		}
	}
}

// loadOp is a load volume's write or cut invoke.
type loadOp struct {
	seq                      uint64
	verb, volume, round, sha string
	lba                      int // a write's (-1: a cut)
	// A cut's: the volume's last acknowledged write before its invoke
	// (ackLSN its typed LSN, nil when none, unread or not a nonnegative
	// integer literal; ackOf its invoke seq).
	ackLSN any
	ackOf  uint64
}

// loadAck is a volume's last acknowledged (ok) write: its durable LSN read
// after it (the write's typed result lsn_after, else lsn: checks.json
// net_cut write_lsn_after / write_lsn) and its invoke seq. lsn is nil
// when that LSN is absent or not a nonnegative integer literal.
type loadAck struct {
	lsn any
	of  uint64
}

// ackedLSN is an ok write completion's typed LSN: result.lsn_after, else
// result.lsn, as a JSON integer literal that is nonnegative (the soak
// verdict's rule). The line is decoded again with json.Number so the
// literal is seen as written: 20.0, 20.5, 1e3, -1, a string or a bool
// is no LSN (nil), never a rounded number. Only this read uses
// json.Number; every other field of the line keeps the view's decoding.
func ackedLSN(line []byte) any {
	var c struct {
		Result map[string]any `json:"result"`
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if d.Decode(&c) != nil {
		return nil
	}
	v, ok := c.Result["lsn_after"]
	if !ok {
		v = c.Result["lsn"]
	}
	n, ok := v.(json.Number)
	if !ok {
		return nil
	}
	i, err := strconv.ParseInt(string(n), 10, 64) // refuses a fraction or exponent
	if err != nil || i < 0 {
		return nil
	}
	return i
}

type loadRead struct {
	volume, sha, outcome string
	lba                  int
	done                 bool
}

// loadWindowView reads the windows and the load volumes' writes, reads and
// observations from the history as it grows.
type loadWindowView struct {
	mu      sync.Mutex
	tail    historyTail
	vols    map[string]bool
	rows    []loadWindowRow
	pending map[uint64]*loadWindow // fault_apply invokes of a declared window not completed yet
	windows []*loadWindow

	ops     map[uint64]loadOp  // load volume write and cut invokes not completed yet
	unknown map[uint64]loadOp  // those answered unknown, by invoke seq
	content map[string]string  // volume/lba -> the last known pattern
	acks    map[string]loadAck // volume -> its last acknowledged write
	mark    uint64             // reads and observations from this seq on are kept
	reads   map[uint64]*loadRead
	obs     map[uint64]tr.HistoryRecord
}

// newLoadWindowView reads the history from its FIRST record: a window
// opened before the load started still holds it. Reads and observations
// are kept from seq mark on.
func newLoadWindowView(path string, vols []string, mark uint64, rows []loadWindowRow) (*loadWindowView, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	v := &loadWindowView{tail: historyTail{path: path}, vols: map[string]bool{}, rows: rows, pending: map[uint64]*loadWindow{},
		ops: map[uint64]loadOp{}, unknown: map[uint64]loadOp{}, content: map[string]string{}, acks: map[string]loadAck{},
		mark: mark, reads: map[uint64]*loadRead{}, obs: map[uint64]tr.HistoryRecord{}}
	for _, x := range vols {
		v.vols[x] = true
	}
	return v, nil
}

func lbaOf(x any) (int, bool) {
	f, ok := x.(float64)
	if !ok || f < 0 || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

func contentKey(vol string, lba int) string { return vol + "/" + strconv.Itoa(lba) }

// readLocked takes in every record appended since the last read.
func (v *loadWindowView) readLocked() error {
	lines, err := v.tail.lines()
	if err != nil {
		return err
	}
	for _, l := range lines {
		var r tr.HistoryRecord
		if json.Unmarshal(l, &r) != nil {
			continue
		}
		switch r.Kind {
		case tr.HistoryInvoke:
			switch {
			case r.Verb == "fault_apply":
				if k, vols, all, ok := v.windowFault(r.Args); ok {
					// A second apply of an open key leaves the open window
					// unclosable, whatever it answers (as C0 reads it).
					for _, w := range v.windows {
						if w.key == k && w.closeSeq == 0 {
							w.orphaned = true
						}
					}
					for _, w := range v.pending {
						if w.key == k { // proven later, it is the earlier apply's window
							w.orphaned = true
						}
					}
					v.pending[r.Seq] = &loadWindow{key: k, vols: vols, all: all, applySeq: r.Seq}
				}
			case r.Verb == "fault_restore":
				if k, _, _, ok := v.windowFault(r.Args); ok {
					for i := len(v.windows) - 1; i >= 0; i-- {
						// Only a restore invoked after the apply's proof closes
						// it (one sent before may have run before the fault).
						if w := v.windows[i]; w.key == k && w.closeSeq == 0 && !w.orphaned && w.openSeq < r.Seq {
							w.restores = append(w.restores, &loadRestore{seq: r.Seq})
							break
						}
					}
				}
			case r.Verb == "write" && v.vols[r.Volume]:
				lba, ok := lbaOf(r.Args["lba"])
				if !ok {
					continue
				}
				sha, _ := r.Args["sha256"].(string)
				round, _ := r.Args["round"].(string)
				v.ops[r.Seq] = loadOp{seq: r.Seq, verb: r.Verb, volume: r.Volume, round: round, sha: sha, lba: lba}
			case r.Verb == "cut" && v.vols[r.Volume]:
				a, ok := v.acks[r.Volume]
				o := loadOp{seq: r.Seq, verb: r.Verb, volume: r.Volume, lba: -1}
				if ok {
					o.ackLSN, o.ackOf = a.lsn, a.of
				}
				v.ops[r.Seq] = o
			case r.Verb == "read" && v.vols[r.Volume] && r.Seq >= v.mark:
				if lba, ok := lbaOf(r.Args["lba"]); ok {
					v.reads[r.Seq] = &loadRead{volume: r.Volume, lba: lba}
				}
			}
		case tr.HistoryComplete:
			if w, ok := v.pending[r.Of]; ok {
				delete(v.pending, r.Of)
				if r.Outcome == tr.OutcomeOK {
					w.openSeq = r.Seq
					v.windows = append(v.windows, w)
				}
				continue
			}
			for _, w := range v.windows {
				for _, rs := range w.restores {
					if rs.seq == r.Of && !rs.done {
						rs.done, rs.ok, rs.comp = true, r.Outcome == tr.OutcomeOK, r.Seq
						if w.closeSeq == 0 {
							w.settle()
						}
					}
				}
			}
			if o, ok := v.ops[r.Of]; ok {
				delete(v.ops, r.Of)
				switch {
				case r.Outcome == tr.OutcomeOK && o.verb == "write":
					v.content[contentKey(o.volume, o.lba)] = o.sha
					v.acks[o.volume] = loadAck{lsn: ackedLSN(l), of: o.seq}
				case r.Outcome == tr.OutcomeUnknown:
					v.unknown[o.seq] = o
				}
			}
			if rd, ok := v.reads[r.Of]; ok {
				rd.done, rd.outcome = true, r.Outcome
				rd.sha, _ = r.Result["sha256"].(string)
			}
		case tr.HistoryObserve:
			switch {
			case r.Verb == "observe" && v.vols[r.Volume] && r.Seq >= v.mark:
				v.obs[r.Seq] = r
			case r.Verb == loadResolveVerb && v.vols[r.Volume]:
				// A read-back that placed a write: the lba's pattern now.
				if p := r.Result["placed"]; p == "old" || p == "new" {
					lba, ok := lbaOf(r.Result["lba"])
					sha, _ := r.Result["read_sha256"].(string)
					if ok && sha != "" {
						v.content[contentKey(r.Volume, lba)] = sha
					}
				}
			}
		}
	}
	return nil
}

// open is the first window open now that covers a load volume (nil: none).
func (v *loadWindowView) open() (*loadWindow, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.readLocked(); err != nil {
		return nil, err
	}
	for _, w := range v.windows {
		covers := false
		for vol := range v.vols {
			covers = covers || w.covers(vol)
		}
		if w.closeSeq == 0 && covers {
			c := *w
			return &c, nil
		}
	}
	return nil, nil
}

// covering is a window covering vol that overlaps an operation recorded
// between seqs from and to (to: the history's next seq after its answer):
// opened before to and not closed before from. nil when none.
func (v *loadWindowView) covering(vol string, from, to uint64) (*loadWindow, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.readLocked(); err != nil {
		return nil, err
	}
	for _, w := range v.windows {
		if w.covers(vol) && w.openSeq < to && (w.closeSeq == 0 || w.closeSeq > from) {
			c := *w
			return &c, nil
		}
	}
	return nil, nil
}

// all is every window read so far, in the order of their applies.
func (v *loadWindowView) all() ([]loadWindow, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.readLocked(); err != nil {
		return nil, err
	}
	out := make([]loadWindow, 0, len(v.windows))
	for _, w := range v.windows {
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].applySeq < out[j].applySeq })
	return out, nil
}

// setMark keeps the reads and observations of the load volumes from seq on.
func (v *loadWindowView) setMark(seq uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.mark = seq
	v.reads, v.obs = map[uint64]*loadRead{}, map[uint64]tr.HistoryRecord{}
}

// unknownOp is vol's write or cut (verb) invoked from seq from on, before
// to, that answered unknown, and for a write the last known pattern of its
// lba before it (a fresh lba's zeros).
func (v *loadWindowView) unknownOp(verb, vol string, from, to uint64) (loadOp, string, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.readLocked(); err != nil {
		return loadOp{}, "", false, err
	}
	for s, o := range v.unknown {
		if s >= from && s < to && o.verb == verb && o.volume == vol {
			delete(v.unknown, s)
			old := ""
			if o.verb == "write" {
				var seen bool
				if old, seen = v.content[contentKey(o.volume, o.lba)]; !seen {
					old = loadZeroSHA
				}
			}
			return o, old, true, nil
		}
	}
	return loadOp{}, "", false, nil
}

// readBack is the read of vol's lba recorded from the mark, its invoke seq.
func (v *loadWindowView) readBack(vol string, lba int) (uint64, *loadRead, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.readLocked(); err != nil {
		return 0, nil, err
	}
	var best uint64
	var out *loadRead
	for s, r := range v.reads {
		if r.volume == vol && r.lba == lba && s >= best {
			best, out = s, r
		}
	}
	if out == nil {
		return 0, nil, nil
	}
	c := *out
	return best, &c, nil
}

// observation is the observe record of vol recorded from the mark.
func (v *loadWindowView) observation(vol string) (*tr.HistoryRecord, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.readLocked(); err != nil {
		return nil, err
	}
	var out *tr.HistoryRecord
	for s, r := range v.obs {
		if r.Volume == vol && (out == nil || s > out.Seq) {
			c := r
			out = &c
		}
	}
	return out, nil
}

// The load's typed records of a fault window (observe records, client
// runner): a slot shed while a window holds the load, and the resolution
// of an unknown answer after one.
const (
	loadShedVerb    = "load_shed"
	loadResolveVerb = "load_resolve"
	// loadShedFaultWindow is the reason of a slot shed for a fault window
	// (V2 counts it apart from the load's overload shed).
	loadShedFaultWindow = "fault_window"
)

// holdFor is the load's hold (loadRun.hold): a window open, or an unknown
// answer being resolved after one, holds every start; an open-loop slot is
// then a typed load_shed, reason fault_window.
func (c *capLoad) holdFor(slot bool) bool {
	c.mu.Lock()
	w := c.resolving
	c.mu.Unlock()
	if w == nil {
		open, err := c.view.open()
		if err != nil {
			c.runnerError("history read: " + err.Error())
			return true
		}
		w = open
	}
	if w == nil {
		return false
	}
	c.mu.Lock()
	c.waited[w.applySeq] = true
	vol := c.vols[c.turn%len(c.vols)].name
	c.mu.Unlock()
	if slot {
		c.fwShed.Add(1)
		if err := c.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: loadShedVerb, Volume: vol,
			Result: map[string]any{"reason": loadShedFaultWindow, "fault_key": w.key, "window": w.applySeq, "step": c.cfg.step, "name_prefix": c.prefix}}); err != nil {
			c.runnerError("load_shed: " + err.Error())
		}
	}
	return true
}

// waitPoll waits one capacityPoll, no later than the load's window end:
// false once that end has come.
func (c *capLoad) waitPoll() bool {
	left := time.Until(c.end)
	if left <= 0 || c.wctx.Err() != nil {
		return false
	}
	t := time.NewTimer(min(left, capacityPoll))
	defer t.Stop()
	select {
	case <-t.C:
		return time.Now().Before(c.end)
	case <-c.wctx.Done():
		return false
	}
}

// resolveUnknown is called when the load's operation action on v, recorded
// between seqs from and to, answered unknown. Outside any declared window
// it answers nil (the load stops, as before). Inside one (a window opened
// before the answer and not closed before the invoke) it holds the load
// until no window is open, then observes the operation through a typed
// action: a write by reading back its lba (placed by its own pattern, new,
// or the lba's last known one, old; anything else is neither), a cut by
// observing the volume's HEAD (readable: observed). It records the
// resolution (load_resolve) and answers it: resolved true lets the load go
// on. A runner error of the read or observe is answered as an error.
func (c *capLoad) resolveUnknown(ctx context.Context, v *capVol, action string, params map[string]string, from, to uint64) (map[string]any, error) {
	w, err := c.view.covering(v.name, from, to)
	if err != nil || w == nil {
		return nil, err
	}
	verb := map[string]string{"v3_op_write": "write", "v3_op_cut": "cut"}[action]
	c.mu.Lock()
	c.resolving = w
	c.waited[w.applySeq] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.resolving = nil
		c.mu.Unlock()
	}()
	res := map[string]any{"action": action, "fault_key": w.key, "window": w.applySeq, "resolved": false}
	if r := params["round"]; r != "" {
		res["round"] = r
	}
	record := func() (map[string]any, error) {
		return res, c.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: loadResolveVerb, Volume: v.name, Result: res})
	}
	op, old, ok, err := c.view.unknownOp(verb, v.name, from, to)
	if err != nil {
		return nil, err
	}
	if !ok {
		res["placed"], res["why"] = "not_read", "the unknown "+verb+"'s invoke is not in the history"
		return record()
	}
	res["of"] = op.seq
	// Hold until no window is open (each one the load waited for named).
	for {
		open, err := c.view.open()
		if err != nil {
			return nil, err
		}
		if open == nil {
			break
		}
		c.mu.Lock()
		c.resolving = open
		c.waited[open.applySeq] = true
		c.mu.Unlock()
		if !c.waitPoll() {
			res["placed"], res["why"] = "not_read", "the window "+open.key+" was still open at the load's end"
			return record()
		}
	}
	if cw, err := c.view.covering(v.name, from, to); err == nil && cw != nil {
		res["restore"] = cw.closeSeq
	}
	local := *c.actx
	c.mu.Lock()
	local.Vars = make(map[string]string, len(c.actx.Vars))
	for k, val := range c.actx.Vars {
		local.Vars[k] = val
	}
	c.mu.Unlock()
	c.view.setMark(c.actx.History.NextSeq())
	if verb == "write" {
		lba := strconv.Itoa(op.lba)
		res["lba"], res["new_sha256"], res["old_sha256"] = op.lba, op.sha, old
		out, err := c.read(ctx, &local, tr.Action{Action: "v3_op_read", Node: c.node, Params: map[string]string{"volume": v.name, "lbas": lba}})
		if err != nil {
			return nil, fmt.Errorf("v3_op_read %s %s (the resolution of seq %d): %w", v.name, lba, op.seq, err)
		}
		seq, rd, err := c.view.readBack(v.name, op.lba)
		if err != nil {
			return nil, err
		}
		switch {
		case rd == nil || !rd.done:
			res["placed"], res["why"] = "not_read", fmt.Sprintf("no read-back of lba %s recorded (the read answered %s)", lba, out["value"])
		case rd.outcome != tr.OutcomeOK:
			res["by"], res["placed"], res["why"] = seq, "not_read", "the read-back answered "+rd.outcome
		default:
			res["by"], res["read_sha256"] = seq, rd.sha
			switch rd.sha {
			case op.sha:
				res["placed"], res["resolved"] = "new", true
			case old:
				res["placed"], res["resolved"] = "old", true
			default:
				res["placed"], res["why"] = "neither", "the read-back shows neither the write's pattern nor the lba's last known one"
			}
		}
		return record()
	}
	if _, err := c.observe(ctx, &local, tr.Action{Action: "v3_op_observe", Node: c.node, Params: map[string]string{"volume": v.name, "files": "skipped"}}); err != nil {
		return nil, fmt.Errorf("v3_op_observe %s (the resolution of seq %d): %w", v.name, op.seq, err)
	}
	o, err := c.view.observation(v.name)
	if err != nil {
		return nil, err
	}
	if o == nil {
		res["placed"], res["why"] = "not_read", "no observation of the volume recorded"
		return record()
	}
	res["by"] = o.Seq
	// What a checker places the cut by: the load's last acknowledged write
	// before the cut's invoke (null when none, or its LSN unread).
	// That write with no typed LSN leaves the frontier unproven, never 0:
	// write_lsn null and write_lsn_unproven true, apart from no write at
	// all (write_lsn and write_lsn_of null).
	res["write_lsn"], res["write_lsn_of"] = op.ackLSN, nil
	if op.ackOf != 0 {
		res["write_lsn_of"] = op.ackOf
		if op.ackLSN == nil {
			res["write_lsn_unproven"] = true
		}
	}
	head, ok := o.Result["head"].(map[string]any)
	if !ok {
		res["placed"], res["why"] = "not_read", "the volume's HEAD was not read"
		return record()
	}
	res["placed"], res["resolved"], res["head_gen"], res["position"] = "observed", true, head["gen"], nil
	if d, ok := o.Result["head_diag"].(map[string]any); ok {
		res["position"] = d["position"]
	}
	return record()
}
