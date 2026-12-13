package v3block

// v3_probe_series: the overload judge's probe series (checkers/
// overload_judge.py L1, L4 and COVERAGE). Before its first probe it writes
// one observe record probe_series {every_seconds, volumes, lbas, client,
// load_blocks, duration_seconds, until, start_token}: the series'
// declaration, a runner observation. Then, for every volume at once and
// every every_seconds (default 10), one round: the typed read of the probe
// lbas, then the typed write of them (v3_op_read and v3_op_write, the same
// handlers as every scripted step, one operation per lba), each with probe
// true (recorded as args.probe), the series' own client (probe_client,
// default "probe") and, for the write, a round of its own (p<n>: each
// write's content differs). Reading first settles an unknown write of the
// round before by the next round's read, before the next write. Rounds
// that queue behind a slow round are skipped, never run back to back.
//
// The probe lbas (lbas, the same on every volume) are the series' own:
// the series is their only writer (its client, never the load's: a
// probe_client equal to the run's client var is refused), and they must lie
// outside the load's lbas: with load_blocks N (the load's lba range
// 0..N-1, the loop's or generator's blocks) a probe lba below N is refused.
// A load whose range is not given cannot be checked here; the judge then
// still refuses to judge safety on a probe lba the load wrote.
//
// It ends like the resource sampler: when every verb of until has been
// recorded after its start (a cursor into the history), at
// duration_seconds (its hard cap), or when its context ends (v3_background's
// stop). Each volume then finishes the round in flight and reads its probe
// lbas once more, so no probe write is left unread. One observe record
// probe_series_end: rounds per volume, skipped ticks, why it stopped, and
// any runner error. A runner error of a probe (a handler error, never a
// product answer: the operation's outcome is the history's) stops that
// volume's rounds and the series answers it after the end record.
//
// Around host 0's net cut (the failover cell, L-6) the series reads the
// cut from the history (the whole history, from its first record: a cut
// before the series started counts too) before each probe of a cut volume: the fault_apply
// of net_cut:host0 (its volumes: args.cut_set, else args.volumes), its
// invocation, its ok completion (the cut proven), the ok completion of its
// fault_restore (the heal proven) and the volume's first ok answer after
// that. checks.json net_cut: a cut holder serves at most
// serving_bound_seconds (20 s) after its last renewal, which lies up to one
// renewal_interval_seconds (8.7 s) before the cut, and the cut lies between
// its invocation and its proof. So a probe of a cut volume is issued:
//
//   - as usual before the cut's invocation + 20 - 8.7 s (the band's start);
//   - not at all from there to the cut proven + 20 s (the band: the holder
//     may fence at any time in it, and an undeclared refusal there is C0's
//     finding): the probe waits for the band's end;
//   - from the cut proven + 20 s until the series sees the heal proven,
//     declared expect not_ok (on host 0: args.host, the action's
//     not_ok_when): C0 takes a refusal or no answer as declared, an ok as
//     its finding (and FENCE's);
//   - from the heal proven until the series sees the volume's first ok
//     answer after it, and invoked no later than the heal + net_cut
//     recovering_seconds (60 s, the judge's L4 bound) less one second (the
//     probe's own start), declared expect recovering: C0 takes a refusal or
//     no answer as declared only where the history shows the volume still
//     recovering;
//   - as usual after that.
//
// Each probe's invocation records planned_mono_ns: the history clock's value
// when plan chose to issue it. The judge reads an operation by its own
// interval (invoke to completion), never by this; it shows where the series
// decided, apart from a stall between the plan and the invoke.
//
// A declared probe's io_seconds is a quarter of the period per probe lba,
// so a round of reads and writes that get no answer still fits half its
// tick. COVERAGE's gap bound (2 x every) across the band: the series issues
// one round of a cut volume just before the band starts (one second
// before, when the regular tick would come later), so the gap there is the
// band plus that second: (proof - invocation) + 8.7 s + 1 s, within 20 s
// while the cut's proof takes at most 10.3 s (beyond, COVERAGE reports the
// gap: the bound is not loosened). The pre-band round is scheduled when a
// round ends and the cut is already invoked, so it needs a round to end
// between the invocation and the band (every_seconds below 11.3 s; the
// spec's 10 s). A wait for a cut (inside its band, or for a proof not yet
// seen) ends at the series' stop with no probe: the volume's last probe,
// its final read included, is settled unissued and the end record says why
// (settled_unprobed), so a cut that never completes cannot hold the series
// past its stop. The end record counts each volume's band waits, pre-band
// rounds and declared probes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

