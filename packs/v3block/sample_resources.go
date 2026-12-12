package v3block

// v3_sample_resources: the soak's resource sampler, an observation only.
// It runs beside the soak's other actions (one parallel phase) and records,
// at once and then every interval_seconds, one observe record
// resource_sample per holder and one per volume:
//
//   - per holder: every name blockvolume-<server> of the run's ownership
//     ledger (WORK/owned, m0-own.sh), the server mapped to its volume and
//     host by the volumes' records. Its identity is the ledger's last record
//     of the name, checked by proc_peak.py at the host's status address (the
//     pid's start time and the listener on that port): pid, start, the FD
//     count (entries of /proc/PID/fd) and OS threads (status Threads). Only
//     with that identity: its memory from GET /status (holder_metrics.py:
//     RSSBytes, HeapInuseBytes, HeapSysBytes); its WAL's retained count in
//     LSNs from GET /status/durable (HeadLSN + 1 - RetainedLSN, 0 for the empty window, only when
//     FrontierKnown: the product exposes the WAL's occupancy as LSNs, its
//     ring is a fixed region of the store file); and its store file (the
//     durable status's Path) and the sidecars .chunkmap and .chunkpresence:
//     apparent bytes and allocated bytes (st_blocks x 512), and the store
//     filesystem's block size (statfs: stat -f %S), the store cap's slack;
//   - per volume: the objects under its store directory (<name>-<layout8>
//     under the chunk path, through the filer's listing), null when the
//     volume has no directory (not created, or deleted).
//
// A value not read is null, its why in the record's absent map: never a
// zero. A failed read of the ledger is a record of kind ledger (state
// unread), and each holder the last read named is recorded unread: a holder
// never drops out of the samples because its enumeration failed. Each sample says what the sampler saw (state): a holder active (its
// identity holds), stopped (its owned process positively not there: not in
// the ledger, not its port's listener, its pid reused or gone) or unread
// (its identity not read); a volume active (its directory listed), absent
// (none) or unread. unread lists an active holder's values null because a
// read failed; a value null for a positive reason (the WAL's frontier not
// known, a replacement between the reads) is not in it. A holder whose identity does not hold (not running, replaced) has
// every value null. Nothing here is found by a process name.
//
// The step records its start (resource_sampling_start: the verbs it waits
// for, its interval, duration and budget), then ends when every verb of
// until has been recorded after it started (a cursor into the history: each record decoded once) (the soak's generator and session write gen_coverage and
// session_end at their normal end: the engine's parallel phase waits for
// all its actions and never stops one), and the completion of an operation
// of every verb of until_complete (a phase that pairs the sampler with one
// typed operation: it ends after that operation answered), else at
// duration_seconds, its hard cap. The duration bounds every read, and each sweep has a work budget
// (sweep_budget_seconds, at most and by default the interval), checked
// between sources: a source not reached within it is recorded unread, with
// why; a read still running at it is cancelled and credits nothing; ticks
// that queued meanwhile are skipped, never run back to back. One observe
// record resource_sampling_end: the samples taken, why it stopped, and the
// observer's own cost (the sweeps' total and longest time, the sweeps that
// overran their budget, the ticks skipped). Its reads are read-only, but
// they still load the host and the filer it measures. It changes nothing.
//
// The generator's pool slots: with spares (v3_gen_run spares), a name that
// leaves the run for good gives its pool slot to a spare, and the generator
// records it (observe gen_slot {slot, name, replaces}; one per pool name at
// the run's start). Before each sweep the sampler reads the gen_slot
// records written since its last read (a cursor of its own from the
// history's start, since the generator's first records may precede this
// step's start record in the parallel phase; each record decoded once,
// only lines naming gen_slot), and a volume of its list that held a slot is
// replaced by that slot's current occupant: each sweep samples the current
// occupant of every slot (its volume and the holders of its hosts) and the
// volumes outside the slots, never every declared spare. A sample of a
// slot's occupant names its slot. A holder's series stays keyed by its
// lifetime (name, pid, start); a slot's earlier occupant is no longer
// sampled once replaced. Slot tracking that fails is missing coverage, not
// a complete sweep of the old scope: a failed open, seek or read of the
// history (its end, or a last line still being written, is no failure), a
// gen_slot record that does not parse (from then on), and a current
// occupant with no cluster spec record (its holders cannot be named) are
// each recorded in that sweep as its enumeration unread (kind ledger,
// state unread, source gen_slot, why), which RG owes like a failed read of
// the ownership ledger.
//
// Each sweep also records the host's memory (kind host: MemTotal and
// MemAvailable of the node's /proc/meminfo, in bytes; state active, or
// unread with each value not read null and why), the overload judge's
// HOST-MEM line.
//
// Each sweep also records the blockmaster (kind master), reported by RG
// and never judged: its identity the holders' way (the ledger's last
// record of master_name, its start time and the listener of the master's
// address, through proc_peak.py; never its name alone), its RSS (VmRSS),
// and its durable stores' bytes on disk (authority_dirs: the sum over
// their files of the apparent and allocated sizes, and their count).
//
// Params: duration_seconds (required), interval_seconds (60),
// sweep_budget_seconds (the interval), until (verbs, space separated),
// until_complete (operation verbs, space separated),
// volumes (default: the cluster spec's names), master (the master's
// address; default the master var), master_name (blockmaster),
// authority_dirs (default WORK/master/authority WORK/master/lifecycle).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const (
	// sampleIntervalSeconds is the default period of the samples (param interval_seconds).
	sampleIntervalSeconds = 60
	// sampleReadTimeoutSeconds bounds each read of one sample (a script, a status read, a stat, a listing).
	sampleReadTimeoutSeconds = 30
	// sampleMaxSeconds is the largest duration_seconds a step may give.
	sampleMaxSeconds = 7 * 86400
)

var (
	// sampleTicks is the sampler's clock: a tick each d.
	sampleTicks = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTicker(d)
		return t.C, t.Stop
	}
	// sampleTicked, when set (tests), is told after each sample.
	sampleTicked func(tick int)
	// sampleStarted, when set (tests), runs right after the start record
	// is written: a record another writer appends at that boundary.
	sampleStarted func(h *tr.History)
)

// sampleHolder is one holder the ledger names: its volume and host.
type sampleHolder struct {
	name, volume string
	host         vsHost
}

