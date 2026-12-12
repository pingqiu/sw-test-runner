"""Select the 24-hour release gate or generate the separate 72-hour evidence run."""
import argparse
import hashlib
import json
from math import ceil
from pathlib import Path
import re
import time


HOUR = 3600
NS = 10**9
CHECKPOINT_DEADLINE_SECONDS = 25 * HOUR
START = ("resource_sampling_start", "gen_header")


def render(template, ops_per_hour):
    if ops_per_hour <= 0:
        raise ValueError("operations per hour must be positive")
    hours = 72
    seconds = hours * HOUR
    # The 24h base documents a measured fast run at 4470 ops/h. Keep
    # 50% headroom over that measured rate (or a higher supplied rate).
    rate = max(4470, ops_per_hour)
    ops = ceil(rate * hours * 1.5)
    names = ceil(ops * .0009 * 1.5)
    spares = ceil(names * 1.2)
    if spares + 34 > 999:
        raise ValueError("allocator would exceed the runner's 999 planned volume limit")
    store_gib = ceil(ops * 4.1 * 1.5 / 1024)
    slots = ceil(store_gib * 1.02)
    # Each of the pool and spare names can leave two 16 MiB stores.
    local_fixed = ceil((32 + spares) * 32 / 1024 + 5)
    local_gib = ceil((.4 * hours + local_fixed) * 1.5)
    values = dict(gen_seconds=seconds, gen_ops=ops, ops_per_hour=rate, plan_seconds=seconds,
                  soak_window_seconds=seconds, session_seconds=seconds+10800,
                  sample_duration_seconds=seconds+12000, gen_spares=spares,
                  budget_names=names, budget_store_gib=store_gib,
                  budget_weed_volumes=store_gib, weed_max_volumes=slots,
                  budget_fds_weed=ceil((2*slots+256)*1.5),
                  fixed_local_gib=local_fixed, budget_local_gib=local_gib,
                  budget_results_gib=ceil(.5*hours*1.5),
                  work_disk_free_gib=ceil((store_gib+local_gib)*1.05))
    lines = template.splitlines()
    # The renderer is tied to the canonical phase/action shape. Fail when
    # that shape changes instead of silently leaving different deadlines.
    for key, value in values.items():
        pattern = re.compile(r"^  "+key+r': "[^"]*"$')
        matches = [i for i, line in enumerate(lines) if pattern.fullmatch(line)]
        if len(matches) != 1:
            raise ValueError(f"canonical scenario must declare {key} once")
        lines[matches[0]] = f'  {key}: "{value}"'
    for old, new in (
        ("name: v3block-soak-24h", "name: v3block-soak-72h"),
        ('  gen_seed: "1"', '  gen_seed: "2"'),
        ("timeout: 29h", "timeout: 77h"),
        ("always_timeout: 240m", "always_timeout: 675m"),
        ("        timeout: 28h", "        timeout: 76h"),
        ("        timeout: 180m", "        timeout: 540m"),
        ("        timeout: 30m", "        timeout: 90m"),
    ):
        if lines.count(old) != 1:
            raise ValueError(f"canonical scenario changed at {old!r}")
        lines[lines.index(old)] = new
    index = lines.index("  - name: soak")
    if lines[index+1:index+3] != ["    parallel: true", "    actions:"]:
        raise ValueError("canonical soak no longer starts all workloads together")
    lines[index+3:index+3] = """
      - action: exec
        node: host
        timeout: 26h
        ignore_error: true
        cmd: |
          python3 -I "{{ runner_src }}/scenarios/v3block/release-b4-soak.py" checkpoint "{{ bundle_dir }}/history.jsonl" "{{ artifacts_dir }}/soak-24h-prefix.jsonl"
""".strip("\n").splitlines()
    return "\n".join(lines)+"\n", values


def checkpoint(history, output, interval=5):
    """Capture exactly the first day, without inserting synthetic END data."""
    digest = hashlib.sha256()
    first = None
    count = 0
    stop_ns = None
    if output.exists():
        raise FileExistsError(output)
    temp = output.with_suffix(".pending")
    with history.open("rb") as source, temp.open("xb") as sink:
        deadline = time.monotonic() + CHECKPOINT_DEADLINE_SECONDS
        while True:
            if time.monotonic() >= deadline:
                raise TimeoutError("no complete prefix reached the health checkpoint")
            start = source.tell()
            raw = source.readline()
            if not raw.endswith(b"\n"):
                source.seek(start)
                time.sleep(interval)
                continue
            rec = json.loads(raw)
            stamp = rec["mono_ns"]
            if stop_ns is not None and stamp > stop_ns:
                break
            if rec["kind"] == "end":
                raise ValueError("run ended before the 24-hour checkpoint")
            if first is None and rec.get("verb") in START:
                first = stamp
                stop_ns = stamp + 24*HOUR*NS
            sink.write(raw)
            digest.update(raw)
            count += 1
    temp.replace(output)
    summary = dict(status="checkpoint_captured", release_gate=False, duration_seconds=24*HOUR,
                   records=count, start_mono_ns=first, cutoff_mono_ns=stop_ns,
                   first_excluded_seq=rec["seq"], sha256=digest.hexdigest(),
                   terminal_verdict=None)
    output.with_suffix(".receipt.json").write_text(json.dumps(summary,indent=2)+"\n", encoding="utf-8")
    return summary


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    plan = commands.add_parser("plan")
    plan.add_argument("output", type=Path)
    plan.add_argument("--hours", type=int, choices=(24, 72), default=72)
    plan.add_argument("--ops-per-hour", type=int, default=4470)
    snap = commands.add_parser("checkpoint")
    snap.add_argument("history", type=Path)
    snap.add_argument("output", type=Path)
    args = parser.parse_args()
    if args.command == "checkpoint":
        print(json.dumps(checkpoint(args.history,args.output)))
        return
    source = Path(__file__).with_name("soak-24h.yaml")
    if args.hours == 24:
        args.output.write_bytes(source.read_bytes())
        print(json.dumps({"hours": args.hours, "release_gate": True,
                          "profile": source.name}))
        return
    scenario, profile = render(source.read_text(encoding="utf-8"), args.ops_per_hour)
    args.output.write_text(scenario, encoding="utf-8", newline="\n")
    print(json.dumps({"hours": args.hours, "release_gate": False, **profile}, indent=2))


if __name__ == "__main__":
    main()
