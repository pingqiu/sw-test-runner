"""Scenario-shaped positive and missing-evidence controls for the soak preflight."""
import json
import os
import re
import unittest
from types import SimpleNamespace
from pathlib import Path
from unittest.mock import patch

import history_check as hc
import soak_verdict as sv
import test_history_check as history_tests
import test_rg as rg_tests
import test_soak_verdict_reruns as recorded_reruns


ROOT = Path(__file__).resolve().parents[1]
SCENARIO = ROOT / "scenarios/v3block/soak-24h.yaml"
PRODUCT = ROOT / "packs/v3block/product"
# Match each required check to evidence the scenario produces: normal I/O and
# deletion, a refusal bracket, a holder reset with readback, a master outage,
# or the continuously active holder and volume sampled throughout the soak.
WITNESSES = {
    "C0": "m0 fixture",
    "C1": "m0 fixture",
    "C2": "m0 fixture",
    "C3": "m0 fixture",
    "C5": "C5 refusal",
    "C6": "C6 unknown resolved",
    "C7": "m0 fixture",
    "DUR": "C6 unknown resolved",
    "MO": "MO outage",
    "RG": "steady load",
}


def scenario_value(name):
    text = SCENARIO.read_text(encoding="utf-8")
    return re.search(rf'^  {name}: "([^"]+)"$', text, re.M).group(1)


