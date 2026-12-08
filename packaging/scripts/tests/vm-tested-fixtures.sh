#!/usr/bin/env bash
# Fixture checks for scripts/vm-tested.sh, the record of a full VM run a
# release carries: in a throwaway git repository, only a release branch with
# everything committed is recorded, the commit that adds the record keeps it
# valid, and another branch, a change of the code or a missing run does not
# pass the check.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VM_TESTED="${SCRIPT_DIR}/../../../scripts/vm-tested.sh"

fail() {
	echo "❌ $*" >&2
	exit 1
}

pass() {
	printf '   \033[1;32m✓\033[0m %s\n' "$1"
}

repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
g() { git -C "$repo" -c user.name=fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false "$@"; }
tested() { (cd "$repo" && bash "$VM_TESTED" "$@"); }
refused() {
	local said
	if said=$(tested "${@:2}"); then fail "expected a refusal with \"$1\", got success"; fi
	[[ $said == *"$1"* ]] || fail "expected a refusal with \"$1\", got: ${said}"
}
six='{"debian-backend":{},"debian-browser":{},"fedora-backend":{},"fedora-browser":{},"ubuntu-backend":{},"ubuntu-browser":{}}'

g init -q -b main
mkdir -p "$repo/packaging/vm"
echo one >"$repo/code"
g add code
g commit -q -m first

refused "main is not a release branch" begin
g checkout -q -b dev/v1.2.3
echo stray >"$repo/stray"
refused "not committed" begin
rm "$repo/stray"
pass "only a release branch with everything committed is recorded"

began=$(tested begin)
tested same "$began"
refused "there is no packaging/vm/tested.json" check dev/v1.2.3
tested write "$began" "$six"
[[ $(tested begin) == "$began" ]] || fail "a record not yet committed changed what a run tests"
g add packaging/vm/tested.json
g commit -q -m record
tested check dev/v1.2.3
pass "the commit that adds the record keeps it valid"

if tested write "$began" 'not json' >/dev/null 2>&1; then fail "a write with runs that are not JSON passed"; fi
tested check dev/v1.2.3
pass "a write that fails leaves the record as it was"

refused "is of dev/v1.2.3, not of dev/v1.2.4" check dev/v1.2.4
pass "a record of another branch is refused"

echo two >"$repo/code"
g commit -q -a -m second
refused "the code changed after the run" check dev/v1.2.3
refused "the code changed while the run went on" same "$began"
refused "the code changed while the run went on" write "$began" "$six"
pass "a change of the code after the run, or during it, is refused"

tested write "$(tested begin)" '{"ubuntu-backend":{}}'
refused "does not hold the six runs" check dev/v1.2.3
pass "a record without all six runs is refused"
