import unittest

import gates


def series(attr, comparable=True):
    return {'attributed': attr, 'comparable': comparable, 'load_ratio': 1.0}


class RGGate(unittest.TestCase):
    def test_judged_when_the_load_holder_and_objects_are_comparable(self):
        rg = {'coverage': {'rss': {'load': {'blockvolume-a-ld pid 1': series('volume ld')}},
                           'objects': {'load': {'ld': series('volume ld')}}}}
        self.assertEqual(gates.rg_gate(rg, 'ld')[0], 'judged')

    def test_red_stop_when_the_load_volume_is_not_judged(self):
        # 4f's shape: only the session volume's holder, its load ended.
        rg = {'coverage': {'rss': {'load': {'blockvolume-a-sv pid 1': series('volume sv', comparable=False)}},
                           'objects': {'load': {'sv': series('volume sv', comparable=False)}}}}
        verdict, _, why = gates.rg_gate(rg, 'ld')
        self.assertEqual(verdict, 'stop')
        self.assertEqual(len(why), 2)

    def test_red_stop_when_only_objects_are_comparable(self):
        rg = {'coverage': {'rss': {'load': {'blockvolume-a-ld pid 1': series('volume ld', comparable=False)}},
                           'objects': {'load': {'ld': series('volume ld')}}}}
        self.assertEqual(gates.rg_gate(rg, 'ld')[0], 'stop')


class Peek(unittest.TestCase):
    LINE = ('1 answer(s) in an env class but not within its bound, UNKNOWN (the first: op seq %d '
            '(snapshot_delete f003, invoke seq %d): row snapdel.free ...)')

    def test_red_an_unknown_at_the_copy_tail_is_a_recheck_not_a_finding(self):
        # 4g at 23:43Z: op seq 914300, 12 records before the copy's end 914312.
        v2 = {'row_unknowns': [self.LINE % (914300, 914187)]}
        findings, recheck = gates.peek_lines(v2, 914312)
        self.assertEqual((findings, len(recheck)), ([], 1))

    def test_an_unknown_well_before_the_tail_is_a_finding(self):
        v2 = {'row_unknowns': [self.LINE % (500000, 499900)]}
        findings, recheck = gates.peek_lines(v2, 914312)
        self.assertEqual((len(findings), recheck), (1, []))

    def test_a_fail_is_always_a_finding(self):
        v2 = {'row_fails': ['op seq 914300 (write v1, invoke seq 914299): row x expects ok, observed refused']}
        self.assertEqual(len(gates.peek_lines(v2, 914312)[0]), 1)


if __name__ == '__main__':
    unittest.main()
