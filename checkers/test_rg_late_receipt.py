"""The late window's receipt (rg_late_receipt): a history read into the
normalized receipt the late-window oracle judges. Green: a run that keeps
the partition gives no failure. Red: each path an operation reaches a
volume by (a drawn operation, a fault's kill by its slot, a store pause by
its record, a sweep's read with no gen_step) is caught on IDLE, and the
manifest's word is checked against the records (early hours, budget), as is
RG's exclusion count."""

import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rg_late_receipt  # noqa: E402

H = 3600 * 10 ** 9
M = 60 * 10 ** 9


class Run:
    """A small run, one operation at a time: STEADY a and b (2 operations an
    hour each; a's early hours from hour 1, b's from hour 2, its first
    operation a little after the run's),
    IDLE c (1 an hour until the settle), POOL p (created at 22h30m)."""

    def __init__(self, quiet=False):
        self.recs, self.seq = [], 0
        self.manifest = {
            'settle_start_ns': 14 * H, 'late_start_ns': 15 * H, 'pool_from_ns': 22 * H, 'planned_end_ns': 24 * H,
            'recent_per_h': '5', 'budget_per_h': '4.0', 'idle': ['c'], 'pool': ['p'],
            'steady': {'a': {'rate': '2', 'early_hours': [1, 14], 'early_counts': [2] * 13},
                       'b': {'rate': '2', 'early_hours': [2, 14], 'early_counts': [2] * 12}},
        }
        self.excluded = 0
        for k, n in enumerate(['a', 'b', 'c', 'p']):
            self.rec('observe', 0, verb='gen_slot', client='gen', result={'name': n, 'slot': k})
        for i, n in enumerate(['a', 'b', 'c']):
            self.op(i * M // 10, 'create', n)
            self.op(i * M // 10 + M // 20, 'attach', n)
        for h in range(1, 14):
            for k, n in enumerate(('a', 'b')):
                self.op(h * H + (10 + k) * M, 'write', n)
                self.op(h * H + (40 + k) * M, 'read', n)
            self.op(h * H + 20 * M, 'write', 'c')
        for h in range(15, 24):
            for k, n in enumerate(('a', 'b')):
                self.op(h * H + (10 + k) * M, 'write', n)
                self.op(h * H + (40 + k) * M, 'read', n)
        if quiet:
            # A quiet tail: no POOL; the manifest says so.
            self.manifest['tail'], self.manifest['pool'] = 'quiet', []
            return
        self.op(22 * H + 30 * M, 'create', 'p')
        self.op(22 * H + 35 * M, 'attach', 'p')
        self.op(22 * H + 45 * M, 'write', 'p')

    def rec(self, kind, at, **kw):
        self.seq += 1
        r = {'kind': kind, 'seq': self.seq, 'mono_ns': at}
        r.update(kw)
        self.recs.append(r)
        return self.seq

    def op(self, at, verb, vol, step=True, outcome='ok', args=None, actor='generator', op=None):
        if step:
            self.rec('observe', at, verb='gen_step', client='gen', volume=vol, result={'action': 'v3_op_' + verb, 'params': {}})
        extra = {'actor': actor} if actor else {}
        inv = self.rec('invoke', at + 1, verb=verb, op=op or OPS.get(verb, ''), client='gen', volume=vol, args=args or {}, **extra)
        self.rec('complete', at + 2, verb=verb, client='gen', volume=vol, of=inv, outcome=outcome)

    def judge(self, others=(), require_quiet=False, sampling_end=True, detail=False, sampling_at=24 * H + 6 * M):
        recs = sorted(self.recs, key=lambda r: (r['mono_ns'], r['seq']))
        notes = ['RG manifest: ' + json.dumps(self.manifest)]
        end = [{'kind': 'observe', 'seq': 0, 'mono_ns': 24 * H + 5 * M, 'verb': 'gen_coverage', 'client': 'gen', 'result': {'notes': notes}}]
        if sampling_end:
            end.append({'kind': 'observe', 'seq': 0, 'mono_ns': sampling_at, 'verb': 'resource_sampling_end', 'client': 'sampler', 'result': {}})
        with tempfile.TemporaryDirectory() as d:
            h = os.path.join(d, 'history.jsonl')
            with open(h, 'w', encoding='utf-8') as f:
                for r in recs + end:
                    f.write(json.dumps(r) + '\n')
            c = os.path.join(d, 'checks.json')
            rg = {'coverage': {'objects': {}}}
            if self.excluded is not None:
                rg['coverage']['objects']['excluded_late_delete'] = self.excluded
            with open(c, 'w', encoding='utf-8') as f:
                json.dump({'RG': rg}, f)
            failures, rec = rg_late_receipt.judge(h, c, others=others, require_quiet=require_quiet)
            return (failures, rec) if detail else failures


# Each verb's operation id, as the product's actions record it.
OPS = {'create': 'VolumeCreate.MarkReady', 'snapshot': 'SnapshotRemoval.Commit', 'restore': 'RestoreTarget.CreateHead',
       'release': 'RestoreTarget.OpRelease', 'delete': 'MoveAdmission.DelMark', 'attach': 'HolderInterface.Start',
       'kill': 'Env.Kill', 'fault_apply': 'Env.StorePause', 'fault_restore': 'Env.StoreContinue', 'restart': 'Env.Restart',
       'stop': 'HolderInterface.StopCommit', 'move': 'MoveAdmission.IssueClean', 'write': 'HolderInterface.Write',
       'read': 'Guest.Read', 'flush': 'Guest.Flush', 'cut': 'HolderInterface.Commit'}
ACTORS = {'session': ['sv'], 'load': ['ld']}  # the soak card's declared actors and their volumes


class QuietTailReceiptTest(unittest.TestCase):
    """A manifest that says the tail is quiet adds the quiet-tail
    assertion (quiet_tail.py): from the late window's start to the run's
    end, only STEADY's single-volume reads and writes; and POOL is empty."""

    def test_a_quiet_tail_gives_no_failure(self):
        self.assertEqual(Run(quiet=True).judge(), [])
        self.assertEqual(Run(quiet=True).judge(others=ACTORS, require_quiet=True), [])

    def test_red_a_late_create_in_a_quiet_tail(self):
        r = Run(quiet=True)
        r.op(22 * H + 30 * M, 'create', 'p')
        self.assertIn('quiet_tail', r.judge())

    def test_red_a_pool_in_a_quiet_tails_manifest(self):
        r = Run(quiet=True)
        r.manifest['pool'] = ['p']
        r.op(22 * H + 30 * M, 'create', 'p')
        self.assertIn('quiet_tail_pool', r.judge())

    def test_red_a_late_fault_in_a_quiet_tail_and_an_early_one_is_none(self):
        r = Run(quiet=True)
        r.op(5 * H, 'fault_apply', '', step=False, args={'fault_key': 'store_pause:weed-filer'})
        r.op(5 * H + 5, 'fault_restore', '', step=False, args={'fault_key': 'store_pause:weed-filer'})
        self.assertEqual(r.judge(), [])
        r.op(20 * H, 'restart', '', step=False, args={'process': 'blockvolume:0'})
        self.assertIn('quiet_tail', r.judge())

    def test_a_declared_actors_request_on_its_own_volume_is_its(self):
        # The session and the steady load run beside the generator; each
        # invoke records the actor that issued it (the scenario step's
        # declared actor). A request whose actor is declared, every volume
        # it touches in that actor's scope, is that actor's.
        r = Run(quiet=True)
        r.op(20 * H, 'write', 'sv', step=False, actor='session')
        r.op(20 * H + M, 'delete', 'ld', step=False, actor='load')
        self.assertEqual(r.judge(others=ACTORS), [])

    def test_red_an_undeclared_names_request_is_judged(self):
        # The reviewer's first red: a standalone delete on a name nobody
        # declared is not exempt by its name alone.
        r = Run(quiet=True)
        r.op(23 * H, 'delete', 'undeclared', step=False)
        self.assertIn('quiet_tail', r.judge(others=ACTORS))

    def test_red_a_generator_owned_request_on_a_declared_name_is_judged(self):
        r = Run(quiet=True)
        r.op(20 * H, 'write', 'sv', step=False, args={'expect_row': 'write.attached'})
        self.assertIn('quiet_tail', r.judge(others=ACTORS))

    def test_red_no_actor_proof_is_no_exemption(self):
        # The absence of expect_row is not actor proof: an ld write with no
        # recorded actor, or with another actor, is judged.
        for actor in (None, '', 'session', 'generator'):
            r = Run(quiet=True)
            r.op(20 * H, 'write', 'ld', step=False, actor=actor)
            self.assertIn('quiet_tail', r.judge(others=ACTORS), actor)
            # A bare volume name declares no actor, so it exempts nothing.
            self.assertIn('quiet_tail', r.judge(others=('sv', 'ld')), actor)

    def test_red_a_restore_into_ld_from_steady_is_judged(self):
        # The reviewer's cross-actor red: the restore's source is STEADY a,
        # so its scope is not the load's alone, even with the load's actor.
        r = Run(quiet=True)
        r.op(23 * H, 'restore', 'ld', step=False, args={'source': 'a', 'snapshot': 'a-s1'}, actor='load')
        self.assertIn('quiet_tail', r.judge(others=ACTORS))
        self.assertIn('quiet_tail', r.judge(others=('load=sv', 'load=ld')))

    def test_red_a_shared_fault_is_never_an_actors(self):
        r = Run(quiet=True)
        r.op(23 * H, 'fault_apply', 'ld', step=False, args={'fault_key': 'store_pause:weed-filer'}, actor='load')
        self.assertIn('quiet_tail', r.judge(others=ACTORS))

    def test_red_a_refused_or_unanswered_late_delete_counts(self):
        r = Run(quiet=True)
        r.op(23 * H, 'delete', 'c', step=False, outcome='refused')
        self.assertIn('quiet_tail', r.judge(others=ACTORS))
        r = Run(quiet=True)
        r.rec('invoke', 14 * H + 59 * M, verb='delete', client='gen', volume='c', args={}, actor='generator')
        self.assertIn('quiet_tail', r.judge(others=ACTORS))

    def test_red_the_card_says_quiet_and_the_receipt_does_not(self):
        r = Run()
        r.manifest['pool'] = []
        failures = r.judge(others=ACTORS, require_quiet=True)
        self.assertIn('quiet_tail_absent', failures)

    def test_red_a_run_without_its_end_record(self):
        r = Run(quiet=True)
        self.assertIn('run_end_missing', r.judge(others=ACTORS, sampling_end=False))

    def test_red_a_late_delete_after_the_samplers_end_is_judged(self):
        # The sampler can end on its own duration before the generator's
        # tail: the window runs to the history's end, not the sampler's.
        # The reviewer's control: the sampler ends by its duration, then a
        # STEADY delete, then the generator's coverage record.
        r = Run(quiet=True)
        r.op(24 * H + 4 * M + 30 * 10**9, 'delete', 'a', step=False)
        failures, rec = r.judge(others=ACTORS, require_quiet=True, sampling_at=24 * H + 4 * M, detail=True)
        self.assertIn('quiet_tail', failures)
        self.assertEqual([v['verb'] for v in rec['quiet_tail_violations']], ['delete'])

    def test_red_a_restore_with_its_source_unrecorded_is_judged(self):
        # A restore records its source (actions.json); with the source
        # absent, the actor's scope cannot be proved.
        r = Run(quiet=True)
        r.op(23 * H, 'restore', 'ld', step=False, args={'snapshot': 'a-s1'}, actor='load')
        self.assertIn('quiet_tail', r.judge(others=ACTORS, require_quiet=True))

    def test_red_an_undeclared_operation_is_no_actors(self):
        # An invoke whose op the product does not declare proves no roles.
        r = Run(quiet=True)
        r.op(23 * H, 'write', 'ld', step=False, actor='load', op='Env.Unknown')
        self.assertIn('quiet_tail', r.judge(others=ACTORS, require_quiet=True))

    def test_the_roles_are_the_products_record(self):
        # A restore's roles are its record's: the volume and args.source.
        self.assertEqual(rg_late_receipt.required_roles('RestoreTarget.CreateHead', 'restore'), ('volume', 'source'))
        self.assertEqual(rg_late_receipt.required_roles('HolderInterface.Write', 'write'), ('volume',))
        self.assertIsNone(rg_late_receipt.required_roles('Env.Unknown', 'write'))

    def test_each_violation_names_its_invoke(self):
        r = Run(quiet=True)
        r.op(23 * H, 'restore', 'ld', step=False, args={'source': 'a'}, actor='load')
        _, rec = r.judge(others=ACTORS, detail=True)
        (v,) = rec['quiet_tail_violations']
        self.assertEqual((v['verb'], v['targets']), ('restore', ['a', 'ld']))
        self.assertIsInstance(v['seq'], int)
        self.assertIn('read or write', v['why'])

    def test_red_a_delete_after_a_steady_read_is_not_absorbed(self):
        # The reviewer's second red: a delete of a STEADY volume right
        # after its read, with no step of its own, is judged as a delete.
        r = Run(quiet=True)
        r.op(23 * H + 40 * M + 5, 'delete', 'a', step=False)
        self.assertIn('quiet_tail', r.judge())


class ReceiptTest(unittest.TestCase):
    def test_a_run_that_keeps_the_partition_gives_no_failure(self):
        self.assertEqual(Run().judge(), [])

    def test_red_a_drawn_write_on_idle(self):
        r = Run()
        r.op(16 * H, 'write', 'c')
        self.assertIn('idle_operation', r.judge())

    def test_red_a_kill_of_an_idle_volumes_holder_by_its_slot(self):
        r = Run()
        r.op(16 * H, 'kill', '', step=False, args={'process': 'blockvolume:2'})
        self.assertIn('idle_operation', r.judge())

    def test_red_a_kill_names_its_holder_by_the_generators_order_not_the_slot(self):
        # A spare takes slot 0 from a: the generator's order is a b c p s,
        # so blockvolume:4 is s (POOL here), and blockvolume:2 still c.
        r = Run()
        r.manifest['pool'] = ['p', 's']
        r.rec('observe', 22 * H, verb='gen_slot', client='gen', result={'name': 's', 'slot': 0, 'replaces': 'a'})
        r.op(22 * H + 50 * M, 'create', 's')
        r.op(22 * H + 52 * M, 'kill', '', step=False, args={'process': 'blockvolume:4'})
        self.assertEqual(r.judge(), [])
        r.op(22 * H + 54 * M, 'kill', '', step=False, args={'process': 'blockvolume:2'})
        self.assertIn('idle_operation', r.judge())

    def test_red_a_shared_store_pause_triggered_from_pool_reaches_every_volume(self):
        # An unscoped store pause pauses the shared store backend every
        # volume uses (product checks.json unknown_windows, scope
        # shared_backend): a POOL operation's pause is on IDLE and STEADY too.
        r = Run()
        for off, verb in ((0, 'fault_apply'), (5, 'fault_restore')):
            r.op(23 * H + off, verb, '', step=False, args={'fault_key': 'store_pause:weed-filer'})
        r.rec('observe', 23 * H + 10, verb='store_pause', client='gen', volume='p', result={})
        f = r.judge()
        self.assertIn('idle_operation', f)
        self.assertIn('steady_verb_or_scope', f)

    def test_a_store_pause_naming_its_volumes_reaches_only_them(self):
        r = Run()
        r.op(23 * H, 'fault_apply', '', step=False, args={'fault_key': 'store_pause:weed-filer', 'volumes': 'p'})
        r.op(23 * H + 5, 'fault_restore', '', step=False, args={'fault_key': 'store_pause:weed-filer', 'volumes': 'p'})
        self.assertEqual(r.judge(), [])

    def test_red_a_sweep_read_on_idle_after_its_record(self):
        r = Run()
        r.rec('observe', 23 * H + 50 * M, verb='gen_sweep', client='gen', result={'ops': []})
        r.op(23 * H + 51 * M, 'read', 'c', step=False)
        self.assertIn('idle_operation', r.judge())

    def test_red_a_steady_hour_over_its_rate(self):
        r = Run()
        r.op(17 * H + 50 * M, 'write', 'a')
        self.assertIn('steady_hour_rate', r.judge())

    def test_red_the_manifests_early_hours_are_not_the_records(self):
        r = Run()
        r.manifest['steady']['a']['early_hours'] = [3, 14]
        self.assertIn('manifest_early_hours', r.judge())

    def test_red_the_manifests_budget_is_not_the_records(self):
        r = Run()
        r.manifest['budget_per_h'] = '5.0'
        self.assertIn('manifest_budget', r.judge())

    def test_red_a_steady_rate_that_is_not_its_early_rate(self):
        r = Run()
        r.manifest['steady']['a']['rate'] = '1.5'
        self.assertIn('quota_early_rate', r.judge())

    def test_red_no_exclusion_count(self):
        r = Run()
        r.excluded = None
        self.assertIn('rg_exclusion', r.judge())

    def test_red_a_volume_outside_the_manifest(self):
        r = Run()
        r.rec('observe', 0, verb='gen_slot', client='gen', result={'name': 'd', 'slot': 4})
        r.op(5 * H, 'create', 'd')
        self.assertIn('population_mismatch', r.judge())


if __name__ == '__main__':
    unittest.main()
