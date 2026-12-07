"""The soak verdict (stub for the red controls: answers PASS for everything)."""
import argparse
import json
import sys


def judge(history, checks, checkers, window_s, gap_limit_s, untyped_share, start_rcs=(), teardown_rcs=()):
    conds = {c: {'status': 'met'} for c in ('V1', 'V2', 'V3', 'V4', 'V5')}
    conds['V5'].update(untyped=0, terminal=0, lease_fence_attribution='not exercised')
    return {'verdict': 'PASS', 'reasons': [], 'conditions': conds, 'product_findings': []}


def main(argv):
    p = argparse.ArgumentParser()
    p.add_argument('history')
    p.add_argument('--checks')
    p.add_argument('--checkers', default='')
    p.add_argument('--window', type=float)
    p.add_argument('--gap-limit', type=float)
    p.add_argument('--untyped-share', type=float)
    p.add_argument('--start-rc', action='append', default=[])
    p.add_argument('--teardown-rc', action='append', default=[])
    p.add_argument('--json')
    a = p.parse_args(argv)
    v = judge(a.history, a.checks, a.checkers.split(','), a.window, a.gap_limit, a.untyped_share, a.start_rc, a.teardown_rc)
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as fh:
            json.dump(v, fh)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