const (
	// probeEverySeconds is the default period of the probe series (the
	// spec's 10 s); the series looks for its until verbs at the same period.
	probeEverySeconds = 10
)

var (
	// probeSecond is the series' unit of time (tests shorten it).
	probeSecond = time.Second
	// probeHandler is the typed operation a probe runs (read when called,
	// so a test's installed handlers count).
	probeHandler = func(name string) tr.ActionHandlerFunc { return genHandlers[name] }
)

// probeFence is how the series plans a cut volume's probes around its
// fence and recovery (checks.json net_cut, each cited): the serving bound,
// the renewal interval before it, and the recovery bound, in seconds.
var probeFence, probeFenceOK = readProbeFence(checksJSON)

type probeFenceFacts struct{ boundSeconds, bandSeconds, recoverSeconds float64 }

func readProbeFence(checks []byte) (probeFenceFacts, bool) {
	var c struct {
		NetCut struct {
			ServingBoundSeconds    float64 `json:"serving_bound_seconds"`
			ServingBoundCite       string  `json:"serving_bound_cite"`
			RenewalIntervalSeconds float64 `json:"renewal_interval_seconds"`
			RenewalIntervalCite    string  `json:"renewal_interval_cite"`
			RecoveringSeconds      float64 `json:"recovering_seconds"`
			RecoveringCite         string  `json:"recovering_cite"`
		} `json:"net_cut"`
	}
	if json.Unmarshal(checks, &c) != nil {
		return probeFenceFacts{}, false
	}
	n := c.NetCut
	f := probeFenceFacts{boundSeconds: n.ServingBoundSeconds, bandSeconds: n.RenewalIntervalSeconds, recoverSeconds: n.RecoveringSeconds}
	return f, n.ServingBoundCite != "" && n.RenewalIntervalCite != "" && n.RecoveringCite != "" &&
		f.bandSeconds > 0 && f.bandSeconds < f.boundSeconds && f.recoverSeconds > 1
}

// probeIOCap is the longest io_seconds the typed read and write take (each
// action's io.runner_deadline_seconds in actions.json, the within_param's
// upper limit: declared/device.go refuses more); 0 when unreadable.
var probeIOCap = readProbeIOCap(actionsJSON)

func readProbeIOCap(desc []byte) int {
	var a struct {
		Actions []struct {
			Action string `json:"action"`
			IO     *struct {
				RunnerDeadlineSeconds int    `json:"runner_deadline_seconds"`
				WithinParam           string `json:"within_param"`
			} `json:"io"`
		} `json:"actions"`
	}
	if json.Unmarshal(desc, &a) != nil {
		return 0
	}
	limit, seen := 0, 0
	for _, x := range a.Actions {
		if x.Action != "v3_op_read" && x.Action != "v3_op_write" {
			continue
		}
		if x.IO == nil || x.IO.WithinParam != "io_seconds" || x.IO.RunnerDeadlineSeconds < 1 {
			return 0
		}
		if seen == 0 || x.IO.RunnerDeadlineSeconds < limit {
			limit = x.IO.RunnerDeadlineSeconds
		}
		seen++
	}
	if seen != 2 {
		return 0
	}
	return limit
}

// declaredIOSeconds is a declared probe's io_seconds: a quarter of the
// period per probe lba (a round of reads and writes that get no answer then
// fits half its tick), at least 1 and at most the actions' own limit
// (capped, the round is shorter still).
func declaredIOSeconds(every, lbas, limit int) int {
	return min(limit, max(1, every/(4*lbas)))
}

// probeCutKey is the cut the series plans around (the failover cell's).
const probeCutKey = "net_cut:host0"

// probePlan is what the series does with one probe of a volume.
type probePlan int

