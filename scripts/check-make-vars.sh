#!/usr/bin/env bash
# make check-make-vars: the Makefile refuses a variable on the command line
# that is not in command_line_vars, so every one that a command line in the
# repository passes to make is held to that list here: in a workflow, a
# script, a recipe calling $(MAKE), a doc or a code comment. It also checks
# that make does refuse a name outside the list. A variable a tool adds by
# itself (CC and CXX from scan-build) is not seen here.
# Usage: check-make-vars.sh REPO_ROOT NAME...   (the accepted names; MAKE from the environment)
set -euo pipefail

repo_root="$1"
shift
make_cmd="${MAKE:-make}"
declare -A accepted=()
for name in "$@"; do
	accepted[$name]=1
done

# The files with a make command line in them, untracked ones included.
candidates='(^|[^A-Za-z0-9_./$-])(make|mk)[[:space:]]|\$\(MAKE\)|\$\{?(MAKE|make_cmd)\}?'
# FILE:LINE:NAME for each NAME=VALUE argument of a make command line: a line
# joined with the lines its trailing backslashes continue, from the word make
# (mk in lanes.sh, $(MAKE), $MAKE or $make_cmd) to the end of that command,
# with quoted text taken out, so CMD='env X=1 ...' passes CMD alone.
# shellcheck disable=SC2016 # an awk program, not shell
scan='{
	start = FNR
	s = $0
	while (s ~ /\\$/ && (getline next_line) > 0) s = substr(s, 1, length(s) - 1) " " next_line
	rest = s
	while (match(rest, /(^|[^A-Za-z0-9_.\/$-])(make|mk)[ \t]|\$\(MAKE\)[ \t]|"?\$\{?(MAKE|make_cmd)\}?"?[ \t]/)) {
		rest = substr(rest, RSTART + RLENGTH)
		tail = rest
		gsub(/\047[^\047]*\047/, "", tail)
		gsub(/"[^"]*"/, "", tail)
		if (match(tail, /[;&|#`)<>]/)) tail = substr(tail, 1, RSTART - 1)
		n = split(tail, words, /[ \t]+/)
		for (i = 1; i <= n; i++) {
			if (words[i] ~ /^[A-Za-z_][A-Za-z0-9_]*=/) {
				name = words[i]
				sub(/=.*/, "", name)
				print FILENAME ":" start ":" name
			}
		}
	}
}'

fail=0
while IFS=: read -r file line name; do
	[[ -z ${accepted[$name]:-} ]] || continue
	printf '%s:%s: %s is set on a make command line but is not in command_line_vars (Makefile)\n' "$file" "$line" "$name"
	fail=1
done < <(cd "$repo_root" && git grep --untracked -lIz -E "$candidates" | xargs -0 -r awk "$scan")

# The Makefile's own check: a name outside the list stops make, one in it does not.
bogus=LINUXIO_CHECK_MAKE_VARS_BOGUS
if out="$("$make_cmd" -s --no-print-directory -C "$repo_root" print-bin-dir "$bogus=1" 2>&1)"; then
	echo "make accepted $bogus on the command line: the check in the Makefile did not run"
	fail=1
elif [[ $out != *"unknown variable on the command line: $bogus"* ]]; then
	printf 'make refused %s=1, but not as an unknown variable:\n%s\n' "$bogus" "$out"
	fail=1
fi
if ! out="$("$make_cmd" -s --no-print-directory -C "$repo_root" print-bin-dir VMS=1 2>&1)"; then
	printf 'make refused VMS=1, which command_line_vars accepts:\n%s\n' "$out"
	fail=1
fi

if ((fail == 0)); then
	echo "✅ Every variable a make command line sets is in command_line_vars"
fi
exit "$fail"
