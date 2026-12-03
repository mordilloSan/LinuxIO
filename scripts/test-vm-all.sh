#!/usr/bin/env bash
# make test-vm-all: Ubuntu's root suites and browser specs, then Fedora's, one
# target after another, ending with each one's result and time and the totals
# of the browser runs. See test-vm-all in mk/vm.mk for what it runs and why.
# Usage: test-vm-all.sh REPO_ROOT LOG_DIR   (MAKE from the environment)
set -uo pipefail

repo_root="$1" log_dir="$2"
make_cmd="${MAKE:-make}"
shown="${log_dir#"$repo_root"/}"

# A host with no libvirt would fail all four the same way, each after its build.
"$make_cmd" --no-print-directory check-vm-host || exit 1

failed=0 stopped=0 recap=()
if [[ -t 1 && -z ${NO_COLOR:-} ]]; then ok=$'\e[32m✓\e[0m' bad=$'\e[31m✘\e[0m'; else ok=✓ bad=✘; fi
# Ctrl-C reaches the target running too; the loop ends once it has stopped.
trap 'stopped=1' INT
for run in "ubuntu backend root suites" "ubuntu browser browser specs" "fedora backend root suites" "fedora browser browser specs"; do
	read -r distro kind label <<<"$run"
	name="$(printf '%-7s %-14s' "$distro" "$label")"
	if ((stopped)); then
		recap+=("  – $name not run")
		continue
	fi
	logs="$log_dir/$distro-$kind"
	rm -rf "$logs" && mkdir -p "$logs" || exit 1
	begun=$EPOCHSECONDS code=0
	LINUXIO_VM_RESULTS_DIR="$logs/results" "$make_cmd" --no-print-directory "test-vm-$kind" DISTRO="${distro#ubuntu}" LINUXIO_VM_LOG_DIR="$logs" || code=$?
	took=$((EPOCHSECONDS - begun))
	line="$name $(printf '%3dm %02ds' $((took / 60)) $((took % 60)))"
	if ((code == 0)); then
		recap+=("  $ok $line")
	else
		failed=1
		recap+=("  $bad $line  $shown/$distro-$kind/")
	fi
	for log in "specs test-vm-browser" "release-update test-vm-browser-release-update"; do
		read -r part file <<<"$log"
		total="$(grep -E '^[0-9]+ passed, ' "$logs/$file.log" 2>/dev/null | tail -n 1)"
		[[ -z $total ]] || recap+=("      $(printf '%-15s' "$part") $total")
	done
done
printf '%s\n' "" "test-vm-all, logs in $shown/" "${recap[@]}"
((stopped == 0)) || exit 130
exit "$failed"
