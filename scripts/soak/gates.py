#!/usr/bin/env python3
"""The soak pipeline's own decisions, kept apart from the shell so each has a control.

mid_gate: the mid-run check at about h2 and h7. history_check runs every
checker on a fresh copy of the history; the run is stopped when any of the
soak's checkers cannot judge (UNKNOWN or INVALID with nothing judged, with
a finding that names the load volume, or with a finding of the permanent
kind: "operations overlap on <any volume>", which blinds the one-at-a-time
checkers for the rest of the run, however long it goes on), and at h7 and later also when rg_gate stops. A FAIL is a finding to
report and does not stop the run; RG before h7 is not gated (its series
span is below what it needs by design).

rg_gate: the h7 check (a soak must not run on if RG cannot judge its load
volume). It reads history_check's RG result on a history copy and answers
'judged' when the load volume's holder has at least one comparable series and
the volume's objects series is comparable, else 'stop' with the reasons.

peek_lines: the hourly V2 peek on a copy. A V2 UNKNOWN or a never-answered call
whose op seq lies in the copy's last `tail` records is reported as 'at the copy
tail, recheck' and not as a finding: on a live run the answer or the
observation that settles it may simply come after the copy was cut.
"""
import argparse
import json
import re
import sys

HOLDER_KINDS = ('rss', 'heap_inuse', 'fds', 'threads', 'wal')


def _load_entries(cov, kind):
    return (cov.get(kind) or {}).get('load') or {}


def rg_gate(rg, load_volume):
    cov = rg.get('coverage') or {}
    holder_ok = []
    for k in HOLDER_KINDS:
        for owner, d in _load_entries(cov, k).items():
            if d.get('attributed') == 'volume %s' % load_volume and d.get('comparable'):
                holder_ok.append(k)
    objects_ok = any(d.get('comparable') for o, d in _load_entries(cov, 'objects').items()
                     if o == load_volume or d.get('attributed') == 'volume %s' % load_volume)
    why = []
    if not holder_ok:
        why.append('no comparable holder series attributed to volume %s' % load_volume)
    if not objects_ok:
        why.append('no comparable objects series for volume %s' % load_volume)
    return ('judged' if not why else 'stop'), sorted(set(holder_ok)), why


RG_GATE_HOUR = 7
BLIND = ('UNKNOWN', 'INVALID')
PERMANENT = re.compile(r'^operations overlap on ')


def mid_gate(checks, load_volume, checkers, hour):
    named = re.compile(r'(?<![\w-])%s(?![\w-])' % re.escape(load_volume))
    why = []
    for c in checkers:
        if c == 'RG':
            continue
        r = checks.get(c)
        if r is None:
            why.append('%s: no result in the checks' % c)
            continue
        if r.get('verdict') in BLIND:
            fs = r.get('findings') or []
            if not r.get('judged') or any(named.search(f) or PERMANENT.search(f) for f in fs):
                why.append('%s %s: %s' % (c, r.get('verdict'), fs[0] if fs else 'nothing judged'))
    rg = {}
    if 'RG' in checkers and hour >= RG_GATE_HOUR:
        verdict, kinds, rg_why = rg_gate(checks.get('RG') or {}, load_volume)
        rg = {'rg': verdict, 'holder_series': kinds}
        why += ['RG: %s' % w for w in rg_why]
    out = {'gate': 'stop' if why else 'judged', 'hour': hour, 'why': why}
    out.update(rg)
    return out


SEQ = re.compile(r'(?<![\w-])op seq (\d+)')  # the op's own seq, never 'invoke seq'


def peek_lines(v2, last_seq, tail=50):
    """Split V2 UNKNOWN lines into findings and copy-tail rechecks."""
    findings, recheck = [], []
    for line in (v2.get('row_unknowns') or []) + (v2.get('row_fails') or []):
        m = SEQ.search(line)
        if m and int(m.group(1)) > last_seq - tail and line in (v2.get('row_unknowns') or []):
            recheck.append(line)
        else:
            findings.append(line)
    return findings, recheck


def main(argv=None):
    p = argparse.ArgumentParser()
    sub = p.add_subparsers(dest='cmd', required=True)
    g = sub.add_parser('rg')
    g.add_argument('checks_json')
    g.add_argument('load_volume')
    m = sub.add_parser('mid')
    m.add_argument('checks_json')
    m.add_argument('load_volume')
    m.add_argument('checkers')
    m.add_argument('hour', type=float)
    a = p.parse_args(argv)
    if a.cmd == 'mid':
        out = mid_gate(json.load(open(a.checks_json, encoding='utf-8')), a.load_volume,
                       [c.strip() for c in a.checkers.split(',') if c.strip()], a.hour)
        print(json.dumps(out, sort_keys=True))
        return 0 if out['gate'] == 'judged' else 3
    if a.cmd == 'rg':
        rg = json.load(open(a.checks_json, encoding='utf-8'))['RG']
        verdict, kinds, why = rg_gate(rg, a.load_volume)
        print(json.dumps({'gate': verdict, 'holder_series': kinds, 'why': why}, sort_keys=True))
        return 0 if verdict == 'judged' else 3


if __name__ == '__main__':
    sys.exit(main())
