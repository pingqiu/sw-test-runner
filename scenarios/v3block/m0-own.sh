#!/usr/bin/env bash
# m0-own.sh: what one M0 run owns, and the only things its teardown touches.
#
#   m0-own.sh claim WORK [SLOTS [EXCLUSIVE]]  create WORK exclusively; print this run's owner token.
#                                             With SLOTS (the run plan's slots, space separated):
#                                             also claim each slot exclusively, and the host shared
#                                             (EXCLUSIVE "true": the host exclusively, refused while
#                                             any other run holds a claim, and refusing other runs
#                                             while it runs), through ONE detached holder that keeps
#                                             the locks (flock, in OWN_LOCK_DIR) for the run's life;
#                                             the holder is recorded in the ledger, so the teardown
#                                             releases the claim last. A held claim is refused,
#                                             naming its holder; WORK is then not acquired
#   m0-own.sh preflight WORK TOKEN NQN_PREFIX NETNS -- LISTENER...
#                                             before any daemon starts, refuse (exit 2, each reason
#                                             named) when: a LISTENER (NAMESPACE/ADDRESS/PORT, "-" the
#                                             root namespace) cannot be bound; a port lies inside the
#                                             kernel's ip_local_port_range; a controller already
#                                             carries this run's NQN prefix; the run's network
#                                             namespace NETNS already exists. Prints the machine's
#                                             totals (controllers, namespaces) as information, unjudged
#   m0-own.sh netns-up WORK TOKEN NETNS ROOT_ADDR NS_ADDR VETH_ROOT VETH_NS
#                                             build T8's host 0 (DAG F4): network namespace NETNS
#                                             with a veth pair, VETH_ROOT ROOT_ADDR/24 in the root
#                                             namespace, VETH_NS NS_ADDR/24 and lo up inside it.
#                                             Refused (exit 2, nothing built) when NETNS or
#                                             VETH_ROOT exists, or any address or route of the
#                                             /24 is in use in the root namespace. Each create
#                                             refuses an existing name itself (after the checks
#                                             too), and an object is recorded in WORK/netns only
#                                             AFTER this run created it, with its identity (the
#                                             namespace's nsfs inode, the link's ifindex): the
#                                             teardown deletes only a recorded object that still
#                                             has that identity, never one that was there before
#                                             or replaced it. The root namespace's nft ruleset is
#                                             never touched (a cut's table lives inside NETNS)
#   m0-own.sh cut WORK TOKEN NETNS TABLE ROOT_ADDR FAILSAFE MAX_CUT BARRIER PROBE_PORT SERVER_PORTS HOST_PORTS
#                                             T8's network cut of host 0 (a namespace of WORK/netns):
#                                             nft table inet TABLE INSIDE NETNS drops TCP BY PORT, on
#                                             any address, both directions: to and from SERVER_PORTS
#                                             (comma separated: the root's servers host 0 dials, the
#                                             relay to blockmaster and weed) and to and from HOST_PORTS
#                                             (host 0's data and ctrl, which the master dials); nothing
#                                             else (never host 0's NVMe or status port, so the guest's
#                                             I/O goes on); never port 22. ROOT_ADDR is the probe's. The
#                                             FAIL-SAFE first: ONE detached process, recorded in the
#                                             ledger, that deletes the table FAILSAFE seconds later
#                                             whatever happens to the run; FAILSAFE must exceed MAX_CUT
#                                             (the longest cut the schedule draws) + BARRIER (the
#                                             re-grant bound). Proven by the table listed AND a probe
#                                             from the namespace to ROOT_ADDR:PROBE_PORT answering
#                                             timeout; PROBE_PORT may be a comma separated list (one
#                                             relay per group of host 0's holders): each port probed,
#                                             every one answering timeout, the probe field then
#                                             PORT:answer for each. One JSON line {outcome, table, at_ns,
#                                             failsafe_pid, failsafe_seconds, probe, error}: ok (exit
#                                             0); refused (exit 2) when nothing was added (the table
#                                             already exists, or the fail-safe could not be armed);
#                                             unknown (exit 1) otherwise
#   m0-own.sh uncut WORK TOKEN NETNS TABLE ROOT_ADDR PROBE_PORT
#                                             delete that table; proven by the table absent AND the
#                                             probe answering (open or refused, not timeout; each port
#                                             of a PROBE_PORT list, as cut's). Only a
#                                             PROVEN uncut stops the fail-safe (by its recorded
#                                             identity); an unproven one leaves it armed, so the
#                                             table still goes at its bound. JSON as cut's: ok (exit
#                                             0), unknown (exit 1); refused (exit 2) when no table of
#                                             this run was there
#   m0-own.sh spawn WORK TOKEN NAME [--log PATH] [--stall S] [--unit FILE] PORTS -- CMD...
#                                             refuse if a PORT already listens; start CMD; record
#                                             "pid starttime NAME"; wait until every PORT listens
#                                             and is held by that process (or it exits: fail); its
#                                             exit status, once it exits, in WORK/log/NAME.exit. When
#                                             its log says the address was in use, the listener of
#                                             each port (declared, or named in the log) is looked
#                                             up: held by a process of this run's ledger, a fault
#                                             of the run named (exit 1); held by a process outside
#                                             the run, or no longer held: exit 3,
#                                             "unknown_environment", never a product failure.
#                                             --unit FILE: CMD runs as a transient systemd unit
#                                             with FILE's restart and stop properties (spawn);
#                                             unit-exec and unit-exit are its start and stop
#                                             hooks, for the unit only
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
#                                             (exit 1), "pause not acknowledged", when none came.
#                                             The pause leaves WORK/.pause-NAME.last (pid, start
#                                             time, acknowledgement file) BEFORE the helper starts;
#                                             the helper's continue leaves ACK.cont: "continued NS
#                                             alive" when it read the process running with its
#                                             start time AFTER its SIGCONT returned (NS, taken
#                                             between the two), "continued NS unseen" when not,
#                                             "gone" when it found the process gone at the bound
#   m0-own.sh continue WORK TOKEN NAME        continue (SIGCONT) the process the last pause
#                                             stopped (WORK/.pause-NAME.last; the ledger's latest
#                                             NAME with no pause record) now; print {outcome,
#                                             process, pid, continued_ns, exited, exit_status,
#                                             exit_ns, reason, error}. Running: SIGCONT, ok,
#                                             exited false. Gone: ok with exited true ONLY when
#                                             (1) the pause record's pid and start time are ONE
#                                             line of NAME in the ledger and the exit record
#                                             WORK/log/NAME.PID.exit (the spawn waiter's or the
#                                             unit's exit hook's: STATUS NS) exists; (2) the
#                                             helper's ACK.cont says "continued C alive": the
#                                             process ran after the continue, so its exit lies
#                                             in (C, exit NS], wholly after the continue's
#                                             completion (continued_ns C); (3) the status is
#                                             recorded as read, never judged. Anything else is
#                                             unknown, named: no pause record, no exit record,
#                                             no continue by the helper (killed while stopped),
#                                             not seen running after it (a window holding the
#                                             continue), an exit record before C, another pid
#   m0-own.sh teardown WORK TOKEN NQN_PREFIX  only if WORK/.owner holds TOKEN: delete the kernel
#                                             NVMe controllers whose subsystem NQN starts with this
#                                             run's own prefix; stop the units of WORK/units
#                                             (spawn --unit); stop each recorded process only if
#                                             its start time still matches (a recycled pid is
#                                             another process); fail if anything owned remains;
#                                             then remove the namespaces of WORK/netns (only if no
#                                             process runs in one), certified gone with their veth
#                                             and the /24's routes
#
# Identity is (pid, start time from /proc/PID/stat), never a pid alone. A run
# that did not acquire WORK (no token, or a token that is not WORK's) changes
# nothing. NVME_SYSFS (default /sys/class/nvme), PROC (default /proc),
# OWN_SETSID (default setsid: the pause helper's launcher) and OWN_ACK_DELAY
# (default 0: seconds the pause waits before reading its acknowledgement)
# exist for the controls; so do OWN_LOCK_DIR (default /run/lock/sw-test-runner:
# the claims), OWN_NETNS_DIR (default /var/run/netns), OWN_ACK_WAIT and
# OWN_CLAIM_LEDGER (default WORK/owned: where the claim records its holder).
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

