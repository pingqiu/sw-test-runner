#!/usr/bin/env bash
# m0-own.sh: what one M0 run owns, and the only things its teardown touches.
#
#   m0-own.sh claim WORK                      create WORK exclusively; print this run's owner token
#   m0-own.sh spawn WORK TOKEN NAME [--log PATH] [--stall S] PORTS -- CMD...
#                                             refuse if a PORT already listens; start CMD; record
#                                             "pid starttime NAME"; wait until every PORT listens
#                                             and is held by that process (or it exits: fail); its
#                                             exit status, once it exits, in WORK/log/NAME.exit
#   m0-own.sh record WORK TOKEN NAME PID      record a process started elsewhere, with its start time
#   m0-own.sh pause WORK TOKEN NAME BOUND     pause the recorded process NAME, found by its pid and
#                                             start time in WORK/owned only, through ONE detached
#                                             helper: it re-checks the start time, sends SIGSTOP,
#                                             writes its acknowledgement (the paused time) to a file
#                                             in WORK, sleeps BOUND seconds (1..600), re-checks the
#                                             start time and sends SIGCONT, whatever happens to the
#                                             caller, so no stop comes after its continue. The caller
#                                             waits for the acknowledgement (OWN_ACK_WAIT seconds,
#                                             default 5) and prints one JSON line {outcome, process,
#                                             pid, paused_ns, bound_seconds, error}: ok with it;
#                                             refused (exit 2) when nothing was stopped (the helper
#                                             cannot launch, or found the process gone); unknown
#                                             (exit 1), "pause not acknowledged", when none came
#   m0-own.sh continue WORK TOKEN NAME        continue (SIGCONT) that process now; print
#                                             {outcome, process, pid, continued_ns, error}
#   m0-own.sh teardown WORK TOKEN NQN_PREFIX  only if WORK/.owner holds TOKEN: delete the kernel
#                                             NVMe controllers whose subsystem NQN starts with this
#                                             run's own prefix; stop each recorded process only if
#                                             its start time still matches (a recycled pid is
#                                             another process); fail if anything owned remains
#
# Identity is (pid, start time from /proc/PID/stat), never a pid alone. A run
# that did not acquire WORK (no token, or a token that is not WORK's) changes
# nothing. NVME_SYSFS (default /sys/class/nvme), PROC (default /proc),
# OWN_SETSID (default setsid: the pause helper's launcher) and OWN_ACK_DELAY
# (default 0: seconds the pause waits before reading its acknowledgement)
# exist for the controls.
set -u
SYS=${NVME_SYSFS:-/sys/class/nvme}
PROC=${PROC:-/proc}

die() { echo "m0-own: $*" >&2; exit 1; }