const (
	probeAsUsual    probePlan = iota // no cut of the volume, before the band, or recovered
	probeWait                        // inside the band: none issued until its end
	probeNotOK                       // past the bound, before the heal proven: declared expect not_ok
	probeRecovering                  // after the heal proven, before the first ok: declared expect recovering
)

// probeCut is one cut of host 0 as the history shows it.
type probeCut struct {
	vols     map[string]bool
	invSeq   uint64
	inv      int64 // the fault_apply's invocation (mono_ns)
	at       int64 // its ok completion: the cut proven; -1 while not completed
	healSeq  uint64
	healed   int64           // the fault_restore's ok completion: the heal proven; -1 while not
	firstOK  map[string]bool // volumes with an ok answer completed after the heal
	preBand  map[string]bool // volumes whose pre-band round ran
	restores map[uint64]bool // fault_restore invocations of the key not completed yet
}

// cutView reads host 0's cuts from the history as it grows.
type cutView struct {
	mu   sync.Mutex
	tail historyTail
	cuts []*probeCut
}

// newCutView reads the history from its FIRST record, not its end (a
// historyTail from newHistoryTail would start at the end): a cut, heal or
// first ok recorded before the series started still decides its probes, so
// the series may start after a cut. The first read takes in the whole file
// once; later reads take only what was appended.
func newCutView(path string) (*cutView, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	return &cutView{tail: historyTail{path: path}}, nil
}

func cutVolumes(args map[string]any) map[string]bool {
	raw, _ := args["cut_set"].(string)
	if strings.TrimSpace(raw) == "" {
		raw, _ = args["volumes"].(string)
	}
	out := map[string]bool{}
	for _, v := range strings.Fields(raw) {
		out[v] = true
	}
	return out
}

// read takes in every record appended since the last read.
func (c *cutView) read() error {
	lines, err := c.tail.lines()
	if err != nil {
		return err
	}
	for _, l := range lines {
		var r tr.HistoryRecord
		if json.Unmarshal(l, &r) != nil {
			continue
		}
		var last *probeCut
		if len(c.cuts) > 0 {
			last = c.cuts[len(c.cuts)-1]
		}
		switch {
		case r.Kind == tr.HistoryInvoke && r.Verb == "fault_apply" && r.Args["fault_key"] == probeCutKey:
			c.cuts = append(c.cuts, &probeCut{vols: cutVolumes(r.Args), invSeq: r.Seq, inv: r.MonoNs, at: -1, healed: -1,
				firstOK: map[string]bool{}, preBand: map[string]bool{}, restores: map[uint64]bool{}})
		case last == nil:
		case r.Kind == tr.HistoryComplete && r.Of == last.invSeq:
			if r.Outcome == tr.OutcomeOK {
				last.at = r.MonoNs
			} else {
				c.cuts = c.cuts[:len(c.cuts)-1] // not proven: no cut to plan around
			}
		case r.Kind == tr.HistoryInvoke && r.Verb == "fault_restore" && r.Args["fault_key"] == probeCutKey && last.healed < 0:
			last.restores[r.Seq] = true
		case r.Kind == tr.HistoryComplete && last.restores[r.Of]:
			delete(last.restores, r.Of)
			if r.Outcome == tr.OutcomeOK && last.healed < 0 {
				last.healSeq, last.healed = r.Seq, r.MonoNs
			}
		case r.Kind == tr.HistoryComplete && r.Outcome == tr.OutcomeOK && last.healed >= 0 && last.vols[r.Volume]:
			last.firstOK[r.Volume] = true
		}
	}
	return nil
}

// bandStart is when the cut's band starts on the history's clock: its
// invocation + the serving bound - one renewal interval (the cut lies
// between its invocation and its proof, the holder's last renewal up to
// one interval before the cut).
func (k *probeCut) bandStart(t probeTimes) int64 { return k.inv + int64(t.bound-t.band) }

// probeTimes are the series' times around a cut, on the history's clock.
type probeTimes struct{ bound, band, recover, lead time.Duration }

