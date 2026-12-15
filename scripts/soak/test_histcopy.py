import json
import os
import tempfile
import unittest

import histcopy


def write(path, recs, tail=''):
    with open(path, 'w', encoding='utf-8') as f:
        for r in recs:
            f.write(json.dumps(r) + '\n')
        f.write(tail)


def read(path):
    with open(path, encoding='utf-8') as f:
        return [json.loads(l) for l in f]


class HistCopy(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.src = os.path.join(self.d, 'h.jsonl')
        self.dst = os.path.join(self.d, 'c.jsonl')

    def test_cut_last_line_is_dropped_and_an_end_record_follows(self):
        write(self.src, [{'seq': 1, 'kind': 'invoke', 'mono_ns': 10}, {'seq': 2, 'kind': 'complete', 'of': 1, 'mono_ns': 20}],
              tail='{"seq": 3, "kind": "inv')
        info = histcopy.copy(self.src, self.dst)
        out = read(self.dst)
        self.assertEqual([r['seq'] for r in out], [1, 2, 3])
        self.assertEqual(out[-1]['kind'], 'end')
        self.assertTrue(info['end_added'])

    def test_an_ended_history_gets_no_second_end(self):
        write(self.src, [{'seq': 1, 'kind': 'invoke', 'mono_ns': 10}, {'seq': 2, 'kind': 'end', 'mono_ns': 20}])
        info = histcopy.copy(self.src, self.dst)
        self.assertFalse(info['end_added'])
        self.assertEqual(len(read(self.dst)), 2)

    def test_dropping_a_volume_renumbers_and_remaps_every_reference(self):
        write(self.src, [
            {'seq': 1, 'kind': 'invoke', 'volume': 'ld', 'mono_ns': 1},
            {'seq': 2, 'kind': 'invoke', 'volume': 'v1', 'verb': 'kill', 'mono_ns': 2},
            {'seq': 3, 'kind': 'complete', 'volume': 'ld', 'of': 1, 'mono_ns': 3},
            {'seq': 4, 'kind': 'complete', 'volume': 'v1', 'of': 2, 'mono_ns': 4},
            {'seq': 5, 'kind': 'observe', 'volume': 'ld', 'mono_ns': 5},
            {'seq': 6, 'kind': 'observe', 'result': {'kill_seq': 2, 'restart_seq': 4}, 'mono_ns': 6},
        ])
        info = histcopy.copy(self.src, self.dst, drop='ld')
        out = read(self.dst)
        self.assertEqual([r['seq'] for r in out], [2, 3, 4, 5, 6])
        self.assertEqual(out[1]['of'], 2)
        self.assertEqual(out[3]['result'], {'kill_seq': 2, 'restart_seq': 3})
        self.assertEqual(out[2]['kind'], 'observe')  # ld's observations stay
        self.assertEqual((info['dropped'], info['unmapped_refs']), (2, 0))

    def test_a_reference_to_a_dropped_record_is_counted(self):
        write(self.src, [
            {'seq': 1, 'kind': 'invoke', 'volume': 'ld', 'mono_ns': 1},
            {'seq': 2, 'kind': 'observe', 'result': {'kill_seq': 1}, 'mono_ns': 2},
        ])
        self.assertEqual(histcopy.copy(self.src, self.dst, drop='ld')['unmapped_refs'], 1)


if __name__ == '__main__':
    unittest.main()
