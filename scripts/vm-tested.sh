#!/usr/bin/env bash
# The record of the VM tests that a release carries: the branch, a hash of
# the product that was tested and the six runs of make test-vm-all that
# passed on it. test-vm-all writes it, run by run; the release pull request's
# vm-tests check and the release workflow read it. See
# docs/development/releases.md, "The VM test record".
# Run in the repository. A refusal is one line on stdout and exit 1.
#   vm-tested.sh begin              the hash of the product a run starting now tests
#   vm-tested.sh same CODE          pass while a run that began at CODE still tests it
#   vm-tested.sh kept CODE          the runs the record holds for this branch and CODE, as JSON
#   vm-tested.sh write CODE RUNS    write the record: RUNS passed on CODE
#   vm-tested.sh check BRANCH       pass when the record is of BRANCH and HEAD's product and holds the six runs
set -euo pipefail

record=packaging/vm/tested.json
runs='["debian-backend","debian-browser","fedora-backend","fedora-browser","ubuntu-backend","ubuntu-browser"]'
# What no package holds and no run is a test of: the docs, the specs, the rig
# (the record is in its folder) and the record's own scripts. A change there
# leaves the runs that passed standing.
apart='docs/ AGENTS.md frontend/src/test/vm/ packaging/vm/ scripts/test-vm-all.sh scripts/vm-tested.sh packaging/scripts/tests/vm-tested-fixtures.sh'
# The one doc the build reads, into the notices a package installs.
built=docs/THIRD_PARTY_NOTICES.md

cd "$(git rev-parse --show-toplevel)"

refuse() {
	echo "$*"
	exit 1
}

# Every file of HEAD that is part of the product. Paths are quoted one way
# whatever the git configuration, so the owner's machine and a runner give
# one answer.
code() {
	git -c core.quotePath=true ls-tree -r HEAD | awk -F'\t' -v apart="$apart" -v built="$built" '
		BEGIN { n = split(apart, prefix, " ") }
		$2 != built { for (i = 1; i <= n; i++) if (index($2, prefix[i]) == 1) next }
		{ print }' | sha256sum | cut -d' ' -f1
}

# Only a run of a release branch with everything committed tested what HEAD holds.
recordable() {
	local branch
	branch="$(git branch --show-current)"
	[[ $branch =~ ^dev/v[0-9]+\.[0-9]+\.[0-9]+$ ]] || refuse "${branch:-a detached HEAD} is not a release branch (dev/vX.Y.Z)"
	[[ -z $(git status --porcelain --untracked-files=normal -- . ":(exclude)$record") ]] || refuse "the tree has changes that are not committed"
	command -v jq >/dev/null || refuse "jq, which writes the record, is not installed"
}

same() {
	recordable
	[[ $(code) == "$1" ]] || refuse "the product changed while the run went on"
}

case "${1:-}" in
begin)
	recordable
	code
	;;
same)
	same "$2"
	;;
kept)
	# A record of another branch or product, or one that cannot be read, keeps nothing.
	jq -c --arg branch "$(git branch --show-current)" --arg code "$2" --argjson runs "$runs" \
		'if .branch == $branch and .code == $code then (.runs // {}) | with_entries(select(.key as $run | $runs | index($run))) else {} end' \
		"$record" 2>/dev/null || echo '{}'
	;;
write)
	same "$2"
	# Read whole first: a jq that fails leaves the record there is as it was.
	text="$(jq -n --arg branch "$(git branch --show-current)" --arg code "$2" --argjson runs "$3" \
		'{branch: $branch, code: $code, runs: $runs}')"
	printf '%s\n' "$text" >"$record"
	;;
check)
	branch="$2"
	how="run make test-vm-all on $branch with everything committed, and commit the $record it writes"
	[[ -f $record ]] || refuse "there is no $record: $how"
	of="$(jq -r '.branch // "no branch"' "$record")"
	[[ $of == "$branch" ]] || refuse "$record is of $of, not of $branch: $how"
	[[ $(jq -r '.code // ""' "$record") == "$(code)" ]] || refuse "the product changed after the runs $record is of: $how"
	lacks="$(jq -r --argjson runs "$runs" '$runs - ((.runs // {}) | keys) | join(", ")' "$record")"
	[[ -z $lacks ]] || refuse "$record lacks $lacks: run make test-vm-all on $branch again, which makes only the runs that are missing, and commit the record"
	;;
*)
	sed -n '2,12s/^# \{0,1\}//p' "$0" >&2
	exit 2
	;;
esac
