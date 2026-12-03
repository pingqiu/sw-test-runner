"""Controls of cut_attempts.

- A real 1 TiB restore target's first cut after a restart (testdata/cut-attempts): 16 attempts over 16 requests, two
  commits refused for naming the cut's own earlier upload, and a second whole-volume staging pass for one candidate.
  The run predates the BEGIN/END bracket: its two bracket lines were added from that run's own detach timing (it
  ended at 20:26:10Z after 4210.6 s). Its sampler stopped before the detach ended, so it has no terminal sample.
- Small synthetic cuts, one defect each, and unreadable inputs of every kind.
Each check must catch its defect, pass when the defect is absent, and answer UNKNOWN on evidence it cannot read."""
import contextlib
import datetime as dt
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import cut_attempts as ca

DATA = Path(__file__).resolve().parent / "testdata" / "cut-attempts"
T0 = 1800000000.0  # a fixed instant for the synthetic cuts


def inputs():
    return [(DATA / n).read_text(encoding="utf-8") for n in ("samples.jsonl", "cli.progress", "holder-lines.txt")]


def iso(t):
    return dt.datetime.fromtimestamp(t, dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def logt(t):
    return dt.datetime.fromtimestamp(t, dt.timezone.utc).strftime("%Y/%m/%d %H:%M:%S.%f")


def sample(t, staged, dirty, attempt=None, start=None, phase="upload", noop=None, cuts_ok=None, cut_seq=None, pause=None,
           sync=None, pops=None, visits=None, tail=None, over=None, rounds=None, presync=None, release=None):
    cut = None if attempt is None else {"attempt": attempt, "phase": phase, "attempt_started_at": iso(start), "started_at": iso(start)}
    r = {"t": t, "CurrentCut": cut, "StagedChunks": staged, "DirtyChunks": dirty}
    if noop is not None:
        r["CutsNoop"], r["CutsOK"] = noop, cuts_ok
    if cut_seq is not None:
        r["CutSeq"] = cut_seq
    # the sampler's LastCut fields, each absent when the status gave none
    lc = {k: x for k, x in (("BarrierPauseNs", pause), ("SyncNs", sync), ("PauseCandidateOps", pops), ("CandidateVisits", visits),
                            ("TailBytes", tail), ("TailOverBound", over), ("PreSyncRounds", rounds), ("PreSyncNs", presync),
                            ("BarrierReleaseNs", release))
          if x is not None}
    if lc:
        r["LastCut"] = lc
    return json.dumps(r)


def line(t, candidates, err, volume="v"):
    return '%s level=INFO storage: cut phases phase_scope=publication volume="%s" candidates=%d uploaded=0 total_ms=1 err="%s"' % (
        logt(t), volume, candidates, err)


def bracket(begin, end, exit_=0, middle=()):
    return ["%f BEGIN" % begin] + list(middle) + ["%f END exit=%d" % (end, exit_)]


def pace(*ops):
    return "\n".join("%d 1000 1000 %d %s" % (int(t * 1e9), lba, res) for t, lba, res in ops)


REFUSED = "storage: capture CAS not applied: layout: commit names an object not written yet: pool/0/0-ab (absent)"


def run(samples, cli, holder=(), pace_log=None):
    return ca.run("\n".join(samples), "\n".join(cli), "\n".join(holder), "v", pace_log)


def verdicts(v):
    return {k: x[0] for k, x in v.items()}


# a clean cut: baseline at T0, one attempt from T0+1.5, publication at T0+3, END at T0+3.5, terminal at T0+4
CLEAN = [sample(T0, 0, 8), sample(T0 + 2, 4, 8, 1, T0 + 1.5), sample(T0 + 4, 8, 0)]
CLEAN_CLI = bracket(T0 + 1, T0 + 3.5)
CLEAN_LINE = [line(T0 + 3, 8, "")]


class RealCut(unittest.TestCase):
    def setUp(self):
        self.rows, self.v = ca.run(*inputs(), "vol1")

    def test_one_row_per_attempt(self):
        self.assertEqual([r["attempt"] for r in self.rows], [str(i) for i in range(1, 17)])

    def test_candidates_come_from_the_samples(self):
        r1 = self.rows[0]
        self.assertEqual((r1["end"], r1["candidates"], r1["line_candidates"]), ("request bound", 262144, 0))
        self.assertTrue(r1["staging_cut_off"])

    def test_a_wrapped_request_line_keeps_its_time_left(self):
        self.assertEqual(self.rows[0]["request_left"], "1h55m4s")

    def test_the_final_answer_is_a_request(self):
        self.assertEqual((self.rows[-1]["request"], self.rows[-1]["request_code"]), (16, "exit=0"))

    def test_ca1_catches_both_refusals_without_a_terminal_sample(self):
        verdict, findings = self.v["CA1"]
        self.assertEqual(verdict, "FAIL")
        self.assertEqual([f.split(":")[0] for f in findings], ["attempt 7", "attempt 15"])

    def test_ca2_is_unknown_without_a_terminal_sample(self):
        self.assertEqual(self.v["CA2"][0], "UNKNOWN")
        self.assertIn("no terminal sample", self.v["CA2"][1][0])

    def test_ca3_sees_the_publish_and_exit_0(self):
        self.assertEqual(self.v["CA3"][0], "PASS")

    def test_with_a_terminal_sample_ca2_catches_the_second_pass(self):
        samples, cli, holder = inputs()
        last = json.loads(samples.strip().splitlines()[-1])
        tail = json.dumps({"t": 1795983975.0, "CurrentCut": None, "StagedChunks": 524288, "DirtyChunks": 0})
        assert last["t"] < 1795983975.0
        _, v = ca.run(samples.rstrip("\n") + "\n" + tail + "\n", cli, holder, "vol1")
        self.assertEqual(v["CA2"][0], "FAIL")
        self.assertIn("524288 staged from the baseline", v["CA2"][1][0])


class Window(unittest.TestCase):
    def test_the_clean_cut_passes(self):
        self.assertEqual(verdicts(run(CLEAN, CLEAN_CLI, CLEAN_LINE)[1]), {"CA1": "PASS", "CA2": "PASS", "CA3": "PASS"})

    def test_a_one_request_success_needs_no_request_line(self):
        # a fast cut: no sample saw its attempt, no request line; END exit=0 and its line are the evidence
        s = [sample(T0, 0, 4), sample(T0 + 3, 4, 0)]
        rows, v = run(s, bracket(T0 + 1, T0 + 2), [line(T0 + 1.5, 4, "")])
        self.assertEqual([(r["attempt"], r["request_code"]) for r in rows], [("unsampled", "exit=0")])
        self.assertEqual(verdicts(v), {"CA1": "PASS", "CA2": "PASS", "CA3": "PASS"})

    def test_a_no_op_cut_is_the_holders_own_count(self):
        counted = [sample(T0, 0, 0, noop=3, cuts_ok=5), sample(T0 + 3, 0, 0, noop=4, cuts_ok=5)]
        self.assertEqual(run(counted, bracket(T0 + 1, T0 + 2))[1]["CA3"][0], "PASS")
        # quiet counters alone, without the holder's no-op count, prove nothing
        self.assertEqual(run([sample(T0, 0, 0), sample(T0 + 3, 0, 0)], bracket(T0 + 1, T0 + 2))[1]["CA3"][0], "UNKNOWN")
        uncounted = [sample(T0, 0, 0, noop=3, cuts_ok=5), sample(T0 + 3, 0, 0, noop=3, cuts_ok=5)]
        self.assertEqual(run(uncounted, bracket(T0 + 1, T0 + 2))[1]["CA3"][0], "UNKNOWN")
        # a publication counted beside the no-op, or staging beside it, is work without its evidence
        also_ok = [sample(T0, 0, 0, noop=3, cuts_ok=5), sample(T0 + 3, 0, 0, noop=4, cuts_ok=6)]
        self.assertEqual(run(also_ok, bracket(T0 + 1, T0 + 2))[1]["CA3"][0], "UNKNOWN")
        staged = [sample(T0, 0, 8, noop=3, cuts_ok=5), sample(T0 + 3, 8, 0, noop=4, cuts_ok=5)]
        self.assertEqual(run(staged, bracket(T0 + 1, T0 + 2))[1]["CA3"][0], "UNKNOWN")

    def test_retained_staged_work_is_not_a_no_op(self):
        # staged 8 before and after, dirty 8 -> 0, no line, no no-op counted: work completed without its evidence
        s = [sample(T0, 8, 8, noop=3, cuts_ok=5), sample(T0 + 3, 8, 0, noop=3, cuts_ok=6)]
        _, v = run(s, bracket(T0 + 1, T0 + 2), [], pace((T0 + 1.5, 1000, "ok")))
        self.assertEqual(v["CA3"][0], "UNKNOWN")
        self.assertEqual(v["CA4"][0], "PASS")

    def test_a_failed_command(self):
        self.assertEqual(run(CLEAN, bracket(T0 + 1, T0 + 3.5, 1), CLEAN_LINE)[1]["CA3"][0], "FAIL")

    def test_another_cuts_earlier_publication_is_not_borrowed(self):
        # an earlier snapshot published before BEGIN; this cut's attempt ran and has no line of its own
        _, v = run(CLEAN, CLEAN_CLI, [line(T0 - 60, 8, "")])
        self.assertEqual((v["CA1"][0], v["CA3"][0]), ("UNKNOWN", "UNKNOWN"))

    def test_a_later_unrelated_publication_is_not_borrowed(self):
        _, v = run(CLEAN, CLEAN_CLI, [line(T0 + 60, 8, "")])
        self.assertEqual(v["CA3"][0], "UNKNOWN")

    def test_a_missing_line_then_a_publication_is_not_ca1_pass(self):
        s = [sample(T0, 0, 8), sample(T0 + 1.2, 2, 8, 1, T0 + 1.1), sample(T0 + 2.2, 6, 8, 2, T0 + 2.1), sample(T0 + 5, 8, 0)]
        _, v = run(s, bracket(T0 + 1, T0 + 4), [line(T0 + 3, 8, "")])
        self.assertEqual(verdicts(v), {"CA1": "UNKNOWN", "CA2": "PASS", "CA3": "PASS"})

    def test_a_refusal_fails_ca1_even_with_a_missing_line(self):
        s = [sample(T0, 0, 8), sample(T0 + 1.2, 2, 8, 1, T0 + 1.1), sample(T0 + 2.2, 6, 8, 2, T0 + 2.1), sample(T0 + 5, 8, 0)]
        _, v = run(s, bracket(T0 + 1, T0 + 4), [line(T0 + 3, 8, REFUSED)])
        self.assertEqual(v["CA1"][0], "FAIL")


class Matching(unittest.TestCase):
    def test_a_sub_second_refusal_then_a_publication_keep_their_own_lines(self):
        s = [sample(T0, 0, 8), sample(T0 + 1.1, 1, 8, 1, T0 + 1.05), sample(T0 + 1.7, 5, 8, 2, T0 + 1.6), sample(T0 + 4, 8, 0)]
        rows, v = run(s, bracket(T0 + 1, T0 + 3.5), [line(T0 + 1.5, 8, REFUSED), line(T0 + 3, 8, "")])
        self.assertEqual([(r["attempt"], r["end"][:7]) for r in rows], [("1", "refused"), ("2", "publish")])
        self.assertEqual(v["CA1"][0], "FAIL")

    def test_an_unsampled_refusal_still_fails_ca1(self):
        s = [sample(T0, 0, 8), sample(T0 + 5, 6, 8, 2, T0 + 4), sample(T0 + 9, 8, 0)]
        rows, v = run(s, bracket(T0 + 1, T0 + 8.5), [line(T0 + 3, 8, REFUSED), line(T0 + 8, 8, "")])
        self.assertEqual([r["attempt"] for r in rows], ["unsampled", "2"])
        self.assertEqual(v["CA1"][0], "FAIL")

    def test_an_extra_line_is_not_given_to_the_next_attempt(self):
        s = [sample(T0, 0, 8), sample(T0 + 1.2, 2, 8, 1, T0 + 1.1), sample(T0 + 5, 6, 8, 2, T0 + 4), sample(T0 + 9, 8, 0)]
        rows, _ = run(s, bracket(T0 + 1, T0 + 8), [line(T0 + 2, 8, "context canceled"), line(T0 + 3, 8, REFUSED), line(T0 + 6, 8, "")])
        self.assertEqual([(r["attempt"], r["end"][:7]) for r in rows], [("1", "request"), ("unsampled", "refused"), ("2", "publish")])


class Staging(unittest.TestCase):
    def test_a_lost_tail_is_unknown(self):
        s = [sample(T0, 0, 100), sample(T0 + 2, 50, 100, 1, T0 + 1.5)]
        self.assertEqual(run(s, bracket(T0 + 1, T0 + 3), [line(T0 + 2.5, 100, "")])[1]["CA2"][0], "UNKNOWN")

    def test_no_baseline_is_unknown(self):
        s = [sample(T0 + 2, 50, 100, 1, T0 + 1.5), sample(T0 + 4, 100, 0)]
        self.assertEqual(run(s, bracket(T0 + 1, T0 + 3), [line(T0 + 2.5, 100, "")])[1]["CA2"][0], "UNKNOWN")

    def test_a_duplicate_pass_behind_an_active_first_sample_fails(self):
        s = [sample(T0, 0, 100), sample(T0 + 2, 100, 100, 1, T0 + 1.5), sample(T0 + 9, 200, 0)]
        self.assertEqual(run(s, bracket(T0 + 1, T0 + 8), [line(T0 + 7, 100, "")])[1]["CA2"][0], "FAIL")

    def test_early_concurrent_writes_are_not_counted_twice(self):
        # baseline dirty 100; 20 acknowledged guest writes; staged 140: the bound is 120, not 140
        s = [sample(T0, 0, 100), sample(T0 + 2, 50, 120, 1, T0 + 1.5), sample(T0 + 9, 140, 0)]
        writes = pace(*[(T0 + 0.5 + i * 0.1, 1000 + i, "ok") for i in range(20)])
        self.assertEqual(run(s, bracket(T0 + 1, T0 + 8), [line(T0 + 7, 120, "")], writes)[1]["CA2"][0], "FAIL")

    def test_repeated_writes_to_the_same_chunks_are_allowed(self):
        s = [sample(T0, 0, 100), sample(T0 + 2, 50, 100, 1, T0 + 1.5), sample(T0 + 9, 130, 0)]
        writes = pace(*[(T0 + 1.2 + i * 0.1, 1000 + i % 4, "ok") for i in range(40)])
        self.assertEqual(run(s, bracket(T0 + 1, T0 + 8), [line(T0 + 7, 100, "")], writes)[1]["CA2"][0], "PASS")

    def test_failed_or_outside_writes_are_no_allowance(self):
        s = [sample(T0, 0, 100), sample(T0 + 2, 50, 100, 1, T0 + 1.5), sample(T0 + 9, 110, 0)]
        writes = pace(*([(T0 + 2 + i * 0.1, 1000, "io_error") for i in range(10)] + [(T0 + 20 + i, 1000, "ok") for i in range(10)]))
        self.assertEqual(run(s, bracket(T0 + 1, T0 + 8), [line(T0 + 7, 100, "")], writes)[1]["CA2"][0], "FAIL")


class Round3(unittest.TestCase):
    def test_adjacent_cuts_on_both_edges_are_not_borrowed(self):
        # this cut's attempt ran and has no line; another cut published 0.25 s outside each edge
        for t in (T0 + 1 - 0.25, T0 + 3.5 + 0.25):
            _, v = run(CLEAN, CLEAN_CLI, [line(t, 8, "")])
            self.assertEqual((v["CA1"][0], v["CA3"][0]), ("UNKNOWN", "UNKNOWN"), t)

    def test_staging_without_its_line_is_not_a_no_op(self):
        # no sampled attempt and the log lost, but the counter moved: work happened, its completion is unknown
        _, v = run([sample(T0, 0, 8), sample(T0 + 3, 8, 0)], bracket(T0 + 1, T0 + 2))
        self.assertEqual(v["CA3"][0], "UNKNOWN")

    def test_a_missing_current_cut_key_is_unreadable(self):
        _, v = run([json.dumps({"t": T0, "StagedChunks": 0, "DirtyChunks": 8})] + CLEAN[1:], CLEAN_CLI, CLEAN_LINE)
        self.assertEqual(set(verdicts(v).values()), {"UNKNOWN"})

    def test_a_request_outside_the_bracket_is_unreadable(self):
        cli = ["%f x: request 1 ended: unavailable (y) after 5m" % (T0 + 0.5)] + CLEAN_CLI
        self.assertEqual(set(verdicts(run(CLEAN, cli, CLEAN_LINE)[1]).values()), {"UNKNOWN"})

    def test_an_acknowledgement_after_end_is_no_allowance(self):
        s = [sample(T0, 0, 100), sample(T0 + 2, 50, 100, 1, T0 + 1.5), sample(T0 + 9, 101, 0)]
        # starts 0.1 s before END, its flush returns 0.3 s after it
        late = "%d 100000000 300000000 1000 ok" % int((T0 + 8 - 0.1) * 1e9)
        self.assertEqual(run(s, bracket(T0 + 1, T0 + 8), [line(T0 + 7, 100, "")], late)[1]["CA2"][0], "FAIL")

    def test_a_duplicated_pace_record_is_unreadable(self):
        rec = "%d 1000 1000 1000 ok" % int((T0 + 2) * 1e9)
        _, v = run(CLEAN, CLEAN_CLI, CLEAN_LINE, "\n".join([rec, rec]))
        self.assertEqual(set(verdicts(v).values()), {"UNKNOWN"})

    def test_out_of_order_pace_records_are_unreadable(self):
        a, z = "%d 1000 1000 1000 ok" % int((T0 + 3) * 1e9), "%d 1000 1000 1001 ok" % int((T0 + 2) * 1e9)
        self.assertEqual(set(verdicts(run(CLEAN, CLEAN_CLI, CLEAN_LINE, "\n".join([a, z]))[1]).values()), {"UNKNOWN"})

    def test_a_guest_load_entirely_before_the_cut_fails_ca4(self):
        writes = pace(*[(T0 - 30 + i, 1000 + i, "ok") for i in range(10)])
        _, v = run(CLEAN, CLEAN_CLI, CLEAN_LINE, writes)
        self.assertEqual(v["CA4"][0], "FAIL")
        self.assertEqual(run(CLEAN, CLEAN_CLI, CLEAN_LINE, pace((T0 + 2, 1000, "ok")))[1]["CA4"][0], "PASS")


class Unreadable(unittest.TestCase):
    def assert_unknown(self, samples, cli, holder=(), pace_log=None):
        _, v = run(samples, cli, holder, pace_log)
        self.assertEqual(set(verdicts(v).values()), {"UNKNOWN"}, v)

    def test_no_bracket(self):
        self.assert_unknown(CLEAN, [], CLEAN_LINE)

    def test_timestamped_garbage_without_a_bracket(self):
        self.assert_unknown(CLEAN, ["%f something else" % (T0 + 1)], CLEAN_LINE)

    def test_two_begins(self):
        self.assert_unknown(CLEAN, ["%f BEGIN" % T0] + CLEAN_CLI, CLEAN_LINE)

    def test_end_before_begin(self):
        self.assert_unknown(CLEAN, ["%f END exit=0" % T0, "%f BEGIN" % (T0 + 1)], CLEAN_LINE)

    def test_untimestamped_cli_line(self):
        self.assert_unknown(CLEAN, CLEAN_CLI[:1] + ["no timestamp"] + CLEAN_CLI[1:], CLEAN_LINE)

    def test_a_gap_in_the_requests(self):
        self.assert_unknown(CLEAN, bracket(T0 + 1, T0 + 3.5, 0, ["%f x: request 2 ended: unavailable (y) after 5m" % (T0 + 2)]), CLEAN_LINE)

    def test_a_counter_reset(self):
        s = [sample(T0, 0, 8), sample(T0 + 1.6, 150, 8, 1, T0 + 1.5), sample(T0 + 2, 0, 8, 1, T0 + 1.5), sample(T0 + 4, 50, 0)]
        self.assert_unknown(s, CLEAN_CLI, CLEAN_LINE)

    def test_a_missing_counter(self):
        self.assert_unknown([sample(T0, 0, 8), json.dumps({"t": T0 + 1, "CurrentCut": None, "DirtyChunks": 8})], CLEAN_CLI, CLEAN_LINE)

    def test_a_negative_counter(self):
        self.assert_unknown([sample(T0, 0, 8), sample(T0 + 1, -1, 8)], CLEAN_CLI, CLEAN_LINE)

    def test_a_broken_sample_line(self):
        self.assert_unknown(CLEAN + ["{not json"], CLEAN_CLI, CLEAN_LINE)

    def test_an_attempt_without_its_start(self):
        bad = json.dumps({"t": T0 + 2, "CurrentCut": {"attempt": 1, "phase": "upload"}, "StagedChunks": 2, "DirtyChunks": 8})
        self.assert_unknown([CLEAN[0], bad, CLEAN[2]], CLEAN_CLI, CLEAN_LINE)

    def test_an_unterminated_err(self):
        self.assert_unknown(CLEAN, CLEAN_CLI, [CLEAN_LINE[0][:-1]])

    def test_a_line_without_candidates(self):
        self.assert_unknown(CLEAN, CLEAN_CLI, [CLEAN_LINE[0].replace("candidates=8 ", "")])

    def test_no_samples(self):
        self.assert_unknown([], CLEAN_CLI, CLEAN_LINE)

    def test_a_malformed_pace_log(self):
        self.assert_unknown(CLEAN, CLEAN_CLI, CLEAN_LINE, "not a pace line")


# a stop: baseline at T0 (8 dirty), the holder's one attempt and its commit inside [T0+1, T0+1.2], no terminal sample
STOP_SAMPLES = [sample(T0, 0, 8)]
STOP_CLI = bracket(T0 + 1, T0 + 1.2, middle=["%f sealed HEAD generation: 9" % (T0 + 1.15)])


def stop_line(t, staged, err=""):
    return '%s level=INFO storage: cut phases phase_scope=publication volume="v" candidates=%d staged=%d uploaded=0 err="%s"' % (
        logt(t), staged, staged, err)


STOP_HOLDER = [stop_line(T0 + 1.05, 8), '%s layout: HEAD write level=INFO volume="v-1234abcd" gen=8->9 head_write=commit epoch=1' % logt(T0 + 1.1)]
LIVE = {"gen": 8, "epoch": 1, "holder": "a-v/r1", "claim_id": "cd9cd995aa", "state": "", "activity": "upload"}
DETACHED = {"gen": 9, "epoch": 1, "holder": "a-v/r1", "claim_id": "cd9cd995aa", "state": "detached", "activity": "idle"}


BRACKET = "%f" % (T0 + 1)  # STOP_CLI's BEGIN, as v3_op_stop records it
ABSENT = object()


def history(pre=LIVE, post=DETACHED, outcome="ok", sealed=9, stops=1, epoch=1, bracket=BRACKET):
    recs, seq = [], 0
    def add(r):
        nonlocal seq
        seq += 1
        r["seq"] = seq
        recs.append(r)
        return seq
    if pre is not None:
        add({"kind": "observe", "verb": "observe", "volume": "v", "result": {"head": pre}})
    for _ in range(stops):
        args = {"server": "a-v"} if epoch is ABSENT else {"server": "a-v", "epoch": epoch}
        result = {"sealed_gen": sealed} if bracket is ABSENT else {"sealed_gen": sealed, "bracket_begin": bracket}
        i = add({"kind": "invoke", "verb": "stop", "volume": "v", "args": args})
        add({"kind": "complete", "of": i, "verb": "stop", "volume": "v", "outcome": outcome, "result": result})
    if post is not None:
        add({"kind": "observe", "verb": "observe", "volume": "v", "result": {"head": post}})
    add({"kind": "end"})
    return "\n".join(json.dumps(r) for r in recs)


def run_stop(hist, samples=STOP_SAMPLES, cli=STOP_CLI, holder=STOP_HOLDER):
    return ca.run("\n".join(samples), "\n".join(cli), "\n".join(holder), "v", None, hist)


class Stop(unittest.TestCase):
    """A stop has no terminal sample: CA3 is the HEAD read after it (the product's detached proof), CA2 the holder's own
    staged count; the holder's commit line is detail only."""

    def test_a_proven_detach_passes(self):
        rows, v = run_stop(history())
        self.assertEqual(verdicts(v), {"CA1": "PASS", "CA2": "PASS", "CA3": "PASS"}, v)
        self.assertIn("gen 9 = the sealed generation", v["CA3"][1][0])
        self.assertIn("detail: the holder logged commit gen 8->9", v["CA3"][1][-1])

    def test_each_field_of_the_detach_proof_is_required(self):
        for k, bad in (("state", ""), ("activity", "upload"), ("gen", 8), ("epoch", 2), ("holder", "b-v/r1"), ("claim_id", "ffff")):
            _, v = run_stop(history(post=dict(DETACHED, **{k: bad})))
            self.assertEqual(v["CA3"][0], "FAIL", k)
            self.assertIn(k, v["CA3"][1][0])

    def test_without_head_it_is_unknown_and_says_so(self):
        for pre, post in ((None, DETACHED), (LIVE, None), (None, None), ("unreadable", DETACHED)):
            _, v = run_stop(history(pre=pre, post=post))
            self.assertEqual(v["CA3"][0], "UNKNOWN", (pre, post))
            self.assertIn("stop judged without HEAD", v["CA3"][1][0])

    def test_a_pre_stop_head_that_is_not_live_is_unknown(self):
        for pre in (dict(LIVE, state="detached"), dict(LIVE, claim_id=""), dict(LIVE, holder="")):
            self.assertEqual(run_stop(history(pre=pre))[1]["CA3"][0], "UNKNOWN", pre)

    def test_the_stop_record_and_the_cli_must_agree(self):
        self.assertEqual(run_stop(history(outcome="unknown"))[1]["CA3"][0], "FAIL")
        self.assertEqual(run_stop(history(sealed=7))[1]["CA3"][0], "FAIL")
        self.assertEqual(run_stop(history(epoch=2))[1]["CA3"][0], "FAIL")
        cli = bracket(T0 + 1, T0 + 1.2)
        self.assertEqual(run_stop(history(), cli=cli)[1]["CA3"][0], "FAIL")
        self.assertEqual(run_stop(history(), cli=bracket(T0 + 1, T0 + 1.2, exit_=1))[1]["CA3"][0], "FAIL")
        self.assertEqual(run_stop(history(sealed="9"))[1]["CA3"][0], "UNKNOWN")

    def test_exactly_one_stop_is_judged(self):
        for stops in (0, 2):
            self.assertEqual(verdicts(run_stop(history(stops=stops))[1]), {"CA1": "UNKNOWN", "CA2": "UNKNOWN", "CA3": "UNKNOWN"})
        self.assertEqual(verdicts(run_stop("{")[1]), {"CA1": "UNKNOWN", "CA2": "UNKNOWN", "CA3": "UNKNOWN"})

    def test_ca2_is_the_holders_own_count(self):
        self.assertEqual(run_stop(history(), holder=[stop_line(T0 + 1.05, 9)])[1]["CA2"][0], "FAIL")
        no_count = [line(T0 + 1.05, 8, "")]
        self.assertEqual(run_stop(history(), holder=no_count)[1]["CA2"][0], "UNKNOWN")
        lineless = STOP_SAMPLES + [sample(T0 + 1.1, 0, 8, 1, T0 + 1.02)]
        self.assertEqual(run_stop(history(), samples=lineless, holder=[])[1]["CA2"][0], "UNKNOWN")

    def test_the_commit_line_is_detail_only(self):
        _, v = run_stop(history(), holder=[stop_line(T0 + 1.05, 8)])
        self.assertEqual(v["CA3"][0], "PASS")
        self.assertIn("no head_write=commit line in the window", v["CA3"][1][-1])

    def test_ca2_needs_positive_staging_evidence(self):
        # no line at all (a stop between sample ticks, the log empty or cut short) is not zero staged
        _, v = run_stop(history(), holder=[])
        self.assertEqual(v["CA2"][0], "UNKNOWN")
        self.assertIn("no staging evidence", v["CA2"][1][0])
        # the last line must be the publication
        _, v = run_stop(history(), holder=[stop_line(T0 + 1.05, 0, "storage: transient")])
        self.assertEqual(v["CA2"][0], "UNKNOWN")
        # an attempt no sample saw still counts by its own line
        fast = [stop_line(T0 + 1.02, 5, "storage: transient"), stop_line(T0 + 1.05, 4)]
        _, v = run_stop(history(), holder=fast)
        self.assertEqual(v["CA2"][0], "FAIL", v["CA2"])
        self.assertIn("9 staged by the holder's own count over 2 lines", v["CA2"][1][0])

    def test_every_epoch_and_generation_must_be_a_positive_integer(self):
        for bad in (ABSENT, 0, True, "1", None):
            for where, h in (("pre", dict(LIVE, epoch=bad)), ("post", dict(DETACHED, epoch=bad)), ("post gen", dict(DETACHED, gen=bad))):
                if bad is ABSENT:
                    h = {k: x for k, x in h.items() if x is not ABSENT}
                kw = {"pre": h} if where == "pre" else {"post": h}
                self.assertEqual(run_stop(history(**kw))[1]["CA3"][0], "UNKNOWN", (where, bad))
            self.assertEqual(run_stop(history(epoch=bad))[1]["CA3"][0], "UNKNOWN", ("stop", bad))
        # all three epochs absent together still do not agree
        pre = {k: x for k, x in LIVE.items() if k != "epoch"}
        post = {k: x for k, x in DETACHED.items() if k != "epoch"}
        self.assertEqual(run_stop(history(pre=pre, post=post, epoch=ABSENT))[1]["CA3"][0], "UNKNOWN")
        self.assertEqual(run_stop(history(sealed=0))[1]["CA3"][0], "UNKNOWN")
        self.assertEqual(run_stop(history(sealed=True))[1]["CA3"][0], "UNKNOWN")

    def test_the_sealed_line_must_be_inside_the_bracket(self):
        for t in (T0 + 0.5, T0 + 1.5):
            sealed = ["%f sealed HEAD generation: 9" % t]
            cli = sealed + bracket(T0 + 1, T0 + 1.2) if t < T0 + 1 else bracket(T0 + 1, T0 + 1.2) + sealed
            self.assertEqual(run_stop(history(), cli=cli)[1]["CA3"][0], "FAIL", t)
        two = bracket(T0 + 1, T0 + 1.2, middle=["%f sealed HEAD generation: 9" % (T0 + 1.1), "%f sealed HEAD generation: 9" % (T0 + 1.15)])
        self.assertEqual(run_stop(history(), cli=two)[1]["CA3"][0], "FAIL")

    def test_the_stop_record_is_bound_to_this_bracket(self):
        for bad in (ABSENT, None, "x", "%f" % (T0 + 50)):
            _, v = run_stop(history(bracket=bad))
            self.assertEqual(v["CA3"][0], "UNKNOWN", bad)

    def test_malformed_history_records_are_unknown(self):
        for text in ('{"kind":"invoke"}', '[1]', '{"seq":true,"kind":"end"}'):
            self.assertEqual(verdicts(run_stop(text)[1]), {"CA1": "UNKNOWN", "CA2": "UNKNOWN", "CA3": "UNKNOWN"}, text)

    def test_the_real_stop_without_head_reads(self):
        """The smoke's tgt stop (product main, 64 MiB): one attempt with staged=0, commit gen 8->9, sealed 9; that run
        read no HEAD around the stop, so CA3 is UNKNOWN by its own words."""
        d = DATA.parent / "cut-attempts-stop"
        rows, v = ca.run(*[(d / n).read_text(encoding="utf-8") for n in ("samples.jsonl", "cli.progress", "holder-lines.txt")],
                         "tgt", None, (d / "history.jsonl").read_text(encoding="utf-8"))
        self.assertEqual(verdicts(v), {"CA1": "PASS", "CA2": "PASS", "CA3": "UNKNOWN"}, v)
        self.assertIn("commit gen 8->9", v["CA3"][1][-1])


def head(t, kind, gen, activity, snapshots, volume="v"):
    """The holder's HEAD-write line (the product's layout log format; its volume label is "VOLUME-<layout id>")."""
    return ('%s layout: HEAD write level=INFO volume="%s-0a1b2c3d" volume_id=0a1b2c3d gen=%d->%d head_write=%s session="s-1" '
            'epoch=1 holder="h/r1" claim="c1" activity=%s state= current="root1" position=0 snapshots=%d dependents=0 took_ms=0.4'
            % (logt(t), volume, gen, gen + 1, kind, activity, snapshots))


# a restored target's first snapshot with nothing dirty: the root is unchanged, so the holder publishes the snapshot
# with one HEAD write (head_write=snapshot-unchanged) and runs no cut, so it logs no cut-phases line
UNCHANGED_SAMPLES = [sample(T0, 0, 0), sample(T0 + 1.6, 0, 0, 1, T0 + 1.5, phase="stage"), sample(T0 + 4, 0, 0)]
UNCHANGED_CLI = bracket(T0 + 1, T0 + 3)
UNCHANGED_HEAD = [head(T0 + 1.8, "session-begin", 2, "snap", 0), head(T0 + 2.5, "snapshot-unchanged", 3, "idle", 1)]


class SnapshotUnchanged(unittest.TestCase):
    def test_an_unchanged_snapshot_is_published_without_a_cut(self):
        rows, v = run(UNCHANGED_SAMPLES, UNCHANGED_CLI, UNCHANGED_HEAD)
        self.assertEqual([r["end"] for r in rows], ["no line"])
        self.assertEqual(verdicts(v), {"CA1": "PASS", "CA2": "PASS", "CA3": "PASS"})
        self.assertIn("snapshot-unchanged gen 3->4", v["CA3"][1][0])
        self.assertIn("no commit", v["CA1"][1][0])

    def test_an_unchanged_write_outside_the_window_is_not_borrowed(self):
        before = [head(T0 + 0.5, "snapshot-unchanged", 3, "idle", 1)]
        v = run(UNCHANGED_SAMPLES, UNCHANGED_CLI, before)[1]
        self.assertEqual((v["CA1"][0], v["CA3"][0]), ("UNKNOWN", "UNKNOWN"))

    def test_another_volumes_unchanged_write_is_not_borrowed(self):
        other = [head(T0 + 2.5, "snapshot-unchanged", 3, "idle", 1, volume="w")]
        v = run(UNCHANGED_SAMPLES, UNCHANGED_CLI, other)[1]
        self.assertEqual((v["CA1"][0], v["CA3"][0]), ("UNKNOWN", "UNKNOWN"))

    def test_a_write_that_left_no_snapshot_is_no_publication(self):
        none = [head(T0 + 2.5, "snapshot-unchanged", 3, "idle", 0)]
        self.assertEqual(run(UNCHANGED_SAMPLES, UNCHANGED_CLI, none)[1]["CA3"][0], "UNKNOWN")

    def test_a_failed_command_still_fails(self):
        v = run(UNCHANGED_SAMPLES, bracket(T0 + 1, T0 + 3, exit_=1), UNCHANGED_HEAD)[1]
        self.assertEqual(v["CA3"][0], "FAIL")

    def test_a_prefix_neighbour_volumes_write_is_not_borrowed(self):
        # volume "v" must not take the publication of "v-other" (its label is "v-other-<layout>")
        neighbour = [head(T0 + 2.5, "snapshot-unchanged", 3, "idle", 1, volume="v-other")]
        v = run(UNCHANGED_SAMPLES, UNCHANGED_CLI, neighbour)[1]
        self.assertEqual((v["CA1"][0], v["CA3"][0]), ("UNKNOWN", "UNKNOWN"))

    def test_a_write_at_the_next_attempts_start_credits_only_that_attempt(self):
        # intervals are half-open, [start, next start): a write exactly at attempt 2's start is attempt 2's alone, so
        # attempt 1 (no line, nothing dirty) is still unexplained
        two = [sample(T0, 0, 0), sample(T0 + 1.2, 0, 0, 1, T0 + 1.1, phase="stage"),
               sample(T0 + 2.1, 0, 0, 2, T0 + 2.0, phase="stage"), sample(T0 + 4, 0, 0)]
        v = run(two, bracket(T0 + 1, T0 + 3), [head(T0 + 2.0, "snapshot-unchanged", 3, "idle", 1)])[1]
        self.assertEqual(v["CA1"][0], "UNKNOWN")
        self.assertEqual([f.split(" has")[0] for f in v["CA1"][1]], ["attempt 1"])

    def test_an_unchanged_write_does_not_excuse_a_dirty_attempt(self):
        # an attempt with eight dirty candidates ran without a line: an unchanged snapshot in the window proves nothing
        # about that attempt's commit, so it stays UNKNOWN
        v = run(CLEAN, CLEAN_CLI, [head(T0 + 2.5, "snapshot-unchanged", 3, "idle", 1)])[1]
        self.assertEqual((v["CA1"][0], v["CA3"][0]), ("UNKNOWN", "UNKNOWN"))


W = 4000000  # the write-pause budget the gate states, in ns


def paused(pause, rise=1, seq=5, before=111, sync=0, pops=0, visits=None, tail=4096, over=False, rounds=1, presync=None, release=None):
    """CLEAN with the cut counter: baseline CutSeq seq (its LastCut paused before), the attempt, then the terminal
    sample with CutSeq seq + rise and that cut's pause."""
    return [sample(T0, 0, 8, cut_seq=seq, pause=before, sync=0, pops=0), sample(T0 + 2, 4, 8, 1, T0 + 1.5, cut_seq=seq, pause=before, sync=0, pops=0),
            sample(T0 + 4, 8, 0, cut_seq=seq + rise, pause=pause, sync=sync, pops=pops, visits=visits, tail=tail, over=over,
                   rounds=rounds, presync=presync, release=release)]


def run_wp(samples, cli=CLEAN_CLI, holder=CLEAN_LINE, pace_log=None, history=None):
    return ca.run("\n".join(samples), "\n".join(cli), "\n".join(holder), "v", pace_log, history, write_pause=True)


LOADED = pace((T0 + 2, 1000, "ok"))  # one acknowledged guest write inside [BEGIN, END]


def fails(v):
    """CA5's failing findings (a cut over the budget or with work in its pause), without its per-cut lines."""
    return [f for f in v["CA5"][1] if " > " in f]


class WritePause(unittest.TestCase):
    """CA5: the guest write pause of each cut the holder counted in the window (Chunk.Stats CutSeq rising by one; that
    sample's LastCut.BarrierPauseNs) is at most W; the cut is loaded when the guest load acknowledged a write inside
    [BEGIN, END], else idle. A pause it cannot read is UNKNOWN, never PASS."""

    def test_the_budget_is_the_gates_and_fixed(self):
        self.assertEqual(ca.PAUSE_BUDGET_NS, W)

    def test_over_w_under_load_fails(self):
        _, v = run_wp(paused(W + 1), pace_log=LOADED)
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        f = v["CA5"][1][0]
        for want in ("attempt 1", "loaded", "%d ns" % (W + 1), "CutSeq 6"):
            self.assertIn(want, f)

    def test_over_w_idle_fails(self):
        _, v = run_wp(paused(W + 1))
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("idle", v["CA5"][1][0])
        self.assertIn("%d ns" % (W + 1), v["CA5"][1][0])

    def test_exactly_w_passes_and_reports_the_max_per_class(self):
        for pace_log, cls in ((LOADED, "loaded"), (None, "idle")):
            _, v = run_wp(paused(W), pace_log=pace_log)
            self.assertEqual(v["CA5"][0], "PASS", v["CA5"])
            self.assertIn("%s: max %d ns over 1 cut" % (cls, W), v["CA5"][1][0])
            # the other checks are judged as before
            self.assertEqual({k: x for k, x in verdicts(v).items() if k != "CA5"},
                             dict({"CA1": "PASS", "CA2": "PASS", "CA3": "PASS"}, **({"CA4": "PASS"} if pace_log else {})))

    def test_an_absent_pause_is_unknown(self):
        _, v = run_wp(paused(None))
        self.assertEqual(v["CA5"][0], "UNKNOWN", v["CA5"])
        self.assertIn("BarrierPauseNs", v["CA5"][1][0])
        # present but not a non-negative integer is no reading either
        for bad in (-1, "5", True, 1.5):
            s = paused(5)
            r = json.loads(s[-1])
            r["LastCut"]["BarrierPauseNs"] = bad
            self.assertEqual(run_wp(s[:-1] + [json.dumps(r)])[1]["CA5"][0], "UNKNOWN", bad)

    def test_a_cut_seq_jump_of_two_is_unknown(self):
        _, v = run_wp(paused(100, rise=2))
        self.assertEqual(v["CA5"][0], "UNKNOWN", v["CA5"])
        self.assertIn("rose 5 -> 7", v["CA5"][1][0])
        # the cut that sample does show is still judged: over W is a proven FAIL
        self.assertEqual(run_wp(paused(W + 1, rise=2))[1]["CA5"][0], "FAIL")

    def test_loaded_or_idle_is_read_from_the_pace_log(self):
        cases = (
            (LOADED, "loaded"),
            (pace((T0 - 30, 1000, "ok")), "idle"),        # the guest load acknowledged nothing inside the window
            (pace((T0 + 2, 1000, "io_error")), "idle"),   # a failed write is no load on the barrier
            (None, "idle"),                               # no guest load ran
        )
        for pace_log, cls in cases:
            _, v = run_wp(paused(W + 1), pace_log=pace_log)
            self.assertEqual(v["CA5"][0], "FAIL")
            self.assertIn(", %s:" % cls, v["CA5"][1][0], pace_log)

    def test_no_counted_cut_is_unknown(self):
        # the command answered, but CutSeq never rose: no pause was measured
        _, v = run_wp(paused(100, rise=0))
        self.assertEqual(v["CA5"][0], "UNKNOWN", v["CA5"])
        self.assertIn("did not rise", v["CA5"][1][0])

    def test_an_absent_cut_seq_is_unknown(self):
        s = paused(100)
        self.assertEqual(run_wp([sample(T0, 0, 8)] + s[1:])[1]["CA5"][0], "UNKNOWN")
        r = json.loads(s[-1])
        r["CutSeq"] = None
        self.assertEqual(run_wp(s[:-1] + [json.dumps(r)])[1]["CA5"][0], "UNKNOWN")

    def test_a_cut_seq_reset_is_unknown(self):
        s = paused(100, rise=1, seq=5)
        r = json.loads(s[-1])
        r["CutSeq"] = 1
        self.assertEqual(run_wp(s[:-1] + [json.dumps(r)])[1]["CA5"][0], "UNKNOWN")

    def test_no_terminal_or_baseline_sample_is_unknown(self):
        self.assertEqual(run_wp(paused(100)[:2])[1]["CA5"][0], "UNKNOWN")
        self.assertEqual(run_wp(paused(100)[1:])[1]["CA5"][0], "UNKNOWN")

    def test_every_counted_cut_is_judged(self):
        # two cuts in the window, each seen by a sample: the larger pause decides
        two = [sample(T0, 0, 8, cut_seq=5, pause=1, sync=0, pops=0), sample(T0 + 2, 4, 8, 1, T0 + 1.5, cut_seq=5, pause=1, sync=0, pops=0),
               sample(T0 + 3, 6, 8, cut_seq=6, pause=300, sync=0, pops=0), sample(T0 + 4, 8, 0, cut_seq=7, pause=W + 7, sync=0, pops=0)]
        _, v = run_wp(two)
        self.assertEqual(v["CA5"][0], "FAIL")
        self.assertEqual(len(fails(v)), 1)  # one failing cut; every cut also has its per-cut line
        self.assertIn("CutSeq 7", v["CA5"][1][0])
        ok = two[:-1] + [sample(T0 + 4, 8, 0, cut_seq=7, pause=900, sync=0, pops=0)]
        _, v = run_wp(ok)
        self.assertEqual(v["CA5"][0], "PASS")
        self.assertIn("idle: max 900 ns over 2 cuts", v["CA5"][1][0])

    def test_an_unreadable_input_leaves_ca5_unknown(self):
        _, v = run_wp(paused(100), cli=[])
        self.assertEqual(v["CA5"][0], "UNKNOWN")

    def test_a_stop_cannot_be_measured(self):
        # a stop's holder exits after its commit: no sample after the cut can read its LastCut
        _, v = ca.run("\n".join(STOP_SAMPLES), "\n".join(STOP_CLI), "\n".join(STOP_HOLDER), "v", None, history(), write_pause=True)
        self.assertEqual(v["CA5"][0], "UNKNOWN")
        self.assertEqual(v["CA3"][0], "PASS")

    def test_without_the_flag_ca5_is_not_judged(self):
        self.assertNotIn("CA5", run(paused(W + 1), CLEAN_CLI, CLEAN_LINE)[1])

    def test_the_command_line_gates_on_ca5(self):
        with tempfile.TemporaryDirectory() as d:
            files = {}
            for name, text in (("s", "\n".join(paused(W + 1))), ("c", "\n".join(CLEAN_CLI)), ("h", "\n".join(CLEAN_LINE))):
                files[name] = str(Path(d) / name)
                Path(files[name]).write_text(text, encoding="utf-8")
            argv = [files["s"], files["c"], files["h"], "v", "--write-pause", "--json", str(Path(d) / "out.json")]
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(ca.main(argv), 1)
            self.assertIn("CA5 FAIL", out.getvalue())
            self.assertEqual(json.loads((Path(d) / "out.json").read_text(encoding="utf-8"))["verdicts"]["CA5"]["verdict"], "FAIL")
            Path(files["s"]).write_text("\n".join(paused(W)), encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(ca.main(argv), 0)


def span(*readings):
    """The baseline (CutSeq 5, an older pause), the attempt in progress, then one sample per reading (cut_seq, pause;
    None leaves that field out), the last one the terminal sample."""
    s = [sample(T0, 0, 8, cut_seq=5, pause=1, sync=0, pops=0), sample(T0 + 2, 4, 8, 1, T0 + 1.5, cut_seq=5, pause=1, sync=0, pops=0)]
    for i, (seq, p) in enumerate(readings):
        s.append(sample(T0 + 3 + i * 0.1 if i + 1 < len(readings) else T0 + 4, 6 if i + 1 < len(readings) else 8,
                        8 if i + 1 < len(readings) else 0, cut_seq=seq, pause=p, sync=0, pops=0))
    return s


class WritePauseEveryCut(unittest.TestCase):
    """CA5 judges every cut of the span, not only the last reading, and keeps every unknown it met."""

    def test_an_earlier_cut_over_w_fails_though_the_last_is_within(self):
        _, v = run_wp(span((6, W + 1), (7, 10)))
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertEqual(len(fails(v)), 1)  # one failing cut; every cut also has its per-cut line
        self.assertIn("cut CutSeq 6 (attempt 1), idle: barrier pause %d ns" % (W + 1), v["CA5"][1][0])

    def test_the_reported_max_is_an_earlier_cut(self):
        _, v = run_wp(span((6, W), (7, 10)))
        self.assertEqual(v["CA5"][0], "PASS", v["CA5"])
        self.assertIn("idle: max %d ns over 2 cuts (cut CutSeq 6 (attempt 1))" % W, v["CA5"][1][0])

    def test_an_earlier_unreadable_cut_is_not_forgotten(self):
        cases = {
            "a missing pause": (span((6, None), (7, 10)), "cut CutSeq 6 (attempt 1): no LastCut.BarrierPauseNs"),
            "a CutSeq gap": (span((7, 10), (8, 10)), "CutSeq rose 5 -> 7"),
            "an absent CutSeq": (span((None, 10), (6, 10), (7, 10)), "CutSeq absent on the sample"),
        }
        for name, (s, want) in cases.items():
            _, v = run_wp(s)
            self.assertEqual(v["CA5"][0], "UNKNOWN", (name, v["CA5"]))
            self.assertIn(want, v["CA5"][1][0], name)

    def test_an_absent_cut_seq_does_not_hide_a_fail(self):
        # one sample lost its CutSeq; a cut read elsewhere in the span paused over W: the proven FAIL wins, the unknown
        # is still listed
        _, v = run_wp(span((None, 10), (6, W + 1), (6, W + 1)))
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("cut CutSeq 6", v["CA5"][1][0])
        self.assertTrue(any("CutSeq absent" in f for f in v["CA5"][1][1:]), v["CA5"])
        # and the cut read across the lost sample is judged against the last readable one
        _, v = run_wp(span((6, 10), (None, 10), (7, W + 1)))
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("cut CutSeq 7", v["CA5"][1][0])


SCENARIO = Path(__file__).resolve().parent.parent / "scenarios" / "public" / "chunk-lifecycle.yaml"
CHECKER = Path(__file__).resolve().parent / "cut_attempts.py"


def judge_cmd(text):
    """The chunk-lifecycle judge step that runs cut_attempts.py: its cmd block, dedented (the scenario's own text)."""
    lines = text.splitlines()
    at = [i for i, l in enumerate(lines) if l.strip() == 'env.CHECK: "{{ runner_src }}/checkers/cut_attempts.py"']
    assert len(at) == 1, "exactly one judge step runs cut_attempts.py, found %d" % len(at)
    i = next(j for j in range(at[0], len(lines)) if lines[j].strip() == "cmd: |")
    indent = len(lines[i]) - len(lines[i].lstrip())
    body = []
    for l in lines[i + 1:]:
        if l.strip() and len(l) - len(l.lstrip()) <= indent:
            break
        body.append(l)
    cut = min(len(l) - len(l.lstrip()) for l in body if l.strip())
    return "\n".join(l[cut:] for l in body) + "\n"


def run_bash(bash, cmd, env, timeout=120):
    """bash -c CMD in a process group of its own; at the timeout the whole group is killed (the step's python and
    anything else it started), not bash alone, and the test fails."""
    if os.name == "nt":
        p = subprocess.Popen([bash, "-c", cmd], env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                             creationflags=subprocess.CREATE_NEW_PROCESS_GROUP)
    else:
        p = subprocess.Popen([bash, "-c", cmd], env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                             start_new_session=True)
    try:
        out, err = p.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        if os.name == "nt":
            # Git bash's own children are not in the Windows process tree: bash is killed, and the pipes are not
            # waited on past a short grace (a child still holding them ends on its own)
            subprocess.run(["taskkill", "/F", "/T", "/PID", str(p.pid)], capture_output=True)
            try:
                p.communicate(timeout=5)
            except subprocess.TimeoutExpired:
                pass
        else:
            import signal
            os.killpg(p.pid, signal.SIGKILL)
            p.communicate()
        raise AssertionError("the judge step did not end within %d s: its process group was killed" % timeout)
    return subprocess.CompletedProcess(p.args, p.returncode, out, err)


def git_bash():
    """A POSIX bash; on Windows only Git's (the System32 one is the WSL launcher, never used here)."""
    b = shutil.which("bash")
    if b is None or (os.name == "nt" and "system32" in b.lower()):
        return None
    return b


def posix(p):
    return str(p).replace("\\", "/")


# The four windows as the scenario judges them, each passing every check: the source's and the target's first
# snapshot (the source's beside the guest load), then each one's stop, 100 s later. The holder log of a volume holds
# its snapshot's and its stop's lines.
S = T0 + 100  # the stops' baseline


SHA = "0123456789abcdef0123456789abcdef01234567"  # the product commit the seeded build receipt names
SIZE = 64 * (1 << 30)  # the size the seeded source was created at


def stop_history():
    recs = [{"seq": 1, "kind": "invoke", "verb": "create", "volume": "src", "args": {"size_bytes": SIZE}},
            {"seq": 2, "kind": "complete", "of": 1, "verb": "create", "volume": "src", "outcome": "ok"},
            {"seq": 3, "kind": "invoke", "verb": "restore", "volume": "tgt", "args": {"source": "src", "snapshot": "s1"}},
            {"seq": 4, "kind": "complete", "of": 3, "verb": "restore", "volume": "tgt", "outcome": "ok"}]
    for vol in ("tgt", "src"):
        n = len(recs)
        recs += [{"seq": n + 1, "kind": "observe", "verb": "observe", "volume": vol, "result": {"head": LIVE}},
                 {"seq": n + 2, "kind": "invoke", "verb": "stop", "volume": vol, "args": {"server": "a-" + vol, "epoch": 1}},
                 {"seq": n + 3, "kind": "complete", "of": n + 2, "verb": "stop", "volume": vol, "outcome": "ok",
                  "result": {"sealed_gen": 9, "bracket_begin": "%f" % (S + 1)}},
                 {"seq": n + 4, "kind": "observe", "verb": "observe", "volume": vol, "result": {"head": DETACHED}}]
    recs.append({"seq": len(recs) + 1, "kind": "end"})
    return "\n".join(json.dumps(r) for r in recs)


def judge_files(work, src_first, tgt_first):
    io_, vol = work / "io", work / "vol"
    io_.mkdir()
    vol.mkdir()
    for v, first in (("src", src_first), ("tgt", tgt_first)):
        (io_ / ("%s.first.jsonl" % v)).write_text("\n".join(first) + "\n", encoding="utf-8")
        (io_ / ("%s.first.progress" % v)).write_text("\n".join(CLEAN_CLI) + "\n", encoding="utf-8")
        (io_ / ("%s.detach.jsonl" % v)).write_text(sample(S, 0, 8) + "\n", encoding="utf-8")
        stop_cli = bracket(S + 1, S + 1.2, middle=["%f sealed HEAD generation: 9" % (S + 1.15)])
        (io_ / ("%s.detach.progress" % v)).write_text("\n".join(stop_cli) + "\n", encoding="utf-8")
        holder = [line(T0 + 3, 8, "", volume=v), stop_line(S + 1.05, 8).replace('volume="v"', 'volume="%s"' % v),
                  '%s layout: HEAD write level=INFO volume="%s-1234abcd" gen=8->9 head_write=commit epoch=1' % (logt(S + 1.1), v)]
        (vol / ("a-%s.r1.log" % v)).write_text("\n".join(holder) + "\n", encoding="utf-8")
    (io_ / "src.pace.log").write_text(LOADED + "\n", encoding="utf-8")
    (io_ / "build.txt").write_text("product %s dirty=0\nrunner %s dirty=0\np0 none\n" % (SHA, SHA[::-1]), encoding="utf-8")


@unittest.skipIf(git_bash() is None, "no POSIX bash to run the scenario's judge step")
class ScenarioJudge(unittest.TestCase):
    """chunk-lifecycle's judge step, run as the scenario writes it: both first snapshots are judged with --write-pause
    (CA5), the stops without it, and a CA5 that does not pass fails the step."""

    def judge(self, src_first, tgt_first, yaml_text=None):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            work, art, shim = d / "work", d / "art", d / "bin"
            for p in (work, art, shim):
                p.mkdir()
            judge_files(work, src_first, tgt_first)
            (d / "history.jsonl").write_text(stop_history() + "\n", encoding="utf-8")
            # python3 is this interpreter; the checker is a recording wrapper of the real one (same arguments, its exit)
            (shim / "python3").write_text('#!/bin/sh\nexec "%s" "$@"\n' % posix(sys.executable), encoding="utf-8")
            os.chmod(shim / "python3", 0o755)
            calls = d / "calls.jsonl"
            wrapper = d / "check.py"
            wrapper.write_text(
                "import json, sys\nsys.path.insert(0, %r)\nimport cut_attempts\n"
                "open(%r, 'a', encoding='utf-8').write(json.dumps(sys.argv[1:]) + '\\n')\n"
                "sys.exit(cut_attempts.main(sys.argv[1:]))\n" % (posix(CHECKER.parent), posix(calls)), encoding="utf-8")
            env = dict(os.environ, WORK=posix(work), ART=posix(art), HIST=posix(d / "history.jsonl"), CHECK=posix(wrapper))
            env["PATH"] = str(shim) + os.pathsep + env.get("PATH", "")
            cmd = judge_cmd(yaml_text if yaml_text is not None else SCENARIO.read_text(encoding="utf-8"))
            p = run_bash(git_bash(), cmd, env)
            argv = [json.loads(l) for l in calls.read_text(encoding="utf-8").splitlines()] if calls.exists() else []
            # the CA5 summaries the step left in its artifacts (pause_flatness.py's input)
            self.summaries = {f.name: json.loads(f.read_text(encoding="utf-8")) for f in art.glob("*.pause.json")}
            return p.returncode, p.stdout + p.stderr, {" ".join(a[3:4] + [Path(a[0]).name.split(".")[1]]): a for a in argv}

    def test_the_first_snapshots_carry_write_pause_and_the_stops_do_not(self):
        rc, out, calls = self.judge(paused(W, before=1), paused(W, before=1))
        self.assertEqual(sorted(calls), ["src detach", "src first", "tgt detach", "tgt first"], out)
        for k in ("src first", "tgt first"):
            self.assertIn("--write-pause", calls[k], k)
            self.assertIn("--tail-bound", calls[k], k)
        for k in ("src detach", "tgt detach"):
            self.assertNotIn("--write-pause", calls[k], k)
            self.assertNotIn("--tail-bound", calls[k], k)
            self.assertIn("--stop", calls[k], k)
        self.assertIn("--pace-log", calls["src first"])
        self.assertEqual(rc, 0, out)
        self.assertEqual(out.count("CA5 PASS"), 2, out)
        # each first snapshot leaves its CA5 summary in the artifacts, for the cross-run flatness check
        for k, v in (("src first", "src"), ("tgt first", "tgt")):
            i = calls[k].index("--write-pause-out")
            self.assertTrue(calls[k][i + 1].endswith("/%s.first.pause.json" % v), calls[k])
        self.assertEqual({n: (x["class"], x["verdict"], x["complete"]) for n, x in self.summaries.items()},
                         {"src.first.pause.json": ("loaded", "PASS", True), "tgt.first.pause.json": ("idle", "PASS", True)})
        # each summary carries the run's own size and product, from its history and its build receipt (the row-1 gate's
        # cohort evidence)
        for n, x in self.summaries.items():
            self.assertEqual((x["run"]["size_bytes"], x["run"]["product"], x["run"]["product_dirty"]), (SIZE, SHA, 0), (n, x["run"]))

    def test_a_ca5_that_does_not_pass_fails_the_step(self):
        ok = paused(W, before=1)
        for name, src, tgt, want in (("src over W", paused(W + 1), ok, "CA5 FAIL"),
                                     ("tgt over W", ok, paused(W + 1), "CA5 FAIL"),
                                     ("src pause absent", paused(None), ok, "CA5 UNKNOWN"),
                                     ("tgt CutSeq jump", ok, paused(100, rise=2), "CA5 UNKNOWN"),
                                     ("tgt pause-sync over W", ok, paused(7 * MS, sync=2 * MS), "CA5 FAIL"),
                                     ("src PauseCandidateOps", paused(100, pops=3), ok, "CA5 FAIL"),
                                     ("src SyncNs absent", paused(100, sync=None), ok, "CA5 UNKNOWN"),
                                     # one cut, one field absent: only its own predicate is unknown
                                     ("src timing over W, no ops", paused(7 * MS, sync=2 * MS, pops=None), ok, "CA5 FAIL"),
                                     ("tgt ops 3, no sync", ok, paused(100, sync=None, pops=3), "CA5 FAIL"),
                                     ("src timing within W, no ops", paused(MS, sync=MS // 2, pops=None), ok, "CA5 UNKNOWN"),
                                     # the pre-barrier tail (--tail-bound)
                                     ("src tail over the bound", paused(100, tail=TAIL + 1), ok, "CA5 FAIL"),
                                     ("tgt TailOverBound", ok, paused(100, over=True), "CA5 FAIL"),
                                     ("src no tail fields", paused(100, tail=None, over=None), ok, "CA5 UNKNOWN")):
            rc, out, _ = self.judge(src, tgt)
            self.assertNotEqual(rc, 0, (name, out))
            self.assertIn(want, out, name)
            self.assertEqual([l.split(":")[0] for l in out.splitlines() if l.startswith("CA") and "PASS" not in l.split(":")[0]],
                             [want], (name, out))

    def test_a_total_over_w_by_the_sync_only_passes_the_step(self):
        rc, out, _ = self.judge(paused(7 * MS, sync=5 * MS), paused(W, before=1))
        self.assertEqual(rc, 0, out)
        self.assertEqual(out.count("CA5 PASS"), 2, out)
        self.assertIn("total over W by the in-pause sync only", out)

    def test_without_the_flag_line_the_control_is_red(self):
        # the control's own check: the scenario with its --write-pause line removed judges no CA5 at all
        text = SCENARIO.read_text(encoding="utf-8")
        flag = ('            [ "$2" = first ] && pace="$pace --write-pause --tail-bound --write-pause-out $ART/$1.first.pause.json '
                '--history $HIST --build $WORK/io/build.txt"\n')
        self.assertEqual(text.count(flag), 1)
        rc, out, calls = self.judge(paused(W + 1), paused(W + 1), text.replace(flag, ""))
        self.assertEqual(rc, 0, out)
        self.assertNotIn("CA5", out)
        self.assertNotIn("--write-pause", calls["src first"])


MS = 1000000


class WritePauseSync(unittest.TestCase):
    """CA5 per cut, on its own LastCut: (b) BarrierPauseNs - SyncNs <= W, idle and loaded; (c) SyncNs reported on its
    own, and a total over W whose excess is all SyncNs is a named finding, not a FAIL; (a) PauseCandidateOps 0 on every
    cut. A counted cut without SyncNs or PauseCandidateOps is UNKNOWN."""

    def test_a_total_over_w_by_the_in_pause_sync_only_passes_with_its_finding(self):
        _, v = run_wp(paused(7 * MS, sync=5 * MS), pace_log=LOADED)
        self.assertEqual(v["CA5"][0], "PASS", v["CA5"])
        lines = [f for f in v["CA5"][1] if "total over W by the in-pause sync only" in f]
        self.assertEqual(len(lines), 1, v["CA5"])
        self.assertIn("cut CutSeq 6 (attempt 1), loaded: total over W by the in-pause sync only: pause 7000000 ns, "
                      "sync 5000000 ns, pause-sync 2000000 ns", lines[0])

    def test_pause_minus_sync_over_w_fails(self):
        for pace_log, cls in ((LOADED, "loaded"), (None, "idle")):
            _, v = run_wp(paused(7 * MS, sync=2 * MS), pace_log=pace_log)
            self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
            self.assertIn("cut CutSeq 6 (attempt 1), %s: barrier pause 7000000 ns minus in-pause sync 2000000 ns = 5000000 ns > "
                          "4000000 ns" % cls, v["CA5"][1][0])
        # the boundary: pause - sync exactly W passes, with the sync-only finding
        _, v = run_wp(paused(W + 3 * MS, sync=3 * MS))
        self.assertEqual(v["CA5"][0], "PASS", v["CA5"])
        self.assertTrue(any("in-pause sync only" in f for f in v["CA5"][1]))
        self.assertEqual(run_wp(paused(W + 3 * MS + 1, sync=3 * MS))[1]["CA5"][0], "FAIL")

    def test_per_candidate_work_in_the_pause_fails(self):
        _, v = run_wp(paused(100, pops=3))
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("cut CutSeq 6 (attempt 1), idle: PauseCandidateOps 3 > 0", v["CA5"][1][0])

    def test_an_absent_sync_is_unknown(self):
        _, v = run_wp(paused(100, sync=None))
        self.assertEqual(v["CA5"][0], "UNKNOWN", v["CA5"])
        self.assertIn("no LastCut.SyncNs", v["CA5"][1][0])

    def test_absent_pause_candidate_ops_is_unknown(self):
        _, v = run_wp(paused(100, pops=None))
        self.assertEqual(v["CA5"][0], "UNKNOWN", v["CA5"])
        self.assertIn("no LastCut.PauseCandidateOps", v["CA5"][1][0])

    def test_a_sync_longer_than_its_pause_is_unknown(self):
        # the sync is measured inside the pause: a larger one is no reading of this pause
        _, v = run_wp(paused(100, sync=200))
        self.assertEqual(v["CA5"][0], "UNKNOWN", v["CA5"])
        self.assertIn("SyncNs 200 ns above its BarrierPauseNs 100 ns", v["CA5"][1][0])

    def test_sync_is_reported_per_cut_and_as_the_class_max(self):
        two = span((6, 2 * MS), (7, 3 * MS))
        r6, r7 = json.loads(two[2]), json.loads(two[3])
        r6["LastCut"].update(SyncNs=1500000, CandidateVisits=40)
        r7["LastCut"].update(SyncNs=500000, CandidateVisits=64)
        _, v = run_wp(two[:2] + [json.dumps(r6), json.dumps(r7)])
        self.assertEqual(v["CA5"][0], "PASS", v["CA5"])
        f = v["CA5"][1]
        self.assertIn("idle: max 2500000 ns over 2 cuts (cut CutSeq 7 (attempt unsampled)), pause minus in-pause sync", f[0])
        self.assertIn("max in-pause sync 1500000 ns (cut CutSeq 6 (attempt 1))", f[0])
        self.assertIn("max CandidateVisits 64", f[0])
        self.assertIn("cut CutSeq 6 (attempt 1): pause 2000000 ns, sync 1500000 ns, pause-sync 500000 ns, PauseCandidateOps 0, "
                      "CandidateVisits 40, release not reported", f)

    def test_fail_wins_over_an_unknown_elsewhere(self):
        s = span((6, None), (7, 100))
        r = json.loads(s[3])
        r["LastCut"]["PauseCandidateOps"] = 2
        _, v = run_wp(s[:3] + [json.dumps(r)])
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("PauseCandidateOps 2 > 0", v["CA5"][1][0])
        self.assertTrue(any("no LastCut.BarrierPauseNs" in x for x in v["CA5"][1]))

    def test_the_summary_file(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            def cli(samples, extra=()):
                files = []
                for name, text in (("s", "\n".join(samples)), ("c", "\n".join(CLEAN_CLI)), ("h", "\n".join(CLEAN_LINE)), ("p", LOADED)):
                    (d / name).write_text(text, encoding="utf-8")
                    files.append(str(d / name))
                argv = files[:3] + ["v", "--pace-log", files[3], "--write-pause", "--write-pause-out", str(d / "pause.json")] + list(extra)
                with contextlib.redirect_stdout(io.StringIO()):
                    rc = ca.main(argv)
                return rc, json.loads((d / "pause.json").read_text(encoding="utf-8"))
            rc, out = cli(paused(7 * MS, sync=5 * MS, visits=12))
            self.assertEqual(rc, 0)
            self.assertEqual((out["check"], out["verdict"], out["class"], out["complete"], out["budget_ns"]), ("CA5", "PASS", "loaded", True, W))
            self.assertEqual(out["classes"], {"loaded": {"cuts": 1, "max_pause_minus_sync_ns": 2 * MS, "max_sync_ns": 5 * MS,
                                                         "max_pause_ns": 7 * MS, "max_pause_candidate_ops": 0, "max_candidate_visits": 12,
                                                         "max_barrier_release_ns": None, "max_pause_plus_release_ns": None}})
            # a FAIL still carries its numbers; an UNKNOWN carries none (no class to compare)
            rc, out = cli(paused(7 * MS, sync=2 * MS))
            self.assertEqual((rc, out["verdict"], out["complete"], out["classes"]["loaded"]["max_pause_minus_sync_ns"]), (1, "FAIL", True, 5 * MS))
            self.assertEqual(out["classes"]["loaded"]["max_candidate_visits"], None)
            rc, out = cli(paused(100, sync=None))
            self.assertEqual((rc, out["verdict"], out["complete"], out["classes"]), (1, "UNKNOWN", False, {}))
            rc, out = cli(paused(100), extra=())
            # without --write-pause there is no CA5 to summarize: the option is refused
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                ca.main([str(d / "s"), str(d / "c"), str(d / "h"), "v", "--write-pause-out", str(d / "x.json")])



class WritePausePartialFields(unittest.TestCase):
    """CA5's two predicates of one cut are judged apart: the timing (BarrierPauseNs and SyncNs) and the candidate work
    (PauseCandidateOps). A field absent makes only its own predicate unknown (kept as a finding); either proven FAIL
    wins."""

    def test_a_timing_fail_is_not_hidden_by_absent_ops(self):
        _, v = run_wp(paused(7 * MS, sync=2 * MS, pops=None))
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("barrier pause 7000000 ns minus in-pause sync 2000000 ns = 5000000 ns > 4000000 ns", v["CA5"][1][0])
        self.assertTrue(any("cut CutSeq 6 (attempt 1): no LastCut.PauseCandidateOps" in f for f in v["CA5"][1]), v["CA5"])

    def test_an_in_budget_timing_without_ops_is_unknown(self):
        _, v = run_wp(paused(MS, sync=MS // 2, pops=None))
        self.assertEqual(v["CA5"][0], "UNKNOWN", v["CA5"])
        self.assertIn("no LastCut.PauseCandidateOps", v["CA5"][1][0])

    def test_a_candidate_work_fail_is_not_hidden_by_an_unread_timing(self):
        for name, s in (("no sync", paused(100, sync=None, pops=3)), ("no pause", paused(None, pops=3)),
                        ("sync above the pause", paused(100, sync=200, pops=3))):
            _, v = run_wp(s)
            self.assertEqual(v["CA5"][0], "FAIL", (name, v["CA5"]))
            self.assertIn("cut CutSeq 6 (attempt 1), idle: PauseCandidateOps 3 > 0", v["CA5"][1][0], name)
            self.assertTrue(any("cut CutSeq 6" in f and ("no LastCut." in f or "above its BarrierPauseNs" in f)
                                for f in v["CA5"][1][1:]), (name, v["CA5"]))

    def test_partial_fields_through_the_command_line(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            for name, s, rc, want in (("timing over W, no ops", paused(7 * MS, sync=2 * MS, pops=None), 1, "CA5 FAIL"),
                                      ("timing within W, no ops", paused(MS, sync=MS // 2, pops=None), 1, "CA5 UNKNOWN"),
                                      ("ops 3, no sync", paused(100, sync=None, pops=3), 1, "CA5 FAIL")):
                for n, text in (("s", "\n".join(s)), ("c", "\n".join(CLEAN_CLI)), ("h", "\n".join(CLEAN_LINE))):
                    (d / n).write_text(text, encoding="utf-8")
                with contextlib.redirect_stdout(io.StringIO()) as out:
                    self.assertEqual(ca.main([str(d / "s"), str(d / "c"), str(d / "h"), "v", "--write-pause"]), rc, name)
                self.assertIn(want, out.getvalue(), name)


class RunIdentity(unittest.TestCase):
    """--history and --build put the run's own size and product into the CA5 summary: the size the volume was created
    at (its one create with outcome ok; a restore target's is its source's), and the product commit of the run's build
    receipt (io/build.txt: "product <sha> dirty=<n>")."""

    def summary_of(self, hist, build, volume="v"):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            for n, text in (("s", "\n".join(paused(W))), ("c", "\n".join(CLEAN_CLI)), ("h", "\n".join(CLEAN_LINE)),
                            ("hist", hist), ("build", build)):
                (d / n).write_text(text, encoding="utf-8")
            argv = [str(d / "s"), str(d / "c"), str(d / "h"), volume, "--write-pause", "--write-pause-out", str(d / "o.json"),
                    "--history", str(d / "hist"), "--build", str(d / "build")]
            with contextlib.redirect_stdout(io.StringIO()):
                ca.main(argv)
            return json.loads((d / "o.json").read_text(encoding="utf-8"))["run"]

    @staticmethod
    def hist(*ops):
        recs = []
        for verb, vol, args, outcome in ops:
            recs.append({"seq": len(recs) + 1, "kind": "invoke", "verb": verb, "volume": vol, "args": args})
            recs.append({"seq": len(recs) + 1, "kind": "complete", "of": len(recs), "verb": verb, "volume": vol, "outcome": outcome})
        recs.append({"seq": len(recs) + 1, "kind": "end"})
        return "\n".join(json.dumps(r) for r in recs)

    BUILD = "product %s dirty=0\nrunner %s dirty=0\n" % (SHA, SHA)

    def test_the_summary_records_the_runs_size_and_product(self):
        run = self.summary_of(self.hist(("create", "v", {"size_bytes": SIZE}, "ok")), self.BUILD)
        self.assertEqual((run["volume"], run["size_bytes"], run["product"], run["product_dirty"]), ("v", SIZE, SHA, 0), run)
        self.assertEqual(run["errors"], [])

    def test_a_restore_targets_size_is_its_sources(self):
        h = self.hist(("create", "src", {"size_bytes": SIZE}, "ok"), ("restore", "tgt", {"source": "src", "snapshot": "s1"}, "ok"))
        run = self.summary_of(h, self.BUILD, volume="tgt")
        self.assertEqual(run["size_bytes"], SIZE, run)

    def test_missing_or_ambiguous_records_leave_the_identity_unset(self):
        for name, h in (("no create", self.hist()),
                        ("only a refused create", self.hist(("create", "v", {"size_bytes": SIZE}, "refused"))),
                        ("two ok creates", self.hist(("create", "v", {"size_bytes": SIZE}, "ok"), ("create", "v", {"size_bytes": 2 * SIZE}, "ok"))),
                        ("no size", self.hist(("create", "v", {}, "ok")))):
            run = self.summary_of(h, self.BUILD)
            self.assertIsNone(run["size_bytes"], name)
            self.assertTrue(run["errors"], name)
        # a refused create beside the ok one (chunk-lifecycle's reserved-name step) does not count
        run = self.summary_of(self.hist(("create", "v", {"size_bytes": SIZE}, "ok"), ("create", "v", {"size_bytes": SIZE}, "refused")), self.BUILD)
        self.assertEqual(run["size_bytes"], SIZE, run)
        for build in ("runner %s dirty=0\n" % SHA, "product nothex dirty=0\n", "product %s dirty=0\nproduct %s dirty=0\n" % (SHA, SHA)):
            run = self.summary_of(self.hist(("create", "v", {"size_bytes": SIZE}, "ok")), build)
            self.assertIsNone(run["product"], build)
            self.assertTrue(run["errors"], build)
        run = self.summary_of(self.hist(("create", "v", {"size_bytes": SIZE}, "ok")), "product %s dirty=3\n" % SHA)
        self.assertEqual((run["product"], run["product_dirty"]), (SHA, 3))

    def test_the_records_need_the_summary(self):
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            ca.main(["s", "c", "h", "v", "--write-pause", "--history", "x"])



TAIL = 1 << 20  # the product's preSyncTailBound


def run_tb(samples, pace_log=None):
    return ca.run("\n".join(samples), "\n".join(CLEAN_CLI), "\n".join(CLEAN_LINE), "v", pace_log, None, write_pause=True,
                  tail_bound=True)


class TailBound(unittest.TestCase):
    """CA5 with --tail-bound: per cut, the pre-barrier tail the pause's own sync flushes (LastCut.TailBytes) is at most
    TAIL_BOUND_BYTES and the product did not flag it over its bound (LastCut.TailOverBound); a cut without either field
    (a build without the bounded pre-sync) is UNKNOWN, never PASS. Its own predicate: the timing and candidate-work
    predicates stand beside it, and a FAIL of any wins."""

    def test_the_bound_is_the_products(self):
        self.assertEqual(ca.TAIL_BOUND_BYTES, TAIL)

    def test_a_tail_over_the_bound_fails(self):
        _, v = run_tb(paused(100, tail=TAIL + 1), pace_log=LOADED)
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("cut CutSeq 6 (attempt 1), loaded: TailBytes 1048577 > 1048576", v["CA5"][1][0])

    def test_tail_over_bound_set_fails(self):
        # the product's own flag fails the cut whatever the bytes say
        _, v = run_tb(paused(100, tail=1000, over=True))
        self.assertEqual(v["CA5"][0], "FAIL", v["CA5"])
        self.assertIn("cut CutSeq 6 (attempt 1), idle: TailOverBound set (TailBytes 1000)", v["CA5"][1][0])

    def test_absent_tail_fields_are_unknown(self):
        for name, kw in (("no fields (a build without the fix)", dict(tail=None, over=None)), ("no TailBytes", dict(tail=None)),
                         ("no TailOverBound", dict(over=None)), ("a TailOverBound that is not a boolean", dict(over=0))):
            _, v = run_tb(paused(100, **kw))
            self.assertEqual(v["CA5"][0], "UNKNOWN", (name, v["CA5"]))
            self.assertTrue(any("cut CutSeq 6" in f and "tail is unread" in f for f in v["CA5"][1]), (name, v["CA5"]))

    def test_at_the_bound_passes_and_reports_rounds_and_tail(self):
        _, v = run_tb(paused(100, tail=TAIL, rounds=3), pace_log=LOADED)
        self.assertEqual(v["CA5"][0], "PASS", v["CA5"])
        self.assertIn("max TailBytes 1048576 (cut CutSeq 6 (attempt 1)), max PreSyncRounds 3", v["CA5"][1][0])
        self.assertTrue(any(f.startswith("cut CutSeq 6 (attempt 1): ") and "PreSyncRounds 3, TailBytes 1048576" in f
                            for f in v["CA5"][1]), v["CA5"])

    def test_the_tail_is_its_own_predicate(self):
        # a timing FAIL stands with the tail unread, and a tail FAIL stands with the timing or candidate work unread
        _, v = run_tb(paused(7 * MS, sync=2 * MS, tail=None, over=None))
        self.assertEqual(v["CA5"][0], "FAIL")
        self.assertIn("minus in-pause sync", v["CA5"][1][0])
        for kw in (dict(sync=None), dict(pops=None), dict(pause=None)):
            args = dict(pause=100, tail=TAIL + 1)
            args.update(kw)
            pause = args.pop("pause")
            _, v = run_tb(paused(pause, **args))
            self.assertEqual(v["CA5"][0], "FAIL", (kw, v["CA5"]))
            self.assertTrue(any("TailBytes 1048577 > 1048576" in f for f in v["CA5"][1]), (kw, v["CA5"]))

    def test_without_the_flag_the_tail_is_not_judged(self):
        self.assertEqual(run_wp(paused(100, tail=None, over=None))[1]["CA5"][0], "PASS")
        self.assertEqual(run_wp(paused(100, tail=TAIL + 1, over=True))[1]["CA5"][0], "PASS")

    def test_the_tail_does_not_make_the_window_incomplete(self):
        # flatness reads the timing: a cut whose timing and candidate work were read is complete even with no tail
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            for n, text in (("s", "\n".join(paused(100, tail=None, over=None))), ("c", "\n".join(CLEAN_CLI)), ("h", "\n".join(CLEAN_LINE))):
                (d / n).write_text(text, encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(ca.main([str(d / "s"), str(d / "c"), str(d / "h"), "v", "--write-pause", "--tail-bound",
                                          "--write-pause-out", str(d / "o.json")]), 1)
            self.assertIn("CA5 UNKNOWN", out.getvalue())
            o = json.loads((d / "o.json").read_text(encoding="utf-8"))
            self.assertEqual((o["complete"], o["classes"]["idle"]["max_tail_bytes"], o["classes"]["idle"]["any_tail_over_bound"]),
                             (True, None, None))

    def test_the_summary_carries_the_tail(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            for n, text in (("s", "\n".join(paused(100, tail=5000, rounds=2, presync=900))), ("c", "\n".join(CLEAN_CLI)),
                            ("h", "\n".join(CLEAN_LINE))):
                (d / n).write_text(text, encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(ca.main([str(d / "s"), str(d / "c"), str(d / "h"), "v", "--write-pause", "--tail-bound",
                                          "--write-pause-out", str(d / "o.json")]), 0)
            o = json.loads((d / "o.json").read_text(encoding="utf-8"))
            m = o["classes"]["idle"]
            self.assertEqual((m["max_tail_bytes"], m["any_tail_over_bound"], m["max_pre_sync_rounds"]), (5000, False, 2))
            self.assertEqual((o["cuts"][0]["tail_bytes"], o["cuts"][0]["tail_over_bound"], o["cuts"][0]["pre_sync_rounds"],
                              o["cuts"][0]["pre_sync_ns"]), (5000, False, 2, 900))

    def test_the_flag_needs_write_pause(self):
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            ca.main(["s", "c", "h", "v", "--tail-bound"])


def run_wps(samples, pace_log=None):
    """run_wp, with CA5's summary (what --write-pause-out writes) as a third element of its verdict."""
    summ = {}
    rows, v = ca.run("\n".join(samples), "\n".join(CLEAN_CLI), "\n".join(CLEAN_LINE), "v", pace_log, None, write_pause=True,
                     summary=summ)
    v["CA5"] = (v["CA5"][0], v["CA5"][1], summ)
    return rows, v


class WritePauseRelease(unittest.TestCase):
    """CA5 reports the barrier's release (LastCut.BarrierReleaseNs: the Unlock's wakes, the flusher hold's release and
    the flusher's wake, outside the guest pause) per cut and as the class max, with pause + release as a separate
    informational figure. It is a metric only: no predicate reads it, the budget stays on pause - sync, and an absent
    field (an older build) is "not reported" (null), never 0."""

    def test_release_reported_per_cut_and_in_the_summary(self):
        _, v = run_wps(paused(3 * MS, sync=MS, release=250000), pace_log=LOADED)
        self.assertEqual(v["CA5"][0], "PASS", v["CA5"])
        s = v["CA5"][2]
        self.assertEqual((s["cuts"][0]["barrier_release_ns"], s["cuts"][0]["pause_plus_release_ns"]), (250000, 3 * MS + 250000))
        m = s["classes"]["loaded"]
        self.assertEqual((m["max_barrier_release_ns"], m["max_pause_plus_release_ns"]), (250000, 3 * MS + 250000))
        self.assertTrue(any("release 250000 ns" in f and "pause+release %d ns" % (3 * MS + 250000) in f
                            for f in v["CA5"][1]), v["CA5"][1])

    def test_absent_release_is_not_reported_never_zero(self):
        _, v = run_wps(paused(3 * MS, sync=MS), pace_log=LOADED)
        s = v["CA5"][2]
        self.assertIsNone(s["cuts"][0]["barrier_release_ns"])
        self.assertIsNone(s["cuts"][0]["pause_plus_release_ns"])
        m = s["classes"]["loaded"]
        self.assertIsNone(m["max_barrier_release_ns"])
        self.assertIsNone(m["max_pause_plus_release_ns"])
        self.assertTrue(any("release not reported" in f for f in v["CA5"][1]), v["CA5"][1])

    def test_a_bad_release_value_is_not_reported(self):
        for bad in (-1, "5", True, 1.5):
            s = paused(3 * MS, sync=MS)
            r = json.loads(s[-1])
            r["LastCut"]["BarrierReleaseNs"] = bad
            out = run_wps(s[:-1] + [json.dumps(r)])[1]["CA5"]
            self.assertEqual(out[0], "PASS", bad)
            self.assertIsNone(out[2]["cuts"][0]["barrier_release_ns"], bad)

    def test_the_verdict_is_the_same_with_and_without_release(self):
        cases = {"pass at W": dict(pause=W), "fail at W + 1": dict(pause=W + 1),
                 "over W by the sync only": dict(pause=7 * MS, sync=5 * MS), "fail over the sync": dict(pause=7 * MS, sync=2 * MS),
                 "work in the pause": dict(pause=MS, pops=3), "no sync": dict(pause=MS, sync=None)}
        for name, kw in cases.items():
            for pace_log in (None, LOADED):
                base = run_wps(paused(**kw), pace_log=pace_log)[1]["CA5"]
                for release in (0, 1, W, 100 * MS):
                    got = run_wps(paused(release=release, **kw), pace_log=pace_log)[1]["CA5"]
                    self.assertEqual(got[0], base[0], (name, release))
                    self.assertEqual(fails({"CA5": got}), fails({"CA5": base}), (name, release))
                    self.assertEqual(got[2]["complete"], base[2]["complete"], (name, release))
                    for cls, m in base[2]["classes"].items():
                        for k, x in m.items():
                            self.assertEqual(got[2]["classes"][cls][k] if k not in ("max_barrier_release_ns", "max_pause_plus_release_ns")
                                             else x, x, (name, release, k))

    def test_the_class_max_needs_every_cut(self):
        def two(r6, r7):
            s = span((6, 10), (7, 20))
            out = []
            for line_, rel in zip(s, (None, None, r6, r7)):
                r = json.loads(line_)
                if rel is not None:
                    r["LastCut"]["BarrierReleaseNs"] = rel
                out.append(json.dumps(r))
            return run_wps(out)[1]["CA5"][2]["classes"]["idle"]
        m = two(300, 200)
        self.assertEqual((m["max_barrier_release_ns"], m["max_pause_plus_release_ns"]), (300, 310))
        m = two(300, None)
        self.assertEqual((m["max_barrier_release_ns"], m["max_pause_plus_release_ns"]), (None, None))

    def test_an_incomplete_window_carries_no_release_maxima(self):
        # one window is one class; a cut it could not read leaves the window incomplete, and its summary then has no
        # class figures at all, so no release maxima either (the cut's own raw reading stays in its record)
        for s in (paused(3 * MS, sync=None, release=250000), span((6, 10), (8, 20))):
            _, v = run_wps(s)
            summ = v["CA5"][2]
            self.assertEqual((v["CA5"][0], summ["complete"], summ["classes"]), ("UNKNOWN", False, {}))

    def test_the_summary_file_carries_the_release_keys(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            for name, text in (("s", "\n".join(paused(3 * MS, sync=MS, release=420000))), ("c", "\n".join(CLEAN_CLI)),
                               ("h", "\n".join(CLEAN_LINE))):
                (d / name).write_text(text, encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()):
                rc = ca.main([str(d / "s"), str(d / "c"), str(d / "h"), "v", "--write-pause", "--write-pause-out", str(d / "p.json")])
            out = json.loads((d / "p.json").read_text(encoding="utf-8"))
        self.assertEqual(rc, 0)
        m = out["classes"]["idle"]
        self.assertEqual((m["max_barrier_release_ns"], m["max_pause_plus_release_ns"]), (420000, 3 * MS + 420000))
        self.assertEqual(out["cuts"][0]["barrier_release_ns"], 420000)


if __name__ == "__main__":
    unittest.main()
