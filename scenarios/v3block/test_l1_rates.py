"""Plan A rejects a summary-only history and repeated calibrations."""

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

RATES = Path(__file__).with_name("l1-rates.py")


def history(run, *, actual=True):
    records = []
    def add(kind, t, **fields):
        records.append(dict(seq=len(records) + 1, kind=kind, mono_ns=t, **fields))
        return len(records)

    if actual:
        add("observe", 1, verb="load_step", result={"step": "baseline", "edge": "start"})
        for i, verb in enumerate(("write", "cut", "snapshot", "snapshot_delete"), 2):
            seq = add("invoke", i * 10, verb=verb, volume="v001")
            add("complete", i * 10 + 1, verb=verb, volume="v001", of=seq, outcome="ok")
    for kind, verbs in (("capacity", ("write", "cut")), ("snapshot", ("snapshot", "snapshot_delete"))):
        row = dict(step="baseline", mode="inflight", inflight=1, volumes=["v001"], duration_seconds=900,
                   started=2, completed=2, achieved_rate=10 + run / 10,
                   by_outcome={v: {"ok": 1} for v in verbs})
        if kind:
            row["load"] = kind
        add("observe", 900_000_000_001, verb="load_summary", result=row)
    if actual:
        add("observe", 900_000_000_002, verb="load_step", result={"step": "baseline", "edge": "stop"})
    add("end", 900_000_000_003)
    return "\n".join(json.dumps(row) for row in records) + "\n"


class RatesTest(unittest.TestCase):
    def rates(self, samples):
        with tempfile.TemporaryDirectory() as directory:
            paths = [Path(directory) / f"{i}.jsonl" for i in range(3)]
            for path, sample in zip(paths, samples):
                path.write_text(sample, encoding="utf-8")
            return subprocess.run([sys.executable, "-I", str(RATES), *paths], capture_output=True, text=True)

    def test_summary_only_does_not_count(self):
        result = self.rates([history(i, actual=False) for i in range(3)])
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)

    def test_distinct_paths_do_not_make_copies_distinct_runs(self):
        result = self.rates([history(0)] * 3)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)

    def test_three_distinct_closed_histories_produce_auditable_rates(self):
        result = self.rates([history(i) for i in range(3)])
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        report = json.loads(result.stdout)
        self.assertEqual(report["write"]["median"], 10.1)
        self.assertEqual(report["snapshot"]["median"], 10.1)
        self.assertEqual(len({item["sha256"] for item in report["histories"]}), 3)


if __name__ == "__main__":
    unittest.main()
