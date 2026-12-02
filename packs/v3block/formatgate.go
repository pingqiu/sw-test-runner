package v3block

// The format gate's operator commands (product #933, the v1.1 format
// switched on by the operator): v3_op_finalize_format, one `sw-block cluster
// finalize-format --json`, and v3_op_retire_host, one `sw-block cluster
// retire-host`. Each is a Go handler (an exception in actions.json). The
// pin (e974f966) holds the typed answers (#939), so the finalize could now be
// declared with an exit_code judge and a JSON result decode; it is not yet.
//
// Only typed fields decide (the rows 5-6 rule): the exit code and the
// --json answer, never the message text, which is recorded as detail.
//
// The answers, read at the pin e974f966 (cluster_format.go unchanged there
// since #939's merge fc08b24d but for the added format-level subcommand):
//   finalize-format (cmd/sw-block/cluster_format.go runClusterFinalizeFormat,
//   finalizeExit*): exit 0 finalized or already, 2 the master refused, 75
//   transient (the master unreachable, a deadline), 1 any other failure (a
//   failed durable write, Internal; a usage error, reason "usage", nothing
//   sent). --json prints one shape for every outcome: {result (finalized,
//   already, refused, unavailable, failed), reason (the master's typed
//   reason, FORMAT_HOSTS_TOO_OLD for the hosts refusal; else the gRPC code,
//   "" on success), hosts [{server, reported}] (the refused hosts, from the
//   refusal's typed metadata), format_level, message}. The refusal is given
//   before any write (core/host/master/format_gate.go FinalizeFormat).
//   retire-host (runClusterRetireHost, at seaweed-block main 00916176): the
//   same exit codes as finalize-format's, 0 retired, 2 refused (the master's
//   typed reason HOST_HOLDS_WORK for a host that still holds a lease or an
//   assignment, before anything is removed), 75 unavailable, 1 any other
//   failure, a usage error included; --json prints {result (retired,
//   refused, unavailable, failed), reason, server, volumes (the held ones,
//   from the refusal's typed metadata), message}.
// A typed action maps the answer to ok / refused / unknown; it never reads
// a log. Nothing here judges: the checkers (UP) read the recorded fields.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

func init() {
	opIDs["finalize_format"] = "FormatGate.Finalize"
	opIDs["retire_host"] = "FormatGate.Retire"
}

var serverIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// finalizeJSON is finalize-format's --json answer (cmd/sw-block/
// cluster_format.go finalizeAnswer).
type finalizeJSON struct {
	Result string `json:"result"`
	Reason string `json:"reason"`
	Hosts  []struct {
		Server   string `json:"server"`
		Reported string `json:"reported"`
	} `json:"hosts"`
	FormatLevel *int   `json:"format_level"`
	Message     string `json:"message"`
}

// previewJSON is the typed answer of `force-move --dry-run --json`
// (cmd/sw-block/workspace.go workspaceForceMoveAnswer): admitted must be
// present and boolean.
type previewJSON struct {
	Admitted *bool  `json:"admitted"`
	Until    string `json:"until"`
	Code     string `json:"code"`
	Reason   string `json:"reason"`
}

// finalizeTypedReason is the master's typed reason of the hosts refusal
// (core/rpc/lifecycleclient ReasonFormatHostsTooOld).
const finalizeTypedReason = "FORMAT_HOSTS_TOO_OLD"

// finalizeFormatOutcome maps one finalize-format --json answer: exit 0 ok
// with format_level and already (result finalized or already, a level in
// the answer); exit 2 refused, reason hosts_too_old with the hosts named
// (hosts_too_old) and what each reported (hosts_reported, data only) when
// the typed reason is FORMAT_HOSTS_TOO_OLD, else reason refused; exit 1
// with reason usage refused locally (nothing sent); every other answer
// unknown. result and typed_reason record the answer's own fields.
func finalizeFormatOutcome(exit int, stdout, stderr string) (string, map[string]any) {
	res := map[string]any{"exit": exit}
	var a finalizeJSON
	decoded := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &a) == nil && a.Result != ""
	if decoded {
		res["result"] = a.Result
		if a.Reason != "" {
			res["typed_reason"] = a.Reason
		}
		if a.Message != "" {
			res["detail"] = a.Message
		}
	} else if d := strings.TrimSpace(firstLine(strings.TrimSpace(stderr))); d != "" {
		res["detail"] = d
	}
	switch exit {
	case 0:
		if !decoded || (a.Result != "finalized" && a.Result != "already") || a.FormatLevel == nil {
			delete(res, "detail")
			res["detail"] = "the --json answer is not a finalized or already answer with a level: " + firstLine(stdout)
			return tr.OutcomeUnknown, res
		}
		delete(res, "detail")
		res["format_level"], res["already"] = *a.FormatLevel, a.Result == "already"
		return tr.OutcomeOK, res
	case 2:
		res["reason"] = "refused"
		if decoded && a.Reason == finalizeTypedReason {
			hosts, reported := []string{}, map[string]string{}
			for _, h := range a.Hosts {
				hosts = append(hosts, h.Server)
				reported[h.Server] = h.Reported
			}
			res["reason"], res["hosts_too_old"], res["hosts_reported"] = "hosts_too_old", hosts, reported
		}
		return tr.OutcomeRefused, res
	case 1:
		if decoded && a.Result == "failed" && a.Reason == "usage" {
			res["reason"] = "refused_locally"
			return tr.OutcomeRefused, res
		}
	}
	return tr.OutcomeUnknown, res
}

// retireJSON is retire-host's --json answer (cmd/sw-block/cluster_format.go
// retireAnswer at seaweed-block main 00916176).
type retireJSON struct {
	Result  string   `json:"result"`
	Reason  string   `json:"reason"`
	Server  string   `json:"server"`
	Volumes []string `json:"volumes"`
	Message string   `json:"message"`
}

