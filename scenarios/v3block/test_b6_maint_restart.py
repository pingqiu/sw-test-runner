import json
from pathlib import Path
import tempfile
import unittest

from b6_maint_restart import measure, restart_rows


START = "2026/12/12 12:00:00 durable: maintenance volume=wb: kicked during the startup wait: attempting the first cut now"
PHASE = "2026/12/12 12:02:29 storage: cut phases phase_scope=publication work_scope=attempt volume=\"wb\" noop=false candidates=16 total_ms=149000.250"
RETURN = "2026/12/12 12:02:30 durable: maintenance volume=wb: first cut attempt after the kick returned (err=cut_stalled)"


class MaintRestartTest(unittest.TestCase):
    def test_full_span_includes_time_outside_engine_timer(self):
        row = measure([START, PHASE, RETURN], "wb")
        self.assertEqual(row["dirty_start_cut_ms"], 150_000)
        self.assertEqual(row["cut_engine_ms"], 149000.250)
        self.assertEqual(row["cut_return"], "cut_stalled")
        self.assertEqual(row["margin_at_2_min_ms"], -30_000)
        self.assertEqual(row["margin_at_6_min_ms"], 210_000)

    def test_incomplete_ambiguous_or_noop_attempt_has_no_duration(self):
        cases = ([START, PHASE], [START, PHASE, PHASE, RETURN],
                 [START, PHASE.replace("noop=false", "noop=true"), RETURN],
                 [START, PHASE.replace("149000.250", "151001.000"), RETURN])
        for rows in cases:
            with self.subTest(rows=rows):
                self.assertNotIn("dirty_start_cut_ms", measure(rows, "wb"))

    def test_selects_the_successful_restart_log(self):
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            (work/"a-wb.42.log").write_text("\n".join([START, PHASE, RETURN]), encoding="utf-8")
            history = work/"history.jsonl"
            rows = [
                {"kind": "invoke", "verb": "restart", "seq": 1,
                 "args": {"process": "blockvolume:1", "volume": "wb"}},
                {"kind": "complete", "verb": "restart", "seq": 2, "of": 1,
                 "outcome": "ok", "result": {"log": "/owned/vol/a-wb.42.log", "pid": 9}},
                {"kind": "invoke", "verb": "restart", "seq": 3, "args": {"process": "blockmaster"}},
                {"kind": "complete", "verb": "restart", "seq": 4, "of": 3, "outcome": "ok",
                 "result": {"log": "/owned/vol/a-wb.42.log"}},
            ]
            history.write_text("".join(json.dumps(row)+"\n" for row in rows), encoding="utf-8")
            row, = restart_rows(history, work)
            self.assertEqual(row["holder_pid"], 9)
            self.assertEqual(row["restart_seq"], 2)
            self.assertEqual(row["dirty_start_cut_ms"], 150_000)
