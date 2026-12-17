import copy
import unittest

from rg_late_oracle import HOUR, MAX_AGE, violations


START = 15 * HOUR + 123
END = START + 9 * HOUR


def dispatch(verb, targets, tick, complete=None, outcome="ok"):
    return {"verb": verb, "targets": targets, "invoke_ns": tick,
            "complete_ns": tick + 1 if complete is None else complete,
            "outcome": outcome}


def receipt():
    born = END - 2 * HOUR
    calls = [dispatch("create", ["p1"], born - 1),
             dispatch("fault", ["p1"], born + 3),
             dispatch("delete", ["p1"], END - 5)]
    for hour in range(9):
        for volume, verb in [("s1", "read"), ("s2", "write")]:
            calls.append(dispatch(verb, [volume], START + hour * HOUR + 1))
    return {"late_start_ns": START, "planned_end_ns": END, "run_end_ns": END,
            "rg_population": ["g2", "s1", "s2"], "idle": ["g2"],
            "steady": {"s1": {"early_rate": 1, "rate": 1}, "s2": {"early_rate": 1, "rate": 1}},
            "budget": 2, "pool": {"p1": born}, "dispatched": sorted(calls, key=lambda op: op["invoke_ns"]),
            "excluded_late_delete": 0}


class LatePartitionControls(unittest.TestCase):
    def rejects(self, code, e):
        self.assertIn(code, violations(e))

    def test_declared_partition_with_tail_delete_and_fault(self):
        self.assertEqual([], violations(receipt()))

    def test_first_candidate_cannot_bypass_budget(self):
        e = receipt()
        e["budget"] = 8
        e["steady"]["s1"] = {"early_rate": 100, "rate": 100}
        self.rejects("quota_budget", e)

    def test_ordinary_draw_cannot_fall_back_to_idle(self):
        e = receipt()
        e["dispatched"].append(dispatch("write", ["g2"], START + 10))
        self.rejects("idle_operation", e)

    def test_age_rechecked_against_run_end_across_lease_observation(self):
        e = receipt()
        birth = END - MAX_AGE
        e["pool"]["p1"] = birth
        next(o for o in e["dispatched"] if o["verb"] == "create").update(dispatch("create", ["p1"], birth - 1))
        e["dispatched"].append(dispatch("observe", ["p1"], END - 8))
        next(o for o in e["dispatched"] if o["verb"] == "delete").update(dispatch("delete", ["p1"], END))
        self.rejects("pool_birth_or_age", e)

    def test_pool_birth_must_be_proved_by_create(self):
        e = receipt()
        next(o for o in e["dispatched"] if o["verb"] == "create")["outcome"] = "unknown"
        self.rejects("pool_birth_or_age", e)

    def test_operation_in_an_indirect_role_still_touches_idle(self):
        e = receipt()
        born = e["pool"]["p1"]
        e["dispatched"].append(dispatch("restore", ["g2", "p1"], born + 10, outcome="refused"))
        self.rejects("idle_operation", e)

    def test_owed_operations_crossing_boundary_are_late(self):
        e = receipt()
        e["dispatched"].append(dispatch("snapshot", ["g2"], START - 1, START + 1))
        self.rejects("idle_operation", e)

    def test_non_read_write_cannot_touch_steady(self):
        e = receipt()
        e["dispatched"].append(dispatch("delete", ["s1"], END - 10, outcome="refused"))
        self.rejects("steady_verb_or_scope", e)

    def test_non_pool_and_unscoped_fault(self):
        for targets in (["unlisted"], []):
            with self.subTest(targets=targets):
                e = receipt()
                e["dispatched"].append(dispatch("fault", targets, END - 10))
                self.rejects("unscoped_or_off_pool", e)

    def test_early_rate_cannot_be_rewritten(self):
        e = receipt()
        e["steady"]["s1"]["rate"] = 2
        self.rejects("quota_early_rate", e)

    def test_rate_is_per_volume_per_hour_not_an_average(self):
        e = receipt()
        invoke = next(o for o in e["dispatched"] if o["verb"] == "read")
        invoke.update(dispatch("read", ["s1"], START + HOUR + 2))
        self.rejects("steady_hour_rate", e)

    def test_sets_disjoint_two_steady_minimum(self):
        for change in ("overlap", "undersized"):
            with self.subTest(change=change):
                e = receipt()
                if change == "overlap":
                    e["idle"].append("s1")
                else:
                    del e["steady"]["s2"]
                self.rejects("manifest", e)

    def test_missing_frozen_volume_and_premature_stop(self):
        e = receipt()
        e["rg_population"].append("lost")
        self.rejects("population_mismatch", e)
        e["run_end_ns"] -= 1
        self.rejects("run_ended_early", e)

    def test_excluded_count_must_be_explicit_integer_zero(self):
        for value in (1, None, False):
            with self.subTest(value=value):
                e = copy.deepcopy(receipt())
                e["excluded_late_delete"] = value
                self.rejects("rg_exclusion", e)


if __name__ == "__main__":
    unittest.main()