// plan is what to do with a probe of vol now (clock: the history's,
// read after the history is: the file read takes time): the latest cut of
// vol decides; for probeWait, how long to wait before looking again.
func (c *cutView) plan(vol string, clock func() int64, t probeTimes) (probePlan, time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.read(); err != nil {
		return probeAsUsual, 0, err
	}
	now := clock()
	for i := len(c.cuts) - 1; i >= 0; i-- {
		k := c.cuts[i]
		if !k.vols[vol] {
			continue
		}
		start := k.bandStart(t)
		switch {
		case k.healed >= 0:
			if k.firstOK[vol] || now+int64(t.lead) > k.healed+int64(t.recover) {
				return probeAsUsual, 0, nil
			}
			return probeRecovering, 0, nil
		case now < start:
			return probeAsUsual, 0, nil
		case k.at < 0:
			return probeWait, t.lead / 4, nil // in the band, the proof not seen yet: look again soon
		case now < k.at+int64(t.bound):
			return probeWait, time.Duration(k.at + int64(t.bound) - now), nil
		default:
			return probeNotOK, 0, nil
		}
	}
	return probeAsUsual, 0, nil
}

// preBand is how long from now until vol's pre-band round is due (the
// band's start less lead), for the latest cut of vol whose band has not
// started and whose pre-band round has not run; false when there is none.
func (c *cutView) preBand(vol string, now int64, t probeTimes) (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read() != nil {
		return 0, false
	}
	for i := len(c.cuts) - 1; i >= 0; i-- {
		k := c.cuts[i]
		if !k.vols[vol] {
			continue
		}
		start := k.bandStart(t)
		if k.preBand[vol] || k.healed >= 0 || now >= start {
			return 0, false
		}
		return max(0, time.Duration(start-int64(t.lead)-now)), true
	}
	return 0, false
}

// waitingFor says what a probe of vol waits for: the latest cut of vol's
// proof (pending) or the band's end.
func (c *cutView) waitingFor(vol string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.cuts) - 1; i >= 0; i-- {
		if k := c.cuts[i]; k.vols[vol] {
			if k.at < 0 {
				return fmt.Sprintf("the fault_apply seq %d not completed: its proof pending", k.invSeq)
			}
			return fmt.Sprintf("the band of the fault_apply seq %d", k.invSeq)
		}
	}
	return "no cut"
}

// ranPreBand marks vol's pre-band round of its latest cut as run.
func (c *cutView) ranPreBand(vol string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.cuts) - 1; i >= 0; i-- {
		if c.cuts[i].vols[vol] {
			c.cuts[i].preBand[vol] = true
			return
		}
	}
}

