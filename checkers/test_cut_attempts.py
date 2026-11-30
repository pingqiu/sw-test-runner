"""Controls of cut_attempts.

- A real 1 TiB restore target's first cut after a restart (testdata/cut-attempts): 16 attempts over 16 requests, two
  commits refused for naming the cut's own earlier upload, and a second whole-volume staging pass for one candidate.
- Small synthetic cuts, one defect each: a fast cut between two samples, a sub-second refusal followed by a
  publication, an unsampled refusal, two lines in one attempt's interval, a counter reset, a duplicate pass hidden
  behind an unmeasured baseline, the written-chunks term, and unreadable inputs of every kind.
Each check must catch its defect, pass when the defect is absent, and answer UNKNOWN on input it cannot read."""
import datetime as dt
import json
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


def sample(t, staged, dirty, attempt=None, start=None, phase="upload"):
    cut = None if attempt is None else {"attempt": attempt, "phase": phase, "attempt_started_at": iso(start), "started_at": iso(start)}
    return json.dumps({"t": t, "CurrentCut": cut, "StagedChunks": staged, "DirtyChunks": dirty})


def line(t, candidates, err, volume="v"):
    return '%s level=INFO storage: cut phases phase_scope=publication volume="%s" candidates=%d uploaded=0 total_ms=1 err="%s"' % (
        logt(t), volume, candidates, err)


REFUSED = "storage: capture CAS not applied: layout: commit names an object not written yet: pool/0/0-ab (absent)"


def run(samples, cli=(), holder=(), written=0):
    return ca.run("\n".join(samples), "\n".join(cli), "\n".join(holder), "v", written)


def verdicts(v):
    return {k: x[0] for k, x in v.items()}


class RealCut(unittest.TestCase):
    def setUp(self):
        self.rows, self.v = ca.run(*inputs(), "vol1")

    def test_one_row_per_attempt(self):
        self.assertEqual([r["attempt"] for r in self.rows], [str(i) for i in range(1, 17)])

    def test_candidates_come_from_the_samples(self):
        r1 = self.rows[0]
        self.assertEqual(r1["end"], "request bound")
        self.assertEqual((r1["candidates"], r1["line_candidates"]), (262144, 0))
        self.assertTrue(r1["staging_cut_off"])

    def test_a_wrapped_request_line_keeps_its_time_left(self):
        self.assertEqual(self.rows[0]["request_left"], "1h55m4s")

    def test_ca1_catches_both_refusals(self):
        verdict, findings = self.v["CA1"]
        self.assertEqual(verdict, "FAIL")
        self.assertEqual([f.split(":")[0] for f in findings], ["attempt 7", "attempt 15"])

    def test_ca2_counts_from_the_pre_cut_baseline(self):
        verdict, findings = self.v["CA2"]
        self.assertEqual(verdict, "FAIL")
        self.assertIn("524288 chunks staged from the pre-cut baseline for a dirty set of 262144", findings[0])

    def test_ca3_sees_the_publish(self):
        self.assertEqual(self.v["CA3"], ("PASS", ["attempt 16"]))