func v3SampleResources(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_sample_resources: no history (typed operations run only with a run bundle)")
	}
	get := func(k string) string { return opParam(act, actx, k) }
	interval := sampleIntervalSeconds
	if raw := get("interval_seconds"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 3600 {
			return nil, fmt.Errorf("v3_sample_resources: interval_seconds %q: 1..3600", raw)
		}
		interval = n
	}
	duration, err := strconv.Atoi(get("duration_seconds"))
	if err != nil || duration < 1 || duration > sampleMaxSeconds {
		return nil, fmt.Errorf("v3_sample_resources: duration_seconds %q: 1..%d (the hard cap)", get("duration_seconds"), sampleMaxSeconds)
	}
	work, filer, chunkPath := get("work"), get("filer"), get("chunk_path")
	if work == "" || filer == "" || chunkPath == "" {
		return nil, errors.New("v3_sample_resources: work, filer and chunk_path are required (params or vars)")
	}
	names := strings.Fields(get("volumes"))
	if len(names) == 0 {
		names = strings.Fields(actx.Vars[specOrderVar])
	}
	if len(names) == 0 {
		return nil, errors.New("v3_sample_resources: no volumes (and no cluster spec)")
	}
	byServer := map[string]sampleHolder{}
	for _, n := range names {
		v, err := loadVolume(actx, n)
		if err != nil {
			return nil, fmt.Errorf("v3_sample_resources: %w", err)
		}
		for _, h := range v.Hosts {
			byServer[h.Server] = sampleHolder{name: "blockvolume-" + h.Server, volume: n, host: h}
		}
	}
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_sample_resources: %w", err)
	}
	until := strings.Fields(get("until"))
	untilComplete := strings.Fields(get("until_complete"))
	s := &sampler{actx: actx, node: node, ledger: work + "/owned", filer: filer, chunkPath: chunkPath, names: names, byServer: byServer,
		client: get("client"), slots: newSlotMap(), cur: names, master: get("master"), masterName: get("master_name"), authorityDirs: strings.Fields(get("authority_dirs")),
		weedMaster: get("weed_master"), storeDir: get("store_dir"), work: work,
		storeLayout: storeLayout{Collection: get("store_collection"), Replication: get("store_replication")}}
	if s.weedMaster != "" && s.storeLayout.Replication == "" {
		return nil, fmt.Errorf("v3_sample_resources: weed_master %s needs store_replication (and store_collection, empty for the default): the layout the product's chunk assign asks for", s.weedMaster)
	}
	if s.masterName == "" {
		s.masterName = "blockmaster"
	}
	if get("holder_unit") != "" {
		s.unitOwner = get("owner")
	}
	if len(s.authorityDirs) == 0 {
		s.authorityDirs = []string{work + "/master/authority", work + "/master/lifecycle"}
	}
	if s.client == "" {
		s.client = "c1"
	}
	budget := interval
	if raw := get("sweep_budget_seconds"); raw != "" {
		b, err := strconv.Atoi(raw)
		if err != nil || b < 1 || b > interval {
			return nil, fmt.Errorf("v3_sample_resources: sweep_budget_seconds %q: 1..interval_seconds (%d)", raw, interval)
		}
		budget = b
	}
	// The cursor is bound to the start record itself: it is placed before
	// the record is written and counts nothing until it has read that very
	// record (its token), so every record after the start, and only those,
	// is what the end detection reads, the same boundary as RG's scope.
	token := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	watch := newSampleWatch(sessionHistorySize(actx.History), until)
	watch.completes(untilComplete)
	watch.startToken = token
	startRes := map[string]any{"until": until, "interval_seconds": interval, "duration_seconds": duration, "sweep_budget_seconds": budget,
		"start_token": token}
	if len(untilComplete) > 0 {
		startRes["until_complete"] = untilComplete
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.client, Verb: "resource_sampling_start",
		Result: startRes}); err != nil {
		return nil, fmt.Errorf("v3_sample_resources: %w", err)
	}
	if sampleStarted != nil {
		sampleStarted(actx.History)
	}
	// The duration bounds every read: each sweep runs under it and under
	// its own work budget.
	durCtx, cancelDur := context.WithTimeout(ctx, time.Duration(duration)*time.Second)
	defer cancelDur()
	ticks, stop := sampleTicks(time.Duration(interval) * time.Second)
	defer stop()
	n, stoppedBy, overran, skipped := 0, "", 0, 0
	var sweepTotal, sweepMax time.Duration
	for stoppedBy == "" {
		n++
		began := time.Now()
		sweepCtx, cancelSweep := context.WithDeadline(durCtx, began.Add(time.Duration(budget)*time.Second))
		err := s.sample(sweepCtx, n, budget)
		if sweepCtx.Err() != nil && durCtx.Err() == nil {
			overran++
		}
		cancelSweep()
		if err != nil {
			return nil, fmt.Errorf("v3_sample_resources: %w", err)
		}
		took := time.Since(began)
		sweepTotal += took
		sweepMax = max(sweepMax, took)
		// Ticks that queued while the sweep ran are skipped, never run back to back.
	drain:
		for {
			select {
			case <-ticks:
				skipped++
			default:
				break drain
			}
		}
		if sampleTicked != nil {
			sampleTicked(n)
		}
		if (len(until) > 0 || len(untilComplete) > 0) && watch.poll(actx.History.Path()) {
			stoppedBy = "until"
			break
		}
		select {
		case <-ticks:
		case <-durCtx.Done():
			stoppedBy = "duration"
			if ctx.Err() != nil {
				stoppedBy = "context"
			}
		}
	}
	res := map[string]any{"samples": n, "stopped_by": stoppedBy, "interval_seconds": interval, "duration_seconds": duration, "until": until,
		"sweep_budget_seconds": budget, "sweeps_overran": overran, "skipped_ticks": skipped,
		"sweep_total_ns": sweepTotal.Nanoseconds(), "sweep_max_ns": sweepMax.Nanoseconds(), "end_detection_records_read": watch.read,
		"start_token": token}
	if len(untilComplete) > 0 {
		res["until_complete"] = untilComplete
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.client, Verb: "resource_sampling_end", Result: res}); err != nil {
		return nil, fmt.Errorf("v3_sample_resources: %w", err)
	}
	actx.Log("  v3_sample_resources: %d samples, stopped by %s", n, stoppedBy)
	return map[string]string{"value": strconv.Itoa(n)}, nil
}

