#!/usr/bin/env python3
"""The soak pipeline's summary: one markdown page from what the pipeline kept.

Reads <out>/card.json (pins), health.jsonl (one line an hour, each with its
"hour"), mid-*.json (the mid-run gates), and the judge's checks.json and
soak-verdict.json when present. It reports and never judges: the verdict is
the soak verdict's (or, for a run stopped at a gate, the pipeline's own judge
on a copy, which it labels so). Every planned hour with no health line is
named, as is a missing verdict. An hour the pipeline could not read after its
retries has a record of its own ("health": "unreadable", its attempts and
why): it is named unreadable, never counted as a line nor as missed.
"""
import argparse
import glob
import json
import os
import sys


def load(path, default=None):
    try:
        with open(path, encoding='utf-8') as f:
            return json.load(f)
    except (OSError, ValueError):
        return default


def health_lines(path):
    out = []
    try:
        with open(path, encoding='utf-8') as f:
            for line in f:
                try:
                    out.append(json.loads(line))
                except ValueError:
                    pass
    except OSError:
        pass
    return out


def unreadable(h):
    """Whether a health.jsonl record is the pipeline's unreadable record."""
    return h.get('health') == 'unreadable'


def missed_hours(health, planned_hours, ended_hour=None):
    """The planned hours 1..last with no health line; last is the planned
    count, or the hour the run ended in when it ended early."""
    last = planned_hours if ended_hour is None else min(planned_hours, int(ended_hour))
    seen = {int(h['hour']) for h in health if isinstance(h.get('hour'), (int, float))}
    return [h for h in range(1, last + 1) if h not in seen]


def first(xs):
    return xs[0] if xs else ''


def render(out_dir):
    card = load(os.path.join(out_dir, 'card.json'), {})
    health = health_lines(os.path.join(out_dir, 'health.jsonl'))
    mids = [load(p, {}) for p in sorted(glob.glob(os.path.join(out_dir, 'mid-*.json')))]
    judge = card.get('judge', 'the run\'s own')
    checks = load(os.path.join(out_dir, 'checks.json'))
    verdict = load(os.path.join(out_dir, 'soak-verdict.json'))
    L = ['# Soak %s' % card.get('tag', '?'), '']
    for k in ('hours', 'seed', 'product', 'runner', 'box', 'started', 'ended', 'stopped_by'):
        if card.get(k) is not None:
            L.append('- %s: %s' % (k, card[k]))
    L.append('')
    if verdict is None:
        L.append('**Verdict: none** (no soak-verdict.json: the judge did not run or its output was not kept)')
    else:
        L.append('**Verdict: %s** (%s judge)' % (verdict.get('verdict'), judge))
        for c, v in sorted((verdict.get('conditions') or {}).items()):
            L.append('- %s %s %s' % (c, v.get('status'), first(v.get('findings') or [])[:300]))
        v2 = (verdict.get('conditions') or {}).get('V2') or {}
        if 'load_volume_slow_hours' in v2:
            L.append('- load volume slow hours (below %s of nominal): %s' % (v2.get('load_volume_floor'), v2['load_volume_slow_hours'] or 'none'))
    L.append('')
    if checks:
        L.append('## Checkers')
        for c, r in sorted(checks.items()):
            if isinstance(r, dict) and 'verdict' in r:
                L.append('- %s %s (judged %s) %s' % (c, r['verdict'], r.get('judged'), first(r.get('findings') or [])[:300]))
        L.append('')
    L.append('## Mid-run checks')
    for m in mids:
        L.append('- h%s: %s %s' % (m.get('hour'), m.get('gate'), '; '.join(m.get('why') or [])[:500]))
    if not mids:
        L.append('- none ran')
    L.append('')
    planned = int(card.get('hours') or 0)
    ended = card.get('ended_hour')
    miss = missed_hours(health, planned, ended)
    lost = [h for h in health if unreadable(h)]
    L.append('## Hourly health')
    L.append('- lines: %d; unreadable hours: %s; missed hours: %s' % (
        len(health) - len(lost), ', '.join(str(h.get('hour')) for h in lost) if lost else 'none',
        ', '.join(map(str, miss)) if miss else 'none'))
    for h in lost:
        L.append('- h%s unreadable after %s attempt(s): %s' % (h.get('hour'), h.get('attempts'), str(h.get('why'))[:300]))
    for h in health:
        if h.get('findings'):
            L.append('- h%s findings: %s' % (h.get('hour'), first(h['findings'])[:300]))
    return '\n'.join(L) + '\n', miss


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument('out_dir')
    a = p.parse_args(argv)
    text, _ = render(a.out_dir)
    with open(os.path.join(a.out_dir, 'summary.md'), 'w', encoding='utf-8') as f:
        f.write(text)
    sys.stdout.write(text)


if __name__ == '__main__':
    sys.exit(main())
