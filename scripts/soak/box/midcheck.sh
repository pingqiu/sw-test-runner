#!/bin/bash
# On the box, as root, reads the run only: every checker on a fresh copy of the running soak's history, then the
# mid-run gate (scripts/soak/gates.py mid_gate).
# Usage: midcheck.sh ROOT SOAKDIR LOAD_VOLUME HOUR [CHECKERS]
# Prints the gate JSON; exit 0 judged, 3 stop, anything else = the check itself could not run.
set -u
R=$1; S=$2; LD=$3; H=$4; CK=${5:-C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG}
C=$R/src/sw-test-runner; O=$S/mid-h$H; mkdir -p "$O"
D=$(ls -1td "$S"/results/*/ | head -1)
python3 -I "$C/scripts/soak/histcopy.py" "$D/history.jsonl" "$O/history.jsonl" > "$O/copy.json" || exit 2
nice -n 10 python3 -I "$C/checkers/history_check.py" "$O/history.jsonl" --json "$O/checks.json" \
  --product "$C/packs/v3block/product" --checkers "$CK" > "$O/check.out" 2>&1
[ -s "$O/checks.json" ] || exit 2
python3 -I "$C/scripts/soak/gates.py" mid "$O/checks.json" "$LD" "$CK" "$H" | tee "$O/gate.json"
exit "${PIPESTATUS[0]}"