// sampleWatch is the end detection: a cursor into the history file and the
// verbs seen so far. Each poll decodes only the records written since the
// last one, each once; a last line not yet complete is left for the next
// poll.
type sampleWatch struct {
	offset int64
	want   map[string]bool
	// wantDone are the operation verbs whose completion is still awaited.
	wantDone map[string]bool
	read     int // records decoded, in all
	// startToken, when set, is the start record's token: records before
	// that record (from offset on) are read past, not counted. startVerb is
	// that record's verb ("": resource_sampling_start; the probe series
	// reads past its own declaration, probe_series).
	startToken string
	startVerb  string
	started    bool
}

func newSampleWatch(from int64, verbs []string) *sampleWatch {
	w := &sampleWatch{offset: from, want: map[string]bool{}}
	for _, v := range verbs {
		w.want[v] = true
	}
	return w
}

// completes adds operation verbs whose completion (a complete record of
// that verb after the start) the watch also waits for.
func (w *sampleWatch) completes(verbs []string) {
	for _, v := range verbs {
		if w.wantDone == nil {
			w.wantDone = map[string]bool{}
		}
		w.wantDone[v] = true
	}
}

// poll reads the complete records written since the last poll and says
// whether every verb has been seen.
func (w *sampleWatch) poll(path string) bool {
	if len(w.want) == 0 && len(w.wantDone) == 0 {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if _, err := f.Seek(w.offset, 0); err != nil {
		return false
	}
	r := bufio.NewReaderSize(f, 1<<20)
	for len(w.want)+len(w.wantDone) > 0 {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // the end, or a last line not yet complete: left for the next poll
		}
		w.offset += int64(len(line))
		w.read++
		var rec tr.HistoryRecord
		if json.Unmarshal(line, &rec) != nil || (rec.Kind != tr.HistoryObserve && rec.Kind != tr.HistoryComplete) {
			continue
		}
		if w.startToken != "" && !w.started {
			verb := w.startVerb
			if verb == "" {
				verb = "resource_sampling_start"
			}
			w.started = rec.Kind == tr.HistoryObserve && rec.Verb == verb && rec.Result["start_token"] == w.startToken
			continue
		}
		if rec.Kind == tr.HistoryComplete {
			delete(w.wantDone, rec.Verb)
			continue
		}
		delete(w.want, rec.Verb)
	}
	return len(w.want) == 0 && len(w.wantDone) == 0
}

type sampler struct {
	actx                     *tr.ActionContext
	node                     runner
	ledger, filer, chunkPath string
	names                    []string
	byServer                 map[string]sampleHolder
	client                   string
	expected                 []sampleHolder // the holders the last read of the ledger named
	slots                    *slotMap       // the generator's pool slots (gen_slot records)
	weedMaster, storeDir     string         // the store sample's reads ("": none)
	storeLayout              storeLayout    // the product's weed layout, the only one whose writable volumes count
	cur                      []string       // this sweep's volumes (names, each slot's by its occupant)
	slotOf                   map[string]int // this sweep's volumes: the slot each occupies
	// The blockmaster: its address (its listener), its name in the
	// ownership ledger, and its durable stores' directories.
	master, masterName string
	authorityDirs      []string
	// work and owner name a holder's unit (holderUnitName) when the
	// holders are units (holder_unit); "": they are not.
	work, unitOwner string
}

// slotMap is the generator's pool slots as its gen_slot records state them:
// each slot's current occupant, and the slot every name ever held. offset
// is its cursor into the history; read counts the records decoded.
type slotMap struct {
	offset   int64
	read     int
	occupant map[int]string
	held     map[string]int
	// broken: a gen_slot record that did not parse (its why): the map is
	// not known from then on.
	broken string
}

func newSlotMap() *slotMap { return &slotMap{occupant: map[int]string{}, held: map[string]int{}} }

// slotOpen opens the history for the slot map's reads (a test replaces it).
var slotOpen = func(path string) (io.ReadSeekCloser, error) { return os.Open(path) }

// poll reads the complete gen_slot records written since the last poll.
// The end of the history, or a last line not yet complete, ends a poll
// (that line is read again by the next); a failed open, seek or read is
// an error, the map as last read (its offset where the failure left it,
// so the next poll reads on from there), and so is a map broken by a
// gen_slot record that did not parse.
func (m *slotMap) poll(path string) error {
	if m.broken != "" {
		return errors.New(m.broken)
	}
	f, err := slotOpen(path)
	if err != nil {
		return fmt.Errorf("open the history: %w", err)
	}
	defer f.Close()
	if _, err := f.Seek(m.offset, io.SeekStart); err != nil {
		return fmt.Errorf("seek the history to %d: %w", m.offset, err)
	}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return nil // the end, or a last line not yet complete: left for the next poll
		}
		if err != nil {
			return fmt.Errorf("read the history at %d: %w", m.offset, err)
		}
		m.offset += int64(len(line))
		if !bytes.Contains(line, []byte(`"gen_slot"`)) {
			continue
		}
		var rec tr.HistoryRecord
		if json.Unmarshal(line, &rec) != nil || rec.Kind != tr.HistoryObserve || rec.Verb != "gen_slot" {
			continue // a line naming gen_slot that is no gen_slot record
		}
		m.read++
		k, ok := rec.Result["slot"].(float64)
		name, _ := rec.Result["name"].(string)
		if !ok || k < 0 || k != float64(int(k)) || name == "" {
			m.broken = fmt.Sprintf("a gen_slot record (seq %d) names no slot and name (%v): the slots' occupants are not known from it on", rec.Seq, rec.Result)
			return errors.New(m.broken)
		}
		m.occupant[int(k)] = name
		m.held[name] = int(k)
	}
}

