"""The records of the filer fault proxy's chaos cells (X2, X8), read from the
run's history alone: the typed operations (an invoke and its complete), the
observations, the proxy's start, arms, disarm and record (its lines as the
proxy wrote them, read into the history by v3_op_filer_proxy_record), and the
checkers' verdicts the cells take as their safety oracle."""
import json

UNKNOWN_CLASS = ('outcome_unknown', 'deadline_exceeded', 'no_progress')
GUARD_ON, GUARD_OFF = 'filer_chunk_condition', 'page_reread_only'


def note_cli_guards(out, runs, holder_guards):
    """Record each CLI run's metadata_guards (decoded from the guard line the
    CLI prints, not a typed field) as an observation: out['cli_guards'] gets
    one row per run, and out['notes'] a line for a run that printed no guard
    or one that disagrees with the holder's typed guards. Nothing here goes
    into fail or unknown: a printed line never decides a verdict."""
    out.setdefault('notes', [])
    rows = out.setdefault('cli_guards', [])
    held = sorted(set(g for g in holder_guards if g))
    for i, c in runs:
        g = res(c).get('metadata_guards') if c is not None else None
        rows.append({'seq': i.get('seq'), 'guards': g})
        if c is None:
            out['notes'].append('CLI run seq %s: no complete, its guard not seen' % i.get('seq'))
        elif not isinstance(g, list) or not g:
            out['notes'].append('CLI run seq %s: no guard line (metadata change guard) printed' % i.get('seq'))
        else:
            off = [x for x in g if x not in held]
            if held and off:
                out['notes'].append("CLI run seq %s: guard %s disagrees with the holder's %s" % (
                    i.get('seq'), ', '.join(off), ', '.join(held)))
    return rows


def load(path):
    out = []
    with open(path, encoding='utf-8') as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                r = json.loads(line)
            except ValueError:
                continue
            if isinstance(r, dict):
                out.append(r)
    return out


def ops(recs, verb, volume=None):
    """[(invoke, complete or None)] of verb (on volume), in history order."""
    comp = {r.get('of'): r for r in recs if r.get('kind') == 'complete'}
    return [(r, comp.get(r.get('seq'))) for r in recs if r.get('kind') == 'invoke' and r.get('verb') == verb
            and (volume is None or r.get('volume') == volume)]


def observes(recs, verb, volume=None):
    return [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == verb
            and (volume is None or r.get('volume') == volume)]


def res(r):
    return (r or {}).get('result') or {}


def proxy(r):
    p = res(r).get('proxy')
    return p if isinstance(p, dict) else {}


def chunk(r):
    c = res(r).get('chunk')
    return c if isinstance(c, dict) else {}


def last_record(recs):
    """The proxy's record as last read (read true), or None."""
    rs = [proxy(r) for r in observes(recs, 'filer_proxy_record') if proxy(r).get('read') is True
          and isinstance(proxy(r).get('lines'), list)]
    return rs[-1] if rs else None


def landed(line):
    """The filer applied the forwarded call: no gRPC error and no refusal in
    the reply body (both fields present and empty)."""
    return line.get('applied_grpc_error') == '' and line.get('applied_reply_error') == ''


def started(recs):
    """The proxy's ok start, or None."""
    s = [proxy(r) for r in observes(recs, 'filer_proxy_start') if proxy(r).get('outcome') == 'ok']
    return s[-1] if s else None


def arms(recs):
    """[(observe record, proxy answer)] of every arm, in order."""
    return [(r, proxy(r)) for r in observes(recs, 'filer_proxy_arm')]


def snapshots(r):
    """HEAD's snapshot names from a typed observation, or None when the read
    is not typed (an error, or no list)."""
    x = res(r)
    if x.get('snapshots_error') or not isinstance(x.get('snapshots'), list):
        return None
    return list(x['snapshots'])


def fold_checks(out, checks, gating):
    """The gating checkers' verdicts (history_check.py --json: one object per
    checker with its verdict); a gating checker missing from the file is
    UNKNOWN, and so is the cell without a readable checks file: it never
    passes without its safety oracle."""
    if checks is None:
        out['unknown'].append('no readable checkers result: the safety oracle (verify, C0) was not read')
        return
    for name in gating:
        c = checks.get(name) or {}
        v = c.get('verdict')
        if v == 'FAIL' and c.get('fail_kind') == 'coverage':
            out['unknown'].append('checker %s FAIL (coverage): not exercised by this run' % name)
        elif v == 'FAIL':
            out['fail'].append('checker %s FAIL' % name)
        elif v != 'PASS':
            out['unknown'].append('checker %s %s' % (name, v or 'missing'))


def read_checks(path):
    if not path:
        return None
    try:
        with open(path, encoding='utf-8') as f:
            return json.load(f)
    except (OSError, ValueError):
        return None  # judged UNKNOWN: no readable oracle


def verdict(out):
    out['verdict'] = 'FAIL' if out['fail'] else 'UNKNOWN' if out['unknown'] else 'PASS'
    return out
