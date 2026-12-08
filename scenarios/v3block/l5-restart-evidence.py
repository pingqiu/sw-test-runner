"""Report L-5 restart attribution and probe recovery from the closed history."""

import json
import pathlib
import sys

sys.path.insert(0, sys.argv[1])
from history_check import Malformed, read_history  # noqa: E402
from overload_judge import PROBE_VERBS, gaps, probe_series, probes  # noqa: E402
from soak_verdict import MASTER_ANSWERING_SLACK_S, MASTER_ANSWERING_VERB, S, attribute_restarts, master_windows, read  # noqa: E402


def recovery(records, windows, step, seconds, live, by_probe):
    edges = {"start": [], "stop": []}
    for record in records:
        data = record.get("result") or {}
        if record.get("verb") == "load_step" and data.get("step") == step and data.get("edge") in edges:
            edges[data["edge"]].append(record["mono_ns"])
    if any(len(points) != 1 for points in edges.values()):
        return dict(verdict="UNKNOWN", reason="missing or repeated step boundary")
    lo, hi = edges["start"][0], edges["stop"][0]
    paired = [w for w in windows if lo <= w[1] < hi]
    basis = "%s + %d s" % (MASTER_ANSWERING_VERB, MASTER_ANSWERING_SLACK_S)
    if len(paired) != 1 or paired[0][2] is None or paired[0][3] != basis:
        return dict(verdict="UNKNOWN", reason="no unique answered master fault in this step")
    _, killed, end, _, _ = paired[0]
    anchor = end - MASTER_ANSWERING_SLACK_S * S
    deadline = anchor + seconds * S
    if hi < deadline or any(killed < start < deadline for _, start, _, _, _ in windows):
        return dict(verdict="UNKNOWN", reason="step ended or another master fault opened before the deadline")
    series = probe_series(records, anchor)
    if not live or series is None or set(series[1]) != set(live):
        return dict(verdict="UNKNOWN", reason="probe series does not cover the declared live volumes")
    every, _ = series
    missing, failed = [], []
    for volume in live:
        for verb in PROBE_VERBS:
            attempts = [(i, c) for i, c in by_probe.get((volume, verb), ())
                        if anchor <= i["mono_ns"] <= hi and c and c["mono_ns"] <= hi]
            if any(c["outcome"] == "ok" and c["mono_ns"] <= deadline for _, c in attempts):
                continue
            name = "%s %s" % (volume, verb)
            if (not any(c["mono_ns"] >= deadline for _, c in attempts)
                    or gaps([i["mono_ns"] for i, _ in attempts], anchor, deadline, every)):
                missing.append(name)
            else:
                failed.append(name)
    return dict(verdict="FAIL" if failed else ("UNKNOWN" if missing else "PASS"),
                answering_mono_ns=anchor, deadline_mono_ns=deadline,
                missed=failed, coverage_gaps=missing)


def main():
    _, _, path, out, seconds, live = sys.argv
    seconds = int(seconds)
    history = read(path)
    # This scenario always uses the instrumented runner. A missing header
    # and missing probes cannot authorize a legacy completion-based window.
    history.require_probe_pair = True
    report = {"profile": "two-restart profile", "recovery_deadline_seconds": seconds,
              "history_error": history.parse_error}
    if not history.parse_error:
        report["attributed_restarts"] = attribute_restarts(history)
        report["untyped_restarts"] = history.restarts_untyped_list
        windows = master_windows(history)
        report["master_windows"] = [
            dict(kill_seq=seq, start_ns=start, end_ns=end, basis=basis, unknown=unknown)
            for seq, start, end, basis, unknown in windows
        ]
        try:
            with open(path, encoding="utf-8") as source:
                records = read_history(source)
            if (not records or records[-1]["kind"] != "end"
                    or not any(r["kind"] == "observe" and r.get("verb") == "answer_counts" for r in records)):
                raise Malformed("the settled run did not finalize its history")
        except Malformed as exc:
            report["history_error"] = str(exc)
        else:
            by_probe = probes(records)
            report["recovery"] = {step: recovery(records, windows, step, seconds, live.split(), by_probe)
                                  for step in ("1x", "2x")}
    pathlib.Path(out).write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