// retireTypedReason is the master's typed reason of a retire refused for a
// host that still holds work (core/rpc/lifecycleclient ReasonHostHoldsWork).
const retireTypedReason = "HOST_HOLDS_WORK"

// retireHostOutcome maps one retire-host --json answer: exit 0 ok when
// result is retired for this server; exit 2 refused, reason holds_work with
// the held volumes when the typed reason is HOST_HOLDS_WORK, else reason
// refused; exit 1 with reason usage refused locally (nothing sent); every
// other answer unknown (75 unavailable, 1 a failure). result and
// typed_reason record the answer's own fields; the message is detail only.
func retireHostOutcome(server string, exit int, stdout, stderr string) (string, map[string]any) {
	res := map[string]any{"exit": exit}
	var a retireJSON
	decoded := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &a) == nil && a.Result != ""
	if decoded {
		res["result"] = a.Result
		if a.Reason != "" {
			res["typed_reason"] = a.Reason
		}
		if a.Message != "" {
			res["detail"] = a.Message
		}
	} else if d := strings.TrimSpace(firstLine(strings.TrimSpace(stderr))); d != "" {
		res["detail"] = d
	}
	switch exit {
	case 0:
		if decoded && a.Result == "retired" && a.Server == server {
			delete(res, "detail")
			return tr.OutcomeOK, res
		}
		res["detail"] = "the --json answer is not a retired answer for " + server + ": " + firstLine(stdout)
		return tr.OutcomeUnknown, res
	case 2:
		res["reason"] = "refused"
		if decoded && a.Reason == retireTypedReason {
			res["reason"], res["volumes"] = "holds_work", append([]string{}, a.Volumes...)
		}
		return tr.OutcomeRefused, res
	case 1:
		if decoded && a.Result == "failed" && a.Reason == "usage" {
			res["reason"] = "refused_locally"
			return tr.OutcomeRefused, res
		}
	}
	return tr.OutcomeUnknown, res
}

// forcePreviewTypedOutcome maps one `force-move --dry-run --json` answer
// (cmd/sw-block/workspace.go workspacePreview with an answer, product #939):
// exit 0 with the typed answer: admitted ok; not admitted refused (the
// master would refuse the move now), the barrier (reason barrier,
// admissible_at_ns) from the typed until, else reason refused; a failed
// preview call by its exit code (1 refused, 2 refused locally, 5 not
// authorized, else unknown). The master's typed reason, when the answer
// carries one, is typed_reason; the preview's reason text is never read.
func forcePreviewTypedOutcome(exit int, stdout, stderr string) (string, map[string]any) {
	res := map[string]any{"exit": exit, "answer": "json"}
	var a previewJSON
	decoded := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &a) == nil
	if decoded {
		res["code"] = a.Code
		if a.Reason != "" {
			res["typed_reason"] = a.Reason
		}
	}
	if exit == 0 {
		// Only an answer that carries a boolean admitted is a typed
		// preview: {}, null, an unrelated object or a wrong type decode
		// (or not) without one, and are no refusal.
		if !decoded || a.Admitted == nil {
			res["detail"] = "the --json answer carries no boolean admitted: " + firstLine(stdout)
			return tr.OutcomeUnknown, res
		}
		if *a.Admitted {
			return tr.OutcomeOK, res
		}
		res["reason"] = "refused"
		if a.Until != "" {
			if t, err := time.Parse(time.RFC3339Nano, a.Until); err == nil {
				res["reason"], res["admissible_at_ns"] = forceBarrierReason, t.UnixNano()
			}
		}
		return tr.OutcomeRefused, res
	}
	res["detail"] = strings.TrimSpace(firstLine(strings.TrimSpace(stderr)))
	switch exit {
	case 1:
		res["reason"] = "refused"
		return tr.OutcomeRefused, res
	case 2:
		res["reason"] = "refused_locally"
		return tr.OutcomeRefused, res
	case 5:
		res["reason"] = "not_authorized"
		return tr.OutcomeRefused, res
	}
	return tr.OutcomeUnknown, res
}

// v3OpFinalizeFormat is v3_op_finalize_format: one `sw-block cluster
// finalize-format --master <master> --json`, recorded as verb
// finalize_format.
func v3OpFinalizeFormat(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_finalize_format")
	if err != nil {
		return nil, err
	}
	return recordBounded(ctx, actx, e, "finalize_format", "", map[string]any{}, func(ctx context.Context) (string, map[string]any) {
		argv := []string{"cluster", "finalize-format", "--master", e.master, "--json"}
		stdout, stderr, code, err := node.Run(ctx, e.cliEnv()+shellQuote(e.cli())+" "+strings.Join(quoteAll(argv), " "))
		if err != nil {
			return tr.OutcomeUnknown, map[string]any{"detail": "the command did not run to an answer: " + err.Error()}
		}
		return finalizeFormatOutcome(code, stdout, stderr)
	})
}

// v3OpRetireHost is v3_op_retire_host: one `sw-block cluster retire-host
// --server S --confirm S --json`, recorded as verb retire_host with
// args.server.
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
		argv := []string{"cluster", "retire-host", "--master", e.master, "--server", server, "--confirm", server, "--json"}
		stdout, stderr, code, err := node.Run(ctx, e.cliEnv()+shellQuote(e.cli())+" "+strings.Join(quoteAll(argv), " "))
		if err != nil {
			return tr.OutcomeUnknown, map[string]any{"detail": "the command did not run to an answer: " + err.Error()}
		}
		return retireHostOutcome(server, code, stdout, stderr)
	})
}
