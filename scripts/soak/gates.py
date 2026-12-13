#!/usr/bin/env python3
"""The soak pipeline's own decisions, kept apart from the shell so each has a control.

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


SEQ = re.compile(r'op seq (\d+)')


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
    a = p.parse_args(argv)
    if a.cmd == 'rg':
        rg = json.load(open(a.checks_json, encoding='utf-8'))['RG']
        verdict, kinds, why = rg_gate(rg, a.load_volume)
        print(json.dumps({'gate': verdict, 'holder_series': kinds, 'why': why}, sort_keys=True))
        return 0 if verdict == 'judged' else 3


if __name__ == '__main__':
    sys.exit(main())
