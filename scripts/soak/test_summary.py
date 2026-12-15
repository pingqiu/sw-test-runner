import json
import os
import tempfile
import unittest

import summary


class Summary(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()

    def put(self, name, obj):
        with open(os.path.join(self.d, name), 'w', encoding='utf-8') as f:
            json.dump(obj, f)

    def health(self, hours):
        with open(os.path.join(self.d, 'health.jsonl'), 'w', encoding='utf-8') as f:
            for h in hours:
                f.write(json.dumps({'hour': h, 'unit': 'active', 'findings': []}) + '\n')

    def test_red_a_missed_hour_is_named(self):
        self.put('card.json', {'tag': 't', 'hours': 6})
        self.health([1, 2, 4, 5, 6])
        text, miss = summary.render(self.d)
        self.assertEqual(miss, [3])
        self.assertIn('missed hours: 3', text)

    def test_red_an_unreadable_hour_is_said_unreadable_not_missed(self):
        # The pipeline records an hour it could not read after its retries.
        self.put('card.json', {'tag': 't', 'hours': 2})
        with open(os.path.join(self.d, 'health.jsonl'), 'w', encoding='utf-8') as f:
            f.write(json.dumps({'hour': 1, 'health': 'unreadable', 'attempts': 3, 'why': 'Connection reset by the-box port 22'}) + '\n')
            f.write(json.dumps({'hour': 2, 'unit': 'active', 'findings': []}) + '\n')
        text, miss = summary.render(self.d)
        self.assertEqual(miss, [])
        self.assertIn('lines: 1; unreadable hours: 1; missed hours: none', text)
        self.assertIn('h1 unreadable after 3 attempt(s): Connection reset by the-box port 22', text)

    def test_a_run_that_ended_early_owes_no_later_hour(self):
        self.put('card.json', {'tag': 't', 'hours': 24, 'ended_hour': 2.4, 'stopped_by': 'mid-run gate at h2'})
        self.health([1, 2])
        self.assertEqual(summary.render(self.d)[1], [])

    def test_red_a_missing_verdict_is_said(self):
        self.put('card.json', {'tag': 't', 'hours': 1})
        self.health([1])
        self.assertIn('**Verdict: none**', summary.render(self.d)[0])

    def test_the_verdict_and_slow_hours_are_carried(self):
        self.put('card.json', {'tag': 't', 'hours': 1})
        self.health([1])
        self.put('soak-verdict.json', {'verdict': 'PASS', 'conditions': {'V2': {'status': 'met', 'findings': [],
                                                                               'load_volume_slow_hours': [0], 'load_volume_floor': 0.9}}})
        self.put('mid-h2.json', {'hour': 2, 'gate': 'stop', 'why': ['C1 UNKNOWN: operations overlap on ld']})
        text = summary.render(self.d)[0]
        self.assertIn('**Verdict: PASS**', text)
        self.assertIn('slow hours (below 0.9 of nominal): [0]', text)
        self.assertIn('h2: stop C1 UNKNOWN: operations overlap on ld', text)


if __name__ == '__main__':
    unittest.main()
