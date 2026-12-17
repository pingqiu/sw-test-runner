#!/usr/bin/env bash
# Self-test of scripts/public-text-check.sh: a scratch repository holding one
# file per case; each category must be caught, the placeholders that replace
# them must pass, and a report must name the file, line and category only.
set -euo pipefail
check=$(cd "$(dirname "$0")/.." && pwd)/public-text-check.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0
cases=0

# run CONTENT PATH: commits one file to a fresh scratch repository and runs
# the check there; sets got (exit code) and out (stdout and stderr).
run() {
	local content=$1 path=$2
	rm -rf "$tmp/r"
	git init -q "$tmp/r"
	mkdir -p "$tmp/r/$(dirname "$path")"
	printf '%s\n' "$content" >"$tmp/r/$path"
	git -C "$tmp/r" add "$path"
	git -C "$tmp/r" -c user.name=t -c user.email=t@example.invalid commit -q -m case
	got=0
	out=$(cd "$tmp/r" && bash "$check" HEAD 2>&1) || got=$?
}

# expect WANT_EXIT NAME CONTENT [PATH]
expect() {
	local want=$1 name=$2 content=$3 path=${4:-file.md}
	cases=$((cases + 1))
	run "$content" "$path"
	if [[ $got != "$want" ]]; then
		echo "FAIL $name: exit $got, want $want"
		fail=1
	fi
}

# expect_report NAME CONTENT PATH WANT_LINE ABSENT: exit 1, the report holds
# WANT_LINE, and no text of the offending line (ABSENT) is echoed.
expect_report() {
	local name=$1 content=$2 path=$3 want=$4 absent=$5
	cases=$((cases + 1))
	run "$content" "$path"
	if [[ $got != 1 ]] || ! grep -q -x -F -- "$want" <<<"$out" || grep -q -F -- "$absent" <<<"$out"; then
		echo "FAIL $name: exit $got, output: $out"
		fail=1
	fi
}

expect 1 "a lab address" "ssh 192.168.1.184"
expect 1 "a Windows share path" 'see V:''/share/runs'
expect 1 "a backslash share path" 'V:''\share\runs\x'
expect 1 "another drive letter" 'copied to X:''/share/runs'
expect 1 "a chat message id" "approved in 6fedcba9876543210fedcba9"
expect 1 "an internal ruling id" "per r9.999zz"
expect 0 "a CI wrapper's dialled default (allowlisted for now)" 'M2="${TESTOPS_M2:-192.168.1.184}"' scripts/run-block-ci.sh
expect 1 "a lab address in another script" "ssh 192.168.1.184" scripts/other.sh
expect 1 "a lab address in a new CI wrapper script (not allowlisted)" 'ssh user@192.168.1.184' scripts/run-new-ci.sh
expect 0 "a lab address in a scenario (allowlisted for now)" "host: 192.168.1.184" scenarios/x.yaml
expect 0 "a lab address in a suite (allowlisted for now)" "host: 192.168.1.181" suites/x.yaml
expect 1 "a lab address outside the dialled paths" "ssh 192.168.1.184" docs/x.md
expect 0 "the phase-20 suite's evidence share (allowlisted for now)" "  save_to: V:""/share/sw-block-evidence/phase20-t6" suites/phase20-t6-stage0.yaml
expect 1 "a share path in another suite" "  save_to: V:""/share/x" suites/other.yaml
expect 1 "another share path in the allowlisted phase-20 suite" "  save_to: V:""/share/other/place" suites/phase20-t6-stage0.yaml
expect 1 "a ruling id in a scenario is still refused" "# per r9.999zz" scenarios/x.yaml
expect 1 "a chat id in the allowlisted suite is still refused" "# 6fedcba9876543210fedcba9" suites/phase20-t6-stage1.yaml
expect 0 "roles, placeholders and synthetic tokens" "the reviewer; ssh 198.51.100.184; /mnt/share/runs; token 0123456789abcdef01234567; sha 6a4bbb6b"
expect 0 "version numbers and review rounds" "weed 4.53; v1.1.5; r1 and R3 review rounds; r2.1"
expect_report "a lab-address report names file, line and category only" $'first line\nNEIGHBOUR-TEXT ssh 192.168.1.184 MORE-TEXT' docs/x.md "docs/x.md:2: lab-address" "NEIGHBOUR-TEXT"
expect_report "a pinned-share report names file, line and category only" "  save_to: V:""/share/other NEIGHBOUR-TEXT" suites/phase20-t6-stage0.yaml "suites/phase20-t6-stage0.yaml:1: share-path" "NEIGHBOUR-TEXT"
# A path holding ':' (staged without a working-tree file: some file
# systems refuse the name, so NTFS path protection is off for it) is
# reported whole.
cases=$((cases + 1))
rm -rf "$tmp/r"
git init -q "$tmp/r"
blob=$(printf 'ssh 192.168.1.184\n' | git -C "$tmp/r" hash-object -w --stdin)
git -C "$tmp/r" -c core.protectNTFS=false update-index --add --cacheinfo "100644,$blob,docs/a:b.md"
git -C "$tmp/r" -c core.protectNTFS=false -c user.name=t -c user.email=t@example.invalid commit -q -m case
got=0
out=$(cd "$tmp/r" && bash "$check" HEAD 2>&1) || got=$?
if [[ $got != 1 ]] || ! grep -q -x -F -- "docs/a:b.md:1: lab-address" <<<"$out"; then
	echo "FAIL a path holding a colon is reported whole: exit $got, output: $out"
	fail=1
fi
expect_report "a message-id report does not echo the id" "see 6fedcba9876543210fedcba9 here" file.md "file.md:1: message-id" "6fedcba9"

if ((fail == 0)); then echo "public-text-check: $cases cases ok"; fi
exit "$fail"
