import json
import unittest

import overload_judge as oj
from test_overload_judge import BUDGETS, S, run_seed, safety_pass


class RestartStormTest(unittest.TestCase):
    def run_step(self, exit_at, reason=None, restart=True):
        def edit(seed):
            if restart:
                seed.op(430*S, 'kill', '', S, args={'process': 'blockmaster'}, op='Env.Kill')
                seed.op(460*S, 'restart', '', 2*S, args={'process': 'blockmaster'}, op='Env.Restart')
            result = {'volume': 'v001', 'exit_status': 75, 'exit_ts': exit_at*S,
                      'exited_ms_before': 0, 'restart_sec': 5,
                      'due_ts': (exit_at+5)*S, 'launch_ts': 481*S}
            if reason is not None:
                result['last_exit_reason'] = reason
            seed.observe(482*S, 'unit_restart', result)
        return oj.judge([json.dumps(r) for r in run_seed(edit=edit)], '2x', BUDGETS, safety=safety_pass, cell='restart')

    def test_reason_and_declared_window_are_both_used(self):
        cases = [(460, 'lease_expired', oj.PASS), (425, 'lease_expired', oj.UNKNOWN),
                 (468, 'lease_expired', oj.UNKNOWN), (460, 'remote_full', oj.UNKNOWN),
                 (460, None, oj.PASS), (468, None, oj.UNKNOWN)]
        for stamp, reason, expected in cases:
            with self.subTest(stamp=stamp, reason=reason):
                report = self.run_step(stamp, reason)
                self.assertEqual(report['lines']['L2']['verdict'], expected, report['lines']['L2'])
        self.assertIn('window, no record', str(self.run_step(460)['lines']['L2']))

    def test_recovery_uses_the_master_reply(self):
        report = self.run_step(460, 'lease_expired')
        self.assertEqual(report['lines']['L4']['verdict'], oj.PASS, report['lines']['L4'])
        self.assertEqual(report['observations']['master_outage']['seconds'], 32)
        report = self.run_step(460, 'lease_expired', restart=False)
        self.assertEqual(report['lines']['L4']['verdict'], oj.UNKNOWN, report['lines']['L4'])