# daemon_leaf: moves THIS shell ($BASHPID: call it directly, never in a
# command substitution) into the run's daemon leaf, so what it starts next
# is born there and outlives the step that started it (a cgroup run ends
# each step's tool leaf with the step; the runner holds the daemon leaf and
# ends it after the teardown). The leaf is SWT_DAEMON_CGROUP, set by the
# runner's cgroup start check; without it (a run with no cgroup phase)
# nothing moves. Fails, saying why on stdout, when the move is not proven
# by /proc/self/cgroup.
daemon_leaf() {
  local cg=${SWT_DAEMON_CGROUP:-}
  [ -n "$cg" ] || return 0
  case "$cg" in /sys/fs/cgroup/*) ;; *) echo "the daemon leaf $cg is not below /sys/fs/cgroup"; return 1 ;; esac
  [ -z "${OWN_TEST_LEAF_DELAY:-}" ] || sleep "$OWN_TEST_LEAF_DELAY"
  echo "$BASHPID" 2> /dev/null > "$cg/cgroup.procs" || { echo "this shell cannot be moved into the daemon leaf $cg"; return 1; }
  [ "$(sed -n 's/^0:://p' "/proc/$BASHPID/cgroup" 2> /dev/null)" = "${cg#/sys/fs/cgroup}" ] || { echo "this shell is not in the daemon leaf $cg after its move"; return 1; }
}

listening() { # PORT -> the pids holding a listener on it, or nothing; fails if ss cannot be read
  local out
  out=$(ss -Hltnp "sport = :$1") || return 2
  printf '%s\n' "$out" | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u
  return 0
}

# lost_bind WORK NAME PID PORT...: NAME exited with "address already in use".
# Who listens on each port (the declared ones and those its log names) is
# compared with the run's own processes (the ledger, by pid and start
# time). A listener of the run's own: the run collided with itself, a fault
# of the runner or the product, named (exit 1). A listener outside the run,
# or none any more: the environment took the port (exit 3); a ledger pid
# alive with another start time is recycled, another process: outside.
# Attribution fails closed: listeners, the ledger, or the identity of a
# ledger pid matching a listener that cannot be read give exit 1,
# "attribution unavailable", never the environment.
# OWN_BIND_LEDGER (default WORK/owned) and OWN_BIND_PROC (default PROC) exist
# for the controls.
lost_bind() {
  local w=$1 name=$2 pid=$3 p q h own_pid own_st own_name outside="" gone="" ledger="" state
  local PROC=${OWN_BIND_PROC:-$PROC} lf=${OWN_BIND_LEDGER:-$1/owned} lg=${log:-$1/log/$2.log}   # the daemon log (spawn --log)
  local na="attribution unavailable: $name (pid $pid) lost a bind (see $lg), and"
  shift 3
  local ports=("$@")
  for q in $(grep -io ':[0-9]*: bind: address already in use' "$lg" | cut -d: -f2); do ports+=("$q"); done
  for p in $(printf '%s\n' "${ports[@]}" | sort -un); do
    h=$(listening "$p") || die "$na the listeners of port $p cannot be read: not filed as the environment"
    [ -n "$h" ] || { gone="$gone $p"; continue; }
    [ -n "$ledger" ] || ledger=$(cat "$lf" 2> /dev/null) || die "$na the run's ledger $lf cannot be read: not filed as the environment"
    for q in $h; do
      local recycled=""
      while read -r own_pid own_st own_name; do
        [ "$own_pid" = "$q" ] || continue
        state=$(proc_state "$own_pid" "$own_st")
        case "$state" in
          running) die "$name (pid $pid) could not bind port $p: it is held by this run's own $own_name (pid $q): the run collided with itself, a runner or product fault, not the environment (see $lg)" ;;
          unreadable) die "$na the identity of pid $q (this run's $own_name in the ledger), which listens on port $p, cannot be read: not filed as the environment" ;;
          *) recycled=", a recycled pid of this run's $own_name" ;;
        esac
      done <<< "$ledger"
      outside="$outside $p (pid $q$recycled)"
    done
  done
  echo "m0-own: unknown_environment: $name (pid $pid) could not bind its port after the preflight passed: held outside the run:${outside:- none}; no longer held:${gone:- none} (see $lg); not a product failure" >&2
  exit 3
}

# probe NETNS ADDR PORT: a TCP connect from inside NETNS: open, refused (the
# kernel's affirmative answer), timeout (3 s, nothing answered: a drop) or
# other:RC.
probe() {
  local out rc
  out=$(ip netns exec "$1" timeout 3 bash -c "exec 3<>/dev/tcp/$2/$3" 2>&1); rc=$?
  if [ $rc = 0 ]; then echo open
  elif printf '%s' "$out" | grep -q 'Connection refused'; then echo refused
  elif [ $rc = 124 ]; then echo timeout
  else echo "other:$rc"; fi
}

# probe_ports NETNS ADDR PORTS: probe's answer for one port; for a comma
# separated list, PORT:answer for each port, comma separated (each relay's
# cut proven by its own probe).
probe_ports() {
  case "$3" in *,*) ;; *) probe "$1" "$2" "$3"; return ;; esac
  local p out=""
  for p in $(printf '%s' "$3" | tr ',' ' '); do out="$out${out:+,}$p:$(probe "$1" "$2" "$p")"; done
  echo "$out"
}

# all_answered ANSWERS WANT...: every answer of probe_ports' ANSWERS (the
# bare one, or each PORT:answer) is one of WANT.
all_answered() {
  local s=$1 a; shift
  [ -n "$s" ] || return 1
  for a in $(printf '%s' "$s" | tr ',' ' '); do
    case "$s" in *,*) a=${a#*:} ;; esac
    case " $* " in *" $a "*) ;; *) return 1 ;; esac
  done
}

# cut_json OUTCOME ERROR: the cut's or uncut's one JSON line.
cut_json() {
  printf '{"outcome":"%s","table":"%s","at_ns":%s,"failsafe_pid":%s,"failsafe_seconds":%s,"probe":"%s","error":"%s"}\n' \
    "$1" "$table" "$(date +%s%N)" "${fpid:-0}" "${fsec:-0}" "${pstate:-}" "$(printf '%s' "$2" | tr -d '"\\')"
}

# table_state NETNS TABLE: yes or no from a listing of the namespace's inet
# tables that SUCCEEDED (TABLE is in it or not); unreadable when the listing
# itself fails (the namespace, ip or nft missing, or any other error): an
# error text is never taken for the table's absence. OWN_NFT (a control)
# replaces the nft command of this read.
table_state() {
  local out
  out=$(ip netns exec "$1" "${OWN_NFT:-nft}" list tables inet 2> /dev/null) || { echo unreadable; return 0; }
  printf '%s\n' "$out" | grep -qxF -- "table inet $2" && echo yes || echo no
}

# armed_failsafes WORK: the pids of the run's cut fail-safes (ledger name
# cut-failsafe) that still run with their recorded start time.
armed_failsafes() {
  local pid st name
  while read -r pid st name; do
    [ "$name" = cut-failsafe ] && [ "$(proc_state "$pid" "$st")" = running ] && echo "$pid"
  done < "$1/owned"
  return 0
}

# in_listing DIR NAME: exit 0 when a listing of directory DIR succeeds and
# holds NAME, 1 when it succeeds without it, 2 when DIR cannot be listed.
in_listing() {
  local names
  [ -d "$1" ] || return 2
  names=$(ls -A "$1" 2> /dev/null) || return 2
  printf '%s\n' "$names" | grep -qxF -- "$2"
}

# ns_id NETNS: the identity of network namespace NETNS (the device and
# inode of the namespace its name is bound to); "absent" only when a
# listing that succeeded shows no such name (the namespace directory, or,
# when that directory does not exist, its parent's); "unreadable" otherwise.
ns_id() {
  local d=${OWN_NETNS_DIR:-/var/run/netns}
  if [ -e "$d/$1" ]; then stat -L -c '%d:%i' "$d/$1" 2> /dev/null || echo unreadable; return 0; fi
  if [ -d "$d" ]; then in_listing "$d" "$1"; else in_listing "$(dirname "$d")" "$(basename "$d")"; fi
  case $? in 1) echo absent ;; *) echo unreadable ;; esac
}

# link_id LINK: the ifindex of LINK in the root namespace; "absent" only
# when a listing of /sys/class/net that succeeded shows no such link;
# "unreadable" otherwise.
link_id() {
  if [ -e "/sys/class/net/$1" ]; then cat "/sys/class/net/$1/ifindex" 2> /dev/null || echo unreadable; return 0; fi
  in_listing /sys/class/net "$1"
  case $? in 1) echo absent ;; *) echo unreadable ;; esac
}

# ns_recorded WORK NETNS: the identity recorded for NETNS (its "netns"
# record in WORK/netns), or nothing.
ns_recorded() {
  awk -v n="$2" '$1 == "netns" && $2 == n { print $3 }' "$1/netns" 2> /dev/null | tail -1
}

# our_netns WORK NETNS: NETNS is one this run created (a "netns" record of
# WORK/netns) and its name still has the identity recorded.
our_netns() {
  local id
  [ -s "$1/netns" ] || return 1
  id=$(awk -v n="$2" '$1 == "netns" && $2 == n { print $3 }' "$1/netns" | tail -1)
  [ -n "$id" ] && [ "$(ns_id "$2")" = "$id" ]
}

# route_of NET: exit 0 when a route of NET.0/24 (NET: three octets) exists
# in the root namespace, 1 when none does, 2 when the routes cannot be read.
route_of() {
  local out
  out=$(ip route) || return 2
  printf '%s\n' "$out" | awk -v n="$1." 'index($1, n) == 1 { f = 1 } END { exit !f }'
}

# ledger_proc NAME: "pid start" of the last process recorded as NAME in the
# ownership ledger, or nothing.
ledger_proc() {
  awk -v n="$2" '$3 == n { p = $1 " " $2 } END { if (p != "") print p }' "$1/owned"
}

# unit_props FILE: the restart and stop properties of a product unit file
# (either section), one KEY=VALUE per line in the file's order, so a
# repeated key means what it means to systemd; fails when FILE cannot be
# read or sets no Restart or RestartSec.
UNIT_KEYS="Restart RestartSec RestartPreventExitStatus StartLimitIntervalSec StartLimitBurst KillSignal TimeoutStopSec"
unit_props() {
  local out
  out=$(awk -v keys="$UNIT_KEYS" 'BEGIN { n = split(keys, k, " "); for (i = 1; i <= n; i++) want[k[i]] = 1 }
    /^[ \t]*[#;]/ { next }
    { l = $0; sub(/^[ \t]+/, "", l); sub(/[ \t]+$/, "", l); i = index(l, "="); if (i == 0) next
      key = substr(l, 1, i - 1); sub(/[ \t]+$/, "", key); val = substr(l, i + 1); sub(/^[ \t]+/, "", val)
      if (key in want) print key "=" val }' "$1") || return 1
  printf '%s\n' "$out" | grep -q '^Restart=' && printf '%s\n' "$out" | grep -q '^RestartSec=' || return 1
  printf '%s\n' "$out"
}

# unit_name TOKEN NAME: the transient unit of NAME in the run of TOKEN.
unit_name() {
  echo "swt-${1:0:12}-$2.service"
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
  # The pause record, for the continue: which incarnation this pause stops
  # and where its helper writes. Written before anything is stopped.
  printf '%s %s %s\n' "$pid" "$st" "$ack" > "$w/.pause-$name.last.tmp" && mv "$w/.pause-$name.last.tmp" "$w/.pause-$name.last" ||
    refuse_json "$name" "the pause record cannot be written: nothing stopped"
  # The helper's continue record (ACK.cont): its time C is taken after
  # SIGCONT returned and before the process is read running (bash's own
  # clock and a builtin read: no fork in between), so "alive" proves the
  # process ran after C.
  # Stopped or traced (T, t), a zombie or dead (Z, X) is not running: "unseen".
  # The helper outlives this call: in a cgroup run it is born in the
  # daemon leaf (this subshell moves there first; a refused move answers
  # "refused WHY" and stops nothing), and it is recorded in the ledger as
  # pause-helper, so the teardown ends it after the processes it pauses.
  ( daemon_leaf > "$ack.why" || { why=$(cat "$ack.why"); rm -f "$ack.why"; printf 'refused %s
' "$why" > "$ack.tmp" && mv "$ack.tmp" "$ack"; exit 0; }
  rm -f "$ack.why"
  exec "$launcher" bash -c 'pid=$1 st=$2 bound=$3 proc=$4 ack=$5
    startof() { local s; s=$(cat "$proc/$pid/stat" 2>/dev/null) || return 1; s=${s##*) }; set -- $s; echo "${20}"; }
    alive() { local s; read -r s < "$proc/$pid/stat" 2> /dev/null || return 1; s=${s##*) }; set -- $s; [ "${20:-}" = "$st" ] && case "$1" in Z|X|T|t) false ;; *) true ;; esac; }
    say() { printf "%s\n" "$1" > "$ack.tmp" && mv "$ack.tmp" "$ack"; }
    cont() { printf "%s\n" "$1" > "$ack.cont.tmp" && mv "$ack.cont.tmp" "$ack.cont"; }
    [ "$(startof)" = "$st" ] || { say "refused the process is gone or recycled"; exit 0; }
    kill -STOP "$pid" || { say "refused SIGSTOP of pid $pid failed"; exit 0; }
    say "paused $(date +%s%N)"
    sleep "$bound"
    if [ "$(startof)" = "$st" ] && kill -CONT "$pid"; then
      if [ -n "${EPOCHREALTIME:-}" ]; then c=${EPOCHREALTIME/[.,]/}000; else c=$(date +%s%N); fi
      if alive; then cont "continued $c alive"; else cont "continued $c unseen"; fi
    else
      cont "gone"
    fi' _ "$pid" "$st" "$bound" "$PROC" "$ack" ) > /dev/null 2>&1 < /dev/null &
  hp=$!
  hst=$(start_of "$hp") && echo "$hp $hst pause-helper" >> "$w/owned"
  sleep "${OWN_ACK_DELAY:-0}"
  i=0
  while [ ! -e "$ack" ] && [ "$i" -lt $(( ${OWN_ACK_WAIT:-5} * 10 )) ]; do
    sleep 0.1
    i=$((i + 1))
  done
  [ -e "$ack" ] || fail_json "$name" "pause not acknowledged within ${OWN_ACK_WAIT:-5} s: the helper may still stop pid $pid, and it continues it by $bound s"
  read -r what rest < "$ack"
  case "$what" in
  paused) printf '{"outcome":"ok","process":"%s","pid":%s,"pid_start":%s,"paused_ns":%s,"bound_seconds":%s,"error":""}\n' "$name" "$pid" "$st" "$rest" "$bound" ;;
  refused) refuse_json "$name" "$rest: nothing stopped" ;;
  *) fail_json "$name" "pause acknowledgement unreadable: $what $rest" ;;
  esac ;;
continue)
  w=$2 tok=$3 name=$4
  owned "$w" "$tok" || fail_json "$name" "not this run's WORK: nothing continued"
  ack=""
  if [ -e "$w/.pause-$name.last" ]; then
    read -r pid st ack < "$w/.pause-$name.last" || fail_json "$name" "the pause record of $name is unreadable"
  else
    set -- $(ledger_proc "$w" "$name")
    pid=${1:-} st=${2:-}
  fi
  [ -n "$pid" ] || fail_json "$name" "$name is not in the ownership ledger"
  case "$(proc_state "$pid" "$st")" in
  running)
    kill -CONT "$pid" || fail_json "$name" "SIGCONT of pid $pid failed"
    printf '{"outcome":"ok","process":"%s","pid":%s,"pid_start":%s,"continued_ns":%s,"exited":false,"exit_status":0,"exit_ns":0,"reason":"","error":""}\n' "$name" "$pid" "$st" "$(date +%s%N)"
    exit 0 ;;
  gone) ;;
  *) fail_json "$name" "$name (pid $pid): its identity cannot be read" ;;
  esac
  # Gone: ok only as an exit by itself after the pause's continue.
  gone="$name (pid $pid) is not running with its recorded start time"
  [ -n "$ack" ] || fail_json "$name" "$gone, and no pause of it is recorded"
  [ "$(awk -v p="$pid" -v n="$name" '$1 == p && $3 == n' "$w/owned" | wc -l)" = 1 ] &&
    awk -v p="$pid" -v s="$st" -v n="$name" '$1 == p && $2 == s && $3 == n { f = 1 } END { exit !f }' "$w/owned" ||
    fail_json "$name" "$gone: pid $pid start $st is not one line of $name in the ownership ledger"
  ef="$w/log/$name.$pid.exit"
  [ -f "$ef" ] || fail_json "$name" "$gone, and no exit record of it ($ef)"
  read -r xs xns < "$ef" || fail_json "$name" "$gone: its exit record is unreadable"
  case "$xs:$xns" in *[!0-9:]*|:*|*:) fail_json "$name" "$gone: malformed exit record: $xs $xns" ;; esac
  [ -f "$ack.cont" ] || fail_json "$name" "$gone: the pause's helper recorded no continue (it exited while stopped, or before the bound)"
  read -r what c seen < "$ack.cont" || fail_json "$name" "$gone: the continue record is unreadable"
  [ "$what" = continued ] || fail_json "$name" "$gone: the pause's helper found it gone at the bound (it exited while stopped)"
  case "$c" in ''|*[!0-9]*) fail_json "$name" "$gone: malformed continue record: $what $c $seen" ;; esac
  [ "$seen" = alive ] || fail_json "$name" "$gone: not seen running after the continue at $c: its exit window holds the continue"
  # Strictly after: an exit stamped at the continue itself is not ordered
  # after it by these stamps (the "alive" read is the independent witness).
  [ "$xns" -gt "$c" ] || fail_json "$name" "$gone: its exit record ($xns) is not after the continue ($c)"
  printf '{"outcome":"ok","process":"%s","pid":%s,"pid_start":%s,"continued_ns":%s,"exited":true,"exit_status":%s,"exit_ns":%s,"reason":"%s","error":""}\n' \
    "$name" "$pid" "$st" "$c" "$xs" "$xns" "exited by itself after the continue: seen running after it, exit record status $xs (not judged here)" ;;
claim)
  w=$2 slots=${3:-} excl=${4:-false}
  case "$w" in /*) ;; *) die "WORK must be absolute" ;; esac
  case "$excl" in true|false) ;; *) die "EXCLUSIVE must be true or false, not $excl" ;; esac
  for sl in $slots; do case "$sl" in *[!0-9]*) die "slot $sl" ;; esac; done
  mkdir "$w" 2>/dev/null || die "$w exists: this run acquires nothing"
  tok=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
  printf '%s\n' "$tok" > "$w/.owner"
  : > "$w/owned"
  if [ -n "$slots" ]; then
    # ONE detached holder takes the host lock (shared, or exclusive for an
    # exclusive run) and each slot's lock, writes who holds each, then
    # becomes a sleep that keeps the locks' descriptors: the claim lasts
    # until the teardown stops it. It acknowledges "claimed" or "refused
    # WHY" whole (a rename).
    ld=${OWN_LOCK_DIR:-/run/lock/sw-test-runner}
    ack="$w/.claim.ack"
    # The holder is born in the run's daemon leaf (a cgroup run), not in
    # this step's; a failed move is the claim's refusal.
    ( daemon_leaf > "$ack.why" || { why=$(cat "$ack.why"); rm -f "$ack.why"; printf 'refused %s\n' "$why" > "$ack.tmp" && mv "$ack.tmp" "$ack"; exit 0; }
      rm -f "$ack.why"
      exec setsid bash -c 'ld=$1 w=$2 excl=$3 ack=$4; shift 4
      say() { printf "%s\n" "$1" > "$ack.tmp" && mv "$ack.tmp" "$ack"; }
      fix="(a run killed hard keeps its claim until its teardown: m0-own.sh teardown WORK TOKEN PREFIX of that work dir releases it)"
      # held_whos: who holds each slot lock that is HELD now (a who file of
      # a run that ended, whose lock is free, is not named).
      held_whos() {
        local f out=""
        for f in "$ld"/slot-*.lock; do
          [ -e "$f" ] || continue
          exec 8> "$f" || continue
          if flock -n 8; then flock -u 8; else out="$out $(cat "${f%.lock}.who" 2> /dev/null);"; fi
          exec 8>&-
        done
        echo "$out"
      }
      mkdir -p "$ld" || { say "refused the lock directory $ld cannot be made"; exit 0; }
      exec 9> "$ld/host.lock" || { say "refused the host lock cannot be opened"; exit 0; }
      if [ "$excl" = true ]; then
        flock -n -x 9 || { say "refused an exclusive run needs the host alone, and other runs hold claims:$(held_whos) $fix"; exit 0; }
        echo "$w (exclusive)" > "$ld/host.who"
      else
        flock -n -s 9 || { say "refused an exclusive run holds the host: $(cat "$ld/host.who" 2> /dev/null) $fix"; exit 0; }
      fi
      fd=10
      for sl; do
        eval "exec $fd> \"\$ld/slot-\$sl.lock\"" || { say "refused the lock of slot $sl cannot be opened"; exit 0; }
        flock -n "$fd" || { say "refused slot $sl is held by $(cat "$ld/slot-$sl.who" 2> /dev/null) $fix"; exit 0; }
        echo "$w (pid $$)" > "$ld/slot-$sl.who"
        fd=$((fd + 1))
      done
      say "claimed"
      exec sleep infinity' _ "$ld" "$w" "$excl" "$ack" $slots ) > /dev/null 2>&1 < /dev/null &
    hp=$!
    # abandon WHY: stop and reap the holder this script launched (its own
    # child: no other process can hold that pid while it is unreaped), so
    # its locks are released, give back WORK, and fail the claim.
    abandon() {
      kill "$hp" 2> /dev/null
      wait "$hp" 2> /dev/null
      rm -f "$w/.owner" "$w/owned" "$w/.claim.ack" "$w/.claim.ack.why" && rmdir "$w"
      die "$1: this run acquires nothing"
    }
    i=0
    while [ ! -e "$ack" ] && [ "$i" -lt $(( ${OWN_ACK_WAIT:-5} * 10 )) ]; do sleep 0.1; i=$((i + 1)); done
    read -r what rest < "$ack" 2> /dev/null || what=none
    if [ "$what" != claimed ]; then
      [ "$what" = refused ] && abandon "claim refused: $rest"
      abandon "claim not acknowledged within ${OWN_ACK_WAIT:-5} s"
    fi
    # The holder owns the locks now: unless it is registered in the ledger
    # (its pid and start time), no teardown could release them. A failed
    # identity read or a failed append abandons the claim.
    st=$(start_of "$hp") || abandon "the claim holder's identity (pid $hp) cannot be read"
    ledger=${OWN_CLAIM_LEDGER:-$w/owned}
    echo "$hp $st claim-holder" >> "$ledger" 2> /dev/null || abandon "the claim holder (pid $hp) cannot be recorded in $ledger"
  fi
  echo "$tok" ;;
preflight)
  w=$2 tok=$3 prefix=$4 ns=$5; shift 5
  owned "$w" "$tok" || die "not this run's WORK: nothing checked"
  [ "${1:-}" = -- ] || die "preflight needs -- before the listeners"; shift
  case "$prefix" in nqn.*-) ;; *) die "NQN prefix $prefix is not run-scoped" ;; esac
  why=()
  read -r lo hi < "$PROC/sys/net/ipv4/ip_local_port_range" 2> /dev/null || why+=("ip_local_port_range unreadable")
  binds=()
  for l in "$@"; do
    lns=${l%%/*} rest=${l#*/}; addr=${rest%%/*} port=${rest#*/}
    case "$port" in ''|*[!0-9]*) die "listener $l" ;; esac
    if [ -n "${lo:-}" ] && [ "$port" -ge "$lo" ] && [ "$port" -le "$hi" ]; then why+=("port $port is inside the kernel's ip_local_port_range $lo-$hi"); fi
    binds+=("$lns $addr $port")
  done
  # Bind each listener where the daemon will bind it: a process outside
  # the runner holding a port refuses the run before anything starts.
  for b in "${binds[@]}"; do
    set -- $b
    run=(python3 -c 'import socket,sys
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
try: s.bind((sys.argv[1], int(sys.argv[2])))
except OSError as e: print(e); sys.exit(1)' "$2" "$3")
    [ "$1" = - ] || run=(ip netns exec "$1" "${run[@]}")
    out=$("${run[@]}" 2>&1) || why+=("listener $1/$2/$3 cannot be bound: $out")
  done
  for d in "$SYS"/nvme*; do
    [ -e "$d" ] || continue
    case "$(cat "$d/subsysnqn" 2> /dev/null)" in "$prefix"*) why+=("controller $(basename "$d") already carries this run's NQN prefix $prefix") ;; esac
  done
  nsdir=${OWN_NETNS_DIR:-/var/run/netns}
  [ -n "$ns" ] && [ -e "$nsdir/$ns" ] && why+=("network namespace $ns already exists")
  nc=0; for d in "$SYS"/nvme*; do [ -e "$d" ] && nc=$((nc + 1)); done
  nn=0; for d in "$nsdir"/*; do [ -e "$d" ] && nn=$((nn + 1)); done
  echo "m0-own: machine totals (information, not judged): $nc NVMe controllers, $nn network namespaces"
  if [ "${#why[@]}" -gt 0 ]; then
    for x in "${why[@]}"; do echo "m0-own: preflight refused: $x" >&2; done
    exit 2
  fi
  echo "m0-own: preflight ok: ${#binds[@]} listeners free, no controller of $prefix" ;;
netns-up)
  w=$2 tok=$3 ns=$4 ra=$5 na=$6 vr=$7 vn=$8
  owned "$w" "$tok" || die "not this run's WORK: nothing built"
  for a in "$ra" "$na"; do
    case "$a" in 10.88.*.*) ;; *) die "address $a is not of the run's 10.88.S.0/24" ;; esac
  done
  net=${ra%.*}
  [ "${na%.*}" = "$net" ] || die "$ra and $na are not of one /24"
  why=()
  # The checks (OWN_TEST_SKIP_PRECHECK, a control, skips them: a name taken
  # between the checks and the create must be refused by the create itself).
  if [ -z "${OWN_TEST_SKIP_PRECHECK:-}" ]; then
    [ "$(ns_id "$ns")" = absent ] || why+=("network namespace $ns already exists")
    [ "$(link_id "$vr")" = absent ] || why+=("link $vr already exists")
    a=$(ip -o addr show) || why+=("the root namespace's addresses cannot be read")
    printf '%s' "$a" | grep -qF " $net." && why+=("an address of $net.0/24 is in use in the root namespace")
    route_of "$net"; case $? in 0) why+=("a route of $net.0/24 exists in the root namespace") ;; 2) why+=("the root namespace's routes cannot be read") ;; esac
  fi
  if [ "${#why[@]}" -gt 0 ]; then
    for r in "${why[@]}"; do echo "m0-own: netns-up refused: $r" >&2; done
    exit 2
  fi
  mkdir -p "$w/log"
  # Intent, acquire, then record. An "intent" line goes to WORK/netns
  # BEFORE each create (no intent written, nothing created); the create
  # refuses an existing name, and its failure writes "released" (this run
  # created nothing under that name). After a create, the identity record
  # ("netns"/"veth" with the identity) resolves the intent and is the only
  # deletion authority. A created object whose identity cannot be read or
  # recorded leaves its intent UNRESOLVED: never deleted by name, and the
  # teardown neither certifies nor releases the claim while that name
  # exists (unresolved custody). OWN_TEST_NS_ID_FAIL (a control) makes the
  # identity read after the create fail. Custody is per ATTEMPT: each
  # intent carries a fresh attempt id, and only a "released" or identity
  # row naming that same attempt resolves it (an earlier attempt's release
  # of the same name never discharges a later one). Rows:
  #   intent ATTEMPT netns NAME NET     released ATTEMPT netns NAME
  #   netns NAME IDENTITY NET ATTEMPT
  #   intent ATTEMPT veth NAME NETNS    released ATTEMPT veth NAME
  #   veth NAME IFINDEX NETNS ATTEMPT
  att=$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')
  [ -n "$att" ] || die "no attempt id could be drawn: nothing built"
  echo "intent $att netns $ns $net" >> "$w/netns" || die "cannot record the intent for $ns in $w/netns: nothing built"
  if ! ip netns add "$ns" 2> "$w/log/netns-up.err"; then
    echo "released $att netns $ns" >> "$w/netns"
    echo "m0-own: netns-up refused: network namespace $ns could not be created: $(head -1 "$w/log/netns-up.err"); nothing built" >&2
    exit 2
  fi
  nid=$(ns_id "$ns")
  [ -n "${OWN_TEST_NS_ID_FAIL:-}" ] && nid=unreadable
  case "$nid" in absent|unreadable) die "created network namespace $ns, but its identity is $nid: its custody stays unresolved (the teardown keeps the claim while it exists; it is never deleted by name)" ;; esac
  echo "netns $ns $nid $net $att" >> "$w/netns" || die "cannot record $ns in $w/netns: its custody stays unresolved (identity $nid)"
  vatt=$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')
  [ -n "$vatt" ] || die "no attempt id could be drawn for link $vr: not created (network namespace $ns is recorded: the teardown removes it)"
  echo "intent $vatt veth $vr $ns" >> "$w/netns" || die "cannot record the intent for link $vr in $w/netns: not created (network namespace $ns is recorded: the teardown removes it)"
  if ! ip link add "$vr" type veth peer name "$vn" netns "$ns" 2> "$w/log/netns-up.err"; then
    echo "released $vatt veth $vr" >> "$w/netns"
    die "link $vr could not be created: $(head -1 "$w/log/netns-up.err") (network namespace $ns is recorded: the teardown removes it)"
  fi
  lid=$(link_id "$vr")
  case "$lid" in absent|unreadable) die "created link $vr, but its identity is $lid: its custody stays unresolved (its namespace $ns is recorded: the teardown removes it, and the pair with it)" ;; esac
  echo "veth $vr $lid $ns $vatt" >> "$w/netns" || die "cannot record link $vr in $w/netns: its custody stays unresolved (its namespace $ns is recorded: the teardown removes it, and the pair with it)"
  ip addr add "$ra/24" dev "$vr" && ip link set "$vr" up \
    && ip netns exec "$ns" ip addr add "$na/24" dev "$vn" \
    && ip netns exec "$ns" ip link set "$vn" up \
    && ip netns exec "$ns" ip link set lo up \
    || die "could not configure $ns and $vr (both recorded: the teardown removes them)"
  echo "m0-own: netns-up ok: $ns, $vr $ra/24 (root) <-> $vn $na/24 ($ns)" ;;
cut)
  w=$2 tok=$3 ns=$4 table=$5 ra=$6 fsec=$7 maxcut=$8 barrier=$9 pport=${10} sports=${11:-} hports=${12:-}
  set -- $(printf '%s %s' "$sports" "$hports" | tr ',' ' ')
  owned "$w" "$tok" || { cut_json refused "not this run's WORK: nothing cut"; exit 2; }
  our_netns "$w" "$ns" || { cut_json refused "$ns is not a namespace of this run (WORK/netns): nothing cut"; exit 2; }
  case "$table" in [a-z]*) ;; *) cut_json refused "table $table"; exit 2 ;; esac
  mkdir -p "$w/log"
  for n in "$fsec" "$maxcut" "$barrier" "${pport//,/}" "$@"; do case "$n" in ''|*[!0-9]*) cut_json refused "not a number: $n"; exit 2 ;; esac; done
  case "$pport" in ,*|*,|*,,*) cut_json refused "probe ports $pport: a comma separated list of numbers"; exit 2 ;; esac
  [ $# -gt 0 ] || { cut_json refused "no port to cut"; exit 2; }
  for port in "$@"; do [ "$port" != 22 ] || { cut_json refused "port 22 is never cut"; exit 2; }; done
  [ "$fsec" -gt $((maxcut + barrier)) ] || { cut_json refused "fail-safe ${fsec}s does not exceed the longest cut ${maxcut}s plus the barrier ${barrier}s"; exit 2; }
  # First: a fail-safe of an earlier cut still armed (its uncut was not
  # proven) would delete this cut's table at ITS bound: no new cut until it
  # is gone, whether or not that cut's table is still there.
  old=$(armed_failsafes "$w" | tr '\n' ' ')
  [ -z "${old// /}" ] || { cut_json refused "a fail-safe of an earlier cut is still armed (pids $old): nothing cut"; exit 2; }
  case "$(table_state "$ns" "$table")" in
    yes) cut_json refused "table inet $table already exists in $ns"; exit 2 ;;
    unreadable) cut_json refused "the tables of $ns cannot be read: nothing cut"; exit 2 ;;
  esac
  # The fail-safe BEFORE the add: one process (no shell left waiting), in
  # its own session, deletes the table after fsec seconds whatever happens
  # to this run; recorded in the ledger so the uncut and the teardown stop
  # it by its identity. It is armed only once it has written its receipt
  # (its own pid, after the interpreter started and before its sleep): no
  # rule is added before that. OWN_TEST_FAILSAFE_FAIL (a control) makes the
  # helper exit before its receipt.
  # The helper binds its delayed delete to the namespace this run ACQUIRED,
  # never to the name: before its receipt it opens the namespace's file and
  # checks the open object's device and inode against the identity
  # recorded at netns-up (no receipt on a mismatch), then keeps that
  # descriptor and, at its bound, enters THAT namespace through it
  # (nsenter --net=/proc/self/fd/N). A namespace that later replaces the
  # name is never touched; the held descriptor keeps the acquired one alive
  # until the helper exits (the teardown stops the helper before it removes
  # the namespace).
  nsid=$(ns_recorded "$w" "$ns")
  nsfile=${OWN_NETNS_DIR:-/var/run/netns}/$ns
  rcpt="$w/log/cut-failsafe.$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n').armed"
  # The fail-safe outlives this call: in a cgroup run it is forked from a
  # shell already in the daemon leaf (a refused move adds no cut).
  fpid=$(daemon_leaf > "$rcpt.why" || exit 97; rm -f "$rcpt.why"; setsid python3 -c 'import os,subprocess,sys,time
if os.environ.get("OWN_TEST_FAILSAFE_FAIL"):
    sys.exit(1)
fd = os.open(sys.argv[5], os.O_RDONLY)
st = os.fstat(fd)
if "%d:%d" % (st.st_dev, st.st_ino) != sys.argv[6]:
    sys.exit(3)
r = sys.argv[4]
with open(r + ".tmp", "w") as f:
    f.write("%d\n" % os.getpid())
os.rename(r + ".tmp", r)
time.sleep(int(sys.argv[1]))
subprocess.run(["nsenter", "--net=/proc/self/fd/%d" % fd, "nft", "delete", "table", "inet", sys.argv[3]], pass_fds=(fd,))' "$fsec" "$ns" "$table" "$rcpt" "$nsfile" "$nsid" > /dev/null 2>&1 < /dev/null & echo $!) || {
    why=$(cat "$rcpt.why" 2> /dev/null); rm -f "$rcpt.why"
    cut_json refused "the fail-safe cannot be placed in the daemon leaf: ${why:-unknown}: no cut added"; exit 2; }
  fst=$(start_of "$fpid") && echo "$fpid $fst cut-failsafe" >> "$w/owned" || {
    kill "$fpid" 2> /dev/null; fpid=0; cut_json refused "the fail-safe could not be armed and recorded: no cut added"; exit 2; }
  for i in $(seq 1 100); do [ -s "$rcpt" ] && break; [ "$(proc_state "$fpid" "$fst")" = running ] || break; sleep 0.05; done
  if [ "$(cat "$rcpt" 2> /dev/null)" != "$fpid" ] || [ "$(proc_state "$fpid" "$fst")" != running ]; then
    [ "$(proc_state "$fpid" "$fst")" = running ] && kill "$fpid" 2> /dev/null
    cut_json refused "the fail-safe (pid $fpid) did not report itself armed: no cut added"; exit 2
  fi
  sp=$(printf '%s' "$sports" | sed 's/,/, /g') hp=$(printf '%s' "$hports" | sed 's/,/, /g')
  # By port, never by address: whatever address host 0 reaches a server
  # by, or the master reaches host 0 from, the cut holds.
  rules="tcp dport { $sp } drop"
  inrules="tcp sport { $sp } drop"
  if [ -n "$hports" ]; then
    rules="$rules; tcp sport { $hp } drop"
    inrules="$inrules; tcp dport { $hp } drop"
  fi
  if ! printf 'table inet %s {\n  chain out {\n    type filter hook output priority 0; policy accept;\n    %s\n  }\n  chain in {\n    type filter hook input priority 0; policy accept;\n    %s\n  }\n}\n' \
      "$table" "$rules" "$inrules" | ip netns exec "$ns" nft -f - 2> "$w/log/cut.err"; then
    cut_json unknown "nft add failed: $(head -1 "$w/log/cut.err"); the fail-safe deletes whatever was added"; exit 1
  fi
  listed=$(table_state "$ns" "$table")
  pstate=$(probe_ports "$ns" "$ra" "$pport")
  if [ "$listed" = yes ] && all_answered "$pstate" timeout; then cut_json ok ""; exit 0; fi
  cut_json unknown "not proven: table listed $listed, probe to $ra:$pport answered $pstate"; exit 1 ;;
uncut)
  w=$2 tok=$3 ns=$4 table=$5 ra=$6 pport=$7
  owned "$w" "$tok" || { cut_json refused "not this run's WORK: nothing uncut"; exit 2; }
  our_netns "$w" "$ns" || { cut_json refused "$ns is not a namespace of this run (WORK/netns): nothing uncut"; exit 2; }
  case "$(table_state "$ns" "$table")" in
    no) cut_json refused "no table inet $table in $ns: nothing to uncut"; exit 2 ;;
    unreadable) cut_json refused "the tables of $ns cannot be read: nothing uncut"; exit 2 ;;
  esac
  mkdir -p "$w/log"
  # OWN_TEST_NFT_DELETE_FAIL (a control): the delete is not run, as a
  # failed delete would leave the table.
  if [ -n "${OWN_TEST_NFT_DELETE_FAIL:-}" ]; then
    echo "test control: the delete was not run" > "$w/log/uncut.err"
  else
    ip netns exec "$ns" nft delete table inet "$table" 2> "$w/log/uncut.err"
  fi
  listed=$(table_state "$ns" "$table")
  pstate=$(probe_ports "$ns" "$ra" "$pport")
  set -- $(ledger_proc "$w" cut-failsafe)
  fpid=${1:-0}
  proven=no
  [ "$listed" = no ] && all_answered "$pstate" open refused && proven=yes
  case "$proven" in
    yes)
      # Proven: the fail-safe has nothing left to do, stopped by its
      # recorded identity.
      if [ -n "${1:-}" ] && [ "$(proc_state "$1" "$2")" = running ]; then kill "$1" 2> /dev/null; fi
      cut_json ok ""; exit 0 ;;
  esac
  # Not proven: the fail-safe stays armed and deletes the table at its bound.
  cut_json unknown "not proven: table listed $listed, probe to $ra:$pport answered $pstate; the fail-safe (pid $fpid) stays armed and deletes the table at its bound"; exit 1 ;;
spawn)
  w=$2 tok=$3 name=$4; shift 4
  owned "$w" "$tok" || die "not this run's WORK: nothing started"
  log="$w/log/$name.log"
  if [ "${1:-}" = --log ]; then log=$2; shift 2; fi
  stall=""
  if [ "${1:-}" = --stall ]; then stall=$2; shift 2; fi
  case "$stall" in ''|*[!0-9]*) [ -z "$stall" ] || die "--stall $stall: whole seconds" ;; esac
  unitf=""
  if [ "${1:-}" = --unit ]; then unitf=$2; shift 2; fi
  ports=()
  while [ $# -gt 0 ] && [ "$1" != -- ]; do ports+=("$1"); shift; done
  [ "${1:-}" = -- ] || die "spawn needs -- before the command"; shift
  for p in "${ports[@]}"; do
    held=$(listening "$p") || die "cannot read the listeners of port $p: $name not started"
    [ -z "$held" ] || die "port $p already listens (pids $(echo $held)): $name not started"
  done
  if [ -n "$unitf" ]; then
  # --unit FILE: CMD runs as the transient systemd unit swt-<token>-NAME
  # with FILE's restart and stop properties (unit_props), so systemd, not
  # the runner, starts it again. It runs in the caller's network namespace
  # (spawn runs inside it, through ip netns exec; PID 1 does not) and
  # appends its output to the log. Each start (unit-exec) records its own
  # pid, which exec keeps, in the ledger, and its wall time and the unit's
  # InvocationID in WORK/log/NAME.PID.start; each stop (unit-exit) writes
  # WORK/log/NAME.PID.exit, as the waiter below does. The launch's identity
  # is the ledger's line for the unit's first main pid.
  # Admission: under the run's unit lock (WORK/units.lock, which the
  # teardown takes to close admission), refused once the teardown began
  # (WORK/closing); the lock is held until systemd-run has answered, so a
  # teardown that holds it sees every admitted unit created or refused.
  # Ownership: the unit's Description is this run's tag ("sw-test-runner
  # TOKEN NAME"), which the teardown checks before it stops anything; the
  # unit is recorded "intent" before systemd-run, then "started" or
  # "refused" (a name another unit holds is never this run's).
  # systemd-run gets no copy of the lock's descriptor (8>&-): nothing it
  # leaves behind can hold the lock past this spawn.
  # The product refuses --volume-lock-dir-test-only under systemd
  # (INVOCATION_ID set): a command carrying it is refused here.
    [ -z "$stall" ] || die "--unit with --stall: the stall watch needs the spawn's own child"
    for a in "$@"; do
      case "$a" in --volume-lock-dir-test-only|--volume-lock-dir-test-only=*)
        die "$name: --volume-lock-dir-test-only is refused under systemd by the product (INVOCATION_ID set): not started" ;;
      esac
    done
    props=$(unit_props "$unitf") || die "$unitf cannot be read or sets no Restart or RestartSec: $name not started"
    case "$name" in *[!A-Za-z0-9_.-]*) die "$name is not a unit name: not started" ;; esac
    unit=$(unit_name "$tok" "$name")
    ns=$(ip netns identify 2> /dev/null) || die "the caller's network namespace cannot be read: $name not started"
    self=$(readlink -f "$0") || die "the path of $0 cannot be read: $name not started"
    exec 8>> "$w/units.lock" || die "the unit lock $w/units.lock cannot be opened: $name not started"
    flock -w 30 8 || die "the unit lock $w/units.lock was not taken within 30 s: $name not started"
    [ ! -e "$w/closing" ] || die "the run's teardown has begun: $name not started"
    : > "$log" || die "log $log cannot be written: $name not started"
    echo "intent $unit $name" >> "$w/units" || die "unit $unit could not be recorded in $w/units: $name not started"
    args=(--unit="$unit" --description="sw-test-runner $tok $name" --quiet)
    while IFS= read -r p; do args+=(-p "$p"); done <<< "$props"
    args+=(-p "StandardOutput=append:$log" -p "StandardError=append:$log" -p "ExecStopPost=/bin/bash $self unit-exit $w $tok $name")
    [ -z "$ns" ] || args+=(-p "NetworkNamespacePath=${OWN_NETNS_DIR:-/var/run/netns}/$ns")
    if ! err=$("${OWN_SYSTEMD_RUN:-systemd-run}" "${args[@]}" -- /bin/bash "$self" unit-exec "$w" "$tok" "$name" -- "$@" 2>&1 > /dev/null 8>&-); then
      echo "refused $unit $name" >> "$w/units"
      die "systemd-run of $unit failed: $(printf '%s' "$err" | head -1) (not started; the teardown stops only a unit carrying this run's tag)"
    fi
    echo "started $unit $name" >> "$w/units" || die "unit $unit started but not recorded started in $w/units (its tag is this run's: the teardown stops it)"
    exec 8>&-
    pid="" st=""
    for i in $(seq 1 200); do
      m=$("${OWN_SYSTEMCTL:-systemctl}" show -p MainPID --value "$unit" 2> /dev/null)
      case "$m" in ''|0|*[!0-9]*) ;; *)
        st=$(awk -v p="$m" -v n="$name" '$1 == p && $3 == n { s = $2 } END { print s }' "$w/owned" 2> /dev/null)
        [ -n "$st" ] && { pid=$m; break; } ;;
      esac
      sleep 0.05
    done
    [ -n "$pid" ] || die "$name: unit $unit recorded no main pid in the ledger within 10 s (the teardown stops the unit; see $log)"
  else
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
  # OWN_TEST_IDENTITY_DELAY (seconds) delays the identity read;
  # OWN_TEST_PUBLISH_WAIT (a path) holds the publication until that path
  # exists (bounded, 20 s), so a test orders identity recorded -> child
  # gone -> publication by handshake, not by time;
  # OWN_TEST_FAIL=identity|append fails that step.
  nonce=$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')
  pidf="$w/log/$name.$nonce.pid"
  (
    # Born in the run's daemon leaf (a cgroup run), not in this step's.
    if ! daemon_leaf > "$pidf.fail.tmp"; then mv "$pidf.fail.tmp" "$pidf.fail"; exit 0; fi
    rm -f "$pidf.fail.tmp"
    setsid "$@" > "$log" 2>&1 < /dev/null &
    c=$!
    [ -n "${OWN_TEST_IDENTITY_DELAY:-}" ] && sleep "$OWN_TEST_IDENTITY_DELAY"
    if [ "${OWN_TEST_FAIL:-}" != identity ] && cs=$(start_of "$c") && [ "${OWN_TEST_FAIL:-}" != append ] && echo "$c $cs $name" >> "$w/owned"; then
      [ -n "${OWN_TEST_PUBLISH_DELAY:-}" ] && sleep "$OWN_TEST_PUBLISH_DELAY"
      if [ -n "${OWN_TEST_PUBLISH_WAIT:-}" ]; then for _ in $(seq 1 400); do [ -e "$OWN_TEST_PUBLISH_WAIT" ] && break; sleep 0.05; done; fi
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
  fi
  # exited WHY: the daemon is gone before it listened. When its log says the
  # address was in use, the lost bind is named by who holds the port
  # (lost_bind), whether it exited at once or later; otherwise the daemon
  # failed. The log is where spawn wrote it ($log, set by --log). A stall
  # recorded before (WORK/log/NAME.PID.stall, written before its SIGQUIT)
  # stays: the caller reads it whatever spawn answers. The gone child's pid
  # is printed first (the last line of output, as on success): its exit
  # status is WORK/log/NAME.PID.exit, which the waiter writes once it reaps
  # it, so a caller reads why it exited from the launcher's own record.
  exited() {
    echo "$pid"
    grep -qi 'address already in use' "$log" 2> /dev/null && lost_bind "$w" "$name" "$pid" "${ports[@]}"
    die "$name $1 (see $log)"
  }
  [ "$(start_of "$pid" 2>/dev/null)" = "$st" ] || exited "(pid $pid, start $st) is not running as launched: it exited at once or its pid is another process now"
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
  # stall file records the state only; whose doing a stopped process
  # (state T) was is the checker's class, from the history. Once per
  # launch. Test controls: OWN_TEST_STALL_IDENTITY replaces the start time
  # read at the stall; OWN_TEST_PUBLISH_START replaces the start time the
  # waiter publishes (a recorded identity the running pid does not have);
  # OWN_TEST_STALL_WRITE_FAIL makes the stall's recording fail;
  # OWN_TEST_STALL_FINAL_FAIL skips the update after the signal.
  reload_at="" stalled=""
  for i in $(seq 1 240); do
    if [ "$(start_of "$pid" 2>/dev/null)" != "$st" ]; then
      exited "(pid $pid) exited before it listened"
    fi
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
          echo "since_reload_ms=$since"; echo "bound_s=$stall"; echo "sigquit=$1"; echo "log=$log"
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
unit-exec)
  # A unit's ExecStart (spawn --unit): record this start (the unit's main
  # pid, which exec keeps) in the ledger, then its start record "<wall ns>
  # <InvocationID>" (written whole, by a rename), then become CMD. Nothing
  # starts once the run's teardown has begun (WORK/closing), outside
  # systemd (no INVOCATION_ID), or when either record cannot be written
  # (exit 1: the reader then names the gap).
  w=$2 tok=$3 name=$4; shift 4
  owned "$w" "$tok" || die "not this run's WORK: nothing started"
  [ "${1:-}" = -- ] || die "unit-exec needs -- before the command"; shift
  [ ! -e "$w/closing" ] || die "the run's teardown has begun: $name not started"
  case "${INVOCATION_ID:-}" in ''|*[!0-9a-zA-Z]*) die "no INVOCATION_ID (not a systemd start): $name not started" ;; esac
  st=$(start_of $$) || die "the identity of pid $$ cannot be read: $name not started"
  echo "$$ $st $name" >> "$w/owned" || die "the ledger append failed: $name not started"
  sf="$w/log/$name.$$.start"
  { echo "$(date +%s%N) $INVOCATION_ID" > "$sf.tmp" && mv "$sf.tmp" "$sf"; } || die "the start record $sf could not be written: $name not started"
  exec "$@" ;;
unit-exit)
  # A unit's ExecStopPost: its main process's exit as the spawn's waiter
  # writes it, "<wait status> <unix ns>" in WORK/log/NAME.PID.exit (an exit
  # code as is, a signal as 128 + its number), from systemd's EXIT_CODE and
  # EXIT_STATUS. The pid is MAINPID when systemd sets it, else the unit's
  # ExecMainPID (systemd 255 sets no MAINPID once the main process has
  # exited; ExecMainPID keeps it), and only one the ledger names as NAME (a
  # start that failed before its record wrote no pid of its own). Always
  # exit 0: the stop's result is the main process's, never this record's;
  # a status or pid it cannot tie goes to WORK/log/NAME.exit.fail instead.
  w=$2 tok=$3 name=$4
  owned "$w" "$tok" || exit 0
  pid=${MAINPID:-}
  case "$pid" in ''|0|*[!0-9]*) pid=$("${OWN_SYSTEMCTL:-systemctl}" show -p ExecMainPID --value "$(unit_name "$tok" "$name")" 2> /dev/null) ;; esac
  case "$pid" in ''|0|*[!0-9]*) echo "no main pid: EXIT_CODE=${EXIT_CODE:-} EXIT_STATUS=${EXIT_STATUS:-}" >> "$w/log/$name.exit.fail"; exit 0 ;; esac
  if ! awk -v p="$pid" -v n="$name" '$1 == p && $3 == n { f = 1 } END { exit !f }' "$w/owned" 2> /dev/null; then
    echo "pid $pid not in the ledger as $name: EXIT_CODE=${EXIT_CODE:-} EXIT_STATUS=${EXIT_STATUS:-}" >> "$w/log/$name.exit.fail"; exit 0
  fi
  s=""
  case "${EXIT_CODE:-}" in
    exited) s=${EXIT_STATUS:-} ;;
    killed|dumped) n=$(kill -l "${EXIT_STATUS#SIG}" 2> /dev/null) && s=$((128 + n)) ;;
  esac
  f="$w/log/$name.$pid.exit"
  case "$s" in
    ''|*[!0-9]*) echo "pid $pid: EXIT_CODE=${EXIT_CODE:-} EXIT_STATUS=${EXIT_STATUS:-}" >> "$w/log/$name.exit.fail" ;;
    *) echo "$s $(date +%s%N)" > "$f.tmp" && mv "$f.tmp" "$f" ;;
  esac
  exit 0 ;;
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
  # The run's units (spawn --unit) before any process: a stopped unit starts
  # nothing again, while a holder killed by its pid below would be started
  # again by its unit. Admission is closed first: under the unit lock (held
  # by a spawn until its systemd-run answered), WORK/closing is made, after
  # which no spawn admits a unit and no unit-exec starts a holder; so the
  # units recorded now are all there will be. A unit is stopped only when
  # systemd shows it carrying this run's tag (its Description,
  # "sw-test-runner TOKEN NAME"): a name another holds is never touched. One
  # whose state cannot be read, whose stop fails, or that is not inactive
  # (or failed) after it, is not certified (rc=1). A holder is signalled
  # below only once its unit is certified stopped (or gone): unit_ok holds
  # those names, unit_names every unit's. With the admission not closed, or
  # the units not read, no process is signalled at all (which are a unit's
  # cannot be told), and the claim is kept.
  units="" unit_ok=" " unit_names=" " units_known=1
  if ! { exec 8>> "$w/units.lock" && flock -w 30 8 && : > "$w/closing"; } 2> /dev/null; then
    echo "m0-own: the unit admission of $w could not be closed: its units not certified" >&2; rc=1; units_known=0
  fi
  exec 8>&-
  in_listing "$w" units
  case $? in
    0) units=$(cat "$w/units") || { echo "m0-own: $w/units exists but cannot be read: not certified" >&2; rc=1; units=""; units_known=0; } ;;
    1) units="" ;;
    *) echo "m0-own: $w cannot be listed: its units not certified" >&2; rc=1; units=""; units_known=0 ;;
  esac
  sctl=${OWN_SYSTEMCTL:-systemctl}
  while read -r u uname; do
    [ -n "$u" ] || continue
    unit_names="$unit_names$uname "
    if ! load=$("$sctl" show -p LoadState --value "$u" 2> /dev/null) || ! desc=$("$sctl" show -p Description --value "$u" 2> /dev/null) || [ -z "$load" ]; then
      echo "m0-own: unit $u: its state cannot be read: not certified" >&2; rc=1; continue
    fi
    started=$(printf '%s\n' "$units" | awk -v u="$u" '$1 == "started" && $2 == u { f = 1 } END { print f + 0 }')
    if [ "$load" = not-found ]; then
      echo "m0-own: unit $u already gone"; unit_ok="$unit_ok$uname "; continue
    fi
    if [ "$desc" != "sw-test-runner $tok $uname" ]; then
      if [ "$started" = 1 ]; then
        echo "m0-own: unit $u was started by this run but now carries \"$desc\": untouched, not certified" >&2; rc=1
      else
        echo "m0-own: unit $u is not this run's (\"$desc\"): untouched"
        unit_ok="$unit_ok$uname "
      fi
      continue
    fi
    "$sctl" stop "$u" 2> /dev/null || { echo "m0-own: stop of unit $u failed: not certified" >&2; rc=1; continue; }
    "$sctl" reset-failed "$u" 2> /dev/null
    if ! act=$("$sctl" show -p ActiveState --value "$u" 2> /dev/null); then
      echo "m0-own: unit $u: its state after the stop cannot be read: not certified" >&2; rc=1; continue
    fi
    case "$act" in
      inactive|failed) echo "m0-own: stopped unit $u"; unit_ok="$unit_ok$uname " ;;
      *) echo "m0-own: unit $u not certified stopped ($act)" >&2; rc=1 ;;
    esac
  done <<< "$(printf '%s\n' "$units" | awk '$1 == "intent" && !seen[$2]++ { print $2, $3 }')"
  # Newest first: the run's own processes before the store they depend on.
  # The list is read once; an unreadable list certifies nothing.
  list=$(tac "$w/owned") || { echo "m0-own: cannot read $w/owned: cleanup not certified" >&2; exit 1; }
  # stop_owned PID START NAME: stop one recorded process by its identity;
  # rc=1 when it cannot be certified gone.
  stop_owned() {
    local pid=$1 st=$2 name=$3
    case "$(proc_state "$pid" "$st")" in
      gone) echo "m0-own: $name (pid $pid) already gone or recycled: untouched"; return ;;
      unreadable) echo "m0-own: identity of $name (pid $pid) unreadable: not certified" >&2; rc=1; return ;;
    esac
    kill "$pid" 2>/dev/null
    kill -CONT "$pid" 2>/dev/null
    for i in $(seq 1 60); do [ "$(proc_state "$pid" "$st")" = running ] || break; sleep 0.5; done
    [ "$(proc_state "$pid" "$st")" = running ] && kill -9 "$pid" 2>/dev/null && sleep 1
    case "$(proc_state "$pid" "$st")" in
      gone) echo "m0-own: stopped $name (pid $pid)" ;;
      running) echo "m0-own: $name (pid $pid) still running" >&2; rc=1 ;;
      *) echo "m0-own: $name (pid $pid): its state after the stop is unreadable: not certified" >&2; rc=1 ;;
    esac
  }
  # The claim holder is released last, and only after every other process
  # and every controller of this run is certified gone: until then another
  # run must not take the slots (or the host, for an exclusive run).
  holders=()
  # A pause helper is ended after the processes it pauses (a paused process
  # is ended by the stop below, which also continues it).
  helpers=()
  while read -r pid st name; do
    [ -n "$pid" ] || continue
    [ "$name" = claim-holder ] && { holders+=("$pid $st"); continue; }
    [ "$name" = pause-helper ] && { helpers+=("$pid $st"); continue; }
    if [ "$units_known" = 0 ]; then
      echo "m0-own: $name (pid $pid) not signalled: this run's units are not known, so its unit may start it again" >&2; rc=1; continue
    fi
    case "$unit_names" in *" $name "*)
      case "$unit_ok" in *" $name "*) ;; *)
        echo "m0-own: $name (pid $pid) not signalled: its unit is not certified stopped and would start it again" >&2; rc=1; continue ;;
      esac ;;
    esac
    stop_owned "$pid" "$st" "$name"
  done <<< "$list"
  for hl in "${helpers[@]}"; do
    read -r hp hs <<< "$hl"
    stop_owned "$hp" "$hs" pause-helper
  done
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
  # The run's network objects (netns-up), after its processes: only what
  # this run created (a WORK/netns record) and only while its name still
  # has the identity recorded. A name now held by another object, or an
  # identity that cannot be read, is left untouched and not certified (the
  # claim is kept). A namespace a process still runs in is not removed (it
  # is not this run's to kill by name). Unreadable evidence (the pids, the
  # identities, the routes) is never taken for absence.
  # The record's absence counts only from a WORK listing that succeeded;
  # a record the listing shows must then be read, or nothing is certified.
  in_listing "$w" netns
  case $? in
    0) recs=$(cat "$w/netns") || { echo "m0-own: $w/netns exists but cannot be read: not certified" >&2; rc=1; recs=""; } ;;
    1) recs="" ;;
    *) echo "m0-own: $w cannot be listed: its network records not certified" >&2; rc=1; recs="" ;;
  esac
  if [ -n "$recs" ]; then
    # Links first, by their recorded ifindex.
    while read -r kind name id rest; do
      [ "$kind" = veth ] || continue
      case "$(link_id "$name")" in
        absent) echo "m0-own: link $name already gone" ;;
        "$id") ip link del "$name" 2> /dev/null || { echo "m0-own: delete of link $name failed" >&2; rc=1; } ;;
        unreadable) echo "m0-own: the identity of link $name cannot be read: untouched, not certified" >&2; rc=1 ;;
        *) echo "m0-own: link $name is not this run's (ifindex $(link_id "$name"), recorded $id): untouched, not certified" >&2; rc=1 ;;
      esac
    done <<< "$recs"
    while read -r kind name id net _; do
      [ -n "$kind" ] || continue
      case "$kind" in
        veth|intent|released) continue ;;
        netns) ;;
        *) echo "m0-own: unrecognized record in $w/netns ($kind $name): nothing touched, not certified" >&2; rc=1; continue ;;
      esac
      cur=$(ns_id "$name")
      case "$cur" in
        absent) echo "m0-own: network namespace $name already gone" ;;
        "$id")
          if ! pids=$(ip netns pids "$name" 2>&1); then
            echo "m0-own: the pids of network namespace $name cannot be read ($pids): not removed, not certified" >&2; rc=1; continue
          fi
          pids=$(printf '%s' "$pids" | tr '\n' ' ')
          if [ -n "${pids// /}" ]; then
            echo "m0-own: network namespace $name still runs pids $pids: not removed" >&2; rc=1; continue
          fi
          ip netns del "$name" || { echo "m0-own: delete of network namespace $name failed" >&2; rc=1; continue; } ;;
        unreadable) echo "m0-own: the identity of network namespace $name cannot be read: untouched, not certified" >&2; rc=1; continue ;;
        *) echo "m0-own: network namespace $name is not this run's (identity $cur, recorded $id): untouched, not certified" >&2; rc=1; continue ;;
      esac
      gone=1
      case "$(ns_id "$name")" in
        absent) ;;
        "$id") echo "m0-own: network namespace $name remains" >&2; gone=0 ;;
        unreadable) echo "m0-own: network namespace $name: its absence cannot be read" >&2; gone=0 ;;
      esac
      route_of "$net"; case $? in
        0) echo "m0-own: a route of $net.0/24 remains" >&2; gone=0 ;;
        2) echo "m0-own: the routes cannot be read: $net.0/24 not certified clear" >&2; gone=0 ;;
      esac
      [ "$gone" = 1 ] && echo "m0-own: removed network namespace $name" || rc=1
    done <<< "$recs"
    # Unresolved custody: an intent with neither its identity record nor a
    # release. While its name exists the run may have created it: nothing
    # is deleted by name, the run is not certified, the claim is kept.
    while read -r kind att what name rest; do
      [ "$kind" = intent ] || continue
      # Resolved only by a row of its own attempt.
      printf '%s\n' "$recs" | awk -v a="$att" -v k="$what" -v n="$name" '($1 == k && $2 == n && $5 == a) || ($1 == "released" && $2 == a && $3 == k && $4 == n) { f = 1 } END { exit !f }' && continue
      case "$what" in netns) cur=$(ns_id "$name") ;; veth) cur=$(link_id "$name") ;; *) cur=unreadable ;; esac
      case "$cur" in
        absent) echo "m0-own: $what $name: created by this run without a recorded identity, and gone now" ;;
        *) echo "m0-own: $what $name may have been created by this run, but its identity was not recorded (custody unresolved, now $cur): not touched, not certified; remove it by hand once it is confirmed this run's" >&2; rc=1 ;;
      esac
    done <<< "$recs"
  fi
  for h in ${holders[@]+"${holders[@]}"}; do
    set -- $h
    if [ "$rc" = 0 ]; then
      stop_owned "$1" "$2" claim-holder
    else
      echo "m0-own: the claim is kept (claim holder pid $1): this run's resources above are not certified gone, so no other run may take its slots; once they are cleared, release it with: m0-own.sh teardown $w $tok $prefix" >&2
    fi
  done
  # A certified teardown says so itself, with this run's token: the judge
  # phase (v3_judgeable) judges a run only with WORK/teardown.certified
  # holding its token. Nothing is written when anything above is not
  # certified; a certification that cannot be written is not certified.
  if [ "$rc" = 0 ]; then
    { printf '%s\n' "$tok" > "$w/teardown.certified.tmp" && mv "$w/teardown.certified.tmp" "$w/teardown.certified"; } ||
      { echo "m0-own: the certification of $w cannot be written: not certified" >&2; rc=1; }
  fi
  # The leftover judged above is this run's prefix only; the machine's
  # totals are information, never judged (other runs own the rest).
  nc=0; for d in "$SYS"/nvme*; do [ -e "$d" ] && nc=$((nc + 1)); done
  echo "m0-own: machine totals (information, not judged): $nc NVMe controllers"
  exit $rc ;;
*) die "usage: claim | preflight | netns-up | cut | uncut | spawn | unit-exec | unit-exit | record | pause | continue | teardown" ;;
esac