// current is the sweep's volumes: each of names, or, for a name that held a
// slot, that slot's current occupant (once each), and the slot of each.
func (m *slotMap) current(names []string) ([]string, map[string]int) {
	var out []string
	slotOf := map[string]int{}
	for _, n := range names {
		if k, ok := m.held[n]; ok {
			n = m.occupant[k]
			slotOf[n] = k
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, slotOf
}

// follow reads the slot records and sets this sweep's volumes and the
// holders they map to (by server). It answers what it could not know, each
// owed by the sweep as its enumeration unread (sample): the slot map not
// read (the sweep then samples the occupants as last read, which may miss
// a replacement), or a current occupant with no cluster spec record (its
// volume is still sampled, its holders cannot be named).
func (s *sampler) follow() []string {
	var problems []string
	if err := s.slots.poll(s.actx.History.Path()); err != nil {
		problems = append(problems, "the generator's slot map is not read ("+err.Error()+"): this sweep samples the slots' occupants as last read")
	}
	if len(s.slots.held) == 0 {
		return problems
	}
	names, slotOf := s.slots.current(s.names)
	byServer := map[string]sampleHolder{}
	for _, n := range names {
		v, err := loadVolume(s.actx, n)
		if err != nil {
			if k, ok := slotOf[n]; ok {
				problems = append(problems, fmt.Sprintf("slot %d's occupant %s: %v: its holders are not named", k, n, err))
			} else {
				problems = append(problems, fmt.Sprintf("volume %s: %v: its holders are not named", n, err))
			}
			continue
		}
		for _, h := range v.Hosts {
			byServer[h.Server] = sampleHolder{name: "blockvolume-" + h.Server, volume: n, host: h}
		}
	}
	s.cur, s.byServer, s.slotOf = names, byServer, slotOf
	return problems
}

// run is one bounded command of a sample, under the sweep's context: a
// command still running at the sweep's budget is cancelled, and an answer
// that comes after it is not credited.
func (s *sampler) run(ctx context.Context, node runner, cmd string) (string, string, int, error) {
	rctx, cancel := context.WithTimeout(ctx, sampleReadTimeoutSeconds*time.Second)
	defer cancel()
	stdout, stderr, code, err := boundedNode{inner: node, bound: sampleReadTimeoutSeconds * time.Second}.Run(rctx, cmd)
	if ctx.Err() != nil {
		return "", "", -1, errors.New("the sweep's budget was spent during this read: not credited")
	}
	return stdout, stderr, code, err
}

// script runs one of the pack's scripts with args and decodes its one JSON object.
func (s *sampler) script(ctx context.Context, node runner, name string, out any, args ...string) string {
	py := declaredScripts()["packs/v3block/scripts/"+name]
	if py == "" {
		return "no script " + name
	}
	stdout, stderr, code, err := s.run(ctx, node, "python3 -I -c "+shellQuote(py)+" "+strings.Join(quoteAll(args), " "))
	if err != nil || code != 0 {
		return fmt.Sprintf("%s: exit %d %v %s", name, code, err, firstLine(stderr))
	}
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), out) != nil {
		return name + ": unreadable answer"
	}
	return ""
}

// sample takes one sample: every holder the ledger names, then every
// volume, each only while the sweep's budget lasts (checked between
// sources); one not reached is recorded unread, with why.
func (s *sampler) sample(ctx context.Context, tick, budget int) error {
	spent := fmt.Sprintf("not read: the sweep's budget (%d s) was spent before this source", budget)
	// Slot tracking that failed is this sweep's enumeration unread (kind
	// ledger, as a failed read of the ownership ledger), never a complete
	// sweep of the old scope (review round 2 P2-4).
	for _, why := range s.follow() {
		if err := s.observe("", map[string]any{"kind": "ledger", "tick": tick, "state": "unread", "source": "gen_slot", "why": why}); err != nil {
			return err
		}
	}
	stdout, stderr, code, err := s.run(ctx, s.node, "cat "+shellQuote(s.ledger))
	var holders []sampleHolder
	seen := map[string]bool{}
	if err == nil && code == 0 {
		for _, line := range strings.Split(stdout, "\n") {
			f := strings.Fields(line)
			if len(f) != 3 || !strings.HasPrefix(f[2], "blockvolume-") || seen[f[2]] {
				continue
			}
			if h, ok := s.byServer[strings.TrimPrefix(f[2], "blockvolume-")]; ok {
				seen[f[2]] = true
				holders = append(holders, h)
			}
		}
		s.expected = holders
	} else {
		why := fmt.Sprintf("the ownership ledger %s: exit %d %v %s", s.ledger, code, err, firstLine(stderr))
		res := map[string]any{"kind": "ledger", "tick": tick, "state": "unread", "why": why}
		if err := s.observe("", res); err != nil {
			return err
		}
		// The holders the last read of the ledger named stay owed: each is
		// recorded unread (its identity not read), never dropped.
		for _, h := range s.expected {
			res := map[string]any{"kind": "holder", "tick": tick, "holder": h.name, "server": h.host.Server, "volume": h.volume, "state": "unread",
				"unread": []string{}, "sidecars": map[string]any{}}
			absent := map[string]any{}
			for _, k := range sampleFields {
				res[k], absent[k] = nil, "not read: the ownership ledger was not read ("+why+")"
			}
			res["absent"] = absent
			if err := s.observe(h.volume, res); err != nil {
				return err
			}
		}
	}
	for _, h := range holders {
		res := map[string]any{}
		if ctx.Err() != nil {
			res = map[string]any{"kind": "holder", "tick": tick, "holder": h.name, "server": h.host.Server, "volume": h.volume, "state": "unread",
				"unread": []string{}, "sidecars": map[string]any{}}
			absent := map[string]any{}
			for _, k := range sampleFields {
				res[k], absent[k] = nil, spent
			}
			res["absent"] = absent
		} else {
			res = s.holder(ctx, tick, h)
		}
		if err := s.observe(h.volume, res); err != nil {
			return err
		}
	}
	// The blockmaster: reported beside the holders, never judged.
	mres := map[string]any{}
	if ctx.Err() != nil {
		mres = map[string]any{"kind": "master", "tick": tick, "name": s.masterName, "state": "unread", "unread": []string{}}
		absent := map[string]any{}
		for _, k := range masterFields {
			mres[k], absent[k] = nil, spent
		}
		mres["absent"] = absent
	} else {
		mres = s.masterSample(ctx, tick)
	}
	if err := s.observe("", mres); err != nil {
		return err
	}
	// The host's memory: the overload judge's HOST-MEM line.
	if err := s.observe("", s.hostSample(ctx, tick, spent)); err != nil {
		return err
	}
	for _, v := range s.cur {
		var res map[string]any
		if ctx.Err() != nil {
			res = map[string]any{"kind": "volume", "tick": tick, "volume": v, "objects": nil, "store_dir": nil, "state": "unread",
				"absent": map[string]any{"objects": spent, "store_dir": spent}}
		} else {
			res = s.volume(ctx, tick, v)
		}
		if err := s.observe(v, res); err != nil {
			return err
		}
	}
	if s.weedMaster != "" && s.storeDir != "" {
		if err := s.observe("", s.storeCapacity(ctx, tick, spent)); err != nil {
			return err
		}
	}
	return nil
}

