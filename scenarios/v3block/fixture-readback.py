#!/usr/bin/env python3
"""fixture-readback.py FIXTURE_HISTORY RUN_HISTORY VOLUME MIN_READS MIN_OBSERVES

A scenario check of fixture-open.yaml, not a checker: a run that opens a
KEPT fixture (fixture-snapshots.yaml) reads blocks the fixture's run wrote,
and its own history holds none of those writes, so the history checkers
cannot judge its reads. This check reads both histories:

- from FIXTURE_HISTORY, VOLUME's image as the fixture's run left it: each
  lba's last acknowledged write (after an unknown write, the value before it
  and the value it tried are both allowed: it may or may not have landed),
  the blocks of an acknowledged fill (args lba_stride,
  chunks, block_bytes, round: the block at lba k*lba_stride holds the tag
  "VOLUME|ROUND|LBA|" repeated to block_bytes, the content its invoke
  names), and a zero block everywhere else;
- from RUN_HISTORY, every ok read of VOLUME: its sha256 must be one the
  image allows at that lba;
- HEAD as the fixture's run left it (VOLUME's last observation there): its
  current root and its snapshots, each by name and by value (root,
  position, metadata, dependents). Every observation of VOLUME in RUN_HISTORY
  must show the same names (exactly the snapshots the fixture's run
  completed ok), the same snapshot values and the same current root: only
  the claim (holder, epoch, claim id), the position and the generation may
  differ. An observation that could not read HEAD fails.

It also refuses a RUN_HISTORY that changes VOLUME's image (any write, fill,
snapshot, snapshot delete, restore or delete of VOLUME, whatever its
outcome): the gate opens the fixture and must leave it as it was built.

Exit 0 and one line ("FX PASS ...") when at least MIN_READS reads and
MIN_OBSERVES observations were judged and every one matched. Exit 1 naming each mismatch, a change of the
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
    pending = []   # writes in completion order, applied once the fill is known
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
            if out in ('ok', 'unknown'):
                pending.append((args['lba'], args['sha256'], out))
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

    def base(lba):
        for stride, chunks, bsize, rnd in fills:
            if lba % stride == 0 and lba // stride < chunks:
                return {fill_block(volume, rnd, lba, bsize)}
        return {zero}
    for lba, sha, out in pending:
        writes[lba] = {sha} if out == 'ok' else writes.get(lba, base(lba)) | {sha}

    def allowed(lba):
        return writes[lba] if lba in writes else base(lba)
    return allowed, problems


def final_head(recs, volume):
    """The fixture's HEAD at its end: (the snapshot names it completed ok,
    its last observation's current root and snapshot map), or a problem."""
    inv = {r['seq']: r for r in recs if r.get('kind') == 'invoke'}
    names = set()
    for r in recs:
        i = inv.get(r.get('of')) if r.get('kind') == 'complete' else None
        if i and i.get('volume') == volume and i.get('verb') == 'snapshot' and r.get('outcome') == 'ok':
            names.add((i.get('args') or {}).get('name'))
    last = None
    for r in recs:
        if r.get('kind') == 'observe' and r.get('verb') == 'observe' and r.get('volume') == volume:
            last = r.get('result') or {}
    diag = (last or {}).get('head_diag')
    if not isinstance(diag, dict) or 'current' not in diag or 'snapshots' not in diag:
        return None, 'the fixture has no observation of %s with its HEAD' % volume
    if sorted(names) != sorted(diag['snapshots'] or {}):
        return None, "the fixture's last HEAD names %s, its history completed %s" % (sorted(diag['snapshots'] or {}), sorted(names))
    return (sorted(names), diag['current'], diag['snapshots']), None


def heads(fixture, run, volume, min_observes):
    """Every observation of volume in the run shows the fixture's HEAD:
    the same snapshot names and values and the same current root."""
    want, problem = final_head(fixture, volume)
    if problem:
        return 0, [problem]
    names, current, snaps = want
    judged, problems = 0, []
    for r in run:
        if r.get('kind') != 'observe' or r.get('verb') != 'observe' or r.get('volume') != volume:
            continue
        res, seq = r.get('result') or {}, r.get('seq')
        judged += 1
        diag = res.get('head_diag')
        if res.get('head') == 'unreadable' or not isinstance(diag, dict):
            problems.append('observation seq %s could not read HEAD' % seq)
            continue
        if res.get('snapshots') != names:
            problems.append('observation seq %s names snapshots %s, the fixture %s' % (seq, res.get('snapshots'), names))
        got = diag.get('snapshots') or {}
        if got != snaps:
            changed = sorted(k for k in set(snaps) | set(got) if got.get(k) != snaps.get(k))
            problems.append("observation seq %s: snapshot values differ from the fixture's: %s" % (seq, changed))
        if diag.get('current') != current:
            problems.append("observation seq %s: the current root differs from the fixture's" % seq)
    if judged < min_observes:
        problems.append('%d observations judged, fewer than %d' % (judged, min_observes))
    return judged, problems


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
    if len(argv) != 6:
        print(__doc__.strip().splitlines()[0], file=sys.stderr)
        return 2
    try:
        min_reads, min_observes = int(argv[4]), int(argv[5])
    except ValueError:
        print('MIN_READS and MIN_OBSERVES are whole numbers: %s %s' % (argv[4], argv[5]), file=sys.stderr)
        return 2
    fixture, run = records(argv[1]), records(argv[2])
    judged, problems = check(fixture, run, argv[3], min_reads)
    observed, head_problems = heads(fixture, run, argv[3], min_observes)
    problems += head_problems
    if problems:
        for p in problems:
            print('FX FAIL: ' + p)
        return 1
    print('FX PASS: %d reads and %d HEAD observations of %s match the fixture, and the run changed nothing' % (judged, observed, argv[3]))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
