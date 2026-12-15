#!/usr/bin/env python3
"""cut-span-check.py HISTORY VOLUME MARGIN_SECONDS

A scenario check of the T8 heal (t8-netcut.yaml), not a checker: the
guest's kernel controller of host 0's volume gives up after ctrl_loss_tmo
seconds without a connection, and a run whose cut lasts too long loses the
guest's device before the heal, so the heal's read-back judges nothing.
It reads, from the run's history alone:

- ctrl_loss_tmo: the guest connect the kernel showed at VOLUME's last ok
  attach (result.guest_connect_effective.values.ctrl_loss_tmo);
- every cut-to-uncut span: from each ok fault_apply (Env.NetCut,
  result.at_ns) to the first ok fault_restore after it (result.at_ns).

Exit 0 (and one line with the numbers) when every span <= ctrl_loss_tmo -
MARGIN_SECONDS (the margin is the time the heal may take after the uncut
before host 0 serves again). Exit 1, naming why, when a span is longer,
or when any of the values is missing (the check cannot be made: no
connect read back, no ok cut, a cut with no ok uncut), or when the
history's cuts are malformed: an ok cut or uncut without a whole at_ns,
a cut while another is open, an uncut with no cut open, an uncut whose
at_ns is not after its cut's.
"""

import json
import sys


def main(argv):
    if len(argv) != 3:
        sys.stderr.write("usage: cut-span-check.py HISTORY VOLUME MARGIN_SECONDS\n")
        return 2
    path, volume, margin = argv[0], argv[1], int(argv[2])
    tmo, spans, cut = None, [], None

    def at_ns(r):
        v = (r.get("result") or {}).get("at_ns")
        if isinstance(v, bool) or not isinstance(v, int) or v <= 0:
            raise ValueError("seq %s %s: at_ns %r is not a whole positive time" % (r.get("seq"), r.get("verb"), v))
        return v

    with open(path) as f:
        for line in f:
            r = json.loads(line)
            if r.get("kind") != "complete" or r.get("outcome") != "ok":
                continue
            res = r.get("result") or {}
            try:
                if r.get("verb") == "attach" and r.get("volume") == volume:
                    v = ((res.get("guest_connect_effective") or {}).get("values") or {}).get("ctrl_loss_tmo")
                    tmo = int(v) if v not in (None, "", "off") else None
                elif r.get("verb") == "fault_apply" and r.get("op") == "Env.NetCut":
                    if cut is not None:
                        raise ValueError("seq %s: a cut while another cut is open" % r.get("seq"))
                    cut = at_ns(r)
                elif r.get("verb") == "fault_restore" and r.get("op") == "Env.NetUncut":
                    if cut is None:
                        raise ValueError("seq %s: an uncut with no cut open" % r.get("seq"))
                    uncut = at_ns(r)
                    if uncut <= cut:
                        raise ValueError("seq %s: the uncut at %d ns is not after its cut at %d ns" % (r.get("seq"), uncut, cut))
                    spans.append((uncut - cut) / 1e9)
                    cut = None
            except ValueError as e:
                sys.stderr.write("cut span check FAILED: malformed cuts: %s\n" % e)
                return 1
    if tmo is None or not spans or cut is not None:
        sys.stderr.write("cut span check: cannot be made: ctrl_loss_tmo %s, %d ok cut(s) with their ok uncut, a cut left without one: %s\n" % (tmo, len(spans), cut is not None))
        return 1
    bound = tmo - margin
    for i, span in enumerate(spans, 1):
        if span > bound:
            sys.stderr.write("cut span check FAILED: cut %d of %d lasted %.1f s, past ctrl_loss_tmo %d s minus the heal's %d s (%d s): the guest's controller of %s may be lost before the heal, so the heal judges nothing; shorten the steps inside the cut\n" % (i, len(spans), span, tmo, margin, bound, volume))
            return 1
    print("cut span check: %d cut(s), the longest %.1f s <= ctrl_loss_tmo %d s - %d s" % (len(spans), max(spans), tmo, margin))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