# start_of PID: the process's start time (field 22 of stat; the command name
# in field 2 may hold spaces and parentheses, so cut after the last ')').
start_of() {
  local s
  s=$(cat "$PROC/$1/stat" 2>/dev/null) || return 1
  s=${s##*) }
  set -- $s
  echo "${20}"
}

# proc_state PID START: running (that pid runs with that start time), gone
# (no such pid, or another process now holds it), or unreadable (it exists
# but its identity cannot be read: nothing may be concluded).
proc_state() {
  # Keep the arguments: 'set --' below replaces the positional parameters.
  local pid=$1 want=$2 s
  [ -e "$PROC/$pid" ] || { echo gone; return; }
  s=$(cat "$PROC/$pid/stat" 2>/dev/null) || { echo unreadable; return; }
  s=${s##*) }
  set -- $s
  [ -n "${20:-}" ] || { echo unreadable; return; }
  [ "${20}" = "$want" ] && echo running || echo gone
}

owned() { # WORK TOKEN
  case "$2" in ''|*[!0-9a-f]*) return 1 ;; esac
  [ "${#2}" = 32 ] || return 1
  [ "$(cat "$1/.owner" 2>/dev/null)" = "$2" ]
}

listening() { # PORT -> the pids holding a listener on it, or nothing; fails if ss cannot be read
  local out
  out=$(ss -Hltnp "sport = :$1") || return 2
  printf '%s\n' "$out" | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u
  return 0
}

# ledger_proc NAME: "pid start" of the last process recorded as NAME in the
# ownership ledger, or nothing.
ledger_proc() {
  awk -v n="$2" '$3 == n { p = $1 " " $2 } END { if (p != "") print p }' "$1/owned"
}

# fail_json PROCESS MESSAGE: an unknown answer, as one JSON line, exit 1.
fail_json() {
  printf '{"outcome":"unknown","process":"%s","pid":0,"error":"%s"}\n' "$1" "$(printf '%s' "$2" | tr -d '"\\')"
  exit 1
}

# refuse_json PROCESS MESSAGE: a refused answer (nothing changed), exit 2.
refuse_json() {
  printf '{"outcome":"refused","process":"%s","pid":0,"error":"%s"}\n' "$1" "$(printf '%s' "$2" | tr -d '"\\')"
  exit 2
}

case "${1:-}" in
pause)
  w=$2 tok=$3 name=$4 bound=$5
  owned "$w" "$tok" || fail_json "$name" "not this run's WORK: nothing paused"
  case "$bound" in ''|*[!0-9]*) fail_json "$name" "bound $bound" ;; esac
  [ "$bound" -ge 1 ] && [ "$bound" -le 600 ] || fail_json "$name" "bound $bound outside 1..600"
  set -- $(ledger_proc "$w" "$name")
  pid=${1:-} st=${2:-}
  [ -n "$pid" ] || fail_json "$name" "$name is not in the ownership ledger"
  [ "$(proc_state "$pid" "$st")" = running ] || fail_json "$name" "$name (pid $pid) is not running with its recorded start time"
  # ONE detached helper stops and continues, in that order: the pause ends by
  # BOUND even if this script, or the runner, dies or stalls, and no stop can
  # come after the continue. Its acknowledgement ("paused NS", or "refused
  # WHY" when it stopped nothing) is written whole (a rename) to ack.
  launcher=${OWN_SETSID:-setsid}
  command -v "$launcher" > /dev/null 2>&1 || refuse_json "$name" "the pause helper cannot launch ($launcher): nothing stopped"
  ack="$w/.pause-$name-$$-$(date +%s%N).ack"
  "$launcher" bash -c 'pid=$1 st=$2 bound=$3 proc=$4 ack=$5
    startof() { local s; s=$(cat "$proc/$pid/stat" 2>/dev/null) || return 1; s=${s##*) }; set -- $s; echo "${20}"; }
    say() { printf "%s\n" "$1" > "$ack.tmp" && mv "$ack.tmp" "$ack"; }
    [ "$(startof)" = "$st" ] || { say "refused the process is gone or recycled"; exit 0; }
    kill -STOP "$pid" || { say "refused SIGSTOP of pid $pid failed"; exit 0; }
    say "paused $(date +%s%N)"
    sleep "$bound"
    [ "$(startof)" = "$st" ] && kill -CONT "$pid"' _ "$pid" "$st" "$bound" "$PROC" "$ack" > /dev/null 2>&1 < /dev/null &
  sleep "${OWN_ACK_DELAY:-0}"
  i=0
  while [ ! -e "$ack" ] && [ "$i" -lt $(( ${OWN_ACK_WAIT:-5} * 10 )) ]; do
    sleep 0.1
    i=$((i + 1))
  done
  [ -e "$ack" ] || fail_json "$name" "pause not acknowledged within ${OWN_ACK_WAIT:-5} s: the helper may still stop pid $pid, and it continues it by $bound s"
  read -r what rest < "$ack"
  case "$what" in
  paused) printf '{"outcome":"ok","process":"%s","pid":%s,"paused_ns":%s,"bound_seconds":%s,"error":""}\n' "$name" "$pid" "$rest" "$bound" ;;
  refused) refuse_json "$name" "$rest: nothing stopped" ;;
  *) fail_json "$name" "pause acknowledgement unreadable: $what $rest" ;;
  esac ;;
continue)
  w=$2 tok=$3 name=$4
  owned "$w" "$tok" || fail_json "$name" "not this run's WORK: nothing continued"
  set -- $(ledger_proc "$w" "$name")
  pid=${1:-} st=${2:-}
  [ -n "$pid" ] || fail_json "$name" "$name is not in the ownership ledger"
  [ "$(proc_state "$pid" "$st")" = running ] || fail_json "$name" "$name (pid $pid) is not running with its recorded start time"
  kill -CONT "$pid" || fail_json "$name" "SIGCONT of pid $pid failed"
  printf '{"outcome":"ok","process":"%s","pid":%s,"continued_ns":%s,"error":""}\n' "$name" "$pid" "$(date +%s%N)" ;;
