"""Controls of cut_attempts on a real 1 TiB restore target's first cut after a restart (testdata/cut-attempts):
16 attempts over 16 requests, two commits refused for naming the cut's own earlier upload, and a whole-volume second
staging pass for one candidate chunk. Each check must catch its defect there, pass on a seeded clean variant of the same
data, and answer UNKNOWN on an input it cannot read."""
import json
import unittest
from pathlib import Path

import cut_attempts as ca

DATA = Path(__file__).resolve().parent / "testdata" / "cut-attempts"


def inputs():
    return [(DATA / n).read_text(encoding="utf-8") for n in ("samples.jsonl", "cli.progress", "holder-lines.txt")]


def clean_variant():
    """The same cut as if attempt 7 had published: its refused line becomes a published one, and nothing after it."""
    samples, cli, holder = inputs()
    keep = []
    for line in samples.splitlines():
        r = json.loads(line)
        a = (r.get("CurrentCut") or {}).get("attempt")
        if a is None or a <= 7:
            keep.append(line)
    hl = holder.splitlines()
    i = next(n for n, l in enumerate(hl) if ca.NOT_WRITTEN in l)
    published = hl[i].split(' err="', 1)[0] + ' err=""'
    return "\n".join(keep), cli, "\n".join(hl[:i] + [published])


class RealCut(unittest.TestCase):
    def setUp(self):
        self.rows, self.v = ca.run(*inputs(), "vol1")

    def test_one_row_per_attempt(self):
        self.assertEqual([r["attempt"] for r in self.rows], list(range(1, 17)))

    def test_bound_ended_attempts_are_not_measured(self):
        r1 = self.rows[0]
        self.assertEqual(r1["end"], "request bound")
        self.assertFalse(r1["candidates_measured"])
        self.assertTrue(r1["staging_cut_off"])
        self.assertGreater(r1["staged"], 50000)

    def test_attempt_seven_compared_every_chunk_and_was_refused(self):
        r7 = self.rows[6]
        self.assertEqual(r7["candidates"], "262144")
        self.assertIn(ca.NOT_WRITTEN, r7["end"])

    def test_ca1_catches_both_refusals(self):
        verdict, findings = self.v["CA1"]
        self.assertEqual(verdict, "FAIL")
        self.assertEqual([f.split(":")[0] for f in findings], ["attempt 7", "attempt 15"])

    def test_ca2_catches_the_second_staging_pass(self):
        verdict, findings = self.v["CA2"]
        self.assertEqual(verdict, "FAIL")
        self.assertIn("for a dirty set of 262144", findings[0])

    def test_ca3_sees_the_publish(self):
        self.assertEqual(self.v["CA3"], ("PASS", ["attempt 16"]))

    def test_table_has_every_attempt(self):
        t = ca.table(self.rows).splitlines()
        self.assertEqual(len(t), 2 + 16)
        self.assertIn("(not measured)", t[2])


class CleanVariant(unittest.TestCase):
    def test_all_pass(self):
        rows, v = ca.run(*clean_variant(), "vol1")
        self.assertEqual(len(rows), 7)
        self.assertEqual({k: x[0] for k, x in v.items()}, {"CA1": "PASS", "CA2": "PASS", "CA3": "PASS"})


class Unreadable(unittest.TestCase):
    def test_a_broken_sample_line_is_unknown_for_all(self):
        samples, cli, holder = inputs()
        _, v = ca.run(samples + "\n{not json\n", cli, holder, "vol1")
        self.assertEqual({x[0] for x in v.values()}, {"UNKNOWN"})

    def test_no_sampled_attempt_is_unknown(self):
        _, v = ca.run('{"t": 1, "CurrentCut": null}\n', "", "", "vol1")
        self.assertEqual({x[0] for x in v.values()}, {"UNKNOWN"})

    def test_other_volume_lines_are_ignored(self):
        samples, cli, holder = inputs()
        rows, v = ca.run(samples, cli, holder.replace('volume="vol1"', 'volume="other"'), "vol1")
        self.assertEqual(v["CA3"][0], "FAIL")
        self.assertTrue(all(r["end"] == "no cut-phases line" for r in rows))


if __name__ == "__main__":
    unittest.main()
