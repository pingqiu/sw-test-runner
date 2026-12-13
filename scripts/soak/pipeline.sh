#!/bin/bash
# The soak pipeline, one command: provision -> stage -> prep -> launch -> alive check -> hourly health (with the V2
# peek) -> mid-run checks (every checker on a fresh copy; a check that cannot judge the load volume stops the run)
# -> wait for the end -> harvest (sha256) -> judge -> summary -> destroy.
#
# Usage: pipeline.sh --hours H --seed N --product SHA --runner-tree DIR --out DIR (--box USER@HOST --key PATH | --provision CMD)
#                    [--tag T] [--known-hosts F] [--root /data/soak] [--disk DEV] [--env K=V ...] [--mid 2h,7h]
#                    [--notify CMD] [--destroy CMD] [--poll SECONDS] [--hour-seconds N] [--alive-after N]
#                    [--replay HISTORY --replay-seconds N]
#   --provision CMD prints USER@HOST (and may print KEY=PATH on a second line); --destroy CMD runs at the end, also
#   after a failure. --notify CMD gets each event line as its last argument. --mid lists the mid-run check times
#   (h or m suffix). Nothing on the controller is deleted; on the box only ROOT is created.
#   --replay is the rehearsal: no product and no prep; box/replay.sh writes the recorded HISTORY over N seconds and
#   every later step runs on it. --hour-seconds shortens the health cadence for a rehearsal.
set -u
HOURS= SEED= PRODUCT= TREE= OUT= BOX= KEY= TAG= KH= ROOT=/data/soak DISK= MID= NOTIFY= PROV= DESTROY= POLL=300
HS=3600 ALIVE=300 REPLAY= REPLAY_S=600
PY=$(command -v python3 || command -v python)
ENVS=()
while (($#)); do
  case "$1" in
    --hours) HOURS=$2 ;; --seed) SEED=$2 ;; --product) PRODUCT=$2 ;; --runner-tree) TREE=$2 ;; --out) OUT=$2 ;;
    --box) BOX=$2 ;; --key) KEY=$2 ;; --tag) TAG=$2 ;; --known-hosts) KH=$2 ;; --root) ROOT=$2 ;; --disk) DISK=$2 ;;
    --env) ENVS+=("$2") ;; --mid) MID=$2 ;; --notify) NOTIFY=$2 ;; --provision) PROV=$2 ;; --destroy) DESTROY=$2 ;;
    --poll) POLL=$2 ;; --hour-seconds) HS=$2 ;; --alive-after) ALIVE=$2 ;; --replay) REPLAY=$2 ;; --replay-seconds) REPLAY_S=$2 ;;
    *) echo "unknown argument $1" >&2; exit 2 ;;
  esac
  shift 2