class SoakJudgeability(unittest.TestCase):
    def test_configured_checkers_have_scenario_witnesses(self):
        configured = os.environ.get("SOAK_CHECKERS", scenario_value("checkers")).split(",")
        self.assertTrue(configured and all(configured), configured)
        self.assertEqual(len(set(configured)), len(configured), configured)
        self.assertEqual(set(configured) - WITNESSES.keys(), set(), "missing scenario witnesses")
        corpus = history_tests.Judged().corpus()
        results = {}
        for name in configured:
            with self.subTest(checker=name):
                witness = WITNESSES[name]
                if witness not in results:
                    if name == "RG":
                        load = os.environ.get("SOAK_LOAD_VOLUME", scenario_value("load_volume"))
                        self.assertEqual(load, rg_tests.RGSteadyLoadVolume.shape["load_volume"])
                        series = rg_tests.RGSteadyLoadVolume().history(lambda _: 3)
                        results[witness] = {"RG": rg_tests.rg(series)}
                    else:
                        results[witness] = hc.check(history_tests.dump(corpus[witness]))
                verdict = results[witness][name]
                self.assertEqual(verdict["verdict"], "PASS", verdict)
                self.assertGreater(verdict["judged"], 0, verdict)

    def test_end_record_alone_cannot_pass_any_required_checker(self):
        results = hc.check(history_tests.dump(history_tests.synth()))
        for name in WITNESSES:
            with self.subTest(checker=name):
                self.assertIn(results[name]["verdict"], {"FAIL", "UNKNOWN"}, results[name])
                self.assertEqual(results[name]["judged"], 0, results[name])


    def test_typed_codes_have_cited_outcomes(self):
        rows, error = sv.load_table(PRODUCT / "expectations.json")
        self.assertIsNotNone(rows, error)
        outcomes = json.loads((PRODUCT / "outcomes.json").read_text(encoding="utf-8"))["rows"]
        by_id = {"|".join(outcome[field] for field in ("action", "path", "code")): outcome
                 for outcome in outcomes}
        checked = 0
        for row in rows.values():
            if not row.get("proposed", True):
                continue
            for code in row["codes"]:
                checked += 1
                with self.subTest(row=row["id"], code=code):
                    cited = [by_id[key] for key in row["outcome_row"] if by_id[key]["code"] == code]
                    self.assertTrue(row["rule"].strip())
                    self.assertTrue(cited, "typed allowance has no cited product outcome")
                    for outcome in cited:
                        self.assertTrue(outcome["cite"].strip())
                        self.assertTrue(outcome["action"] == "*" or outcome["action"] in row["action"])
                        self.assertEqual(outcome["outcome"], row["expect"])

                    other = "preflight_unregistered_code"
                    self.assertNotIn(other, row["codes"] + row["env"])
                    answer = row["expect"]

                    def verdict(candidate, observed_code):
                        return sv.judge_answer(None, candidate, answer, observed_code, 0, 0, (0, 0))[0]

                    self.assertEqual(verdict(row, code), "inside")
                    self.assertEqual(verdict(row, other), "fail")
        self.assertGreater(checked, 0)


    def test_tightening_delete_free_removes_recorded_rerun_allowance(self):
        recs = recorded_reruns.records(recorded_reruns.DELETES)
        table = recorded_reruns.real_table()
        row = next(row for row in table["rows"] if row["id"] == "delete.free")
        original, _ = recorded_reruns.v2(recs, table)
        self.assertEqual(original["declared_reruns"], {"harness": 9, "product": 0})
        self.assertEqual(original["row_fail_count"], 0, original["row_fails"])

        del row["rerun_codes"]
        tightened, _ = recorded_reruns.v2(recs, table)
        self.assertEqual(tightened["row_fail_count"], 9, tightened["row_fails"])
        for seq in recorded_reruns.REFUSED:
            self.assertTrue(any(f"invoke seq {seq})" in fail for fail in tightened["row_fails"]),
                            tightened["row_fails"])

    def test_tightening_snapshot_delete_busy_exposes_the_startup_exemption(self):
        recs = recorded_reruns.records(recorded_reruns.V19)
        table = recorded_reruns.real_table()
        row = next(row for row in table["rows"] if row["id"] == "snapdel.free")
        row["env"].remove("layout_busy")
        tightened, _ = recorded_reruns.v2(recs, table)
        self.assertEqual(tightened["row_fail_count"], 0, tightened["row_fails"])

        # The recorded startup-wait answers bypass the ordinary row. A policy
        # of "must answer ok" would have to remove that exemption as well.
        with patch.object(sv, "busy_startup_wait", return_value=False):
            strict, _ = recorded_reruns.v2(recs, table)
        self.assertEqual(strict["row_fail_count"], 9, strict["row_fails"])
        self.assertTrue(all("row snapdel.free" in fail and "code layout_busy" in fail
                            for fail in strict["row_fails"]), strict["row_fails"])

    def test_environment_allowances_match_the_calls_wire_codes(self):
        rows, error = sv.load_table(PRODUCT / "expectations.json")
        self.assertIsNotNone(rows, error)
        start = 10 * sv.S
        end = 20 * sv.S
        evidence = SimpleNamespace(master_faults=[(start, end, 1)], first_full=(start, 1))
        cases = (
            ("create.fresh", "remote_unavailable", "fail"),  # chunk CLI spelling, not v3ctl's gRPC code
            ("create.fresh", "Unavailable", "fail"),         # no confirmed outage evidence
            ("create.fresh", "DeadlineExceeded", "fail"),    # no confirmed outage evidence
            ("write.attached", "remote_full", "fail"),       # guest device I/O emits no typed code
            ("write.attached", None, "v5"),                  # the uncoded failure is still surfaced by V5
        )
        for name, code, want in cases:
            with self.subTest(row=name, code=code):
                got, why = sv.judge_answer(evidence, rows[name], "unknown", code,
                                           end, start, (1, start))
                self.assertEqual(got, want, why)

    def test_stuck_delete_is_not_a_busy_allowance(self):
        rows, error = sv.load_table(PRODUCT / "expectations.json")
        self.assertIsNotNone(rows, error)
        for name in ("snapdel.free", "snapdel.intent_pending"):
            with self.subTest(row=name):
                got, why = sv.judge_answer(None, rows[name], "unknown", "delete_intent_stuck",
                                            20 * sv.S, 10 * sv.S, (1, 10 * sv.S))
                self.assertEqual(got, "fail", why)

    def test_environment_allowances_are_bounded(self):
        rows, error = sv.load_table(PRODUCT / "expectations.json")
        self.assertIsNotNone(rows, error)
        start = 10 * sv.S
        end = 20 * sv.S
        checked = set()
        for row in rows.values():
            if not row.get("proposed", True):
                continue
            for code in row["env"]:
                checked.add(code)
                with self.subTest(row=row["id"], code=code):
                    self.assertTrue(row["bound"].strip())
                    rd = SimpleNamespace(master_faults=[(start, end, 1)], first_full=(start, 1),
                                         v2_requests={1: "request"}, v2_invokes={1: (start, row["action"][0], "v1", row["id"], None)})
                    settled = {(row["action"][0], "v1", "request"): [(end + 1, "ok", None, end)]}

                    def assertion(want, invoke_time, complete_time, busy=(1, start), settles=None):
                        result, why = sv.judge_answer(rd, row, "unknown", code, complete_time, invoke_time,
                                                      busy, of=1, settles=settles)
                        self.assertEqual(result, want, why)

                    if code in sv.CREATE_OUTAGE_CODES:
                        for invoke_time, complete_time, expected in (
                            (start, end, "inside"),
                            (start - 1, end, "inside"),
                            (end + 1, end + 2, "fail"),
                            (start, end + 1, "inside" if code == "DeadlineExceeded" else "fail"),
                        ):
                            result, why = sv.judge_answer(rd, row, "unknown", code, complete_time, invoke_time,
                                                          (1, start), create_windows=[(start, end)])
                            self.assertEqual(result, expected, why)
                    elif code == sv.UNAVAILABLE_CODE:
                        assertion("inside", start, end)
                        assertion("fail", end + 1, end + 2)
                    elif code == sv.FULL_CODE:
                        deadline = start + sv.FULL_TOLERANCE_S * sv.S
                        assertion("inside", start, deadline)
                        assertion("fail", start, deadline + 1)
                    elif code in sv.BUSY_CODES:
                        deadline = start + sv.BUSY_MAX_S * sv.S
                        spent = "fail" if row.get("stuck_fail") else "unknown"
                        assertion("inside", start, deadline, (sv.BUSY_MAX_ANSWERS, start))
                        assertion(spent, start, deadline + 1)
                        assertion(spent, start, end, (sv.BUSY_MAX_ANSWERS + 1, start))
                    elif code == sv.STALL_CODE:
                        assertion("inside", start, end, settles=settled)
                        # Settling another request does not establish this one.
                        unrelated = {(row["action"][0], "v1", "other"): [(end + 1, "ok", None, end)]}
                        assertion("unknown", start, end, settles=unrelated)
                    else:
                        self.fail(f"environment allowance {code} lacks a boundary witness")
        self.assertTrue(checked, "no scenario environment allowance was exercised")


if __name__ == "__main__":
    unittest.main()
