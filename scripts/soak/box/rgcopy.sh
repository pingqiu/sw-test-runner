#!/bin/bash
# On the box, as root, reads the run only: history_check RG on a copy of the running soak's history, then the gate.
# Usage: rgcopy.sh ROOT SOAKDIR LOAD_VOLUME  -> prints the gate JSON; exit 0 judged, 3 stop, other = could not check.
set -u
R=$1; S=$2; LD=$3
C=$R/src/sw-test-runner; O=$S/rgcopy; mkdir -p "$O"
D=$(ls -1td "$S"/results/*/ | head -1)
python3 -I "$C/scripts/soak/histcopy.py" "$D/history.jsonl" "$O/history.jsonl" > "$O/copy.json" || exit 2
nice -n 10 python3 -I "$C/checkers/history_check.py" "$O/history.jsonl" --json "$O/checks.json" \
  --product "$C/packs/v3block/product" --checkers RG > "$O/check.out" 2>&1
[ -s "$O/checks.json" ] || exit 2
python3 -I "$C/scripts/soak/gates.py" rg "$O/checks.json" "$LD"
