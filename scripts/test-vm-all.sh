#!/usr/bin/env bash
# make test-vm-all: Ubuntu's root suites and browser specs, then Debian's, then
# Fedora's, one target after another, ending with each one's result and time and the totals
# of the browser runs. See test-vm-all in mk/vm.mk for what it runs and why.
# Usage: test-vm-all.sh REPO_ROOT LOG_DIR   (MAKE from the environment)
set -uo pipefail

repo_root="$1" log_dir="$2"
make_cmd="${MAKE:-make}"
shown="${log_dir#"$repo_root"/}"

# A host with no libvirt would fail all six the same way, each after its build.
"$make_cmd" --no-print-directory check-vm-host || exit 1

# A run of a release branch with everything committed is recorded for the
# release, and the runs the record already holds for this product are not
# made again (docs/development/releases.md, "The VM test record").
tested="$repo_root/scripts/vm-tested.sh" runs='{}' recording=0
if began="$(cd "$repo_root" && "$tested" begin)"; then
	recording=1
	runs="$(cd "$repo_root" && "$tested" kept "$began")"
	[[ $runs == '{}' ]] || echo "test-vm-all: the record holds $(jq -r 'keys | join(", ")' <<<"$runs") for this product; running the rest"
else
	echo "test-vm-all: this run is not recorded for a release: $began"
fi

failed=0 stopped=0 recap=() before=
if [[ -t 1 && -z ${NO_COLOR:-} ]]; then ok=$'\e[32m✓\e[0m' bad=$'\e[31m✘\e[0m'; else ok=✓ bad=✘; fi
# Ctrl-C reaches the target running too; the loop ends once it has stopped.
trap 'stopped=1' INT
for run in "ubuntu backend root suites" "ubuntu browser browser specs" "debian backend root suites" "debian browser browser specs" "fedora backend root suites" "fedora browser browser specs"; do
	read -r distro kind label <<<"$run"
	name="$(printf '%-7s %-14s' "$distro" "$label")"
	if ((stopped)); then
		recap+=("  – $name not run")
		continue
	fi
	if ((recording)) && passed="$(jq -er --arg run "$distro-$kind" '(.[$run] // empty) | "\(.finished // "earlier") at \((.commit // "an unnamed commit")[0:8])"' <<<"$runs" 2>/dev/null)"; then
		recap+=("  $ok $name kept, passed $passed")
		continue
	fi
	# A VM that is shut off keeps what its data disks hold on the tmpfs, and
	# the VMs of three distributions together fill it: the VMs of the one
	# before are reverted, which makes their data disks new. Before the first
	# run it is the VMs of both others, which an earlier run may have left full.
	if [[ $before != "$distro" ]]; then
		for other in ${before:-ubuntu debian fedora}; do
			[[ $other != "$distro" ]] || continue
			said="$("$make_cmd" --no-print-directory vm-reset DISTRO="${other#ubuntu}" 2>&1)" || [[ $said == *"does not exist"* ]] ||
				echo "test-vm-all: $other's VMs were not reverted and still hold room on the data disks' tmpfs" >&2
		done
		if ((stopped)); then
			recap+=("  – $name not run")
			continue
		fi
	fi
	before=$distro
	# Each of the six builds what the tree holds as it starts.
	if ((recording)) && ! why="$(cd "$repo_root" && "$tested" same "$began" 2>&1)"; then
		recording=0
		echo "test-vm-all: this run is not recorded for a release: $why"
	fi
	logs="$log_dir/$distro-$kind"
	rm -rf "$logs" && mkdir -p "$logs" || exit 1
	begun=$EPOCHSECONDS code=0
	LINUXIO_VM_RESULTS_DIR="$logs/results" "$make_cmd" --no-print-directory "test-vm-$kind" DISTRO="${distro#ubuntu}" LINUXIO_VM_LOG_DIR="$logs" || code=$?
	took=$((EPOCHSECONDS - begun))
	line="$name $(printf '%3dm %02ds' $((took / 60)) $((took % 60)))"
	if ((code == 0)); then
		recap+=("  $ok $line")
		runs="$(jq -c --arg run "$distro-$kind" --arg commit "$(git -C "$repo_root" rev-parse HEAD)" --arg finished "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson seconds "$took" \
			'.[$run] = {commit: $commit, finished: $finished, seconds: $seconds}' <<<"$runs" 2>/dev/null)"
	else
		failed=1
		recap+=("  $bad $line  $shown/$distro-$kind/")
	fi
	for log in "specs test-vm-browser" "release-update test-vm-browser-release-update"; do
		read -r part file <<<"$log"
		total="$(grep -E '^[0-9]+ passed, ' "$logs/$file.log" 2>/dev/null | tail -n 1)"
		[[ -n $total ]] || continue
		recap+=("      $(printf '%-15s' "$part") $total")
		runs="$(jq -c --arg run "$distro-$kind" --arg part "$part" --arg total "$total" 'if has($run) then .[$run][$part] = $total else . end' <<<"$runs" 2>/dev/null)"
	done
	# Written as each one passes, so a later failure or Ctrl-C keeps it.
	if ((recording && code == 0)) && ! why="$(cd "$repo_root" && "$tested" write "$began" "$runs" 2>&1)"; then
		recording=0
		echo "test-vm-all: this run is not recorded for a release: $why"
	fi
done
printf '%s\n' "" "test-vm-all, logs in $shown/" "${recap[@]}"
((stopped == 0)) || exit 130
if ((recording)); then
	if why="$(cd "$repo_root" && "$tested" check "$(git -C "$repo_root" branch --show-current)" 2>&1)"; then
		echo "test-vm-all: packaging/vm/tested.json holds the six runs; commit it as it is"
	else
		echo "test-vm-all: $why"
	fi
fi
exit "$failed"