claim)
  w=$2
  case "$w" in /*) ;; *) die "WORK must be absolute" ;; esac
  mkdir "$w" 2>/dev/null || die "$w exists: this run acquires nothing"
  tok=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
  printf '%s\n' "$tok" > "$w/.owner"
  : > "$w/owned"
  echo "$tok" ;;
spawn)
  w=$2 tok=$3 name=$4; shift 4
  owned "$w" "$tok" || die "not this run's WORK: nothing started"
  log="$w/log/$name.log"
  if [ "${1:-}" = --log ]; then log=$2; shift 2; fi
  stall=""
  if [ "${1:-}" = --stall ]; then stall=$2; shift 2; fi
  case "$stall" in ''|*[!0-9]*) [ -z "$stall" ] || die "--stall $stall: whole seconds" ;; esac
  ports=()
  while [ $# -gt 0 ] && [ "$1" != -- ]; do ports+=("$1"); shift; done
  [ "${1:-}" = -- ] || die "spawn needs -- before the command"; shift
  for p in "${ports[@]}"; do
    held=$(listening "$p") || die "cannot read the listeners of port $p: $name not started"
    [ -z "$held" ] || die "port $p already listens (pids $(echo $held)): $name not started"
  done
  # One exchange per launch, so a name started again never reads an earlier
  # launch's files. The waiter records the process in the ledger itself, at
  # once, and only then publishes its pid to WORK/log/NAME.NONCE.pid: the
  # teardown owns every child whose pid was published, and one whose
  # exchange fails after the record. If the identity cannot be read or the
  # ledger append fails, the waiter kills and reaps its own child (it is its
  # parent: the pid cannot be reused before the wait) and leaves
  # NAME.NONCE.pid.fail instead: the spawn fails, nothing is left running.
  # The exit status "<wait status> <unix ns>" goes to WORK/log/NAME.PID.exit
  # (each file written whole, by a rename). Test controls:
  # OWN_TEST_PUBLISH_DELAY (seconds) delays the publication;
  # OWN_TEST_FAIL=identity|append fails that step.
  nonce=$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')
  pidf="$w/log/$name.$nonce.pid"
  (
    setsid "$@" > "$log" 2>&1 < /dev/null &
    c=$!
    if [ "${OWN_TEST_FAIL:-}" != identity ] && cs=$(start_of "$c") && [ "${OWN_TEST_FAIL:-}" != append ] && echo "$c $cs $name" >> "$w/owned"; then
      [ -n "${OWN_TEST_PUBLISH_DELAY:-}" ] && sleep "$OWN_TEST_PUBLISH_DELAY"
      echo "$c ${OWN_TEST_PUBLISH_START:-$cs}" > "$pidf.tmp" && mv "$pidf.tmp" "$pidf"
    else
      kill -KILL "$c" 2>/dev/null
      wait "$c" 2>/dev/null
      echo "not owned: its identity could not be read or the ledger append failed; killed and reaped" > "$pidf.fail.tmp" && mv "$pidf.fail.tmp" "$pidf.fail"
      exit 0
    fi
    wait "$c"
    s=$?
    exitf="$w/log/$name.$c.exit"
    echo "$s $(date +%s%N)" > "$exitf.tmp" && mv "$exitf.tmp" "$exitf"
  ) > /dev/null 2>&1 < /dev/null &
  for i in $(seq 1 200); do [ -s "$pidf" ] || [ -s "$pidf.fail" ] && break; sleep 0.05; done
  [ -s "$pidf.fail" ] && die "$name not started: $(cat "$pidf.fail") (see $w/log/$name.log)"
  pub=$(cat "$pidf" 2>/dev/null) || die "$name: no pid published in $pidf (a child recorded in the ledger is the teardown's; see $w/log/$name.log)"
  # The launch's identity is the one the waiter recorded (pid and start
  # time, the ledger's tuple), never a fresh read: a pid that exited and was
  # reused before this point is another process, refused here.
  pid=${pub%% *} st=${pub#* }
  case "$pid:$st" in *[!0-9:]*|:*|*:) die "$name: the published identity $pub is malformed" ;; esac
  [ "$(start_of "$pid" 2>/dev/null)" = "$st" ] || die "$name (pid $pid, start $st) is not running as launched: it exited or its pid is another process now (see $w/log/$name.log)"
  # The stall watch (--stall S, a blockmaster's start): once its own log
  # (only this pid writes it) holds "durable authority reload" (the store
  # loaded: core/host/bootstrap/bootstrap.go:134) and still no "listen="
  # line (core/host/master/host.go:387, both at product 77bc0fd2) S seconds
  # after that was first seen, write the stall's
  # facts to WORK/log/NAME.PID.stall (whole, by a rename): the pid and start
  # time, its state, wchan and kernel stack, the milliseconds since the
  # reload line was first seen, and whether SIGQUIT went: sent only while
  # the pid still has the recorded start time (nothing on a changed or
  # unreadable identity), so a Go process writes every goroutine's stack
  # into its log. The recorded launch identity (st, the waiter's tuple) is
  # checked before /proc is read and again right before the signal. A
  # stopped process (state T) is the harness's doing, named so. Once per
  # launch. Test controls: OWN_TEST_STALL_IDENTITY replaces the start time
  # read at the stall; OWN_TEST_PUBLISH_START replaces the start time the
  # waiter publishes (a recorded identity the running pid does not have);
  # OWN_TEST_STALL_WRITE_FAIL makes the stall's recording fail;
  # OWN_TEST_STALL_FINAL_FAIL skips the update after the signal.
  reload_at="" stalled=""
  for i in $(seq 1 240); do
    [ "$(start_of "$pid" 2>/dev/null)" = "$st" ] || die "$name (pid $pid) exited before it listened (see $w/log/$name.log)"
    all=1
    for p in "${ports[@]}"; do held=$(listening "$p") && printf '%s\n' "$held" | grep -qx "$pid" || all=0; done
    [ $all = 1 ] && { echo "$pid"; exit 0; }
    if [ -n "$stall" ] && [ -z "$stalled" ] && grep -qF 'durable authority reload' "$log" 2>/dev/null && ! grep -qF 'listen=' "$log" 2>/dev/null; then
      [ -n "$reload_at" ] || reload_at=$(date +%s%N)
      since=$(( ($(date +%s%N) - reload_at) / 1000000 ))
      if [ "$since" -ge $(( stall * 1000 )) ]; then
        stalled=1
        sf="$w/log/$name.$pid.stall"
        [ -n "${OWN_TEST_STALL_WRITE_FAIL:-}" ] && sf="$w/no-such-dir/$name.$pid.stall"
        stat=$(cat "$PROC/$pid/stat" 2>/dev/null) || stat=""
        sstate="" sstart=""
        if [ -n "$stat" ]; then rest=${stat##*) }; sstate=$(echo "$rest" | awk '{print $1}'); sstart=$(echo "$rest" | awk '{print $20}'); fi
        [ -n "${OWN_TEST_STALL_IDENTITY:-}" ] && sstart=$OWN_TEST_STALL_IDENTITY
        wchan="not read: the identity changed or is unreadable" kstack=$wchan
        if [ -n "$sstart" ] && [ "$sstart" = "$st" ]; then
          wchan=$(cat "$PROC/$pid/wchan" 2>/dev/null) || wchan=unreadable
          kstack=$(cat "$PROC/$pid/stack" 2>/dev/null | tr '\n' '|')
          [ -n "$kstack" ] || kstack=unreadable
        fi
        harness=""
        [ "$sstate" = T ] && harness="stopped (state T)"
        # This run's kill-start catches (their ledger WORK/log/catch-stops):
        # the ones alive at the stall (catch pid@start -> target pid@start)
        # and the ones that recorded a STOP of this pid at its start.
        catches_alive="" catch_stop="" cf="$w/log/catch-stops"
        # The ledger's absence only from a listing of WORK/log that lacks it;
        # a directory that cannot be listed, or a ledger that cannot be read,
        # is unreadable (which proves nothing), never absent.
        if ! dl=$(ls -1A "$w/log" 2>/dev/null); then
          catches_alive=unreadable catch_stop=unreadable
        elif ! printf '%s\n' "$dl" | grep -qxF catch-stops; then
          :
        elif [ ! -r "$cf" ]; then
          catches_alive=unreadable catch_stop=unreadable
        else
          # Read whole first: a failed read is unreadable, never partial
          # evidence. A STOP counts only by its receipt ("stopped"), never
          # by the intent written before the signal ("stop").
          if ledger=$(cat "$cf" 2>/dev/null); then
            while read -r kind c t _; do
              case "$kind" in
                begin) cp=${c#catch=}; cpid=${cp%@*}; cst=${cp#*@}
                       [ "$(start_of "$cpid" 2>/dev/null)" = "$cst" ] && catches_alive="$catches_alive $cp->${t#target=}" ;;
                stopped) [ "${t#target=}" = "$pid@$st" ] && catch_stop="$catch_stop ${c#catch=}" ;;
              esac
            done <<< "$ledger"
          else
            catches_alive=unreadable catch_stop=unreadable
          fi
        fi
        # The stall is recorded BEFORE any signal: written, renamed into
        # place and read back with sigquit=pending; a failed write, rename or
        # read-back sends nothing and ends the spawn, "stall not recorded".
        stall_facts() {
          echo "pid=$pid"; echo "start=$st"; echo "state=$sstate"; echo "wchan=$wchan"; echo "stack=$kstack"
          echo "since_reload_ms=$since"; echo "bound_s=$stall"; echo "sigquit=$1"; echo "harness=$harness"; echo "log=$log"
          echo "catches_alive=${catches_alive# }"; echo "catch_stop=${catch_stop# }"
        }
        if ! { stall_facts pending > "$sf.tmp" && mv "$sf.tmp" "$sf" && grep -qx "pid=$pid" "$sf" && grep -qx "sigquit=pending" "$sf"; } 2>/dev/null; then
          die "$name (pid $pid): stall not recorded ($sf): no SIGQUIT sent (see $log)"
        fi
        q="not sent: the identity changed or is unreadable"
        # The recorded launch tuple, right before the signal.
        now_start=$(start_of "$pid" 2>/dev/null) || now_start=""
        [ -n "${OWN_TEST_STALL_IDENTITY:-}" ] && now_start=$OWN_TEST_STALL_IDENTITY
        if [ -n "$sstart" ] && [ "$sstart" = "$st" ] && [ "$now_start" = "$st" ]; then
          if kill -QUIT "$pid" 2>/dev/null; then q=sent; else q=failed; fi
        fi
        # The signal's result replaces pending; if that update fails the
        # file still says pending (the signal may have gone), never absent.
        if [ -z "${OWN_TEST_STALL_FINAL_FAIL:-}" ]; then
          { stall_facts "$q" > "$sf.tmp" && mv "$sf.tmp" "$sf"; } 2>/dev/null
        fi
      fi
    fi
    sleep 0.5
  done
  die "$name (pid $pid) did not hold ports ${ports[*]} within 120 s" ;;
record)
  w=$2 tok=$3 name=$4 pid=$5
  owned "$w" "$tok" || die "not this run's WORK: nothing recorded"
  case "$pid" in ''|*[!0-9]*) die "pid $pid" ;; esac
  st=$(start_of "$pid") || die "$name (pid $pid) is not running"
  echo "$pid $st $name" >> "$w/owned" ;;
teardown)
  w=$2 tok=$3 prefix=$4
  if ! owned "$w" "$tok"; then echo "m0-own: this run acquired no WORK ($w): nothing touched"; exit 0; fi
  case "$prefix" in nqn.*-) ;; *) die "NQN prefix $prefix is not run-scoped" ;; esac
  rc=0
  for d in "$SYS"/nvme*; do
    [ -e "$d" ] || continue
    q=$(cat "$d/subsysnqn" 2>/dev/null) || { echo "m0-own: unreadable $d/subsysnqn" >&2; rc=1; continue; }
    case "$q" in "$prefix"*) echo 1 > "$d/delete_controller" || { echo "m0-own: delete of $d failed" >&2; rc=1; } ;; esac
  done
  # Newest first: the run's own processes before the store they depend on.
  # The list is read once; an unreadable list certifies nothing.
  list=$(tac "$w/owned") || { echo "m0-own: cannot read $w/owned: cleanup not certified" >&2; exit 1; }
  while read -r pid st name; do
    [ -n "$pid" ] || continue
    case "$(proc_state "$pid" "$st")" in
      gone) echo "m0-own: $name (pid $pid) already gone or recycled: untouched"; continue ;;
      unreadable) echo "m0-own: identity of $name (pid $pid) unreadable: not certified" >&2; rc=1; continue ;;
    esac
    kill "$pid" 2>/dev/null
    for i in $(seq 1 60); do [ "$(proc_state "$pid" "$st")" = running ] || break; sleep 0.5; done
    [ "$(proc_state "$pid" "$st")" = running ] && kill -9 "$pid" 2>/dev/null && sleep 1
    case "$(proc_state "$pid" "$st")" in
      gone) echo "m0-own: stopped $name (pid $pid)" ;;
      running) echo "m0-own: $name (pid $pid) still running" >&2; rc=1 ;;
      *) echo "m0-own: $name (pid $pid): its state after the stop is unreadable: not certified" >&2; rc=1 ;;
    esac
  done <<< "$list"
  # The kernel removes a deleted controller asynchronously: wait (bounded)
  # until none of this run's prefix is left before calling one a leftover.
  left=""
  for i in $(seq 1 40); do
    left=""
    for d in "$SYS"/nvme*; do
      [ -e "$d" ] || continue
      case "$(cat "$d/subsysnqn" 2>/dev/null)" in "$prefix"*) left="$left $d" ;; esac
    done
    [ -z "$left" ] && break
    sleep 0.25
  done
  [ -z "$left" ] || { echo "m0-own: controllers of this run remain after 10 s:$left" >&2; rc=1; }
  exit $rc ;;
*) die "usage: claim | spawn | record | pause | continue | teardown" ;;
esac
