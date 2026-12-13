# The pipeline's hourly health step (sourced by pipeline.sh; a test sources it with its own `on` and `say`).
# Reads: on, say, PY, LOG, O, R, S, UNIT, LD, SV, HOURS.
# health_hour N: the health line of hour N, appended to $O/health.jsonl with its "hour".
health_hour() {
  local n=$1 h
  h=$(on 900 "sudo bash $S/health.sh $R $S $UNIT.service $LD $SV $((HOURS * 3600))" 2>>"$LOG" | tail -1)
  if [ -n "$h" ]; then
    echo "$h" | "$PY" -I -c "import json,sys;d=json.loads(sys.stdin.read());d['hour']=$n;print(json.dumps(d,sort_keys=True))" >> "$O/health.jsonl" \
      && say "h$n $(tail -1 "$O/health.jsonl" | cut -c1-600)"
  else
    say "h$n health line not read"
  fi
}