// hostFields are a host sample's values, in bytes: each present, or null
// with its why in absent.
var hostFields = []string{"mem_total", "mem_available"}

// hostSample is the sweep's host sample (kind host): MemTotal and
// MemAvailable of the node's /proc/meminfo, the kernel's own figures (kB
// there, bytes here). active when both were read, unread otherwise (a
// value not read null, with why); never a zero.
func (s *sampler) hostSample(ctx context.Context, tick int, spent string) map[string]any {
	res := map[string]any{"kind": "host", "tick": tick}
	absent := map[string]any{}
	for _, k := range hostFields {
		res[k], absent[k] = nil, spent
	}
	if ctx.Err() == nil {
		stdout, stderr, code, err := s.run(ctx, s.node, "cat /proc/meminfo")
		if err != nil || code != 0 {
			why := fmt.Sprintf("/proc/meminfo: exit %d %v %s", code, err, firstLine(stderr))
			for _, k := range hostFields {
				absent[k] = why
			}
		} else {
			for _, k := range hostFields {
				absent[k] = "/proc/meminfo has no readable line for it"
			}
			keys := map[string]string{"MemTotal:": "mem_total", "MemAvailable:": "mem_available"}
			for _, line := range strings.Split(stdout, "\n") {
				f := strings.Fields(line)
				k, ok := keys[firstField(f)]
				if !ok || len(f) != 3 || f[2] != "kB" {
					continue
				}
				if n, perr := strconv.ParseInt(f[1], 10, 64); perr == nil && n >= 0 {
					res[k] = n * 1024
					delete(absent, k)
				}
			}
		}
	}
	res["state"] = "active"
	if len(absent) > 0 {
		res["state"] = "unread"
		res["absent"] = absent
	}
	return res
}

func firstField(f []string) string {
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// storeFields are a store sample's values: each present, or null with its
// why in absent.
var storeFields = []string{"max_volumes", "free_volumes", "writable_volumes", "used_bytes", "disk_free_bytes"}

// storeCapacity is the sweep's store sample (kind store): the weed
// master's volume slots, the free ones and the writable volumes of the
// product's layout (storeLayout: its collection and replication)
// (/dir/status), the store directory's bytes used (du -sb) and its
// filesystem's free bytes (df -P -B1). active when every value was read,
// unread otherwise (the values not read null, each with why). v3_gen_run
// stops on it (gen.go storeCapacity).
func (s *sampler) storeCapacity(ctx context.Context, tick int, spent string) map[string]any {
	res := map[string]any{"kind": "store", "tick": tick, "weed_master": s.weedMaster, "store_dir": s.storeDir,
		"collection": s.storeLayout.Collection, "replication": s.storeLayout.Replication}
	absent := map[string]any{}
	for _, k := range storeFields {
		res[k], absent[k] = nil, spent
	}
	node := sampleBounded{s: s, inner: s.node}
	if ctx.Err() == nil {
		if st, why := readStore(ctx, node, s.weedMaster, s.storeLayout); why != "" {
			absent["max_volumes"], absent["free_volumes"], absent["writable_volumes"] = why, why, why
		} else {
			res["max_volumes"], res["free_volumes"], res["writable_volumes"] = st.Max, st.Free, st.Writable
			delete(absent, "max_volumes")
			delete(absent, "free_volumes")
			delete(absent, "writable_volumes")
		}
		out, stderr, code, err := node.Run(ctx, "du -sb "+shellQuote(s.storeDir))
		if f := strings.Fields(out); err == nil && code == 0 && len(f) >= 1 {
			if n, perr := strconv.ParseInt(f[0], 10, 64); perr == nil {
				res["used_bytes"] = n
				delete(absent, "used_bytes")
			} else {
				absent["used_bytes"] = fmt.Sprintf("du %s: %q", s.storeDir, f[0])
			}
		} else {
			absent["used_bytes"] = fmt.Sprintf("du %s: exit %d %v %s", s.storeDir, code, err, firstLine(stderr))
		}
		if _, free, why := dfFree(ctx, node, s.storeDir); why != "" {
			absent["disk_free_bytes"] = why
		} else {
			res["disk_free_bytes"] = free
			delete(absent, "disk_free_bytes")
		}
	}
	res["state"] = "active"
	if len(absent) > 0 {
		res["state"] = "unread"
		res["absent"] = absent
	}
	return res
}

// masterFields are a master sample's values: each present, or null with
// its why in absent.
var masterFields = []string{"pid", "start", "rss_bytes", "authority_apparent_bytes", "authority_allocated_bytes", "authority_files"}

// masterSample is the blockmaster's sample: its identity the holders' way
// (proc_peak.py: the ledger's last record of its name, its start time, the
// listener of the master's port; never its name alone), its RSS (VmRSS),
// and its durable stores' bytes on disk (the sum over their files,
// apparent and allocated, and their count). state active, stopped (the
// owned process positively not there) or unread; a value not read is null
// with why and, while active, listed unread.
func (s *sampler) masterSample(ctx context.Context, tick int) map[string]any {
	res := map[string]any{"kind": "master", "tick": tick, "name": s.masterName, "state": "unread"}
	absent := map[string]any{}
	unread := map[string]bool{}
	set := func(k string, v any) { res[k] = v; delete(absent, k); delete(unread, k) }
	miss := func(why string, keys ...string) {
		for _, k := range keys {
			if _, done := res[k]; !done {
				absent[k] = why
				unread[k] = true
			}
		}
	}
	defer func() {
		list := []string{}
		if res["state"] == "active" {
			for k := range unread {
				list = append(list, k)
			}
			sort.Strings(list)
		}
		res["unread"] = list
		for _, k := range masterFields {
			if _, ok := res[k]; !ok {
				res[k] = nil
				if absent[k] == nil {
					absent[k] = "not read"
				}
			}
		}
		res["absent"] = absent
	}()
	proc := []string{"pid", "start", "rss_bytes"}
	if s.master == "" {
		miss("no master address (the master param or run var)", proc...)
	} else {
		var p struct {
			Proc struct {
				PID   *int64  `json:"pid"`
				Start *string `json:"start"`
				RSS   *int64  `json:"VmRSSBytes"`
				Why   string  `json:"why"`
				State string  `json:"state"`
			} `json:"proc"`
		}
		switch why := s.script(ctx, s.node, "proc_peak.py", &p, s.ledger, s.masterName, s.master, "read"); {
		case why != "":
			miss("identity: "+why, proc...)
		case p.Proc.State == "absent":
			res["state"] = "stopped"
			for _, k := range proc {
				absent[k] = "the owned " + s.masterName + " is not running: " + p.Proc.Why
			}
		case p.Proc.PID == nil || p.Proc.Start == nil || p.Proc.Why != "" || p.Proc.State != "owned":
			miss("identity: "+p.Proc.Why, proc...)
		default:
			res["state"] = "active"
			set("pid", *p.Proc.PID)
			set("start", *p.Proc.Start)
			if p.Proc.RSS != nil {
				set("rss_bytes", *p.Proc.RSS)
			} else {
				miss("VmRSS not read", "rss_bytes")
			}
		}
	}
	// The durable stores: every file under them, its size and its blocks.
	stores := []string{"authority_apparent_bytes", "authority_allocated_bytes", "authority_files"}
	stdout, stderr, code, err := s.run(ctx, s.node, "find "+strings.Join(quoteAll(s.authorityDirs), " ")+" -type f -exec stat -c '%s|%b|%B' {} +")
	if err != nil || code != 0 {
		miss(fmt.Sprintf("the stores' listing (%s): exit %d %v %s", strings.Join(s.authorityDirs, " "), code, err, firstLine(stderr)), stores...)
		return res
	}
	var apparent, allocated, files uint64
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "|")
		size, e1 := strconv.ParseUint(strings.TrimSpace(f[0]), 10, 64)
		if len(f) != 3 || e1 != nil {
			miss("the stores' listing: unreadable line "+strconv.Quote(line), stores...)
			return res
		}
		blocks, e2 := strconv.ParseUint(f[1], 10, 64)
		unit, e3 := strconv.ParseUint(strings.TrimSpace(f[2]), 10, 64)
		if e2 != nil || e3 != nil {
			miss("the stores' listing: unreadable line "+strconv.Quote(line), stores...)
			return res
		}
		apparent, allocated, files = apparent+size, allocated+blocks*unit, files+1
	}
	set("authority_apparent_bytes", apparent)
	set("authority_allocated_bytes", allocated)
	set("authority_files", files)
	return res
}

