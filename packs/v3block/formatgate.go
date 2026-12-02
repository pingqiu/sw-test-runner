package v3block

// The format gate's operator commands (product #933, the v1.1 format
// switched on by the operator): v3_op_finalize_format, one `sw-block cluster
// finalize-format`, and v3_op_retire_host, one `sw-block cluster
// retire-host`. Each is a Go handler (an exception in actions.json) because
// the refusal is told from the other answers of the same exit only by the
// product's text, which the pinned product does not have yet: once the pin
// holds #933 both are declarable with an exit_code judge whose table row
// matches that text (message_contains) and refused_before_change.
//
// The answers, read at #933's head (f78d55a8):
//   finalize-format (cmd/sw-block/cluster_format.go:48-76, :109-114):
//     exit 0 "format level N finalized: v1.0.x binaries now refuse this
//     cluster's stores" (raised now) or "format level N (already finalized;
//     nothing written)"; exit 1 "sw-block: cluster finalize-format: <the
//     master's message>" for a refusal, a failed durable write
//     (Unavailable) and an unreachable master alike; exit 2 usage or a bad
//     level (InvalidArgument), nothing sent or written.
//     The refusal's message (core/host/master/format_gate.go:187-189,
//     :166-180) names each registered host that does not read level 1:
//     "<server> (no report)" or "<server> (process <p> of <vol> (reads
//     level N)[, ...])", sorted, joined by ", ". It is refused before any
//     write (format_gate.go:222-224, before attest.finalize at :225).
//   retire-host (cmd/sw-block/cluster_format.go:80-105): exit 0 "host <id>
//     retired"; exit 1 "sw-block: cluster retire-host: <message>", every
//     master refusal beginning "retire refused: " (format_gate.go:240-253),
//     each before RemoveNode (:254); exit 2 usage.
// A typed action maps the answer to ok / refused / unknown; it never reads
// a log. Nothing here judges: the checkers (UP) read the recorded fields.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
)

func init() {
	opIDs["finalize_format"] = "FormatGate.Finalize"
	opIDs["retire_host"] = "FormatGate.RetireHost"
}

var (
	finalizeRaisedRE  = regexp.MustCompile(`^format level (\d+) finalized: v1\.0\.x binaries now refuse this cluster's stores\r?$`)
	finalizeAlreadyRE = regexp.MustCompile(`^format level (\d+) \(already finalized; nothing written\)\r?$`)
	finalizeRefusedRE = regexp.MustCompile(`^sw-block: cluster finalize-format: (format finalize refused: registered hosts do not read format level 1: (.+); upgrade each one, or retire it \(sw-block cluster retire-host\))\r?$`)
	retireOKRE        = regexp.MustCompile(`^host (\S+) retired\r?$`)
	retireRefusedRE   = regexp.MustCompile(`^sw-block: cluster retire-host: (retire refused: .*?)\r?$`)
	retireHoldsRE     = regexp.MustCompile(`^retire refused: host "([^"]+)" holds a lease or an assignment for volumes (.+); move them first$`)
	serverIDRE        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// splitHosts splits the refusal's host list at the commas outside
// parentheses: each item is "<server> (...)".
func splitHosts(list string) []string {
	var out []string
	depth, from := 0, 0
	for i := 0; i < len(list); i++ {
		switch list[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 && strings.HasPrefix(list[i:], ", ") {
				out = append(out, list[from:i])
				from = i + 2
			}
		}
	}
	return append(out, list[from:])
}

// finalizeFormatOutcome maps one finalize-format answer to the history's
// outcome and result: ok with format_level and already; refused with
// reason hosts_too_old and the servers it names (hosts_too_old, and those
// with no report, hosts_no_report), or reason refused_locally (exit 2);
// every other answer unknown.
func finalizeFormatOutcome(exit int, stdout, stderr string) (string, map[string]any) {
	res := map[string]any{"exit": exit}
	errLine := strings.TrimSpace(firstLine(strings.TrimSpace(stderr)))
	switch exit {
	case 0:
		first := firstLine(stdout)
		for _, c := range []struct {
			re      *regexp.Regexp
			already bool
		}{{finalizeRaisedRE, false}, {finalizeAlreadyRE, true}} {
			if m := c.re.FindStringSubmatch(first); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil {
					res["format_level"], res["already"] = n, c.already
					return tr.OutcomeOK, res
				}
			}
		}
		res["detail"] = "the answer names no format level: " + strings.TrimSpace(first)
		return tr.OutcomeUnknown, res
	case 1:
		m := finalizeRefusedRE.FindStringSubmatch(strings.TrimRight(strings.TrimSpace(stderr), "\r"))
		if m == nil {
			res["detail"] = errLine
			return tr.OutcomeUnknown, res
		}
		hosts, none := []string{}, []string{}
		for _, item := range splitHosts(m[2]) {
			server, rest, ok := strings.Cut(item, " (")
			if !ok || !serverIDRE.MatchString(server) || !strings.HasSuffix(rest, ")") {
				res["detail"] = "the refusal names a host that does not parse: " + item
				return tr.OutcomeUnknown, res
			}
			hosts = append(hosts, server)
			if rest == "no report)" {
				none = append(none, server)
			}
		}
		res["reason"], res["hosts_too_old"], res["hosts_no_report"], res["detail"] = "hosts_too_old", hosts, none, m[1]
		return tr.OutcomeRefused, res
	case 2:
		res["reason"], res["detail"] = "refused_locally", errLine
		return tr.OutcomeRefused, res
	}
	res["detail"] = errLine
	return tr.OutcomeUnknown, res
}

