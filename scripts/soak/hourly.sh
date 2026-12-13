# The pipeline's hourly health step (sourced by pipeline.sh; a test sources it with its own `on` and `say`).
# Reads: on, say, PY, LOG, O, R, S, UNIT, LD, SV, HOURS.
#
# health_hour N: the health line of hour N, appended to $O/health.jsonl with its "hour". One ssh reset must not
# lose the hour: up to HEALTH_TRIES attempts, HEALTH_BACKOFF seconds apart, each bounded by 900 s and by what is
# left of HEALTH_BUDGET seconds for the whole step (well under the hour; the first attempt always runs). An attempt
# reads the hour when its last stdout line is a JSON object. Still unread, the hour is recorded, never skipped:
# {"hour": N, "health": "unreadable", "attempts": A, "why": the last ssh error line}, and the log says it.
# box/health.sh is safe to run again: it reads the run only, rewrites its own peek files, and takes the peek's
# lock first, so a retry waits for an attempt whose ssh was reset but which still runs on the box.
HEALTH_TRIES=${HEALTH_TRIES:-3}
HEALTH_BACKOFF=${HEALTH_BACKOFF:-30}
HEALTH_BUDGET=${HEALTH_BUDGET:-1200}
health_hour() {
  local n=$1 a=0 start=$SECONDS left t out rc h why=
  while [ "$a" -lt "$HEALTH_TRIES" ]; do
    left=$((HEALTH_BUDGET - (SECONDS - start)))
    [ "$a" -eq 0 ] || [ "$left" -ge 60 ] || break
    t=$((left < 900 ? left : 900)); [ "$t" -ge 1 ] || t=1
    a=$((a + 1))
    out=$(on "$t" "sudo bash $S/health.sh $R $S $UNIT.service $LD $SV $((HOURS * 3600))" 2>"$O/health.err"); rc=$?
    cat "$O/health.err" >> "$LOG"
    h=$(printf '%s\n' "$out" | tail -1)
    if [ -n "$h" ] && printf '%s\n' "$h" | "$PY" -I -c "import json,sys;d=json.loads(sys.stdin.read());assert isinstance(d,dict);d['hour']=$n;print(json.dumps(d,sort_keys=True))" >> "$O/health.jsonl" 2>/dev/null; then
      say "h$n $(tail -1 "$O/health.jsonl" | cut -c1-600)"
      return 0
    fi
    why=$(grep -v '^[[:space:]]*$' "$O/health.err" | tail -1)
    if [ -z "$why" ]; then
      if [ -n "$h" ]; then why="not a JSON line: $(printf '%s' "$h" | cut -c1-200)"; else why="no line (exit status $rc)"; fi
    fi
    if [ "$a" -lt "$HEALTH_TRIES" ]; then
      say "h$n health attempt $a of $HEALTH_TRIES not read: $why; again in ${HEALTH_BACKOFF}s"
      sleep "$HEALTH_BACKOFF"
    fi
  done
  "$PY" -I -c "import json,sys;print(json.dumps({'hour':int(sys.argv[1]),'health':'unreadable','attempts':int(sys.argv[2]),'why':sys.argv[3]},sort_keys=True))" \
    "$n" "$a" "$why" >> "$O/health.jsonl"
  say "h$n health line UNREADABLE after $a attempt(s): $why (recorded in health.jsonl)"
}
