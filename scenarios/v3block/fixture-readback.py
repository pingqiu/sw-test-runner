#!/usr/bin/env python3
"""fixture-readback.py FIXTURE_HISTORY RUN_HISTORY VOLUME MIN_READS

A scenario check of fixture-open.yaml, not a checker: a run that opens a
KEPT fixture (fixture-snapshots.yaml) reads blocks the fixture's run wrote,
and its own history holds none of those writes, so the history checkers
cannot judge its reads. This check reads both histories:

- from FIXTURE_HISTORY, VOLUME's image as the fixture's run left it: each
  lba's last acknowledged write (an unknown write's value is also allowed,
  it may have landed), the blocks of an acknowledged fill (args lba_stride,
  chunks, block_bytes, round: the block at lba k*lba_stride holds the tag
  "VOLUME|ROUND|LBA|" repeated to block_bytes, the content its invoke
  names), and a zero block everywhere else;
- from RUN_HISTORY, every ok read of VOLUME: its sha256 must be one the
  image allows at that lba.

It also refuses a RUN_HISTORY that changes VOLUME's image (any write, fill,
snapshot, snapshot delete, restore or delete of VOLUME, whatever its
outcome): the gate opens the fixture and must leave it as it was built.

Exit 0 and one line ("FX PASS ...") when at least MIN_READS reads were
judged and every one matched. Exit 1 naming each mismatch, a change of the
image, too few reads, or a fixture whose fill or writes cannot be read
(a fill not ok, a write without an lba or sha256).
"""

import hashlib
import json
import sys

CHANGES = {'write', 'fill', 'snapshot', 'snapshot_delete', 'restore', 'delete'}


def records(path):
    with open(path) as f:
        return [json.loads(line) for line in f if line.strip()]


def fill_block(volume, rnd, lba, size):
    tag = ('%s|%s|%d|' % (volume, rnd, lba)).encode()
    return hashlib.sha256((tag * (size // len(tag) + 1))[:size]).hexdigest()


def image(recs, volume):
    """The fixture's image of volume: a function lba -> allowed sha256s."""
    inv = {r['seq']: r for r in recs if r.get('kind') == 'invoke'}
    writes, fills, problems = {}, [], []
    for r in recs:
        if r.get('kind') != 'complete':
            continue
        i = inv.get(r.get('of'))
        if not i or i.get('volume') != volume:
            continue
        args, out = i.get('args') or {}, r.get('outcome')
        if i.get('verb') == 'write':
            if not isinstance(args.get('lba'), int) or not args.get('sha256'):
                problems.append('fixture write seq %d has no lba or sha256' % i['seq'])
                continue
            if out == 'ok':
                writes[args['lba']] = {args['sha256']}
            elif out == 'unknown':
                writes.setdefault(args['lba'], set()).add(args['sha256'])
        elif i.get('verb') == 'fill':
            if out != 'ok':
                problems.append('fixture fill seq %d is %s, not ok: its blocks are unknown' % (i['seq'], out))
                continue
            try:
                fills.append((int(args['lba_stride']), int(args['chunks']), int(args['block_bytes']), str(args['round'])))
            except (KeyError, TypeError, ValueError):
                problems.append('fixture fill seq %d lacks lba_stride, chunks, block_bytes or round' % i['seq'])
    size = fills[0][2] if fills else 4096
    zero = hashlib.sha256(bytes(size)).hexdigest()

    def allowed(lba):
        if lba in writes:
            return writes[lba]
        for stride, chunks, bsize, rnd in fills:
            if lba % stride == 0 and lba // stride < chunks:
                return {fill_block(volume, rnd, lba, bsize)}
        return {zero}
    return allowed, problems


def check(fixture, run, volume, min_reads):
    allowed, problems = image(fixture, volume)
    inv = {r['seq']: r for r in run if r.get('kind') == 'invoke'}
    judged = 0
    for r in run:
        if r.get('kind') == 'invoke' and r.get('volume') == volume and r.get('verb') in CHANGES:
            problems.append('the run changes the fixture: %s seq %d' % (r['verb'], r['seq']))
        if r.get('kind') != 'complete' or r.get('outcome') != 'ok':
            continue
        i = inv.get(r.get('of'))
        if not i or i.get('verb') != 'read' or i.get('volume') != volume:
            continue
        lba, got = (i.get('args') or {}).get('lba'), (r.get('result') or {}).get('sha256')
        judged += 1
        if not isinstance(lba, int) or not got:
            problems.append('read seq %d has no lba or sha256' % i['seq'])
        elif got not in allowed(lba):
            problems.append('read lba %d seq %d returned %s, not %s' % (lba, i['seq'], got, sorted(allowed(lba))))
    if judged < min_reads:
        problems.append('%d reads judged, fewer than %d' % (judged, min_reads))
    return judged, problems


def main(argv):
    if len(argv) != 5:
        print(__doc__.strip().splitlines()[0], file=sys.stderr)
        return 2
    try:
        min_reads = int(argv[4])
    except ValueError:
        print('MIN_READS is a whole number: %s' % argv[4], file=sys.stderr)
        return 2
    judged, problems = check(records(argv[1]), records(argv[2]), argv[3], min_reads)
    if problems:
        for p in problems:
            print('FX FAIL: ' + p)
        return 1
    print('FX PASS: %d reads of %s match the fixture, and the run changed nothing' % (judged, argv[3]))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
