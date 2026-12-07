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

import (
	"context"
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
)

const (
	// probeEverySeconds is the default period of the probe series (the spec's 10 s).
	probeEverySeconds = 10
	// probePollMillis is how often the series looks for its until verbs.
	probePollMillis = 1000
)

var (
	// probeSecond is the series' unit of time (tests shorten it).
	probeSecond = time.Second
	// probeHandler is the typed operation a probe runs (read when called,
	// so a test's installed handlers count).
	probeHandler = func(name string) tr.ActionHandlerFunc { return genHandlers[name] }
)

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
	p := &prober{actx: actx, node: act.Node, client: client, lbas: strings.Join(lbaList, " "), every: time.Duration(every) * probeSecond, stop: stop,
		rounds: map[string]int{}, skipped: map[string]int{}, fail: make(chan struct{})}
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
	poll := time.NewTicker(min(time.Duration(probePollMillis)*time.Millisecond, time.Duration(every)*probeSecond))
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
	lbas   string
	every  time.Duration
	stop   chan struct{}

	mu      sync.Mutex
	rounds  map[string]int
	skipped map[string]int
	errs    []string
	fail    chan struct{} // closed at the first runner error (made with the prober)
}

func (p *prober) failed() <-chan struct{} { return p.fail }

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

// op runs one typed probe on vol with its own copy of the run's vars (the
// volume state an operation updates stays the series' own, never published).
func (p *prober) op(ctx context.Context, actx *tr.ActionContext, action, vol string, extra map[string]string) error {
	params := map[string]string{"volume": vol, "lbas": p.lbas, "probe": "true", "client": p.client}
	for k, v := range extra {
		params[k] = v
	}
	if _, err := probeHandler(action)(ctx, actx, tr.Action{Action: action, Node: p.node, Params: params}); err != nil {
		return fmt.Errorf("%s %s: %w", action, vol, err)
	}
	return nil
}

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
		if err := p.op(octx, &local, "v3_op_read", vol, nil); err != nil {
			p.failWith(err)
			return
		}
		if err := p.op(octx, &local, "v3_op_write", vol, map[string]string{"round": "p" + strconv.Itoa(n)}); err != nil {
			p.failWith(err)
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
			select {
			case <-ticks.C:
				continue
			case <-p.stop:
			}
		}
		if err := p.op(octx, &local, "v3_op_read", vol, nil); err != nil {
			p.failWith(err)
		}
		return
	}
}
