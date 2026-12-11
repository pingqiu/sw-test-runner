#!/usr/bin/env python3
"""stamped-writer.py: the guest for the snapshot-with-an-attachment scenario.

Writes 4 KiB blocks over a fixed working set of a block device, O_DIRECT. Each
write is journaled twice: its intent "I lba gen" before the write and its
completion "C lba gen" after it returns. The image the device holds at any
pause is then known up to the writes in flight: for every LBA, the last
completed generation, or one more where an intent has no completion (the
write may or may not have reached the device; a pause is SIGSTOP plus
inflight 0, so it may be complete and not yet journaled).

    stamped-writer.py run DEV JOURNAL SEED LBAS [--rate N]
        loop until SIGTERM: pick an LBA of [0, LBAS), bump its generation,
        append "I lba gen", write block(SEED, lba, gen), append "C lba gen"
        (each line flushed). SIGSTOP/SIGCONT pause it (the platform's pause).
    stamped-writer.py expect JOURNAL LBAS
        print the expected image as JSON {"gens": {lba: gen}, "pending":
        [lba...]}: the last completed generation of each LBA, and the LBAs
        whose last intent has no completion (gen or gen+1 accepted there).
    stamped-writer.py settle DEV SEED JOURNAL LBAS
        after a kill and restart: verify the device against the journal (every
        completed write must read back: exit 1 and print the mismatches if not),
        then rewrite JOURNAL as one "S lba gen" line per LBA, each pending LBA
        resolved to the generation the device holds. Prints one JSON line
        {ok, blocks_compared, pending, pending_landed, ...}.
    stamped-writer.py verify DEV SEED EXPECT_JSON
        read every LBA of the expected image and compare: prints one JSON line
        {ok, blocks_compared, pending, pending_ahead, mismatched (first 10),
        mismatched_count, read_errors}; exit 0 only when ok.

block(seed, lba, gen) is sha256("seed:lba:gen") repeated to 4096 bytes; gen 0
is all zeros (an LBA never written reads as zeros on a fresh volume).

Only an LBA whose last intent has no completion may hold gen+1; any other
difference is a mismatch.
"""
import json
import mmap
import os
import random
import signal
import sys
import time
import hashlib

BLOCK = 4096
# O_DIRECT on a device; STAMPED_WRITER_NO_DIRECT=1 (tests on a plain file) drops it.
DIRECT = 0 if os.environ.get("STAMPED_WRITER_NO_DIRECT") == "1" else getattr(os, "O_DIRECT", 0)


