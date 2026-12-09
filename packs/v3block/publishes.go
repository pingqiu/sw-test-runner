package v3block

// The master's re-admissions of a holder (v3_master_publishes). A holder
// its unit relaunched inside a network cut serves again only once the
// blockmaster publishes its new endpoint (core/authority: "authority
// published replica R epoch=E endpoint_version=N (REASON)"). The publish is
// logged by the blockmaster only; this read turns each logged publish into
// one history record, holder_readmit, so that a checker (NH's V1) can judge
// "a relaunched holder acknowledges only after its re-admission" without a
// hand check of the log.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// publishLine is one blockmaster publish, after grep -n's "LINE:" prefix.
var publishLine = regexp.MustCompile(`^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d{6}) blockmaster: volume=(\S+) authority published replica (\S+) epoch=(\d+) endpoint_version=(\d+) \((\w+)\)$`)

// publishLineVar holds the last blockmaster log line a publish read
// recorded: a later read records only the lines after it.
const publishLineVar = "master_publish_line"

type masterPublish struct {
	line, epoch, version        int
	wallNs                      int64
	stamp, volume, replica, why string
}

// v3_master_publishes: one read of the blockmaster's publish lines.
func v3MasterPublishes(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_master_publishes")
	if err != nil {
		return nil, err
	}
	return e.masterPublishes(ctx, actx, node, optionalParam(act, "read"))
}

// masterPublishes reads WORK/log/blockmaster.log's publish lines and the
// host clock in one command, bracketed by History.Now before and after it:
// a wall time maps to the bracket's middle within u (readmit_ts_u), the
// unit read's method (readUnits). Every new line is parsed before any is
// recorded; a malformed one, an unreadable log or clock fail the read,
// which marks the run's unit evidence incomplete (unitEvidenceVar) and
// leaves no completion record. A whole read leaves its completion record
// under its name (param read), which v3_judgeable requires.
func (e opEnv) masterPublishes(ctx context.Context, actx *tr.ActionContext, node runner, read string) (_ map[string]string, err error) {
	if read == "" {
		return nil, fmt.Errorf("v3_master_publishes: no read name (param read): a read the judge phase cannot require")
	}
	defer func() {
		if err != nil {
			actx.Vars[unitEvidenceVar] = err.Error()
		}
	}()
	cmd := fmt.Sprintf(`f=%s/log/blockmaster.log
[ -r "$f" ] || { echo "no readable $f" >&2; exit 3; }
echo "now=$(date +%%s%%N) tz=$(date +%%z)"
grep -n 'authority published replica' "$f"; [ $? -le 1 ] || exit 3
exit 0`, shellQuote(e.work))
	before := actx.History.Now()
	out, stderr, code, rerr := node.Run(ctx, cmd)
	after := actx.History.Now()
	if rerr != nil || code != 0 {
		return nil, fmt.Errorf("v3_master_publishes: the blockmaster log unreadable (exit %d): %s", code, firstLine(stderr))
	}
	hist, u := before+(after-before)/2, after-before
	done, _ := strconv.Atoi(actx.Vars[publishLineVar])
	pubs, nowNs, err := parsePublishes(out, done)
	if err != nil {
		return nil, fmt.Errorf("v3_master_publishes: %w", err)
	}
	last := done
	for _, p := range pubs {
		rec := map[string]any{"volume": p.volume, "replica": p.replica, "epoch": p.epoch, "endpoint_version": p.version, "reason": p.why,
			"readmit_ts": hist - (nowNs - p.wallNs), "readmit_ts_u": u, "line": p.line, "source": "blockmaster.log"}
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_readmit", Volume: p.volume, Result: rec}); err != nil {
			return nil, err
		}
		actx.Log("  holder_readmit(%s): replica %s epoch %d endpoint_version %d (%s)", p.volume, p.replica, p.epoch, p.version, p.why)
		last = p.line
	}
	actx.Vars[publishLineVar] = strconv.Itoa(last)
	actx.Vars[unitReadVar(read)] = strconv.Itoa(len(pubs))
	return map[string]string{"value": tr.OutcomeOK, "publishes": strconv.Itoa(len(pubs))}, ctx.Err()
}

// parsePublishes reads the command's answer: the clock sample line
// ("now=NS tz=+HHMM") and grep -n's publish lines, keeping those after
// line done. A line that is not a whole publish is an error, never skipped.
func parsePublishes(out string, done int) ([]masterPublish, int64, error) {
	var nowNs int64
	var loc *time.Location
	var pubs []masterPublish
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if strings.HasPrefix(l, "now=") {
			f := strings.Fields(l)
			if len(f) != 2 || !strings.HasPrefix(f[1], "tz=") {
				return nil, 0, fmt.Errorf("host clock %q", l)
			}
			n, err := strconv.ParseInt(strings.TrimPrefix(f[0], "now="), 10, 64)
			z, zerr := time.Parse("-0700", strings.TrimPrefix(f[1], "tz="))
			if err != nil || zerr != nil || n <= 0 {
				return nil, 0, fmt.Errorf("host clock %q", l)
			}
			nowNs, loc = n, z.Location()
			continue
		}
		no, rest, ok := strings.Cut(l, ":")
		line, err := strconv.Atoi(no)
		if !ok || err != nil {
			return nil, 0, fmt.Errorf("publish line %q", l)
		}
		if line <= done {
			continue
		}
		m := publishLine.FindStringSubmatch(rest)
		if m == nil {
			return nil, 0, fmt.Errorf("malformed publish line %d: %q", line, rest)
		}
		p := masterPublish{line: line, stamp: m[1], volume: m[2], replica: m[3], why: m[6]}
		p.epoch, _ = strconv.Atoi(m[4])
		p.version, _ = strconv.Atoi(m[5])
		pubs = append(pubs, p)
	}
	if loc == nil {
		return nil, 0, fmt.Errorf("no host clock sample in the answer")
	}
	for i := range pubs {
		// The blockmaster logs in the host's local zone (the clock line's).
		t, err := time.ParseInLocation("2006/01/02 15:04:05.000000", pubs[i].stamp, loc)
		if err != nil {
			return nil, 0, fmt.Errorf("publish line %d: %w", pubs[i].line, err)
		}
		pubs[i].wallNs = t.UnixNano()
	}
	return pubs, nowNs, nil
}