done
[ -n "$HOURS" ] && [ -n "$SEED" ] && [ -n "$PRODUCT" ] && [ -n "$TREE" ] && [ -n "$OUT" ] || { sed -n 2,12p "$0" >&2; exit 2; }
[ -n "$BOX$PROV" ] || { echo "--box or --provision" >&2; exit 2; }
TAG=${TAG:-soak${HOURS}h$(date -u +%m%d%H%M)}
# The scenario takes the tag as its run tag, which must match [a-z0-9]{1,32} (v3_run_plan); refuse it here, before
# anything is staged, not a minute into the run.
echo "$TAG" | grep -Eqx '[a-z0-9]{1,32}' || { echo "tag $TAG is not [a-z0-9]{1,32} (the scenario's run tag rule)" >&2; exit 2; }
HERE=$(cd "$(dirname "$0")" && pwd)
RUNNER=$(git -C "$TREE" rev-parse HEAD) || exit 2
[ -z "$(git -C "$TREE" status --porcelain --untracked-files=no)" ] || { echo "runner tree $TREE has local changes" >&2; exit 2; }
[ -n "$MID" ] || { if [ "$HOURS" -ge 7 ]; then MID=2h,7h; else MID=20m,45m; fi; }
O=$OUT/$TAG; mkdir -p "$O"; LOG=$O/pipeline.log
UNIT=soak-$TAG; S=$ROOT/$TAG; R=$ROOT/r
LD=ld; SV=sv
say() { local l; l="$(date -u +%FT%TZ) $TAG: $*"; echo "$l" | tee -a "$LOG"; [ -z "$NOTIFY" ] || $NOTIFY "$l" >/dev/null 2>&1 || true; }
card() { "$PY" -I - "$O/card.json" "$@" <<'PY'
import json, sys
p = sys.argv[1]
try:
    c = json.load(open(p))
except (OSError, ValueError):
    c = {}
for kv in sys.argv[2:]:
    k, v = kv.split('=', 1)
    try:
        v = json.loads(v)
    except ValueError:
        pass
    c[k] = v
json.dump(c, open(p, 'w'), indent=1, sort_keys=True)
PY
}
destroyed=
finish() {
  if [ -n "$DESTROY" ] && [ -z "$destroyed" ]; then destroyed=1; say "destroy: $DESTROY"; $DESTROY >> "$LOG" 2>&1 || say "destroy FAILED (rc $?): the box may still be up"; fi
}
trap finish EXIT
secs() { case "$1" in *h) echo $(( ${1%h} * 3600 )) ;; *m) echo $(( ${1%m} * 60 )) ;; *) echo "$1" ;; esac; }

if [ -n "$PROV" ]; then
  say "provision: $PROV"
  p=$($PROV 2>>"$LOG") || { say "provision FAILED"; exit 1; }
  BOX=$(echo "$p" | head -1); k=$(echo "$p" | sed -n 's/^KEY=//p' | head -1); KEY=${KEY:-$k}
fi
KH=${KH:-$O/known_hosts}
SSH=(ssh -o UserKnownHostsFile="$KH" -o StrictHostKeyChecking=accept-new -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=30)
[ -z "$KEY" ] || SSH+=(-i "$KEY")
on() { local t=$1; shift; timeout "$t" "${SSH[@]}" "$BOX" "$@"; }
put() { scp -q -o UserKnownHostsFile="$KH" -o BatchMode=yes ${KEY:+-i "$KEY"} "$@"; }
card tag="$TAG" hours="$HOURS" seed="$SEED" product="$PRODUCT" runner="$RUNNER" box="\"${BOX#*@}\"" root="$ROOT" mid="$MID"
for e in "${ENVS[@]}"; do echo "$e"; done > "$O/env.txt"