func (s *sampler) observe(vol string, res map[string]any) error {
	if k, ok := s.slotOf[vol]; ok && res["kind"] != "ledger" {
		res["slot"] = k
	}
	return s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.client, Verb: "resource_sample", Volume: vol, FromWallNs: time.Now().UnixNano(), Result: res})
}

// sampleFields are a holder sample's values: each present, or null with
// its why in absent.
var sampleFields = []string{"pid", "start", "fds", "threads", "rss_bytes", "heap_inuse_bytes", "heap_sys_bytes", "wal_retained_lsns",
	"store_path", "store_apparent_bytes", "store_allocated_bytes", "store_block_bytes"}

func (s *sampler) holder(ctx context.Context, tick int, h sampleHolder) map[string]any {
	res := map[string]any{"kind": "holder", "tick": tick, "holder": h.name, "server": h.host.Server, "volume": h.volume, "state": "unread"}
	absent := map[string]any{}
	unread := map[string]bool{} // null because a read failed (not for a positive reason)
	set := func(k string, v any) { res[k] = v; delete(absent, k); delete(unread, k) }
	miss := func(why string, keys ...string) {
		for _, k := range keys {
			if _, done := res[k]; !done {
				absent[k] = why
				unread[k] = true
			}
		}
	}
	// na: null for a positive reason (the product's own state, a replacement): no read failed.
	na := func(why string, keys ...string) {
		for _, k := range keys {
			delete(res, k)
			absent[k] = why
			delete(unread, k)
		}
	}
	defer func() {
		list := []string{}
		if res["state"] == "active" {
			for k := range unread {
				list = append(list, k)
			}
			sort.Strings(list)
		}
		res["unread"] = list
		for _, k := range sampleFields {
			if _, ok := res[k]; !ok {
				res[k] = nil
				if absent[k] == nil {
					absent[k] = "not read"
				}
			}
		}
		res["absent"] = absent
		if _, ok := res["sidecars"]; !ok {
			res["sidecars"] = map[string]any{}
		}
	}()
	node := hostNode(s.actx, s.node, h.host)
	// The identity: the ledger's last record of the name, checked at the status address.
	var p struct {
		Proc struct {
			PID     *int64            `json:"pid"`
			Start   *string           `json:"start"`
			FDCount *int64            `json:"FDCount"`
			Threads *int64            `json:"Threads"`
			Unread  map[string]string `json:"Unread"`
			Why     string            `json:"why"`
			State   string            `json:"state"`
		} `json:"proc"`
	}
	if why := s.script(ctx, node, "proc_peak.py", &p, s.ledger, h.name, h.host.Status, "read"); why != "" {
		miss("identity: "+why, sampleFields...)
		return res
	}
	if p.Proc.PID == nil || p.Proc.Start == nil || p.Proc.Why != "" || p.Proc.State != "owned" {
		if p.Proc.State == "absent" {
			res["state"] = "stopped"
			if u := s.unitSnapshot(ctx, node, h.name); u != nil {
				res["unit"] = u
			}
		}
		miss("identity: "+p.Proc.Why, sampleFields...)
		return res
	}
	res["state"] = "active"
	set("pid", *p.Proc.PID)
	set("start", *p.Proc.Start)
	if p.Proc.FDCount != nil {
		set("fds", *p.Proc.FDCount)
	} else {
		miss("fds: "+p.Proc.Unread["FDCount"], "fds")
	}
	if p.Proc.Threads != nil {
		set("threads", *p.Proc.Threads)
	} else {
		miss("threads: "+p.Proc.Unread["Threads"], "threads")
	}
	// The endpoint reads, then the identity again: a holder replaced in
	// between would have answered them, so their values are not credited.
	s.endpoints(ctx, node, h, res, set, miss, na)
	var again struct {
		Proc struct {
			PID   *int64  `json:"pid"`
			Start *string `json:"start"`
			Why   string  `json:"why"`
			State string  `json:"state"`
		} `json:"proc"`
	}
	why := s.script(ctx, node, "proc_peak.py", &again, s.ledger, h.name, h.host.Status, "read")
	read := why == "" && again.Proc.Why == "" && again.Proc.State == "owned" && again.Proc.PID != nil && again.Proc.Start != nil
	same := read && *again.Proc.PID == *p.Proc.PID && *again.Proc.Start == *p.Proc.Start
	// A replacement is proven only by a recheck that read: another owned pid
	// or start, or the owned process positively gone (absent). A recheck
	// that could not be read leaves the endpoint values unverified: not
	// credited, and owed (unread), never taken for a replacement.
	replaced := (read && !same) || (why == "" && again.Proc.State == "absent")
	res["crossed"] = replaced
	switch {
	case same:
		res["recheck"] = "same"
	case replaced:
		res["recheck"] = "replaced"
		now := again.Proc.Why
		if again.Proc.PID != nil && again.Proc.Start != nil {
			now = fmt.Sprintf("pid %d start %s", *again.Proc.PID, *again.Proc.Start)
		}
		na(fmt.Sprintf("the holder was replaced between the reads (pid %d start %s, then %s): not credited", *p.Proc.PID, *p.Proc.Start, now), sampleEndpointFields...)
		res["sidecars"] = map[string]any{}
	default:
		res["recheck"] = "unread"
		now := why
		if now == "" {
			now = again.Proc.Why
		}
		for _, k := range sampleEndpointFields {
			delete(res, k)
		}
		miss(fmt.Sprintf("the identity recheck after the reads was not read (%s): the reads unverified, not credited", now), sampleEndpointFields...)
		res["sidecars"] = map[string]any{}
	}
	return res
}