// probeLBAs reads the probe lbas: integers 0 or more, space or comma
// separated, none repeated, at least one.
func probeLBAs(raw string) ([]int, error) {
	var out []int
	for _, f := range strings.Fields(strings.ReplaceAll(raw, ",", " ")) {
		if !digits.MatchString(f) || len(f) > 18 {
			return nil, fmt.Errorf("lba %q is not an integer of 0 or more", f)
		}
		n, _ := strconv.Atoi(f)
		if slices.Contains(out, n) {
			return nil, fmt.Errorf("lba %d is repeated", n)
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, errors.New("no probe lba")
	}
	return out, nil
}

func v3ProbeSeries(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_probe_series: no history (typed operations run only with a run bundle)")
	}
	get := func(k string) string { return optionalParam(act, k) }
	every := probeEverySeconds
	if raw := get("every_seconds"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 3600 {
			return nil, fmt.Errorf("v3_probe_series: every_seconds %q: 1..3600", raw)
		}
		every = n
	}
	duration, err := strconv.Atoi(get("duration_seconds"))
	if err != nil || duration < 1 || duration > sampleMaxSeconds {
		return nil, fmt.Errorf("v3_probe_series: duration_seconds %q: 1..%d (the hard cap)", get("duration_seconds"), sampleMaxSeconds)
	}
	lbas, err := probeLBAs(get("lbas"))
	if err != nil {
		return nil, fmt.Errorf("v3_probe_series: lbas: %w", err)
	}
	loadBlocks := 0
	if raw := get("load_blocks"); raw != "" {
		if loadBlocks, err = strconv.Atoi(raw); err != nil || loadBlocks < 1 {
			return nil, fmt.Errorf("v3_probe_series: load_blocks %q: the load's lba range, 1 or more", raw)
		}
		for _, l := range lbas {
			if l < loadBlocks {
				return nil, fmt.Errorf("v3_probe_series: probe lba %d lies inside the load's lbas 0..%d: the probe lbas must be the series' own", l, loadBlocks-1)
			}
		}
	}
	client := get("probe_client")
	if client == "" {
		client = "probe"
	}
	loadClient := actx.Vars["client"]
	if loadClient == "" {
		loadClient = "c1" // the typed operations' default client (opConfig)
	}
	if client == loadClient {
		return nil, fmt.Errorf("v3_probe_series: probe_client %q is the run's client: the probe lbas need one writer of their own", client)
	}
	vols := strings.Fields(get("volumes"))
	if len(vols) == 0 {
		vols = strings.Fields(actx.Vars[specOrderVar])
	}
	if len(vols) == 0 {
		return nil, errors.New("v3_probe_series: no volumes (and no cluster spec)")
	}
	for _, v := range vols {
		if _, err := loadVolume(actx, v); err != nil {
			return nil, fmt.Errorf("v3_probe_series: %w", err)
		}
	}
	for _, name := range []string{"v3_op_read", "v3_op_write"} {
		if probeHandler(name) == nil {
			return nil, fmt.Errorf("v3_probe_series: no handler for %s", name)
		}
	}
	until := strings.Fields(get("until"))
	lbaList := make([]string, len(lbas))
	for i, l := range lbas {
		lbaList[i] = strconv.Itoa(l)
	}
	if probeIOCap < 1 {
		return nil, errors.New("v3_probe_series: actions.json v3_op_read and v3_op_write state no io runner_deadline_seconds for io_seconds")
	}
	if !probeFenceOK {
		return nil, errors.New("v3_probe_series: product/checks.json net_cut states no cited serving_bound_seconds and renewal_interval_seconds (0 < interval < bound)")
	}
	cuts, err := newCutView(actx.History.Path())
	if err != nil {
		return nil, fmt.Errorf("v3_probe_series: %w", err)
	}
	token := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	watch := newSampleWatch(sessionHistorySize(actx.History), until)
	watch.startToken, watch.startVerb = token, "probe_series"
	decl := map[string]any{"every_seconds": every, "volumes": vols, "lbas": lbas, "client": client, "duration_seconds": duration, "until": until, "start_token": token}
	if loadBlocks > 0 {
		decl["load_blocks"] = loadBlocks
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "probe_series", Result: decl}); err != nil {
		return nil, fmt.Errorf("v3_probe_series: %w", err)
	}

	stop := make(chan struct{})
	p := &prober{actx: actx, node: act.Node, client: client, lbas: lbaList, every: time.Duration(every) * probeSecond, stop: stop,
		rounds: map[string]int{}, skipped: map[string]int{}, fail: make(chan struct{}),
		cuts: cuts, declaredSeconds: declaredIOSeconds(every, len(lbas), probeIOCap), waits: map[string]int{}, notOK: map[string]int{}, recovering: map[string]int{}, preRounds: map[string]int{}, settled: map[string]string{},
		times: probeTimes{bound: time.Duration(probeFence.boundSeconds * float64(probeSecond)), band: time.Duration(probeFence.bandSeconds * float64(probeSecond)),
			recover: time.Duration(probeFence.recoverSeconds * float64(probeSecond)), lead: probeSecond}}
	var wg sync.WaitGroup
	for _, v := range vols {
		wg.Add(1)
		go func(v string) {
			defer wg.Done()
			p.run(ctx, v)
		}(v)
	}
	hard := time.NewTimer(time.Duration(duration) * probeSecond)
	defer hard.Stop()
	poll := time.NewTicker(time.Duration(every) * probeSecond)
	defer poll.Stop()
	stoppedBy := ""
	for stoppedBy == "" {
		select {
		case <-ctx.Done():
			stoppedBy = "context"
		case <-hard.C:
			stoppedBy = "duration"
		case <-p.failed():
			stoppedBy = "runner_error"
		case <-poll.C:
			if len(until) > 0 && watch.poll(actx.History.Path()) {
				stoppedBy = "until"
			}
		}
	}
	close(stop)
	wg.Wait()
	total := 0
	for _, n := range p.rounds {
		total += n
	}
	res := map[string]any{"stopped_by": stoppedBy, "rounds": p.rounds, "skipped_ticks": p.skipped, "start_token": token}
	if len(p.waits) > 0 {
		res["fence_band_waits"] = p.waits
	}
	if len(p.notOK) > 0 {
		res["declared_not_ok"] = p.notOK
	}
	if len(p.recovering) > 0 {
		res["declared_recovering"] = p.recovering
	}
	if len(p.preRounds) > 0 {
		res["pre_band_rounds"] = p.preRounds
	}
	if len(p.settled) > 0 {
		res["settled_unprobed"] = p.settled
	}
	if len(p.errs) > 0 {
		sort.Strings(p.errs)
		res["errors"] = p.errs
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "probe_series_end", Result: res}); err != nil {
		return nil, fmt.Errorf("v3_probe_series: %w", err)
	}
	if len(p.errs) > 0 {
		return nil, fmt.Errorf("v3_probe_series: %s", strings.Join(p.errs, "; "))
	}
	actx.Log("  v3_probe_series: %d rounds, stopped by %s", total, stoppedBy)
	return map[string]string{"value": strconv.Itoa(total)}, nil
}

