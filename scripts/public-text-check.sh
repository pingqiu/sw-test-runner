#!/usr/bin/env bash
# Catches a few generic kinds of internal text in the repository's tracked
# files: lab LAN addresses (RFC 1918 192.168.x.x) outside the paths runs
# dial, drive-letter share paths, chat message ids (24 hex digits with a
# current timestamp prefix, 6...) and ruling ids
# (rN.NNN). It does not know internal names; exact names are checked outside
# the repository. Use roles ("the reviewer"), documentation addresses
# (RFC 5737, e.g. 198.51.100.x) and placeholders (/mnt/share) instead.
#
# Usage: public-text-check.sh [TREE]   (default HEAD; any git tree-ish)
# Exit 0: clean. Exit 1: at least one hit. Exit 2: usage or git error.
# Each hit is reported as PATH:LINE: CATEGORY, never with the line's text.
set -euo pipefail
tree=${1:-HEAD}
git rev-parse -q --verify "$tree^{tree}" >/dev/null || { echo "public-text: unknown tree $tree" >&2; exit 2; }

# Lab addresses are allowed, for now, where runs dial them: scenarios,
# suites, the example scenarios, the CI wrapper scripts' defaults, the
# controller's dashboard default and the docs site's wiki links. They become
# required run parameters in a later change.
lab_allow=('scenarios/**' 'suites/**' 'examples/v3-testops/scenarios/**'
	'scripts/run-block-ci.sh' 'scripts/run-rdma-ci.sh' 'scripts/run-s3-ci.sh' 'scripts/run-vfs-ci.sh'
	'scripts/testops-ci-worker.sh' 'cmd/testops-controller/main.go' 'mkdocs.yml')
# The two phase-20 suites write their evidence to the lab share: that one
# line is allowed there, for now. Any other share path is refused.
share_allow=('suites/phase20-t6-stage0.yaml' 'suites/phase20-t6-stage1.yaml')
share_pinned='  save_to: V:''/share/sw-block-evidence/phase20-t6'
self=(':(exclude)scripts/public-text-check.sh' ':(exclude)scripts/tests/test_public_text_check.sh')

hit=0
# report CATEGORY: reads "TREE:PATH:LINE:TEXT" lines, prints PATH:LINE only.
report() {
	local cat=$1 line rest path n
	while IFS= read -r line; do
		rest=${line#*:}
		path=${rest%%:*}
		rest=${rest#*:}
		n=${rest%%:*}
		echo "$path:$n: $cat"
		hit=1
	done
}

# scan CATEGORY PATTERN FILTER PATHSPEC...: hits of PATTERN, minus lines
# whose text equals FILTER exactly (when FILTER is not empty).
scan() {
	local cat=$1 pat=$2 filter=$3 out rc=0
	shift 3
	out=$(git grep -I -n -i -E "$pat" "$tree" -- "$@") || rc=$?
	[ "$rc" -le 1 ] || { echo "public-text: git grep failed ($rc)" >&2; exit 2; }
	[ -n "$out" ] || return 0
	if [ -n "$filter" ]; then
		out=$(printf '%s\n' "$out" | awk -v f="$filter" '{ s=$0; sub(/^[^:]*:[^:]*:[0-9]+:/, "", s); if (s != f) print }')
	fi
	[ -n "$out" ] || return 0
	report "$cat" <<<"$out"
}

lab_excl=()
for p in "${lab_allow[@]}"; do lab_excl+=(":(exclude,glob)$p"); done
share_excl=()
for p in "${share_allow[@]}"; do share_excl+=(":(exclude)$p"); done

scan lab-address '192\.168\.[0-9]+\.[0-9]+' '' . "${self[@]}" "${lab_excl[@]}"
scan share-path '[A-Za-z]:[/\\]+share' '' . "${self[@]}" "${share_excl[@]}"
scan share-path '[A-Za-z]:[/\\]+share' "$share_pinned" "${share_allow[@]}"
scan message-id '\b6[0-9a-f]{23}\b' '' . "${self[@]}"
scan ruling-id '\br[0-9]\.[0-9]{3,}[a-z]*\b' '' . "${self[@]}"

if [ "$hit" -eq 1 ]; then
	echo "public-text: internal text found at the lines above; replace it with roles, documentation addresses or placeholders" >&2
	exit 1
fi
echo "public-text: clean"
