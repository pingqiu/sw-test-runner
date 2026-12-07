package v3block

// v3_op_weed_volume_add: a second SeaweedFS volume server, how an operator
// adds capacity (L-7's capacity return, its recovery anchor). An operation
// of the environment (verb store_add, Env.StoreAdd), like a store pause:
// no model action commits it and it names no volume.
//
// It makes the server's directory and starts
//
//   weed volume -ip=IP -port=PORT -port.grpc=GRPC_PORT -dir=DIR -master=WEED_MASTER -max=MAX
//
// through the run's ownership launcher (m0-own.sh spawn NAME PORT GRPC_PORT
// -- ...): the launcher refuses when a port already listens, records "pid
// start NAME" in the run's ledger (WORK/owned) before it answers, and
// answers the pid only once that process holds both ports; the teardown
// stops it by that record, like every weed process of the run. The outcome
// is read from the launcher's answer and the ledger, never from a log:
//   - ok: the launcher answered a pid (exit 0): pid, and start from the
//     ledger's line of that pid and name, in the result;
//   - refused: the ledger holds no more lines of NAME after the call than
//     before it: nothing was started (a port in use, a directory that could
//     not be made);
//   - unknown: anything else (a process was recorded but did not answer ok,
//     or the ledger could not be read again); the teardown stops whatever
//     was recorded.
// A ledger that cannot be read before the call starts nothing (an error).
//
// Params: weed (the binary, an absolute path), port, grpc_port, dir (an
// absolute path), weed_master (host:port), max (volume slots, default 8),
// ip (default 127.0.0.1), name (the ledger name, default weed-volume-2);
// own_script, work and owner (params or vars: the run's ledger).

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

func init() {
	// The environment's capacity return: no model action commits it.
	opIDs["store_add"] = "Env.StoreAdd"
}

var (
	weedVolumeName = regexp.MustCompile(`^weed-volume-[a-z0-9-]{1,32}$`)
	hostPort       = regexp.MustCompile(`^[A-Za-z0-9.-]+:[0-9]{1,5}$`)
	weedIP         = regexp.MustCompile(`^[0-9A-Za-z.:-]{1,64}$`)
)

func v3OpWeedVolumeAdd(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	const action = "v3_op_weed_volume_add"
	node, e, err := opConfig(actx, act, action)
	if err != nil {
		return nil, err
	}
	get := func(k string) string { return optionalParam(act, k) }
	weed, dir, master := get("weed"), get("dir"), get("weed_master")
	name, ip, maxSlots := get("name"), get("ip"), get("max")
	if name == "" {
		name = "weed-volume-2"
	}
	if ip == "" {
		ip = "127.0.0.1"
	}
	if maxSlots == "" {
		maxSlots = "8"
	}
	port, perr := strconv.Atoi(get("port"))
	grpc, gerr := strconv.Atoi(get("grpc_port"))
	slots, merr := strconv.Atoi(maxSlots)
	switch {
	case !strings.HasPrefix(weed, "/"):
		return nil, fmt.Errorf("%s: weed %q: the binary's absolute path", action, weed)
	case !strings.HasPrefix(dir, "/") || strings.Contains(dir, ".."):
		return nil, fmt.Errorf("%s: dir %q: an absolute path", action, dir)
	case !hostPort.MatchString(master):
		return nil, fmt.Errorf("%s: weed_master %q: host:port", action, master)
	case perr != nil || port < 1 || port > 65535 || gerr != nil || grpc < 1 || grpc > 65535 || port == grpc:
		return nil, fmt.Errorf("%s: port %q and grpc_port %q: two different ports", action, get("port"), get("grpc_port"))
	case merr != nil || slots < 1 || slots > 100000:
		return nil, fmt.Errorf("%s: max %q: 1..100000", action, maxSlots)
	case !weedVolumeName.MatchString(name):
		return nil, fmt.Errorf("%s: name %q: weed-volume-<id>", action, name)
	case !weedIP.MatchString(ip):
		return nil, fmt.Errorf("%s: ip %q", action, ip)
	case e.ownScript == "" || e.work == "" || e.owner == "":
		return nil, fmt.Errorf("%s: no run ledger (own_script, work, owner): nothing started", action)
	}
	ledger := e.work + "/owned"
	count := func(c context.Context) (int, error) {
		out, stderr, code, err := declared.Call(c, node.Run, fmt.Sprintf("awk -v n=%s '$3 == n { c++ } END { print c+0 }' %s", shellQuote(name), shellQuote(ledger)))
		if err != nil || code != 0 {
			return 0, fmt.Errorf("the ledger %s: exit %d %v %s", ledger, code, err, firstLine(stderr))
		}
		n, cerr := strconv.Atoi(strings.TrimSpace(out))
		if cerr != nil || n < 0 {
			return 0, fmt.Errorf("the ledger %s: count %q", ledger, strings.TrimSpace(out))
		}
		return n, nil
	}
	before, err := count(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: nothing started", action, err)
	}
	argv := []string{weed, "volume", "-ip=" + ip, "-port=" + strconv.Itoa(port), "-port.grpc=" + strconv.Itoa(grpc), "-dir=" + dir, "-master=" + master, "-max=" + strconv.Itoa(slots)}
	args := map[string]any{"process": name, "port": port, "grpc_port": grpc, "dir": dir, "weed_master": master, "max": slots}
	return recordBounded(ctx, actx, e, "store_add", "", args, func(octx context.Context) (string, map[string]any) {
		cmd := "mkdir -p " + shellQuote(dir) + " && bash " + strings.Join(quoteAll(append([]string{e.ownScript, "spawn", e.work, e.owner, name, strconv.Itoa(port), strconv.Itoa(grpc), "--"}, argv...)), " ")
		stdout, stderr, code, err := node.Run(octx, cmd)
		res := map[string]any{}
		pid := lastLine(stdout)
		// The ledger is read again whatever the launch answered, under the
		// ownership calls' own bound (the operation's may be spent).
		rctx, cancel := context.WithTimeout(context.WithoutCancel(octx), declared.OwnershipBound)
		defer cancel()
		if err == nil && code == 0 && digits.MatchString(pid) {
			out, _, lcode, lerr := declared.Call(rctx, node.Run, fmt.Sprintf("awk -v p=%s -v n=%s '$1 == p && $3 == n { s = $2 } END { print s }' %s", pid, shellQuote(name), shellQuote(ledger)))
			start := strings.TrimSpace(out)
			if lerr == nil && lcode == 0 && digits.MatchString(start) {
				res["pid"], res["start"] = pid, start
				return tr.OutcomeOK, res
			}
			res["pid"] = pid
			res["detail"] = "the launcher answered pid " + pid + " but the ledger's line of it could not be read (the teardown stops what was recorded)"
			return tr.OutcomeUnknown, res
		}
		res["detail"] = fmt.Sprintf("launcher exit %d %v: %s", code, err, firstLine(stderr))
		after, cerr := count(rctx)
		switch {
		case cerr != nil:
			res["detail"] = res["detail"].(string) + "; " + cerr.Error() + " after the call: whether it started is not known"
			return tr.OutcomeUnknown, res
		case after == before:
			return tr.OutcomeRefused, res
		default:
			res["detail"] = res["detail"].(string) + "; a process of the name was recorded (the teardown stops it)"
			if digits.MatchString(pid) {
				res["pid"] = pid
			}
			return tr.OutcomeUnknown, res
		}
	})
}