// retireHostOutcome maps one retire-host answer of server: ok when the
// answer names server; refused for every master "retire refused: " answer
// (reason holds_work with its volumes, else refused) and for exit 2
// (refused_locally); every other answer unknown.
func retireHostOutcome(server string, exit int, stdout, stderr string) (string, map[string]any) {
	res := map[string]any{"exit": exit}
	errLine := strings.TrimSpace(firstLine(strings.TrimSpace(stderr)))
	switch exit {
	case 0:
		first := strings.TrimSpace(firstLine(stdout))
		if m := retireOKRE.FindStringSubmatch(first); m != nil && m[1] == server {
			return tr.OutcomeOK, res
		}
		res["detail"] = "the answer does not name " + server + ": " + first
		return tr.OutcomeUnknown, res
	case 1:
		m := retireRefusedRE.FindStringSubmatch(errLine)
		if m == nil {
			res["detail"] = errLine
			return tr.OutcomeUnknown, res
		}
		res["reason"], res["detail"] = "refused", m[1]
		if h := retireHoldsRE.FindStringSubmatch(m[1]); h != nil && h[1] == server {
			res["reason"], res["volumes"] = "holds_work", strings.Split(h[2], ", ")
		}
		return tr.OutcomeRefused, res
	case 2:
		res["reason"], res["detail"] = "refused_locally", errLine
		return tr.OutcomeRefused, res
	}
	res["detail"] = errLine
	return tr.OutcomeUnknown, res
}

// v3OpFinalizeFormat is v3_op_finalize_format: one `sw-block cluster
// finalize-format --master <master>`, recorded as verb finalize_format.
func v3OpFinalizeFormat(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_finalize_format")
	if err != nil {
		return nil, err
	}
	return recordBounded(ctx, actx, e, "finalize_format", "", map[string]any{}, func(ctx context.Context) (string, map[string]any) {
		argv := []string{"cluster", "finalize-format", "--master", e.master}
		stdout, stderr, code, err := node.Run(ctx, e.cliEnv()+shellQuote(e.cli())+" "+strings.Join(quoteAll(argv), " "))
		if err != nil {
			return tr.OutcomeUnknown, map[string]any{"detail": "the command did not run to an answer: " + err.Error()}
		}
		return finalizeFormatOutcome(code, stdout, stderr)
	})
}

// v3OpRetireHost is v3_op_retire_host: one `sw-block cluster retire-host
// --server S --confirm S`, recorded as verb retire_host with args.server.
func v3OpRetireHost(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_retire_host")
	if err != nil {
		return nil, err
	}
	server := optionalParam(act, "server")
	return recordBounded(ctx, actx, e, "retire_host", "", map[string]any{"server": server}, func(ctx context.Context) (string, map[string]any) {
		if !serverIDRE.MatchString(server) {
			return tr.OutcomeRefused, map[string]any{"reason": "refused_locally", "detail": fmt.Sprintf("server %q is not a server id: nothing sent", server)}
		}
		argv := []string{"cluster", "retire-host", "--master", e.master, "--server", server, "--confirm", server}
		stdout, stderr, code, err := node.Run(ctx, e.cliEnv()+shellQuote(e.cli())+" "+strings.Join(quoteAll(argv), " "))
		if err != nil {
			return tr.OutcomeUnknown, map[string]any{"detail": "the command did not run to an answer: " + err.Error()}
		}
		return retireHostOutcome(server, code, stdout, stderr)
	})
}
