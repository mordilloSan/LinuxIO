#!/usr/bin/env bash
# The record of a full make test-vm-all run that a release carries: the branch
# and the code that were tested and the six runs that passed. test-vm-all
# writes it; the release pull request's vm-tests check and the release
# workflow read it. See docs/development/releases.md, "The VM test record".
# Run in the repository. A refusal is one line on stdout and exit 1.
#   vm-tested.sh begin              the hash of the code a run starting now tests
#   vm-tested.sh same CODE          pass while a run that began at CODE still tests it
#   vm-tested.sh write CODE RUNS    write the record of a run that began at CODE
#   vm-tested.sh check BRANCH       pass when the record is of BRANCH and of HEAD's code
set -euo pipefail

record=packaging/vm/tested.json
runs='["debian-backend","debian-browser","fedora-backend","fedora-browser","ubuntu-backend","ubuntu-browser"]'

cd "$(git rev-parse --show-toplevel)"

refuse() {
	echo "$*"
	exit 1
}

# Every file of HEAD but the record, so the commit that adds the record
# leaves the hash as it was. Paths are quoted one way whatever the git
# configuration, so the owner's machine and a runner give one answer.
code() {
	git -c core.quotePath=true ls-tree -r HEAD | awk -F'\t' -v record="$record" '$2 != record' | sha256sum | cut -d' ' -f1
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
	[[ $(code) == "$1" ]] || refuse "the code changed while the run went on"
}

case "${1:-}" in
begin)
	recordable
	code
	;;
same)
	same "$2"
	;;
write)
	same "$2"
	# Read whole first: a jq that fails leaves the record there is as it was.
	text="$(jq -n --arg branch "$(git branch --show-current)" --arg commit "$(git rev-parse HEAD)" --arg code "$2" \
		--arg finished "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson runs "$3" \
		'{branch: $branch, commit: $commit, code: $code, finished: $finished, runs: $runs}')"
	printf '%s\n' "$text" >"$record"
	;;
check)
	branch="$2"
	how="run make test-vm-all on $branch with everything committed, and commit the $record it writes"
	[[ -f $record ]] || refuse "there is no $record: $how"
	of="$(jq -r '.branch // "no branch"' "$record")"
	[[ $of == "$branch" ]] || refuse "$record is of $of, not of $branch: $how"
	[[ $(jq -r '.code // ""' "$record") == "$(code)" ]] || refuse "the code changed after the run $record is of: $how"
	jq -e --argjson runs "$runs" '(.runs | keys) == $runs' "$record" >/dev/null || refuse "$record does not hold the six runs: $how"
	;;
*)
	sed -n '2,10s/^# \{0,1\}//p' "$0" >&2
	exit 2
	;;
esac
