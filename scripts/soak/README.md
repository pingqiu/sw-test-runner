# The soak pipeline

One command runs a block soak end to end and leaves one directory with everything a verdict needs:

```
bash scripts/soak/pipeline.sh --hours 24 --seed 20261216 --product <seaweedfs commit> \
  --runner-tree <clean runner checkout> --out <dir> --box <user@host> --key <ssh key> [--notify <cmd>]
```

`--hours 72` runs the same scenario over a 72 h window. Two soaks at once are two invocations on two boxes.
`--provision CMD` / `--destroy CMD` replace `--box`: the first prints `user@host` (and optionally `KEY=path`);
the second runs at the end, also after a failure.

## Steps

1. **Stage**: `git archive` of the runner tree at its HEAD (refused with local changes), `swblock` built from it,
   both with sha256.
2. **Prep** (`box/prep.sh`, root): Go, the product at `--product`, the pinned `weed`, the workload's mirror and npm
   cache. A disk given with `--disk` must be empty (no signature, no partition). It refuses a box with product
   processes running.
3. **Launch** (`box/run.sh`) in its own systemd unit (`soak-<tag>`, delegated cgroup). Hours other than 24 move
   the planned window and the session bound; `--hours 1` is the scenario's 1 h smoke row. `--env K=V` passes
   extra scenario variables.
4. **Alive check** at +5 min.
5. **Hourly health** (`box/health.sh`): unit state, `[FAIL]` lines, free disk, and the V2 peek on a history copy.
   An UNKNOWN in the copy's last records is reported as a recheck, not a finding (`gates.peek_lines`): on a live
   run the answer or observation that settles it can come after the copy was cut. The step (`hourly.sh`) tries up
   to 3 times, 30 s apart, within 20 min, and reads only `health.sh`'s success payload (`"health": "ok"`; an error
   object it prints is a failed attempt); an hour still unread is recorded in `health.jsonl` as
   `{"hour": N, "health": "unreadable", "attempts": A, "why": "<last ssh error line>"}`. `health.sh` is safe to
   run again: it reads the run only and holds its peek's lock while it rewrites it.
6. **Mid-run checks** (`box/midcheck.sh`, at `--mid`, default 2h,7h): every checker on a fresh copy
   (`histcopy.py`: whole records only, plus a synthetic end record). The run is **stopped** when any of the soak's
   checkers cannot judge (UNKNOWN or INVALID with nothing judged, with a finding naming the load volume, or with
   any `operations overlap on <volume>` finding, which blinds the one-at-a-time checkers for the rest of the run), and
   from h7 also when RG has no comparable series for the load volume (`gates.mid_gate`). A FAIL does not stop the
   run; it is reported.
7. **Harvest**: results, driver and run logs, the run's log directory, with the sha256 checked against the box's.
8. **Judge**: the run's own `checks.json` and `soak-verdict.json`. A run stopped at a gate did not judge
   itself: the pipeline runs the checkers and the soak verdict on the harvested history and labels the judge so.
9. **Summary** (`summary.py`): `summary.md`, with every planned hour that has no health line named, and every
   unreadable hour named as unreadable (not as missed).

## Output

`<out>/<tag>/`: `card.json` (pins, times, who judged), `pipeline.log`, `health.jsonl`, `mid-*.json`,
`harvest.tgz` and `harvest.sha256`, `checks.json`, `soak-verdict.json`, `summary.md`.

## Controls

`python -m unittest test_histcopy test_gates test_summary` from this directory. The red controls: a load volume
whose operations overlap, judged by the real `history_check.py`, stops the run at h2; an UNKNOWN at the copy's
tail is not reported as a finding; a missed hour and a missing verdict are named.
