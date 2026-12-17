"""The late window's receipt: a run's history read into the normalized
receipt the late-window oracle (rg_late_oracle) judges, from the records
alone, beside the generator's manifest.

The generator splits the run's volumes at the late window's start into IDLE
(no operation to the end), STEADY (reads and writes at each one's printed
early rate) and POOL (every other late operation, on volumes created in the
late window), and prints the sets in a note of its coverage record
("RG manifest: {...}"). This reads, independently of the generator's own
counts:

  - the clock: hours from the run's origin, its first gen_step that is not
    an observation (the generator counts the same records);
  - the operations: each generator operation (a gen_step that is not an
    observation) with every invoke it made (its targets: the volumes its
    step and its records name, a restore's source by its snapshot; its
    complete time: the last of them, none while one is open), and every
    other invoke on its own (a fault's: a holder's process by its place in
    the generator's order, the pool then each spare as taken, a
    store fault's apply and restore on every volume, the shared backend's
    scope, unless the apply names its volumes;
    an outage's writes, the follow-ups, the sweep's reads). A process that
    is no volume's holder (the master) has no target: the oracle sees it
    unscoped;
  - the RG population at the late window's start: every generator name
    created or restored (answered ok or unknown) before it and not deleted
    ok before it;
  - each STEADY volume's early rate: the median of its operations in each
    full hour from ceil(its first operation + 1 h) to the settle hour;
  - each POOL volume's birth: its create's completion;
  - the run's end: the sampling's end (resource_sampling_end), else the
    history's end;
  - RG's excluded_late_delete, from the checkers' result.

A manifest that says the tail is quiet adds the quiet-tail assertion
(quiet_tail.py) on every raw invoke, one entry each, none merged into
another: from the late window's start to the run's end, only STEADY's
single-volume reads and writes; and an empty POOL. Each violation names its
invoke (seq, verb, scope) and the failed condition. Only a declared
independent actor's request is left out (--others actor=volume: the soak's
session=sv, load=ld): its recorded actor is declared and every volume it
affects (a restore's source too) is in that actor's scope, and it records
every role its operation's product record declares (actions.json); a fault
never is. The quiet window runs to the history's last record, not the
sampler's end.
--require-quiet: the card declares a quiet tail, and a receipt without one
fails. A run without its end record (resource_sampling_end) fails. An
invoke joins a generator step only as one of its calls (the step's verb).

It also checks the manifest against the records where the oracle takes the
manifest's word: each STEADY volume's early hours and the budget (0.8 of the
mean of the two full hours before the settle hour)."""

import argparse
import json
import math
import os
import sys
from fractions import Fraction

# Beside this file; under python -I its directory is not on the path.
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import quiet_tail  # noqa: E402
import rg_late_oracle  # noqa: E402

HOUR = 3600 * 10 ** 9
OBSERVATIONS = {'v3_op_observe', 'v3_op_healthy', 'v3_op_cut_look'}
FAULT_VERBS = {'kill', 'restart', 'kill_term', 'kill_cut', 'kill_starting', 'restart_holder', 'fault_apply', 'fault_restore',
               'stop_master', 'fault_apply_net', 'fault_restore_net', 'fault_apply_store', 'fault_restore_store'}
# Records that end a generator operation's invokes: what follows is not its.
SHARED_PREFIX, SHARED_SUBJECTS = 'store_pause:', 'volumes'
EVERY = '*'  # a shared fault's target before the names are known: every volume
ENDERS = {'gen_step', 'healthy', 'master_outage', 'store_pause', 'gen_sweep', 'fault_kill', 'fault_during', 'gen_coverage'}
TARGET_ARGS = ('target_volume', 'target', 'source')
BUDGET_SHARE = Fraction(4, 5)


def load(path):
    with open(path, encoding='utf-8') as f:
        return [json.loads(line) for line in f if line.strip()]


def manifest(recs):
    for r in recs:
        if r['kind'] == 'observe' and r.get('verb') == 'gen_coverage':
            for n in (r.get('result') or {}).get('notes') or []:
                if n.startswith('RG manifest: '):
                    return json.loads(n[len('RG manifest: '):])
    return None


def late_start_ns(recs):
    """The late window's start on the history's clock, from the generator's
    RG manifest (its origin, the first generator step that is not an
    observation, plus late_start_ns); None without a manifest or a step."""
    man = manifest(recs)
    if man is None or 'late_start_ns' not in man:
        return None
    steps = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'gen_step' and r.get('client') == 'gen'
             and (r.get('result') or {}).get('action') not in OBSERVATIONS]
    return steps[0]['mono_ns'] + man['late_start_ns'] if steps else None