// prober is one series' state shared by its volumes' rounds.
type prober struct {
	actx   *tr.ActionContext
	node   string
	client string
	lbas   []string // the probe lbas: each its own operation, planned on its own
	every  time.Duration
	stop   chan struct{}

	mu      sync.Mutex
	rounds  map[string]int
	skipped map[string]int
	errs    []string
	fail    chan struct{} // closed at the first runner error (made with the prober)

	cuts            *cutView
	times           probeTimes
	declaredSeconds int // io_seconds of a declared probe: a quarter of the period per probe lba
	waits           map[string]int
	notOK           map[string]int
	recovering      map[string]int
	preRounds       map[string]int
	settled         map[string]string // volumes whose last probe the stop settled unissued, and why
}

func (p *prober) failed() <-chan struct{} { return p.fail }

// fail2 answers a volume's probe error: a runner error ends the series;
// a probe settled at the stop (errProbeSettled) only ends this volume.
func (p *prober) fail2(err error) {
	if !errors.Is(err, errProbeSettled) {
		p.failWith(err)
	}
}

func (p *prober) failWith(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.errs = append(p.errs, err.Error())
	select {
	case <-p.fail:
	default:
		close(p.fail)
	}
}

// op runs one typed probe of one lba on vol with its own copy of the run's
// vars (the volume state an operation updates stays the series' own, never
// published).
func (p *prober) op(ctx context.Context, actx *tr.ActionContext, action, vol, lba string, extra map[string]string) error {
	params := map[string]string{"volume": vol, "lbas": lba, "probe": "true", "client": p.client}
	for k, v := range extra {
		params[k] = v
	}
	if _, err := probeHandler(action)(ctx, actx, tr.Action{Action: action, Node: p.node, Params: params}); err != nil {
		return fmt.Errorf("%s %s: %w", action, vol, err)
	}
	return nil
}

// probe runs action on each probe lba of vol, one operation each (the
// typed action makes one invocation per lba), each planned on its own
// right before it starts: a heal or a band entry while one lba runs
// decides the next lba's declaration.
func (p *prober) probe(ctx context.Context, actx *tr.ActionContext, action, vol string, extra map[string]string) error {
	for _, lba := range p.lbas {
		if err := p.probeLBA(ctx, actx, action, vol, lba, extra); err != nil {
			return err
		}
	}
	return nil
}