# Stage: the swblock binary and the runner tree at RUNNER, stamped.
st=$O/stage; mkdir -p "$st/tree"
git -C "$TREE" archive HEAD | tar -xf - -C "$st/tree" && echo "$RUNNER" > "$st/tree/RUNNER_BASE_COMMIT" || exit 1
(cd "$st/tree" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$st/swblock" ./cmd/swblock) || { say "build FAILED"; exit 1; }
tar -czf "$st/runner.tgz" -C "$st/tree" . && (cd "$st" && sha256sum swblock runner.tgz > staged.sha256)
say "staged runner $RUNNER product $PRODUCT ($(cut -c1-12 "$st/staged.sha256" | tr '\n' ' '))"
for i in 1 2 3 4 5 6 7 8 9 10; do on 30 true 2>/dev/null && break; sleep 30; done
on 30 "mkdir -p soak-in-$TAG" && put "$st/swblock" "$st/runner.tgz" "$O/env.txt" "$st"/tree/scripts/soak/box/*.sh "$BOX:soak-in-$TAG/" || { say "copy FAILED"; exit 1; }
if [ -n "$REPLAY" ]; then
  put "$REPLAY" "$BOX:soak-in-$TAG/replay.jsonl" || exit 1
  on 300 "sudo mkdir -p $R/src/sw-test-runner $S && sudo tar -xzf soak-in-$TAG/runner.tgz -C $R/src/sw-test-runner && sudo cp soak-in-$TAG/replay.jsonl $S/" || { say "rehearsal stage FAILED"; exit 1; }
  card replay="\"$(basename "$REPLAY")\""
else
  on 3600 "sudo bash soak-in-$TAG/prep.sh $R $PRODUCT \$HOME/soak-in-$TAG $DISK" > "$O/prep.out" 2>&1
  grep -q PREP-OK "$O/prep.out" || { say "prep FAILED: $(grep MISS "$O/prep.out" | head -1)"; exit 1; }
fi
on 60 "sudo mkdir -p $S && sudo cp soak-in-$TAG/*.sh soak-in-$TAG/env.txt $S/" || exit 1

# Launch in its own unit (its cgroup holds every process the run starts).
if [ -n "$REPLAY" ]; then RUN="bash $S/replay.sh $S $TAG $S/replay.jsonl $REPLAY_S"; else RUN="bash $S/run.sh $R $S $TAG $SEED $PRODUCT $RUNNER $HOURS $S/env.txt"; fi
on 60 "sudo systemd-run --unit=$UNIT --property=Delegate=yes --collect --quiet $RUN" || { say "launch FAILED"; exit 1; }
t0=$(date +%s); card started="\"$(date -u +%FT%TZ)\""
say "launched unit $UNIT on ${BOX#*@}: $HOURS h, seed $SEED"
sleep "$ALIVE"
a=$(on 60 "systemctl is-active $UNIT; sudo grep -c '\[FAIL\]' $S/run.out; sudo tail -1 $S/driver.log" 2>&1)
echo "$a" | head -1 | grep -qx active || { say "alive check: not active at +${ALIVE}s: $(echo "$a" | tr '\n' ' ')"; }
say "alive at +${ALIVE}s: $(echo "$a" | tr '\n' ' ')"

# Hourly health and the mid-run checks, until the run ends.
IFS=, read -ra MIDS <<< "$MID"; next_h=1; stopped=; leftover=
while :; do
  el=$(( $(date +%s) - t0 ))
  active=$(on 60 "systemctl is-active $UNIT" 2>/dev/null)
  ended=$(on 60 "sudo grep -c 'DRIVER END' $S/driver.log" 2>/dev/null)
  if [ "${ended:-0}" -ge 1 ] || { [ -n "$active" ] && [ "$active" != active ] && [ "$active" != activating ]; }; then break; fi
  if [ "$el" -ge $((next_h * HS)) ]; then
    h=$(on 900 "sudo bash $S/health.sh $R $S $UNIT.service $LD $SV $((HOURS * 3600))" 2>>"$LOG" | tail -1)
    if [ -n "$h" ]; then
      echo "$h" | "$PY" -I -c "import json,sys;d=json.loads(sys.stdin.read());d['hour']=$next_h;print(json.dumps(d,sort_keys=True))" >> "$O/health.jsonl" \
        && say "h$next_h $(tail -1 "$O/health.jsonl" | cut -c1-600)"
    else
      say "h$next_h health line not read"
    fi
    next_h=$((next_h + 1))
  fi
  for i in "${!MIDS[@]}"; do
    m=${MIDS[$i]}; [ -n "$m" ] || continue
    if [ "$el" -ge "$(secs "$m")" ]; then
      MIDS[$i]=
      hr=$("$PY" -c "print(round($(secs "$m")/3600, 2))")
      g=$(on 3600 "sudo bash $S/midcheck.sh $R $S $LD $hr" 2>>"$LOG" | tail -1); rc=$?
      echo "${g:-{\}}" > "$O/mid-$m.json"
      if echo "$g" | grep -q '"gate": "stop"'; then
        stopped="mid-run check at $m"; say "STOP at $m: $g"
        on 120 "sudo systemctl stop $UNIT" >> "$LOG" 2>&1
        # A stopped unit runs no teardown: release the run's own mounts and nvme connections.
        rel=$(on 300 "sudo bash $S/release.sh $S $TAG" 2>>"$LOG"); rrc=$?
        say "released (rc $rrc): $(echo "$rel" | tail -1)"
        [ "$rrc" -eq 0 ] || leftover="release.sh rc $rrc: $(echo "$rel" | tail -1)"
        break 2
      elif echo "$g" | grep -q '"gate": "judged"'; then
        say "mid-run check at $m: judged"
      else
        say "mid-run check at $m could not run (rc $rc): the run goes on, the check is owed"
      fi
    fi
  done
  sleep "$POLL"
done
card ended="\"$(date -u +%FT%TZ)\"" ended_hour="$("$PY" -c "print(round(($(date +%s)-$t0)/$HS, 2))")"
[ -z "$stopped" ] || card stopped_by="\"$stopped\""
say "run ended: $(on 60 "sudo tail -2 $S/driver.log" 2>&1 | tr '\n' ' ')"

# Harvest: the results, the driver's logs and the run's logs, with sha256.
on 3600 "cd $S && sudo tar --use-compress-program='nice -n 10 gzip -1' -cf $ROOT/$TAG-harvest.tgz --exclude='*.pid' --exclude='*.exit' --exclude='w-$TAG/vol/*/*' results driver.log run.out soak.dir mid-* peek w-$TAG/log w-$TAG/vol 2>/dev/null; sudo chmod 644 $ROOT/$TAG-harvest.tgz; sha256sum $ROOT/$TAG-harvest.tgz" > "$O/harvest.box.sha256" 2>>"$LOG"
put "$BOX:$ROOT/$TAG-harvest.tgz" "$O/harvest.tgz" || { say "harvest copy FAILED"; exit 1; }
(cd "$O" && sha256sum harvest.tgz > harvest.sha256)
[ "$(cut -d' ' -f1 "$O/harvest.sha256")" = "$(cut -d' ' -f1 "$O/harvest.box.sha256")" ] || { say "harvest sha256 differs from the box's"; exit 1; }
say "harvest $(cut -c1-16 "$O/harvest.sha256") $(du -h "$O/harvest.tgz" | cut -f1)"

# Judge: the run's own verdict when it ran; for a stopped run, the checkers and the verdict on the harvested history.
mkdir -p "$O/x" && tar -xzf "$O/harvest.tgz" -C "$O/x" results || exit 1
D=$(ls -1td "$O"/x/results/*/ | head -1)
if [ -s "$D/artifacts/soak-verdict.json" ]; then
  cp "$D/artifacts/checks.json" "$D/artifacts/soak-verdict.json" "$O/" 2>/dev/null; card judge='"the run'"'"'s own"'
else
  card judge='"the pipeline'"'"'s, on the harvested history (the run did not judge itself)"'
  "$PY" -I "$HERE/histcopy.py" "$D/history.jsonl" "$O/history.judged.jsonl" > "$O/copy.json"
  nice -n 10 "$PY" -I "$TREE/checkers/history_check.py" "$O/history.judged.jsonl" --json "$O/checks.json" \
    --product "$TREE/packs/v3block/product" --checkers C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG > "$O/check.out" 2>&1
  nice -n 10 "$PY" -I "$TREE/checkers/soak_verdict.py" "$O/history.judged.jsonl" --checks "$O/checks.json" \
    --product "$TREE/packs/v3block/product" --checkers C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG --window $((HOURS * 3600)) --gap-limit 300 --untyped-share 0.05 \
    --expectations "$TREE/packs/v3block/product/expectations.json" --sampler-streams "volume@32 holder:holder host master store" \
    --session-volume $SV --load-volume $LD $(grep -q -- "'--load-rate'" "$TREE/checkers/soak_verdict.py" && echo --load-rate 1) $([ "$HOURS" = 1 ] && echo --rg-short) --json "$O/soak-verdict.json" > "$O/verdict.out" 2>&1
fi
"$PY" -I "$HERE/summary.py" "$O" > /dev/null
say "summary: $(grep -m1 '^\*\*Verdict' "$O/summary.md") -> $O/summary.md"
# A stopped run whose leftovers were not all released holds the box: an error, so no next run starts on it.
if [ -n "$leftover" ]; then say "ERROR: $TAG's leftovers are still on the box ($leftover): release them before any next run"; exit 5; fi
