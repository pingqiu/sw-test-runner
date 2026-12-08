"""The run's identity, from the history's run header alone.

A chaos cell's judge writes it into its record (run), so that the cell's
verdict can show the twin is this fault run's twin: the same product build
(product_sha), runner checkout (runner_sha), scenario file and content
(scenario, scenario_sha256), seed (the header's gen_seed) and box class
(box_class). A field the header does not record is empty."""

FIELDS = ('product_sha', 'runner_sha', 'scenario', 'scenario_sha256', 'seed', 'box_class')
HEADER_KEY = {'seed': 'gen_seed'}


def identity(recs):
    """The identity the run header records, or None when the history has no
    run header or two headers that disagree on it."""
    found = None
    for r in recs:
        if r.get('kind') != 'observe' or r.get('verb') != 'run_header':
            continue
        res = r.get('result') or {}
        ident = {}
        for f in FIELDS:
            v = res.get(HEADER_KEY.get(f, f))
            ident[f] = v if isinstance(v, str) else ('' if v is None else str(v))
        if found is not None and found != ident:
            return None
        found = ident
    return found
