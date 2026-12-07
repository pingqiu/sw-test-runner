"""The run's identity read from the history's run header."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import run_identity as ri  # noqa: E402

SUM = '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef'


def header(**res):
    return {'kind': 'observe', 'verb': 'run_header', 'seq': 1, 'result': res}


class RunIdentity(unittest.TestCase):
    def test_every_field_from_the_header(self):
        recs = [header(product_sha='abc1234', runner_sha='def5678', scenario='scenarios/v3block/x.yaml', scenario_sha256=SUM,
                       gen_seed='42', box_class='d4s_v5', workspace_ttl='30s')]
        self.assertEqual(ri.identity(recs), {'product_sha': 'abc1234', 'runner_sha': 'def5678', 'scenario': 'scenarios/v3block/x.yaml',
                                             'scenario_sha256': SUM, 'seed': '42', 'box_class': 'd4s_v5'})

    def test_a_field_not_recorded_is_empty(self):
        self.assertEqual(ri.identity([header(product_sha='abc1234')])['box_class'], '')

    def test_no_header(self):
        self.assertIsNone(ri.identity([{'kind': 'observe', 'verb': 'observe', 'result': {}}]))

    def test_two_headers_that_disagree(self):
        recs = [header(product_sha='abc1234'), header(product_sha='0000000')]
        self.assertIsNone(ri.identity(recs))


if __name__ == '__main__':
    unittest.main()