def median(c):
    c = sorted(c)
    if not c:
        return Fraction(0)
    if len(c) % 2:
        return Fraction(c[len(c) // 2])
    return Fraction(c[len(c) // 2 - 1] + c[len(c) // 2], 2)


def declared_actors(others):
    """The card's independent actors and their volumes, {actor: {volume}}:
    from a mapping, or from "actor=volume" strings. A bare name carries no
    actor and so declares nothing."""
    if isinstance(others, dict):
        return {a: set(v) for a, v in others.items() if a}
    out = {}
    for item in others or ():
        actor, sep, vol = str(item).partition('=')
        if sep and actor and vol:
            out.setdefault(actor, set()).add(vol)
    return out


PRODUCT_ACTIONS = os.path.join(os.path.dirname(os.path.abspath(__file__)), os.pardir, 'packs', 'v3block', 'product', 'actions.json')
ROLE_ARGS = ('target_volume', 'target', 'source', 'process')   # record args that name a volume or a process
_ROLES = None


def required_roles(op, verb):
    """The roles an invoke of (op, verb) must record, by the product's own
    action records (actions.json): 'volume' when the record names one, and
    each non-optional record arg that names a volume or a process; across
    every declaration of (op, verb). None: the product declares no such
    operation, so no role, and no actor's scope, can be proved."""
    global _ROLES
    if _ROLES is None:
        with open(PRODUCT_ACTIONS, encoding='utf-8') as f:
            doc = json.load(f)
        _ROLES = {}
        for a in (doc['actions'] if isinstance(doc, dict) else doc):
            rec = a.get('record') or {}
            roles = _ROLES.setdefault((a.get('op'), a.get('verb')), set())
            if rec.get('volume'):
                roles.add('volume')
            for k, v in (rec.get('args') or {}).items():
                if k in ROLE_ARGS and not (isinstance(v, dict) and v.get('optional')):
                    roles.add(k)
    roles = _ROLES.get((op, verb))
    return None if roles is None else tuple(sorted(roles, key=lambda k: (k != 'volume', k)))


def roles_proved(r):
    """Invoke r records every role its operation declares."""
    roles = required_roles(r.get('op'), r.get('verb'))
    if roles is None:
        return False
    args = r.get('args') or {}
    return all(r.get('volume') if k == 'volume' else args.get(k) for k in roles)


def effective_targets(r):
    """Everything invoke r affects, by the operation's own roles: its
    volume, the volumes its args name (a restore's source too) and the
    process it names."""
    args = r.get('args') or {}
    return {t for t in ({r.get('volume'), args.get('process')} | {args.get(k) for k in TARGET_ARGS}) if t}


def other_actor(r, others):
    """Invoke r is a declared independent actor's: its recorded provenance
    (the actor field every invoke carries, the declared actor of the step
    that issued it) names a declared actor, and every volume it affects is
    in that actor's declared scope. A fault (a shared effect) is never one;
    an invoke with no target it can prove is not one; the absence of the
    generator's expect_row proves nothing."""
    actors = declared_actors(others)
    scope = actors.get(r.get('actor') or '')
    if scope is None or r.get('verb') in FAULT_VERBS:
        return False
    if str((r.get('args') or {}).get('fault_key', '')).startswith(SHARED_PREFIX):
        return False
    if not roles_proved(r):
        return False   # a declared role unrecorded: its scope cannot be proved
    targets = effective_targets(r)
    return bool(targets) and targets <= scope


def raw_late(recs, others):
    """Every invoke of the history, one entry each, none merged into
    another and only a declared other actor's left out: its verb, its
    volume, the volumes and process its args name, its times and outcome."""
    comp = {r['of']: r for r in recs if r['kind'] == 'complete'}
    out = []
    for r in recs:
        if r['kind'] != 'invoke' or other_actor(r, others):
            continue
        c = comp.get(r['seq'])
        out.append({'seq': r['seq'], 'verb': r['verb'], 'actor': r.get('actor'), 'targets': sorted(effective_targets(r)),
                    'invoke_ns': r['mono_ns'], 'complete_ns': c['mono_ns'] if c else None,
                    'outcome': c['outcome'] if c else None})
    return out


def why_forbidden(o, steady):
    """The failed condition of a forbidden late invoke, in words."""
    if o['verb'] not in ('read', 'write'):
        return f"{o['verb']} is not a read or write"
    if len(o['targets']) != 1:
        return f"a read or write must name exactly one STEADY volume; it names {len(o['targets'])}"
    return f"a read or write on {o['targets'][0]}, not a STEADY volume"


def operations(recs, others=()):
    """The run's operations, in order: (gen_step-built and invoke-built)
    dicts with verb, targets, invoke_ns, complete_ns, outcome, and 'step'
    (the gen_step's volume, the generator's count key) for a generator one."""
    comp = {r['of']: r for r in recs if r['kind'] == 'complete'}
    # A holder process blockvolume:<i> is the generator's i-th name: the
    # pool, then each spare as it took a slot (its first gen_slot record).
    order = []
    for r in recs:
        if r['kind'] == 'observe' and r.get('verb') == 'gen_slot':
            n = (r.get('result') or {}).get('name')
            if n and n not in order:
                order.append(n)
    names = set(order)
    snaps, ops, cur = {}, [], None
    for r in recs:
        if r['kind'] == 'observe':
            verb = r.get('verb')
            if verb == 'gen_step' and r.get('client') == 'gen':
                res = r.get('result') or {}
                action = res.get('action', '')
                if action in OBSERVATIONS:
                    cur = None
                    continue
                p = res.get('params') or {}
                targets = {r.get('volume')} | {p.get(k) for k in TARGET_ARGS}
                if action == 'v3_op_restore':
                    targets.add(snaps.get(p.get('snapshot')))
                cur = {'verb': action[len('v3_op_'):] if action.startswith('v3_op_') else action, 'targets': targets,
                       'invoke_ns': r['mono_ns'], 'complete_ns': None, 'outcome': None, 'step': r.get('volume'), 'open': 0, 'calls': 0}
                ops.append(cur)
            elif verb in ENDERS:
                cur = None
            continue
        if r['kind'] != 'invoke':
            continue
        c = comp.get(r['seq'])
        args = r.get('args') or {}
        if r['verb'] == 'snapshot' and c and c['outcome'] == 'ok' and args.get('name'):
            snaps[args['name']] = r.get('volume')
        if r['verb'] not in FAULT_VERBS and other_actor(r, others):
            continue   # a declared other actor's request, wherever it falls
        # An invoke joins the step before it only as one of its calls (the
        # step's own verb); any other stands alone, never merged.
        if r['verb'] in FAULT_VERBS or cur is None or r['verb'] != cur['verb']:
            proc = str(args.get('process') or '')
            targets = {r.get('volume')}
            if proc.startswith('blockvolume:'):
                i = int(proc.split(':', 1)[1])
                targets.add(order[i] if i < len(order) else None)
            targets |= {args.get(k) for k in TARGET_ARGS}
            o = {'verb': r['verb'], 'targets': targets, 'invoke_ns': r['mono_ns'], 'complete_ns': c['mono_ns'] if c else None,
                 'outcome': c['outcome'] if c else None, 'step': None}
            if str(args.get('fault_key', '')).startswith(SHARED_PREFIX):
                # A store fault's scope is the shared backend's: every volume,
                # unless its apply names its volumes (product checks.json
                # unknown_windows, scope shared_backend, subjects_arg).
                named = str(args.get(SHARED_SUBJECTS) or '').split()
                o['targets'] = set(named) if named else {EVERY}
            ops.append(o)
            continue
        cur['targets'] |= {r.get('volume')} | {args.get(k) for k in TARGET_ARGS}
        cur['calls'] += 1
        if c is None:
            cur['open'] += 1
        else:
            cur['complete_ns'] = max(cur['complete_ns'] or 0, c['mono_ns'])
            cur['outcome'] = c['outcome']
    for o in ops:
        o['targets'] = sorted(t for t in o['targets'] if t)
        if o.pop('open', 0):
            o['complete_ns'] = None
        o.pop('calls', None)
    return ops


def receipt(recs, excluded, others=()):
    """The normalized receipt, and the manifest checks' own failures."""
    man = manifest(recs)
    if man is None:
        return None, ['no_manifest']
    steps = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'gen_step' and r.get('client') == 'gen'
             and (r.get('result') or {}).get('action') not in OBSERVATIONS]
    origin = steps[0]['mono_ns']
    start = origin + man['late_start_ns']
    end_recs = [r['mono_ns'] for r in recs if r['kind'] == 'observe' and r.get('verb') == 'resource_sampling_end']
    end = end_recs[-1] if end_recs else max(r['mono_ns'] for r in recs)
    ops = operations(recs, others)
    names = {(r.get('result') or {}).get('name') for r in recs if r['kind'] == 'observe' and r.get('verb') == 'gen_slot'}
    born, gone = {}, {}
    for o in ops:
        if o['complete_ns'] is None or o['complete_ns'] > start:
            continue
        if o['verb'] == 'create' and o['outcome'] in ('ok', 'unknown'):
            for t in o['targets']:
                born.setdefault(t, o['complete_ns'])
        if o['verb'] == 'restore' and o['outcome'] in ('ok', 'unknown'):
            for t in o['targets']:
                if t not in born and t != o['step']:
                    born[t] = o['complete_ns']   # its target: the source was born before
        if o['verb'] == 'delete' and o['outcome'] == 'ok':
            for t in o['targets']:
                gone[t] = o['complete_ns']
    population = sorted(n for n in names if n in born and n not in gone)
    every = sorted(set(names) | set(man['idle']) | set(man['steady']) | set(man['pool']))
    for o in ops:
        if EVERY in o['targets']:
            o['targets'] = every
    # Each STEADY volume's early rate, from the records.
    per = {}
    first = {}
    for o in ops:
        if o['step'] is None:
            continue
        t = o['invoke_ns'] - origin
        first.setdefault(o['step'], t)
        h = t // HOUR
        per.setdefault(o['step'], {}).setdefault(h, 0)
        per[o['step']][h] += 1
    total = {}
    for r in steps:
        h = (r['mono_ns'] - origin) // HOUR
        total[h] = total.get(h, 0) + 1
    hs = man['settle_start_ns'] // HOUR
    own = []
    steady = {}
    for n, row in man['steady'].items():
        lo = math.ceil(Fraction(first.get(n, 0) + HOUR, HOUR)) if n in first else None
        early = median([per.get(n, {}).get(h, 0) for h in range(lo, hs)]) if lo is not None else Fraction(0)
        if lo is None or [lo, hs] != list(row['early_hours']):
            own.append('manifest_early_hours')
        steady[n] = {'rate': row['rate'], 'early_rate': str(early)}
    budget = BUDGET_SHARE * Fraction(total.get(hs - 1, 0) + total.get(hs - 2, 0), 2)
    if Fraction(man['budget_per_h']) != budget:
        own.append('manifest_budget')
    pool = {}
    for n in man['pool']:
        births = [o for o in ops if o['verb'] == 'create' and o['outcome'] == 'ok' and o['targets'] == [n] and o['complete_ns'] is not None]
        pool[n] = births[0]['complete_ns'] if births else -1
    rec = {
        'late_start_ns': start, 'run_end_ns': end, 'planned_end_ns': origin + man['planned_end_ns'],
        'idle': man['idle'], 'steady': steady, 'pool': pool, 'budget': man['budget_per_h'],
        'rg_population': population, 'excluded_late_delete': excluded,
        'dispatched': [{k: o[k] for k in ('verb', 'targets', 'invoke_ns', 'complete_ns', 'outcome')} for o in ops],
    }
    return rec, sorted(set(own))


def judge(history, checks=None, others=(), require_quiet=False):
    """The oracle's failures and the manifest checks', together, sorted.
    require_quiet: the card declares a quiet tail, so the receipt must."""
    recs = load(history)
    excluded = None
    if checks:
        with open(checks, encoding='utf-8') as f:
            rg = json.load(f).get('RG') or {}
        excluded = ((rg.get('coverage') or {}).get('objects') or {}).get('excluded_late_delete')
    rec, own = receipt(recs, excluded, others)
    if rec is None:
        return own, None
    failures = set(rg_late_oracle.violations(rec)) | set(own)
    if not any(r['kind'] == 'observe' and r.get('verb') == 'resource_sampling_end' for r in recs):
        failures.add('run_end_missing')   # a truncated run: its end is not proven
    quiet = manifest(recs).get('tail') == 'quiet'
    if require_quiet and not quiet:
        failures.add('quiet_tail_absent')
    if quiet:
        # A quiet tail: only STEADY's reads and writes from the late
        # window's start to the run's end (quiet_tail.py), on every raw
        # invoke, none merged into another; and no POOL.
        # The window runs to the history's last record: the sampler can end
        # on its own duration before the generator's tail and sweep.
        rec['quiet_tail_end_ns'] = max(r['mono_ns'] for r in recs)
        raw = dict(rec, dispatched=raw_late(recs, others), run_end_ns=rec['quiet_tail_end_ns'])
        bad = quiet_tail.violations(raw)
        rec['quiet_tail_forbidden'] = len(bad)
        rec['quiet_tail_violations'] = [dict(o, why=why_forbidden(o, rec['steady'])) for o in bad]
        if bad:
            failures.add('quiet_tail')
        if rec['pool']:
            failures.add('quiet_tail_pool')
    return sorted(failures), rec


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument('history')
    ap.add_argument('--checks', help="the checkers' result (checks.json): RG's excluded_late_delete")
    ap.add_argument('--out', help='write the normalized receipt here')
    ap.add_argument('--others', default='',
                    help="the card's independent actors and their volumes, actor=volume comma separated (the soak: session=sv,load=ld)")
    ap.add_argument('--require-quiet', action='store_true', help='the card declares a quiet tail: the receipt must')
    a = ap.parse_args(argv)
    failures, rec = judge(a.history, a.checks, others=tuple(n for n in a.others.split(',') if n),
                          require_quiet=a.require_quiet)
    if a.out and rec is not None:
        with open(a.out, 'w', encoding='utf-8') as f:
            json.dump(rec, f)
    print(json.dumps(failures))
    return 1 if failures else 0


if __name__ == '__main__':
    sys.exit(main())
