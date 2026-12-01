#!/usr/bin/env python3
"""head-v10-check.py FILER_HTTP CHUNK_PATH VOLUME OUT

A scenario check of fixture-open.yaml, not a checker: HEAD's raw bytes, as
the filer holds them, are a v1.0 record: no version field, no ext and no
v1.1 size (a v1.0.2 binary is read-side only, r2.771 C; the decoded HEAD
that v3_op_observe records would drop an unknown key, so the raw bytes are
read here). It lists CHUNK_PATH on the filer's HTTP address, finds VOLUME's
one store directory (VOLUME-<id8>), fetches its HEAD and writes the bytes to
OUT (kept as the run's evidence).

Exit 0 and one line naming HEAD's keys when the record is v1.0. Exit 1 when
it carries a later field, is not a JSON object, or when the directory or
HEAD cannot be read.
"""

import json
import sys
import urllib.request

LATER = ('version', 'ext', 'current_bytes')


def fetch(url, accept=None):
    req = urllib.request.Request(url, headers={'Accept': accept} if accept else {})
    with urllib.request.urlopen(req, timeout=10) as r:
        return r.read()


def store_dir(listing, volume):
    names = [e.get('FullPath', '').rsplit('/', 1)[-1] for e in listing.get('Entries') or []]
    mine = [n for n in names if n.startswith(volume + '-')]
    return mine[0] if len(mine) == 1 else None


def judge(raw):
    try:
        head = json.loads(raw)
    except ValueError as e:
        return None, 'HEAD is not JSON: %s' % e
    if not isinstance(head, dict):
        return None, 'HEAD is not a JSON object'
    later = [k for k in LATER if k in head]
    if later:
        return sorted(head), 'HEAD carries %s: not a v1.0 record' % later
    return sorted(head), None


def main(argv):
    if len(argv) != 5:
        print(__doc__.strip().splitlines()[0], file=sys.stderr)
        return 2
    base, path, volume, out = argv[1].rstrip('/'), argv[2].rstrip('/'), argv[3], argv[4]
    try:
        listing = json.loads(fetch('http://%s%s/' % (base, path), 'application/json'))
    except (OSError, ValueError) as e:
        print('HEAD check: %s cannot be listed: %s' % (path, e))
        return 1
    d = store_dir(listing, volume)
    if not d:
        print('HEAD check: no single %s- directory under %s' % (volume, path))
        return 1
    try:
        raw = fetch('http://%s%s/%s/HEAD' % (base, path, d))
    except OSError as e:
        print('HEAD check: %s/%s/HEAD cannot be read: %s' % (path, d, e))
        return 1
    with open(out, 'wb') as f:
        f.write(raw)
    keys, problem = judge(raw)
    if problem:
        print('HEAD check FAIL: ' + problem)
        return 1
    print('HEAD check PASS: %s/HEAD keys %s' % (d, keys))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
