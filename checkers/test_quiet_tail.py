import unittest

from quiet_tail import violations


def op(verb, targets, start, end, outcome="ok"):
    return {"verb": verb, "targets": targets, "invoke_ns": start,
            "complete_ns": end, "outcome": outcome}


def run(*operations):
    return {"late_start_ns": 10, "run_end_ns": 25, "planned_end_ns": 20,
            "steady": {"a": {}, "b": {}}, "dispatched": operations}


class QuietTail(unittest.TestCase):
    def test_steady_read_write_and_early_fault(self):
        self.assertEqual([], violations(run(
            op("fault_apply", [], 3, 4), op("read", ["a"], 10, 11),
            op("write", ["b"], 24, 25))))

    def test_shared_pause_is_forbidden_even_with_pool_attribution(self):
        for verb in ("fault_apply", "fault_restore"):
            with self.subTest(verb=verb):
                wrong = op(verb, ["pool"], 15, 16)
                self.assertEqual([wrong], violations(run(wrong)))

    def test_forbidden_verbs_including_tail_and_refused_operations(self):
        for verb in ("create", "attach", "stop", "move", "snapshot", "restore", "release", "delete", "kill", "restart"):
            with self.subTest(verb=verb):
                wrong = op(verb, ["pool"], 23, 24, "refused")
                self.assertEqual([wrong], violations(run(wrong)))

    def test_forbidden_scope_for_reads_and_writes(self):
        for targets in (["idle"], ["pool"], [], ["a", "b"]):
            with self.subTest(targets=targets):
                wrong = op("read", targets, 15, 16)
                self.assertEqual([wrong], violations(run(wrong)))

    def test_crossing_and_unanswered_faults(self):
        for complete in (None, 10, 11):
            with self.subTest(complete=complete):
                wrong = op("fault_apply", [], 8, complete, "unknown")
                self.assertEqual([wrong], violations(run(wrong)))


if __name__ == "__main__":
    unittest.main()
