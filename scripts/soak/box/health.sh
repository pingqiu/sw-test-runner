#!/bin/bash
# On the box, as root, reads the run only: one health line (JSON) for a running soak, with the V2 peek on a copy.
# Its output contract (hourly.sh reads it): the last line is either the success payload, "health": "ok" with unit,
# fail_lines, free_gib, records, v2, rows, declared_reruns, load_volume_outcomes, findings and recheck, or an error
# object {"error": why}; anything else (a traceback, nothing) is no line.
# Usage: health.sh ROOT SOAKDIR UNIT LOAD_VOLUME SESSION_VOLUME [WINDOW_SECONDS]
set -u
R=$1; S=$2; UNIT=$3; LD=$4; SV=$5; WIN=${6:-86400}
C=$R/src/sw-test-runner; P=$S/peek; mkdir -p "$P"
# Safe to run again (the pipeline retries after an ssh reset): it reads the run only and rewrites its own peek files.
# An attempt whose ssh was reset may still run here, so each run holds the peek's lock while it writes and reads it.
exec 9>"$P/.lock"
flock -w 600 9 || { echo '{"error":"the peek is held by another health.sh for 600 s"}'; exit 0; }
D=$(ls -1td "$S"/results/*/ 2>/dev/null | head -1)
[ -n "$D" ] || { echo '{"error":"no results dir yet"}'; exit 0; }
python3 -I "$C/scripts/soak/histcopy.py" "$D/history.jsonl" "$P/history.jsonl" > "$P/copy.json"
echo '{}' > "$P/checks.json"
# The verdict goes to a file of this run's own (emptied first: a pid reused after a killed run finds its file empty),
# moved over v.json only when the run wrote it: a run that failed leaves no earlier v.json to be read as its own.
J=$P/v.json.$$; : > "$J"
nice -n 10 python3 -I "$C/checkers/soak_verdict.py" "$P/history.jsonl" --checks "$P/checks.json" \
  --checkers "C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG" --window "$WIN" --gap-limit 300 --untyped-share 0.05 \
  --expectations "$C/packs/v3block/product/expectations.json" --sampler-streams "volume@32 holder:holder host master store" \
  --session-volume "$SV" --load-volume "$LD" --json "$J" > "$P/out.txt" 2>&1
[ -s "$J" ] || { echo '{"error":"the verdict run wrote no result (peek/out.txt says why)"}'; exit 0; }
mv -f "$J" "$P/v.json" || { echo '{"error":"the verdict could not be moved over peek/v.json"}'; exit 0; }
python3 -I - "$P/v.json" "$P/copy.json" "$UNIT" "$S" "$C/scripts/soak" <<'PY'
import json, os, subprocess, sys
sys.path.insert(0, sys.argv[5])
import gates
v2 = json.load(open(sys.argv[1]))['conditions']['V2']
cp = json.load(open(sys.argv[2]))
findings, recheck = gates.peek_lines(v2, cp['last_seq'])
st = os.statvfs(sys.argv[4])
unit = subprocess.run(['systemctl', 'is-active', sys.argv[3]], capture_output=True, text=True).stdout.strip()
fails = 0
try:
    fails = sum(1 for l in open(os.path.join(sys.argv[4], 'run.out'), errors='replace') if '[FAIL]' in l)
except OSError:
    pass
print(json.dumps({'health': 'ok', 'unit': unit, 'fail_lines': fails, 'free_gib': st.f_bavail * st.f_frsize // 2**30,
                  'records': cp['records'], 'v2': v2.get('status'), 'rows': v2.get('rows'),
                  'declared_reruns': v2.get('declared_reruns'), 'load_volume_outcomes': v2.get('load_volume_outcomes'),
                  'findings': findings, 'recheck': recheck}, sort_keys=True))
PY
