#!/usr/bin/env bash
# Fixture checks for scripts/test-vm-all.sh, which runs the six VM test runs:
# against a make that only notes what it was asked and waits, a host that
# plans nine VMs gets two lanes side by side on named VMs, built once, with a
# failed run named in the recap, and a host that plans three gets the six one
# after another, each planning its own VMs. No VM is touched.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TEST_VM_ALL="${SCRIPT_DIR}/../../../scripts/test-vm-all.sh"

fail() {
	echo "❌ $*" >&2
	[[ ! -s ${out:-} ]] || sed 's/^/    /' "$out" >&2
	[[ ! -s ${TRACE:-} ]] || sed 's/^/    trace: /' "$TRACE" >&2
	exit 1
}

pass() {
	printf '   \033[1;32m✓\033[0m %s\n' "$1"
}

root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
mkdir -p "$root/packaging/vm" "$root/scripts"
out="$root/out" logs="$root/logs"
export TRACE="$root/trace"

# The rig's plan is what the fixture says, and nothing is recorded.
cat >"$root/packaging/vm/linuxio-vm.sh" <<'EOF'
#!/usr/bin/env bash
[[ $1 == plan ]] && cat "$(dirname "$0")/plan"
EOF
cat >"$root/scripts/vm-tested.sh" <<'EOF'
#!/usr/bin/env bash
echo "a fixture"
exit 1
EOF
# A root suites run takes a second and a browser run two, so the second
# browser run starts while the suites still go and the third after them.
cat >"$root/make" <<'EOF'
#!/usr/bin/env bash
target=$2 distro=ubuntu vms=its-own logs=""
for arg in "${@:3}"; do
	case $arg in
	DISTRO=?*) distro=${arg#DISTRO=} ;;
	VM=*) vms=${arg#VM=} ;;
	LINUXIO_VM_LOG_DIR=*) logs=${arg#LINUXIO_VM_LOG_DIR=} ;;
	esac
done
case $target in
check-vm-host) ;;
vm-all-build) echo "build" >>"$TRACE" ;;
test-vm-backend | test-vm-browser)
	run="$distro-${target#test-vm-}"
	echo "start $run on $vms built=${LINUXIO_VM_BUILT:-}" >>"$TRACE"
	if [[ $target == test-vm-backend ]]; then sleep 1; else sleep 2; fi
	[[ $target != test-vm-browser ]] || echo "7 passed, 0 skipped, 0 failed in 2s" >"$logs/test-vm-browser.log"
	echo "end $run" >>"$TRACE"
	[[ $run != "${FAIL:-}" ]]
	;;
*) exit 2 ;;
esac
EOF
chmod +x "$root/packaging/vm/linuxio-vm.sh" "$root/scripts/vm-tested.sh" "$root/make"

# all PLAN: the script's exit code for a host that plans PLAN VMs.
all() {
	local code=0
	echo "$1" >"$root/packaging/vm/plan"
	: >"$TRACE"
	MAKE="$root/make" bash "$TEST_VM_ALL" "$root" "$logs" >"$out" 2>&1 || code=$?
	echo "$code"
}
has() { grep -qF -- "$1" "$2" || fail "expected \"$1\" in ${2##*/}"; }
line_of() { grep -nF -- "$1" "$TRACE" | head -n 1 | cut -d: -f1; }

[[ $(FAIL=debian-backend all 9) == 1 ]] || fail "a failed run did not fail test-vm-all"
[[ $(grep -c '^build$' "$TRACE") == 1 ]] || fail "the six were not built once"
[[ $(grep -c '^start .* built=1$' "$TRACE") == 6 ]] || fail "six runs with LINUXIO_VM_BUILT were expected"
for distro in ubuntu debian fedora; do has "start $distro-backend on 8 9 " "$TRACE"; done
has "start ubuntu-browser on 1 2 3 4 5 6 7 " "$TRACE"
has "start debian-browser on 1 2 3 4 5 6 7 " "$TRACE"
has "start fedora-browser on 1 2 3 4 5 6 7 8 9 " "$TRACE"
(($(line_of "start ubuntu-browser") < $(line_of "end ubuntu-backend"))) || fail "the browser specs did not start beside the root suites"
(($(line_of "start debian-backend") < $(line_of "end ubuntu-browser"))) || fail "Debian's root suites did not run beside Ubuntu's browser specs"
pass "a host that plans nine VMs runs two lanes of one build, the specs on every VM once the suites are done"

recap="$(sed -n '/^test-vm-all, logs in/,$p' "$out" | tail -n +2 | grep -v '^      ' | awk '{print $2 "-" $3}')"
[[ $recap == $'ubuntu-root\nubuntu-browser\ndebian-root\ndebian-browser\nfedora-root\nfedora-browser' ]] || fail "the recap is not the six in order: ${recap//$'\n'/ }"
has "✘ debian  root suites" "$out"
has "logs/debian-backend/" "$out"
[[ $(grep -c '✓' "$out") -ge 5 ]] || fail "five runs were expected to pass"
has "specs           7 passed, 0 skipped, 0 failed in 2s" "$out"
[[ -e "$logs/ubuntu-backend/output.log" ]] || fail "a lane's run kept no output.log"
pass "the recap holds the six in order, the failed one with its folder and the browser totals"

[[ $(all 3) == 0 ]] || fail "six passing runs failed test-vm-all"
[[ $(grep -c '^build$' "$TRACE") == 1 ]] || fail "the six were not built once"
order="$(grep '^start ' "$TRACE" | awk '{print $2 ":" $4}' | tr '\n' ' ')"
[[ $order == "ubuntu-backend:its-own ubuntu-browser:its-own debian-backend:its-own debian-browser:its-own fedora-backend:its-own fedora-browser:its-own " ]] ||
	fail "a host that plans three VMs did not run the six one after another: $order"
(($(line_of "end ubuntu-backend") < $(line_of "start ubuntu-browser"))) || fail "two runs went side by side on a small host"
pass "a host that plans three VMs runs the six one after another, each planning its own"

echo "✅ test-vm-all fixtures passed"
