#!/usr/bin/env python3
"""The blockmaster's re-admissions of relaunched holders, as history
records, for a run bundle recorded before v3_master_publishes existed.

    master_publishes.py HISTORY BLOCKMASTER_LOG OUT [--tz +0000]

Writes OUT: HISTORY with one observe holder_readmit per publish line of
BLOCKMASTER_LOG ("authority published replica R epoch=E endpoint_version=N
(REASON)"), the same record v3_master_publishes writes in a run, inserted
before the end record. A wall time is placed on the history's clock by the
history's own pairs of wall and mono time (records carrying from_wall_ns
and from_mono_ns): readmit_ts = wall - the pairs' median offset, and
readmit_ts_u = the pairs' spread plus the log's microsecond. Fewer than 2
pairs, a malformed publish line, or a history without its end record is
an error (exit 2), never a partial file.
"""
import argparse
import datetime
import json
import re
import sys

LINE = re.compile(r'^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d{6}) blockmaster: volume=(\S+) authority published replica (\S+) '
                  r'epoch=(\d+) endpoint_version=(\d+) \((\w+)\)$')


def publishes(log_lines, tz):
    out = []
    for n, raw in enumerate(log_lines, 1):
        line = raw.rstrip('\n')
        if 'authority published replica' not in line:
            continue
        m = LINE.match(line)
        if not m:
            raise ValueError('malformed publish line %d: %r' % (n, line))
        t = datetime.datetime.strptime(m.group(1), '%Y/%m/%d %H:%M:%S.%f').replace(tzinfo=tz)
        wall = int(t.timestamp()) * 10**9 + t.microsecond * 1000
        out.append({'line': n, 'wall': wall, 'volume': m.group(2), 'replica': m.group(3), 'epoch': int(m.group(4)),
                    'endpoint_version': int(m.group(5)), 'reason': m.group(6)})
    return out


def clock(recs):
    """The history's wall-to-mono offset and its uncertainty, from its own
    pairs (from_wall_ns, from_mono_ns)."""
    offs = sorted(r['from_wall_ns'] - r['from_mono_ns'] for r in recs
                  if isinstance(r.get('from_wall_ns'), int) and isinstance(r.get('from_mono_ns'), int))
    if len(offs) < 2:
        raise ValueError('the history holds %d wall/mono pair(s): at least 2 are needed to place a wall time' % len(offs))
    return offs[len(offs) // 2], offs[-1] - offs[0] + 1000


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    ap.add_argument('history')
    ap.add_argument('log')
    ap.add_argument('out')
    ap.add_argument('--tz', default='+0000', help="the log's zone (the host's), +HHMM")
    a = ap.parse_args(argv)
    try:
        tz = datetime.datetime.strptime(a.tz, '%z').tzinfo
        recs = [json.loads(l) for l in open(a.history, encoding='utf-8') if l.strip()]
        if not recs or recs[-1].get('kind') != 'end':
            raise ValueError('the history has no end record')
        with open(a.log, encoding='utf-8', errors='strict') as f:
            pubs = publishes(f, tz)
        off, u = clock(recs)
    except (OSError, ValueError) as e:
        print('master_publishes: %s' % e, file=sys.stderr)
        return 2
    end = recs.pop()
    at = recs[-1]['mono_ns'] if recs else end['mono_ns']
    seq = max(r['seq'] for r in recs) if recs else 0
    for p in pubs:
        seq += 1
        recs.append({'seq': seq, 'kind': 'observe', 'client': 'runner', 'verb': 'holder_readmit', 'volume': p['volume'], 'mono_ns': at,
                     'result': {'volume': p['volume'], 'replica': p['replica'], 'epoch': p['epoch'], 'endpoint_version': p['endpoint_version'],
                                'reason': p['reason'], 'readmit_ts': p['wall'] - off, 'readmit_ts_u': u, 'line': p['line'],
                                'source': 'blockmaster.log (offline: master_publishes.py)'}})
    end['seq'] = seq + 1
    recs.append(end)
    with open(a.out, 'w', encoding='utf-8', newline='\n') as f:
        for r in recs:
            f.write(json.dumps(r) + '\n')
    print('master_publishes: %d holder_readmit record(s), offset %d ns, u %d ns' % (len(pubs), off, u))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
