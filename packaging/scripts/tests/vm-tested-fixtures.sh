#!/usr/bin/env bash
# Fixture checks for scripts/vm-tested.sh, the record of the VM tests a
# release carries: in a throwaway git repository, only a release branch with
# everything committed is recorded, the commit that adds the record and a
# change to a doc or a spec keep it valid and keep its runs, and another
# branch, a change of the product or a missing run does not pass the check.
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
five='{"debian-backend":{},"debian-browser":{},"fedora-backend":{},"ubuntu-backend":{},"ubuntu-browser":{}}'
six='{"debian-backend":{},"debian-browser":{},"fedora-backend":{},"fedora-browser":{},"ubuntu-backend":{},"ubuntu-browser":{}}'

g init -q -b main
mkdir -p "$repo/packaging/vm" "$repo/docs" "$repo/frontend/src/test/vm"
echo one >"$repo/code"
echo one >"$repo/docs/feature.md"
echo one >"$repo/docs/THIRD_PARTY_NOTICES.md"
echo one >"$repo/frontend/src/test/vm/a.spec.ts"
g add -A
g commit -q -m first

refused "main is not a release branch" begin
g checkout -q -b dev/v1.2.3
echo stray >"$repo/stray"
refused "not committed" begin
rm "$repo/stray"
pass "only a release branch with everything committed is recorded"

began=$(tested begin)
tested same "$began"
[[ $(tested kept "$began") == '{}' ]] || fail "runs were kept with no record"
refused "there is no packaging/vm/tested.json" check dev/v1.2.3
tested write "$began" "$five"
[[ $(tested begin) == "$began" ]] || fail "a record not yet committed changed what a run tests"
refused "lacks fedora-browser" check dev/v1.2.3
pass "a record without all six runs is refused, and names the one missing"

g add packaging/vm/tested.json
echo two >"$repo/docs/feature.md"
echo two >"$repo/frontend/src/test/vm/a.spec.ts"
g commit -q -a -m "the record, a doc and a spec"
[[ $(tested begin) == "$began" ]] || fail "a doc or a spec changed what the product is"
[[ $(tested kept "$began") == "$five" ]] || fail "the runs that passed were not kept: $(tested kept "$began")"
tested write "$began" "$six"
g commit -q -a -m "the sixth run"
tested check dev/v1.2.3
pass "the record's commit and a change to a doc or a spec keep the runs that passed"

if tested write "$began" 'not json' >/dev/null 2>&1; then fail "a write with runs that are not JSON passed"; fi
tested check dev/v1.2.3
pass "a write that fails leaves the record as it was"

refused "is of dev/v1.2.3, not of dev/v1.2.4" check dev/v1.2.4
g checkout -q -b dev/v1.2.4
[[ $(tested kept "$began") == '{}' ]] || fail "runs of another branch were kept"
g checkout -q dev/v1.2.3
pass "a record of another branch is refused, and none of its runs is kept"

echo two >"$repo/docs/THIRD_PARTY_NOTICES.md"
g commit -q -a -m "the notices the build reads"
refused "the product changed after the runs" check dev/v1.2.3
g reset -q --hard HEAD~1
echo two >"$repo/code"
g commit -q -a -m second
refused "the product changed after the runs" check dev/v1.2.3
refused "the product changed while the run went on" same "$began"
refused "the product changed while the run went on" write "$began" "$six"
[[ $(tested kept "$(tested begin)") == '{}' ]] || fail "runs of another product were kept"
pass "a change of the product is refused and keeps no run"