// sampleEndpointFields are the values a holder sample reads from its
// endpoints (its status, its durable status, its store files' stat).
var sampleEndpointFields = []string{"rss_bytes", "heap_inuse_bytes", "heap_sys_bytes", "wal_retained_lsns", "store_path", "store_apparent_bytes", "store_allocated_bytes", "store_block_bytes"}

// endpoints reads a holder's memory from its status, its WAL's retained
// span and store file from its durable status, and the store files' sizes.
func (s *sampler) endpoints(ctx context.Context, node runner, h sampleHolder, res map[string]any, set func(string, any), miss, na func(string, ...string)) {
	// Memory, from the holder's status.
	var m struct {
		Memory *struct {
			RSSBytes, HeapInuseBytes, HeapSysBytes *uint64
		} `json:"Memory"`
		Unread map[string]string `json:"Unread"`
	}
	if why := s.script(ctx, node, "holder_metrics.py", &m, h.host.Status, h.volume); why != "" {
		miss("memory: "+why, "rss_bytes", "heap_inuse_bytes", "heap_sys_bytes")
	} else if m.Memory == nil {
		miss("memory: "+m.Unread["Memory"], "rss_bytes", "heap_inuse_bytes", "heap_sys_bytes")
	} else {
		for k, v := range map[string]*uint64{"rss_bytes": m.Memory.RSSBytes, "heap_inuse_bytes": m.Memory.HeapInuseBytes, "heap_sys_bytes": m.Memory.HeapSysBytes} {
			if v != nil {
				set(k, *v)
			} else {
				miss("memory: the status has no "+k, k)
			}
		}
	}
	// The WAL's retained span and the store file, from the durable status.
	stdout, stderr, code, err := s.run(ctx, node, "curl -fsS -m 10 "+shellQuote("http://"+h.host.Status+"/status/durable?volume="+h.volume))
	var d struct {
		Volumes []struct {
			VolumeID             string
			Path                 string
			FrontierKnown        *bool
			HeadLSN, RetainedLSN *uint64
		}
	}
	switch {
	case err != nil || code != 0:
		miss(fmt.Sprintf("durable status: exit %d %v %s", code, err, firstLine(stderr)), "wal_retained_lsns", "store_path", "store_apparent_bytes", "store_allocated_bytes", "store_block_bytes")
		return
	case json.Unmarshal([]byte(stdout), &d) != nil:
		miss("durable status: unreadable answer", "wal_retained_lsns", "store_path", "store_apparent_bytes", "store_allocated_bytes", "store_block_bytes")
		return
	}
	var vs []int
	for i, v := range d.Volumes {
		if v.VolumeID == h.volume {
			vs = append(vs, i)
		}
	}
	if len(vs) != 1 {
		miss(fmt.Sprintf("durable status: %d entries for %s", len(vs), h.volume), "wal_retained_lsns", "store_path", "store_apparent_bytes", "store_allocated_bytes", "store_block_bytes")
		return
	}
	v := d.Volumes[vs[0]]
	switch {
	case v.FrontierKnown != nil && !*v.FrontierKnown:
		na("durable status: the WAL's frontier is not known (FrontierKnown false)", "wal_retained_lsns")
	case v.FrontierKnown == nil || v.HeadLSN == nil || v.RetainedLSN == nil:
		miss("durable status: no FrontierKnown, HeadLSN or RetainedLSN", "wal_retained_lsns")
	case *v.RetainedLSN > *v.HeadLSN+1:
		// The window is [RetainedLSN, HeadLSN]; an empty one is encoded
		// RetainedLSN = HeadLSN + 1 (seaweed-block core/storage/walstore.go:
		// 255-258, :333-338). Beyond that the answer is inconsistent.
		miss(fmt.Sprintf("durable status: RetainedLSN %d beyond HeadLSN %d + 1", *v.RetainedLSN, *v.HeadLSN), "wal_retained_lsns")
	default:
		set("wal_retained_lsns", *v.HeadLSN+1-*v.RetainedLSN)
	}
	if !strings.HasPrefix(v.Path, "/") {
		miss("durable status: no store path", "store_path", "store_apparent_bytes", "store_allocated_bytes", "store_block_bytes")
		return
	}
	set("store_path", v.Path)
	files := []string{v.Path, v.Path + ".chunkmap", v.Path + ".chunkpresence"}
	stdout, _, _, err = s.run(ctx, node, "stat -c '%n|%s|%b|%B' -- "+strings.Join(quoteAll(files), " "))
	sizes := map[string][2]uint64{}
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
			f := strings.Split(line, "|")
			if len(f) != 4 {
				continue
			}
			size, e1 := strconv.ParseUint(f[1], 10, 64)
			blocks, e2 := strconv.ParseUint(f[2], 10, 64)
			unit, e3 := strconv.ParseUint(f[3], 10, 64)
			if e1 == nil && e2 == nil && e3 == nil {
				sizes[f[0]] = [2]uint64{size, blocks * unit}
			}
		}
	}
	if sz, ok := sizes[v.Path]; ok {
		set("store_apparent_bytes", sz[0])
		set("store_allocated_bytes", sz[1])
	} else {
		miss("stat: the store file was not read", "store_apparent_bytes", "store_allocated_bytes", "store_block_bytes")
	}
	// The store filesystem's block size (statfs): the store cap's one-block slack.
	stdout, stderr, code, err = s.run(ctx, node, "stat -f -c %S -- "+shellQuote(v.Path))
	if b, perr := strconv.ParseUint(strings.TrimSpace(stdout), 10, 64); err == nil && code == 0 && perr == nil && b > 0 {
		set("store_block_bytes", b)
	} else {
		miss(fmt.Sprintf("stat -f: the store filesystem's block size was not read (exit %d %v %s)", code, err, firstLine(stderr)), "store_block_bytes")
	}
	sidecars := map[string]any{}
	for _, side := range []string{"chunkmap", "chunkpresence"} {
		if sz, ok := sizes[v.Path+"."+side]; ok {
			sidecars[side] = map[string]any{"apparent_bytes": sz[0], "allocated_bytes": sz[1]}
		}
	}
	res["sidecars"] = sidecars
}

