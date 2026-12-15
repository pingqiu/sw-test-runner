import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import release_b4


SOAK = Path(__file__).resolve().parents[1] / "scenarios" / "v3block"
spec = importlib.util.spec_from_file_location("release_b4_soak", SOAK / "release-b4-soak.py")
soak = importlib.util.module_from_spec(spec)
spec.loader.exec_module(soak)


class B4(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        self.history = self.root / "history.jsonl"

    def history_for(self, steps, health=None):
        n = 0
        with self.history.open("w", encoding="utf-8") as stream:
            for verb, volume, args, answer in steps:
                inv = dict(seq=n+1, kind="invoke", verb=verb, volume=volume, args=args, mono_ns=n*1000000)
                done = dict(seq=n+2, kind="complete", of=n+1, verb=verb, volume=volume,
                            outcome="ok", result=answer, mono_ns=(n+1)*1000000)
                stream.write(json.dumps(inv)+"\n"+json.dumps(done)+"\n")
                n += 2
            if health is not None:
                n += 1
                stream.write(json.dumps(dict(seq=n, kind="observe", verb="healthy",
                                             result=health))+"\n")
            stream.write(json.dumps(dict(seq=n+1, kind="end", result={"open_invocations": 0}))+"\n")

    def test_upgrade_detects_missing_and_corrupted_rollback_blocks(self):
        matrix = [("write", "a"), ("read", "a"), ("read", "a"),
                  ("write", "b"), ("read", "b"), ("read", "b")]
        steps = []
        for verb, byte in matrix:
            for lba in range(1024):
                args = {"lba": lba}
                target = args if verb == "write" else {}
                target["sha256"] = byte*64
                steps.append((verb, "v1", args, target if verb == "read" else {}))
        self.history_for(steps)
        self.assertEqual(release_b4.upgrade(self.history)["verdict"], "PASS")
        self.history_for(steps[:-1])
        self.assertEqual(release_b4.upgrade(self.history)["coverage"]["rollback_reads_v114"], 1023)
        steps[-1][3]["sha256"] = "c"*64
        self.history_for(steps)
        self.assertIn("rollback_reads_v114: hash mismatch at block 1023", release_b4.upgrade(self.history)["failures"])

    def upgrade_steps(self):
        steps = []
        for verb, byte in [("write", "a"), ("read", "a"), ("read", "a"),
                           ("write", "b"), ("read", "b"), ("read", "b")]:
            for lba in range(1024):
                if verb == "write":
                    steps.append((verb, "v1", {"lba": lba, "sha256": byte*64}, {}))
                else:
                    steps.append((verb, "v1", {"lba": lba}, {"sha256": byte*64}))
        return steps

    def test_upgrade_control_is_rejected_on_the_runs_own_history(self):
        self.history_for(self.upgrade_steps())
        before = self.history.read_text(encoding="utf-8")
        report = release_b4.upgrade_control(self.history, self.root / "control.jsonl")
        self.assertTrue(report["rejected"], report)
        self.assertEqual(report["block"], 1023)
        self.assertEqual(report["failures"], [])
        self.assertEqual(report["control_failures"], ["rollback_reads_v114: hash mismatch at block 1023"])
        self.assertEqual(self.history.read_text(encoding="utf-8"), before, "the control changed the run's history")
        self.assertEqual(release_b4.upgrade(self.history)["verdict"], "PASS")

    def test_upgrade_control_without_a_read_digest_is_an_error(self):
        self.history_for([("write", "v1", {"lba": 0, "sha256": "a"*64}, {})])
        with self.assertRaises(ValueError):
            release_b4.upgrade_control(self.history, self.root / "control.jsonl")

    def test_upgrade_control_cli_fails_when_not_rejected(self):
        self.history_for(self.upgrade_steps())
        out = self.root / "mismatch-control.json"
        argv = ["release_b4.py", "upgrade-control", str(self.history), str(out)]
        blind = {"verdict": "PASS", "failures": []}
        with mock.patch.object(release_b4, "upgrade", return_value=blind), mock.patch.object(sys, "argv", argv):
            self.assertTrue(release_b4.main())
        self.assertFalse(json.loads(out.read_text(encoding="utf-8"))["rejected"])

    def test_teardown_proof_needs_this_runs_certificate(self):
        work, out = self.root / "work", self.root / "teardown.json"
        work.mkdir()
        cert = work / "teardown.certified"
        cases = [("missing", None, "tok"), ("another run's", "other\n", "tok"),
                 ("no token", "tok\n", ""), ("partial", "to", "tok")]
        for name, content, token in cases:
            with self.subTest(name):
                cert.unlink(missing_ok=True)
                if content is not None:
                    cert.write_text(content, encoding="utf-8")
                out.write_text("stale", encoding="utf-8")
                self.assertIsNotNone(release_b4.teardown_proof(work, token, out))
                self.assertFalse(out.exists(), "a refused proof left an earlier one")
        cert.write_text("tok\n", encoding="utf-8")
        self.assertIsNone(release_b4.teardown_proof(work, "tok", out))
        self.assertEqual(json.loads(out.read_text(encoding="utf-8")), {"teardown_certified": True, "token": "tok"})

    def test_teardown_command_exits_3_without_a_certificate(self):
        work, out = self.root / "work", self.root / "teardown.json"
        work.mkdir()
        for argv, want in [(["teardown", str(work), "tok", str(out)], 3),
                           (["teardown", str(work), "tok"], 2)]:
            with mock.patch.object(sys, "argv", ["release_b4.py", *argv]):
                self.assertEqual(release_b4.main(), want)
        (work / "teardown.certified").write_text("tok\n", encoding="utf-8")
        with mock.patch.object(sys, "argv", ["release_b4.py", "teardown", str(work), "tok", str(out)]):
            self.assertEqual(release_b4.main(), 0)
        self.assertTrue(out.exists())

    def test_density_only_reports_complete_timings(self):
        steps = [(verb, f"v{n:02}", {}, {}) for verb in ("create", "attach", "snapshot") for n in range(1,17)]
        health = {"healthy": True, "holders": {
            f"v{n:02}": {"pid": n, "start": "1"} for n in range(1, 17)
        }}
        self.history_for(steps, health)
        report = release_b4.density(self.history)
        self.assertEqual(report["volumes"], 16)
        self.assertEqual(report["serving_holder_pids"], list(range(1, 17)))
        self.assertEqual(report["latency"]["snapshot"]["p95_ms"], 1)
        self.history_for(steps[:-1], health)
        self.assertEqual(release_b4.density(self.history)["status"], "incomplete")
        health["holders"]["v16"]["pid"] = 15
        self.history_for(steps, health)
        self.assertEqual(release_b4.density(self.history)["status"], "incomplete")

    def test_release_gate_is_the_unmodified_canonical_24_hour_profile(self):
        output = self.root / "gate.yaml"
        result = subprocess.check_output(
            [sys.executable, SOAK/"release-b4-soak.py", "plan", output, "--hours", "24"],
            text=True,
        )
        self.assertTrue(json.loads(result)["release_gate"])
        self.assertEqual(output.read_bytes(), (SOAK/"soak-24h.yaml").read_bytes())
        gate = output.read_text(encoding="utf-8")
        self.assertIn('gen_spares: "117"', gate)
        self.assertIn('checkers: "C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG"', gate)
        self.assertNotIn("soak-24h-prefix", gate)

    def test_72_hour_profile_keeps_all_jobs_and_nongating_checkpoint(self):
        template = (SOAK/"soak-24h.yaml").read_text(encoding="utf-8")
        rendered, plan = soak.render(template, 4470)
        self.assertEqual(plan["gen_seconds"], 72*3600)
        self.assertGreaterEqual(plan["gen_ops"], 4470*72)
        self.assertEqual(plan["gen_spares"], 783)
        self.assertIn('gen_seed: "2"', rendered)
        self.assertIn('checkers: "C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG"', rendered)
        self.assertIn("timeout: 76h", rendered)
        self.assertIn("timeout: 26h\n        ignore_error: true", rendered)
        self.assertIn("soak-24h-prefix.jsonl", rendered)
        self.assertIn("v3_capacity_load", rendered)
        self.assertIn("v3_history_end", rendered)
        self.assertIn("soak-verdict.json", rendered)

    def test_checkpoint_is_a_real_prefix_and_does_not_forge_end(self):
        edge = 24*3600*10**9 + 7
        rows = [
            dict(seq=1, kind="observe", verb="capacity_preflight", mono_ns=0),
            dict(seq=2, kind="observe", verb="resource_sampling_start", mono_ns=7),
            dict(seq=3, kind="invoke", verb="write", mono_ns=edge),
            dict(seq=4, kind="complete", verb="write", of=3, mono_ns=edge+1),
        ]
        self.history.write_text("".join(json.dumps(row)+"\n" for row in rows))
        output = self.root / "prefix.jsonl"
        receipt = soak.checkpoint(self.history,output,interval=0)
        self.assertEqual(receipt["first_excluded_seq"], 4)
        self.assertFalse(receipt["release_gate"])
        self.assertIsNone(receipt["terminal_verdict"])
        self.assertEqual([json.loads(line) for line in output.read_text().splitlines()], rows[:3])


    def test_checkpoint_expires_on_its_own_before_the_action_timeout(self):
        self.history.write_text("", encoding="utf-8")
        output = self.root / "prefix.jsonl"
        with mock.patch.object(soak.time, "monotonic",
                               side_effect=[0, soak.CHECKPOINT_DEADLINE_SECONDS]):
            with self.assertRaises(TimeoutError):
                soak.checkpoint(self.history, output, interval=0)
        self.assertFalse(output.exists())
        self.assertFalse(output.with_suffix(".receipt.json").exists())


if __name__ == "__main__":
    unittest.main()
