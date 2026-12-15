#!/bin/bash
# On the box, inside its own unit: a rehearsal run with no product. It writes a recorded history into a fresh
# results directory, one record at a time over SECONDS, then ends as run.sh does (driver.log DRIVER END). Every
# pipeline step after the launch (alive check, health, mid-run checks, stop, harvest, judge, summary) runs on it.
# Usage: replay.sh SOAKDIR TAG HISTORY SECONDS
set -u
S=$1; TAG=$2; H=$3; SECS=$4
d=$S/results/$(date -u +%Y%m%d-%H%M%S)-replay; mkdir -p "$d/artifacts"
n=$(wc -l < "$H"); step=$(python3 -c "print(max(0.001, $SECS / max(1, $n)))")
echo "$(date -u +%FT%TZ) start run_tag=$TAG replay=$(basename "$H") records=$n seconds=$SECS" >> "$S/driver.log"
while IFS= read -r line; do printf '%s\n' "$line" >> "$d/history.jsonl"; sleep "$step"; done < "$H"
echo "$d/" > "$S/soak.dir"
echo "$(date -u +%FT%TZ) done rc=0 dir=$d/" >> "$S/driver.log"
echo "$(date -u +%FT%TZ) DRIVER END" >> "$S/driver.log"