// volume is one volume's sample: its objects under its store directory.
func (s *sampler) volume(ctx context.Context, tick int, name string) map[string]any {
	res := map[string]any{"kind": "volume", "tick": tick, "volume": name, "objects": nil, "store_dir": nil, "state": "unread"}
	absent := map[string]any{}
	res["absent"] = absent
	// The listings run through the sampler's bounded path: cancelled at the
	// sweep's budget, an answer after it not credited.
	node := sampleBounded{s: s, inner: s.node}
	dirs, why := listDirs(ctx, node, s.filer, s.chunkPath, name+"-")
	switch {
	case why != "":
		absent["objects"], absent["store_dir"] = why, why
	case len(dirs) == 0:
		absent["objects"], absent["store_dir"] = "no store directory (not created, or deleted)", "none"
		res["state"] = "absent"
	case len(dirs) > 1:
		absent["objects"], absent["store_dir"] = fmt.Sprintf("%d store directories: %s", len(dirs), strings.Join(dirs, " ")), "several"
	default:
		res["store_dir"] = dirs[0]
		files, why := listFiles(ctx, node, s.filer, s.chunkPath, dirs[0])
		if why != "" {
			absent["objects"] = why
		} else {
			res["objects"] = len(files)
			res["state"] = "active"
		}
	}
	if ctx.Err() != nil && res["state"] != "unread" {
		// An answer that came after the sweep's budget: not credited.
		late := "the sweep's budget was spent during this listing: not credited"
		res["state"], res["objects"], res["store_dir"] = "unread", nil, nil
		absent["objects"], absent["store_dir"] = late, late
	}
	return res
}

// sampleBounded runs a listing's commands through the sampler's bounded
// path (sampler.run): each bounded by the read bound and the sweep's
// context, an answer after the context's end not credited.
type sampleBounded struct {
	s     *sampler
	inner runner
}

func (b sampleBounded) Run(ctx context.Context, cmd string) (string, string, int, error) {
	return b.s.run(ctx, b.inner, cmd)
}

func (b sampleBounded) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return b.s.run(ctx, b.inner, cmd)
}

// unitSnapshot is a stopped unit holder's unit as one command shows it: one
// systemctl show (ActiveState, SubState, NRestarts, InvocationID: one
// snapshot), the ledger's last pid of the holder (WORK/owned) and that
// pid's exit record (WORK/log/NAME.PID.exit: "STATUS NS"). The judge tells
// a unit's restart gap from a stopped holder by it. nil: the holders are
// not units, or the command or its answer failed (the sample stays as it
// is: stopped, unread).
func (s *sampler) unitSnapshot(ctx context.Context, node runner, name string) map[string]any {
	if s.unitOwner == "" {
		return nil
	}
	unit := holderUnitName(s.unitOwner, name)
	out, _, code, err := node.Run(ctx, fmt.Sprintf(`u=%s; n=%s; w=%s
systemctl show -p ActiveState -p SubState -p NRestarts -p InvocationID "$u" || exit 3
p=$(awk -v n="$n" '$3 == n { p = $1 } END { print p }' "$w/owned") || exit 3
echo "ledger_pid=$p"
if [ -n "$p" ] && [ -f "$w/log/$n.$p.exit" ]; then echo "exit=$(cat "$w/log/$n.$p.exit")" || exit 3; fi
exit 0`, shellQuote(unit), shellQuote(name), shellQuote(s.work)))
	if err != nil || code != 0 {
		return nil
	}
	u := map[string]any{"name": unit, "exit_status": nil}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		switch k {
		case "ActiveState":
			u["active_state"] = v
		case "SubState":
			u["sub_state"] = v
		case "InvocationID":
			u["invocation_id"] = v
		case "NRestarts":
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil
			}
			u["n_restarts"] = n
		case "ledger_pid":
			if !digits.MatchString(v) {
				return nil
			}
			u["ledger_pid"] = v
		case "exit":
			f := strings.Fields(v)
			if len(f) != 2 || !digits.MatchString(f[0]) || !digits.MatchString(f[1]) {
				return nil
			}
			n, _ := strconv.Atoi(f[0])
			u["exit_status"] = n
		}
	}
	for _, k := range []string{"active_state", "sub_state", "invocation_id", "n_restarts", "ledger_pid"} {
		if _, ok := u[k]; !ok {
			return nil
		}
	}
	return u
}