// probeLBA runs one probe of one lba of vol as host 0's cut allows
// (cutView.plan): as usual; inside the band, after waiting for its end;
// past the bound and before the heal proven, declared expect not_ok; after
// the heal proven and before the volume's first ok, declared expect
// recovering.
func (p *prober) probeLBA(ctx context.Context, actx *tr.ActionContext, action, vol, lba string, extra map[string]string) error {
	for {
		var planned int64
		clock := func() int64 { planned = p.actx.History.Now(); return planned }
		plan, wait, err := p.cuts.plan(vol, clock, p.times)
		if err != nil {
			return fmt.Errorf("%s %s: the cut's records: %w", action, vol, err)
		}
		expect, count := "", map[string]int(nil)
		switch plan {
		case probeWait:
			p.mu.Lock()
			p.waits[vol]++
			p.mu.Unlock()
			// Stop-aware: the series' stop (its context, its duration, an
			// until, a runner error) ends the wait with no probe: a probe
			// issued now would be inside the band (or before an unseen
			// proof), where no declaration is safe.
			t := time.NewTimer(wait)
			select {
			case <-t.C:
				continue
			case <-p.stop:
				t.Stop()
				p.mu.Lock()
				p.settled[vol] = fmt.Sprintf("stopped while %s waited for host 0's cut (%s): not issued", action, p.cuts.waitingFor(vol))
				p.mu.Unlock()
				return errProbeSettled
			}
		case probeNotOK:
			expect, count = declared.ExpectNotOK, p.notOK
		case probeRecovering:
			expect, count = declared.ExpectRecovering, p.recovering
		}
		e := map[string]string{"planned_mono_ns": strconv.FormatInt(planned, 10)}
		if expect != "" {
			e["expect"], e["io_seconds"] = expect, strconv.Itoa(p.declaredSeconds)
		}
		for k, v := range extra {
			e[k] = v
		}
		if expect == "" {
			return p.op(ctx, actx, action, vol, lba, e)
		}
		p.mu.Lock()
		count[vol]++
		p.mu.Unlock()
		return p.op(ctx, actx, action, vol, lba, e)
	}
}

// errProbeSettled ends a volume's rounds at the series' stop while a probe
// waited for a cut: no probe was issued, and the end record says why
// (settled_unprobed); not a runner error.
var errProbeSettled = errors.New("settled at the stop: no probe issued")

// run is one volume's rounds: read, then write, every every; at the stop,
// the round in flight ends and the probe lbas are read once more. Its
// operations run to their own runner deadlines, whatever the series'
// context (a stop never cuts an operation in half).
func (p *prober) run(ctx context.Context, vol string) {
	local := *p.actx
	local.Vars = make(map[string]string, len(p.actx.Vars))
	for k, v := range p.actx.Vars {
		local.Vars[k] = v
	}
	octx := context.WithoutCancel(ctx)
	ticks := time.NewTicker(p.every)
	defer ticks.Stop()
	for n := 1; ; n++ {
		if err := p.probe(octx, &local, "v3_op_read", vol, nil); err != nil {
			p.fail2(err)
			return
		}
		if err := p.probe(octx, &local, "v3_op_write", vol, map[string]string{"round": "p" + strconv.Itoa(n)}); err != nil {
			p.fail2(err)
			return
		}
		p.mu.Lock()
		p.rounds[vol]++
		p.mu.Unlock()
		// Ticks that queued while the round ran are skipped.
	drain:
		for {
			select {
			case <-ticks.C:
				p.mu.Lock()
				p.skipped[vol]++
				p.mu.Unlock()
			default:
				break drain
			}
		}
		select {
		case <-p.stop:
		default:
			// The next round at the tick, or just before a cut's band
			// when the tick would come later (COVERAGE's gap across it).
			var pre <-chan time.Time
			if d, ok := p.cuts.preBand(vol, p.actx.History.Now(), p.times); ok && d < p.every {
				t := time.NewTimer(d)
				defer t.Stop()
				pre = t.C
			}
			select {
			case <-ticks.C:
				continue
			case <-pre:
				p.cuts.ranPreBand(vol)
				p.mu.Lock()
				p.preRounds[vol]++
				p.mu.Unlock()
				continue
			case <-p.stop:
			}
		}
		if err := p.probe(octx, &local, "v3_op_read", vol, nil); err != nil {
			p.fail2(err)
		}
		return
	}
}