def block(seed: str, lba: int, gen: int) -> bytes:
    if gen == 0:
        return bytes(BLOCK)
    d = hashlib.sha256(f"{seed}:{lba}:{gen}".encode()).digest()
    return (d * (BLOCK // len(d)))[:BLOCK]


def expected(journal_lines, lbas: int):
    """The last completed generation of each LBA, and the LBAs whose last
    intent has no completion."""
    gens, pending = {}, {}
    for line in journal_lines:
        line = line.strip()
        if not line:
            continue
        kind, lba_s, gen_s = line.split()
        lba, gen = int(lba_s), int(gen_s)
        if kind not in ("I", "C", "S") or not 0 <= lba < lbas or gen < 1:
            raise ValueError(f"journal line out of range: {line!r}")
        if kind == "S":
            # settled: a generation read back from the device (settle)
            if lba in gens or lba in pending:
                raise ValueError(f"settled line after writes: {line!r}")
            gens[lba] = gen
        elif kind == "I":
            if gen != gens.get(lba, 0) + 1:
                raise ValueError(f"intent out of order: {line!r}")
            pending[lba] = gen
        else:
            if pending.get(lba) != gen:
                raise ValueError(f"completion without its intent: {line!r}")
            gens[lba] = gen
            del pending[lba]
    return gens, sorted(pending)


def _aligned(n: int):
    buf = mmap.mmap(-1, n)
    return buf


def run(dev: str, journal: str, seed: str, lbas: int, rate: float) -> int:
    stop = False

    def on_term(_sig, _frame):
        nonlocal stop
        stop = True

    signal.signal(signal.SIGTERM, on_term)
    gens = {}
    if os.path.exists(journal):
        with open(journal) as f:
            gens, pending = expected(f, lbas)
        if pending:
            raise SystemExit(f"journal has writes in flight {pending}: start a new journal")
    fd = os.open(dev, os.O_WRONLY | DIRECT | os.O_SYNC)
    buf = _aligned(BLOCK)
    rng = random.Random(f"{seed}:{os.getpid()}")
    gap = 1.0 / rate if rate > 0 else 0.0
    with open(journal, "a", buffering=1) as j:
        while not stop:
            lba = rng.randrange(lbas)
            gen = gens.get(lba, 0) + 1
            buf.seek(0)
            buf.write(block(seed, lba, gen))
            j.write(f"I {lba} {gen}\n")
            j.flush()
            os.pwritev(fd, [buf], lba * BLOCK)
            gens[lba] = gen
            j.write(f"C {lba} {gen}\n")
            j.flush()
            if gap:
                time.sleep(gap)
    os.close(fd)
    return 0


def verify(dev: str, seed: str, expect: dict, pending) -> dict:
    """Compare the device's blocks with the expected image: gen, or gen+1
    where the LBA is pending. LBAs never completed but pending expect gen 0
    or 1."""
    want = {int(k): v for k, v in expect.items()}
    pend = set(int(x) for x in (pending or []))
    for lba in pend:
        want.setdefault(lba, 0)
    fd = os.open(dev, os.O_RDONLY | DIRECT)
    buf = _aligned(BLOCK)
    mismatched, read_errors, ahead = [], 0, 0
    try:
        for lba in sorted(want):
            gen = want[lba]
            try:
                n = os.preadv(fd, [buf], lba * BLOCK)
            except OSError:
                read_errors += 1
                continue
            got = bytes(buf[:BLOCK]) if n == BLOCK else b""
            if got == block(seed, lba, gen):
                continue
            if lba in pend and got == block(seed, lba, gen + 1):
                ahead += 1
                continue
            mismatched.append(lba)
    finally:
        os.close(fd)
    return {"ok": not mismatched and read_errors == 0, "blocks_compared": len(want),
            "pending": len(pend), "pending_ahead": ahead,
            "mismatched": mismatched[:10], "mismatched_count": len(mismatched),
            "read_errors": read_errors}


def settle(dev: str, seed: str, journal: str, lbas: int) -> dict:
    with open(journal) as f:
        gens, pending = expected(f, lbas)
    r = verify(dev, seed, {str(k): v for k, v in gens.items()}, pending)
    if not r["ok"]:
        return r
    fd = os.open(dev, os.O_RDONLY | DIRECT)
    buf = _aligned(BLOCK)
    landed = 0
    try:
        for lba in pending:
            os.preadv(fd, [buf], lba * BLOCK)
            g = gens.get(lba, 0)
            if bytes(buf[:BLOCK]) == block(seed, lba, g + 1):
                gens[lba] = g + 1
                landed += 1
    finally:
        os.close(fd)
    tmp = journal + ".settle"
    with open(tmp, "w") as f:
        for lba in sorted(gens):
            f.write(f"S {lba} {gens[lba]}\n")
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, journal)
    r["pending_landed"] = landed
    return r


def main(argv) -> int:
    if len(argv) >= 6 and argv[1] == "run":
        rate = 0.0
        if len(argv) == 8 and argv[6] == "--rate":
            rate = float(argv[7])
        return run(argv[2], argv[3], argv[4], int(argv[5]), rate)
    if len(argv) == 4 and argv[1] == "expect":
        with open(argv[2]) as f:
            gens, pending = expected(f, int(argv[3]))
        print(json.dumps({"gens": {str(k): v for k, v in gens.items()}, "pending": pending}))
        return 0
    if len(argv) == 6 and argv[1] == "settle":
        r = settle(argv[2], argv[3], argv[4], int(argv[5]))
        print(json.dumps(r))
        return 0 if r["ok"] else 1
    if len(argv) == 5 and argv[1] == "verify":
        with open(argv[4]) as f:
            e = json.load(f)
        r = verify(argv[2], argv[3], e["gens"], e.get("pending"))
        print(json.dumps(r))
        return 0 if r["ok"] else 1
    print(__doc__, file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
