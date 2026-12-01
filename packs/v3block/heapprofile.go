package v3block

// v3_op_heap_profile: a heap profile of a volume's holder (product/actions.json
// lists it as an exception). A holder built with the lab tag
// swblock_lab_bigvol serves GET /debug/pprof/heap on its existing status
// listener (the --status-addr the attach passed), loopback clients only;
// a release build has no such route (product PR #849; the cites are in the
// exception's entry). The runner GETs it from that listener with curl. When
// the holder's current host lives in a network namespace (T8's host 0, the
// volume's netns field, the {{volume.netns}} / {{process.netns}} of the
// declared holder actions), the GET runs inside it as those actions' reads
// do (ip netns exec <netns> sh -c '<command>', declared.InNetns): the
// listener is on that namespace's loopback. Otherwise it runs in the root
// namespace. A namespace name ip netns would not take is refused, nothing
// asked. The identity reads stay in the root namespace (/proc is the
// machine's). It maps the product's answer:
//
//   ok       HTTP 200 and the body a complete gzip stream (gzip -t; a pprof
//            profile is gzip-compressed) of more than 0 bytes, saved as
//            WORK/log/heap-profile/heap-<volume>-<pid>-<ns>.pprof; its path,
//            size and the holder's identity (pid, start) recorded. The
//            identity is read before and after the GET: the same process.
//   refused  404 (no route: a release build, or a product without the
//            route), 403 (the route's loopback refusal), or nothing asked
//            (no holder identity recorded, or it is not running, or a
//            malformed namespace name).
//   unknown  anything else: a curl failure (timeout, connection), another
//            status, a 200 whose body is short or not a complete gzip
//            stream, another process at the pid after the GET.
//
// The body is written under a temporary name and renamed to the profile
// only when complete; nothing is deleted. Params: volume, gc (true: ?gc=1,
// a full GC first, the product page's form for live allocations),
// timeout_seconds (60, curl's --max-time). Recorded as an operation of the
// environment (verb heap_profile, Env.HeapProfile) on the volume; its args
// name the status address, gc and, when it has one, the host's netns.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

func init() {
	// No model action: a diagnostic read of the holder process, the
	// environment's as a CPU profile is.
	opIDs["heap_profile"] = "Env.HeapProfile"
}

func v3OpHeapProfile(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	const name = "v3_op_heap_profile"
	gc := true
	if g := optionalParam(act, "gc"); g != "" {
		b, err := strconv.ParseBool(g)
		if err != nil {
			return nil, fmt.Errorf("%s: gc %q is not true or false", name, g)
		}
		gc = b
	}
	node, e, v, err := opBegin(actx, act, name)
	if err != nil {
		return nil, err
	}
	if e.work == "" {
		return nil, fmt.Errorf("%s: work is required (params or vars): the profile is saved under WORK/log/heap-profile", name)
	}
	limit := actions.ParseInt(optionalParam(act, "timeout_seconds"), 60)
	if v.Cur < 0 || v.Cur >= len(v.Hosts) {
		return nil, fmt.Errorf("%s: volume %s has no current host", name, v.Name)
	}
	h := v.Hosts[v.Cur]
	url := "http://" + h.Status + "/debug/pprof/heap"
	if gc {
		url += "?gc=1"
	}
	args := map[string]any{"status_addr": h.Status, "gc": gc}
	if h.Netns != "" {
		args["netns"] = h.Netns
	}
	pid, start := v.PID, v.PIDStart
	return recordBounded(ctx, actx, e, "heap_profile", v.Name, args, func(ctx context.Context) (string, map[string]any) {
		if !digits.MatchString(pid) || !digits.MatchString(start) {
			return tr.OutcomeRefused, map[string]any{"detail": "no holder identity recorded: nothing asked"}
		}
		res := map[string]any{"pid": pid, "pid_start": start}
		// Not hostNode: it falls back to the root namespace on a name it
		// cannot use, and this GET must reach the holder's own listener.
		hn, nerr := declared.InNetns(node, h.Netns)
		if nerr != nil {
			res["detail"] = "the holder's host namespace: " + nerr.Error() + ": nothing asked"
			return tr.OutcomeRefused, res
		}
		if got, state := procStart(ctx, node, pid); state != procRunning || got != start {
			if state == procUnreadable {
				res["detail"] = "the holder's identity could not be read: nothing asked"
			} else {
				res["detail"] = "the holder (pid " + pid + ", start " + start + ") is not running: nothing asked"
			}
			return tr.OutcomeRefused, res
		}
		dir := e.work + "/log/heap-profile"
		path := fmt.Sprintf("%s/heap-%s-%s-%d.pprof", dir, v.Name, pid, nowFn().UnixNano())
		body := path + ".body"
		// One shell: the GET, its status, and the body's integrity; the
		// complete profile renamed into place.
		cmd := fmt.Sprintf(`mkdir -p %[1]s || exit 3; c=$(curl -s -m %[2]d -o %[3]s -w '%%{http_code}' %[4]s); r=$?; g=1; s=0; `+
			`if [ -f %[3]s ]; then s=$(stat -c %%s -- %[3]s); gzip -t -- %[3]s 2>/dev/null && g=0; fi; `+
			`if [ "$r" = 0 ] && [ "$c" = 200 ] && [ "$g" = 0 ] && [ "$s" -gt 0 ]; then mv -f -- %[3]s %[5]s || g=2; fi; echo "$r ${c:-000} $g $s"`,
			shellQuote(dir), limit, shellQuote(body), shellQuote(url), shellQuote(path))
		stdout, stderr, code, err := hn.Run(ctx, cmd)
		f := strings.Fields(stdout)
		if err != nil || code != 0 || len(f) != 4 {
			res["detail"] = fmt.Sprintf("the fetch's answer is unreadable (exit %d): %s %s", code, firstLine(stdout), firstLine(stderr))
			return tr.OutcomeUnknown, res
		}
		curlExit, status, gz, size := f[0], f[1], f[2], f[3]
		n, nerr := strconv.ParseInt(size, 10, 64)
		if st, serr := strconv.Atoi(status); serr == nil {
			res["http_status"] = st
		}
		switch {
		case curlExit != "0":
			res["detail"] = "curl exit " + curlExit + " (28: timeout, 7: no connection)"
			return tr.OutcomeUnknown, res
		case status == "404":
			res["detail"] = "404: the holder serves no heap profile route (a build without the lab tag swblock_lab_bigvol, or a product without the route): nothing taken"
			return tr.OutcomeRefused, res
		case status == "403":
			res["detail"] = "403: the route refused a non-loopback client: nothing taken"
			return tr.OutcomeRefused, res
		case status != "200":
			res["detail"] = "HTTP " + status
			return tr.OutcomeUnknown, res
		case gz == "2":
			res["detail"] = "a complete profile, not renamed into place: " + body
			return tr.OutcomeUnknown, res
		case gz != "0" || nerr != nil || n <= 0:
			res["detail"] = fmt.Sprintf("HTTP 200 but the body (%s bytes, kept at %s) is not a complete gzip stream", size, body)
			return tr.OutcomeUnknown, res
		}
		// The same process before and after: the profile is the recorded holder's.
		if got, state := procStart(ctx, node, pid); state != procRunning || got != start {
			res["detail"] = fmt.Sprintf("the holder's identity changed or could not be read after the GET (state %s): the profile at %s is not known to be its", state, path)
			return tr.OutcomeUnknown, res
		}
		res["path"], res["size_bytes"] = path, n
		return tr.OutcomeOK, res
	})
}
