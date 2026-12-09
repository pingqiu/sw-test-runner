"""master_publishes.py: a bundle's blockmaster publishes as holder_readmit
records, placed by the history's own wall/mono pairs."""
import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
TOOL = os.path.join(HERE, 'master_publishes.py')
S = 10**9
OFF = 1796758726712227883   # wall - mono
LOG = ('2026/12/08 20:04:00.000001 blockmaster: something else\n'
       '2026/12/08 20:04:06.897175 blockmaster: volume=v001 authority published replica r1 epoch=1 endpoint_version=2 (RefreshEndpoint)\n')


def history(pairs=2, end=True):
    recs = [{'seq': i + 1, 'kind': 'observe', 'client': 'runner', 'verb': 'resource_sample', 'mono_ns': (10 + i) * S,
             'from_mono_ns': (10 + i) * S - S // 2, 'from_wall_ns': (10 + i) * S - S // 2 + OFF + i * 100, 'result': {}} for i in range(pairs)]
    if end:
        recs.append({'seq': len(recs) + 1, 'kind': 'end', 'mono_ns': 100 * S})
    return recs


class MasterPublishes(unittest.TestCase):
    def run_tool(self, recs, log):
        d = tempfile.mkdtemp()
        h, lg, out = os.path.join(d, 'h.jsonl'), os.path.join(d, 'bm.log'), os.path.join(d, 'out.jsonl')
        with open(h, 'w') as f:
            f.write(''.join(json.dumps(r) + '\n' for r in recs))
        with open(lg, 'w') as f:
            f.write(log)
        p = subprocess.run([sys.executable, '-I', TOOL, h, lg, out], capture_output=True, text=True)
        got = [json.loads(l) for l in open(out)] if os.path.exists(out) else None
        return p.returncode, p.stderr, got

    def test_each_publish_one_record_before_the_end(self):
        code, err, got = self.run_tool(history(), LOG)
        self.assertEqual(code, 0, err)
        self.assertEqual(got[-1]['kind'], 'end')
        ra = [r for r in got if r.get('verb') == 'holder_readmit']
        self.assertEqual(len(ra), 1, got)
        res = ra[0]['result']
        self.assertEqual((res['volume'], res['endpoint_version'], res['line'], res['reason']), ('v001', 2, 2, 'RefreshEndpoint'))
        wall = 1796760246897175000   # 2026-12-08T20:04:06.897175Z
        offs = sorted([OFF, OFF + 100])
        self.assertEqual(res['readmit_ts'], wall - offs[1])   # the median of two: the upper
        self.assertEqual(res['readmit_ts_u'], 100 + 1000)    # the pairs' spread + the log's microsecond
        self.assertEqual([r['seq'] for r in got], list(range(1, len(got) + 1)))

    def test_fails_closed(self):
        for name, recs, log in (('malformed publish line', history(), LOG + '2026/12/08 20:05:00 blockmaster: volume=v1 authority published replica r1 epoch=x\n'),
                                ('one wall/mono pair', history(pairs=1), LOG),
                                ('no end record', history(end=False), LOG)):
            code, err, got = self.run_tool(recs, log)
            self.assertEqual((code, got), (2, None), (name, err))


if __name__ == '__main__':
    unittest.main()