class Synthetic(unittest.TestCase):
    def test_a_fast_cut_between_two_samples_still_counts(self):
        rows, v = run([sample(T0, 0, 4), sample(T0 + 2, 4, 0)], holder=[line(T0 + 1, 4, "")])
        self.assertEqual([r["attempt"] for r in rows], ["unsampled"])
        self.assertEqual(verdicts(v), {"CA1": "PASS", "CA2": "UNKNOWN", "CA3": "PASS"})

    def test_a_sub_second_refusal_then_a_publication_keep_their_own_lines(self):
        s = [sample(T0, 0, 8), sample(T0 + 0.1, 1, 8, 1, T0 + 0.05), sample(T0 + 0.7, 5, 8, 2, T0 + 0.6), sample(T0 + 3, 8, 0)]
        rows, v = run(s, holder=[line(T0 + 0.5, 8, REFUSED), line(T0 + 2, 8, "")])
        self.assertEqual([(r["attempt"], r["end"][:7]) for r in rows], [("1", "refused"), ("2", "publish")])
        self.assertEqual(verdicts(v), {"CA1": "FAIL", "CA2": "PASS", "CA3": "PASS"})

    def test_an_unsampled_refusal_still_fails_ca1(self):
        s = [sample(T0, 0, 8), sample(T0 + 5, 6, 8, 2, T0 + 4), sample(T0 + 9, 8, 0)]
        rows, v = run(s, holder=[line(T0 + 3, 8, REFUSED), line(T0 + 8, 8, "")])
        self.assertEqual([r["attempt"] for r in rows], ["unsampled", "2"])
        self.assertEqual(v["CA1"][0], "FAIL")

    def test_two_lines_in_one_interval_make_two_rows(self):
        s = [sample(T0, 0, 8), sample(T0 + 1, 2, 8, 1, T0 + 0.5), sample(T0 + 9, 8, 0)]
        rows, v = run(s, holder=[line(T0 + 2, 8, "context canceled"), line(T0 + 3, 8, REFUSED)])
        self.assertEqual([r["attempt"] for r in rows], ["1", "unsampled"])
        self.assertEqual(rows[0]["end"], "request bound")
        self.assertEqual(v["CA1"][0], "FAIL")

    def test_an_extra_line_is_not_given_to_the_next_attempt(self):
        s = [sample(T0, 0, 8), sample(T0 + 1, 2, 8, 1, T0 + 0.5), sample(T0 + 5, 6, 8, 2, T0 + 4), sample(T0 + 9, 8, 0)]
        rows, _ = run(s, holder=[line(T0 + 2, 8, "context canceled"), line(T0 + 3, 8, REFUSED), line(T0 + 6, 8, "")])
        self.assertEqual([(r["attempt"], r["end"][:7]) for r in rows], [("1", "request"), ("unsampled", "refused"), ("2", "publish")])

    def test_a_duplicate_pass_behind_an_active_first_sample_fails(self):
        # pre-cut counter 0, first active 100, final 200, dirty 100: 200 were staged
        s = [sample(T0, 0, 100), sample(T0 + 1, 100, 100, 1, T0 + 0.5), sample(T0 + 9, 200, 0)]
        _, v = run(s, holder=[line(T0 + 8, 100, "")])
        self.assertEqual(v["CA2"][0], "FAIL")

    def test_the_written_chunks_widen_the_bound(self):
        s = [sample(T0, 0, 100), sample(T0 + 1, 50, 100, 1, T0 + 0.5), sample(T0 + 9, 120, 0)]
        holder = [line(T0 + 8, 100, "")]
        self.assertEqual(run(s, holder=holder)[1]["CA2"][0], "FAIL")
        self.assertEqual(run(s, holder=holder, written=20)[1]["CA2"][0], "PASS")

    def test_no_published_line_with_the_last_line_present_fails_ca3(self):
        s = [sample(T0, 0, 8), sample(T0 + 1, 2, 8, 1, T0 + 0.5)]
        self.assertEqual(run(s, holder=[line(T0 + 2, 8, "context canceled")])[1]["CA3"][0], "FAIL")
        self.assertEqual(run(s, holder=[])[1]["CA3"][0], "UNKNOWN")


class Unreadable(unittest.TestCase):
    def assert_unknown(self, samples, cli=(), holder=()):
        _, v = run(samples, cli, holder)
        self.assertEqual(set(verdicts(v).values()), {"UNKNOWN"}, v)

    ok = [sample(T0, 0, 8), sample(T0 + 1, 2, 8, 1, T0 + 0.5), sample(T0 + 3, 8, 0)]
    pub = [line(T0 + 2, 8, "")]

    def test_the_clean_cut_passes(self):
        self.assertEqual(verdicts(run(self.ok, holder=self.pub)[1]), {"CA1": "PASS", "CA2": "PASS", "CA3": "PASS"})

    def test_a_counter_reset(self):
        self.assert_unknown([sample(T0, 0, 8), sample(T0 + 1, 150, 8, 1, T0 + 0.5), sample(T0 + 2, 0, 8, 1, T0 + 0.5), sample(T0 + 3, 50, 0)], holder=self.pub)

    def test_no_pre_cut_baseline(self):
        self.assert_unknown(self.ok[1:], holder=self.pub)

    def test_a_missing_counter(self):
        self.assert_unknown([sample(T0, 0, 8), json.dumps({"t": T0 + 1, "CurrentCut": None, "DirtyChunks": 8})], holder=self.pub)

    def test_a_negative_counter(self):
        self.assert_unknown([sample(T0, 0, 8), sample(T0 + 1, -1, 8)], holder=self.pub)

    def test_a_broken_sample_line(self):
        self.assert_unknown(self.ok + ["{not json"], holder=self.pub)

    def test_an_attempt_without_its_start(self):
        bad = json.dumps({"t": T0 + 1, "CurrentCut": {"attempt": 1, "phase": "upload"}, "StagedChunks": 2, "DirtyChunks": 8})
        self.assert_unknown([self.ok[0], bad], holder=self.pub)

    def test_garbage_in_the_cli_file(self):
        self.assert_unknown(self.ok, cli=["no timestamp here"], holder=self.pub)

    def test_a_gap_in_the_requests(self):
        self.assert_unknown(self.ok, cli=["%f sw-block ops chunk snapshot: request 2 ended: unavailable (x) after 5m" % T0], holder=self.pub)

    def test_an_unterminated_err(self):
        self.assert_unknown(self.ok, holder=[line(T0 + 2, 8, "")[:-1]])

    def test_a_line_without_candidates(self):
        self.assert_unknown(self.ok, holder=[line(T0 + 2, 8, "").replace("candidates=8 ", "")])

    def test_no_samples(self):
        self.assert_unknown([], holder=self.pub)

    def test_other_volume_lines_are_not_this_cut(self):
        _, v = run(self.ok, holder=[line(T0 + 2, 8, "", volume="other")])
        self.assertEqual(v["CA3"][0], "UNKNOWN")


if __name__ == "__main__":
    unittest.main()
