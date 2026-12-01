"""Controls of the raw HEAD check (scenarios/v3block/head-v10-check.py): a
v1.0 HEAD passes; a HEAD with any v1.1 field (version, ext, current_bytes),
or one that is not a JSON object, fails; the store directory is the
volume's one VOLUME-<id8> entry."""
import importlib.util
import json
import unittest
from pathlib import Path

HC = Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'head-v10-check.py'
_spec = importlib.util.spec_from_file_location('head_v10_check', HC)
hc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(hc)

V10 = {'volume_id': '309016fbc5b31531e1e7c44585851c7d', 'epoch': 1, 'holder': 'a-v1/r1', 'claim_id': 'k',
       'activity': {'kind': 'idle'}, 'current': 'f9402e92', 'position': 65543, 'snapshots': {}}


class HeadV10Check(unittest.TestCase):
    def test_a_v10_head_passes(self):
        keys, problem = hc.judge(json.dumps(V10).encode())
        self.assertIsNone(problem)
        self.assertEqual(keys, sorted(V10))

    def test_any_v11_field_fails(self):
        for field, value in (('version', 1), ('ext', {'a': 1}), ('current_bytes', 10)):
            h = dict(V10, **{field: value})
            _, problem = hc.judge(json.dumps(h).encode())
            self.assertIsNotNone(problem, field)
            self.assertIn(field, problem)

    def test_not_a_json_object_fails(self):
        for raw in (b'[1]', b'not json', b''):
            _, problem = hc.judge(raw)
            self.assertIsNotNone(problem, raw)

    def test_the_volumes_one_store_directory(self):
        listing = {'Entries': [{'FullPath': '/fixture/v1-309016fb'}, {'FullPath': '/fixture/v2-11111111'}]}
        self.assertEqual(hc.store_dir(listing, 'v1'), 'v1-309016fb')
        self.assertIsNone(hc.store_dir({'Entries': listing['Entries'] + [{'FullPath': '/fixture/v1-22222222'}]}, 'v1'))
        self.assertIsNone(hc.store_dir({'Entries': None}, 'v1'))
        self.assertIsNone(hc.store_dir(listing, 'v'))  # a prefix of a name is not its directory


if __name__ == '__main__':
    unittest.main()
