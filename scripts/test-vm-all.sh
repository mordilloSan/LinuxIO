#!/usr/bin/env bash
# make test-vm-all: the root suites and the browser specs on Ubuntu, Debian and
# Fedora, six runs of one build, ending with each one's result and time and
# the totals of the browser runs. See test-vm-all in mk/vm.mk for what it runs
# and why.
#
# On a host that plans six VMs or more (linuxio-vm.sh plan) the six go in two
# lanes side by side, each one distribution after another: the root suites on
# two VMs and the browser specs on the others, which get every VM once the
# suites are done. Each distribution has VMs of its own, so Debian's suites
# run beside Ubuntu's specs. A run is told how many VMs to take and picks
# free ones itself, so the lanes together never take more than the plan, and
# a VM another target holds is passed over. (Told which ones, a run failed at
# once when one was held, 2026-12-11.) Each run's output then goes to output.log in
# its folder, and the terminal shows a line as each starts and ends and, below
# them, one line for each run under way: how long it has run and the latest
# line of its output, drawn again every second. On a smaller host the six go
# one after another with their output on the terminal, each planning its own
# VMs.
# Usage: test-vm-all.sh REPO_ROOT LOG_DIR   (MAKE from the environment)
set -uo pipefail

repo_root="$1" log_dir="$2"
make_cmd="${MAKE:-make}"
shown="${log_dir#"$repo_root"/}"
vm_script="$repo_root/packaging/vm/linuxio-vm.sh"

# A host with no libvirt would fail all six the same way, after the build.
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

failed=0 stopped=0 lanes=1 planned=0
if [[ -t 1 && -z ${NO_COLOR:-} ]]; then ok=$'\e[32m✓\e[0m' bad=$'\e[31m✘\e[0m'; else ok=✓ bad=✘; fi
order=(ubuntu-backend ubuntu-browser debian-backend debian-browser fedora-backend fedora-browser)

# The name of the run $1 in the recap, such as "ubuntu  root suites".
name_of() {
	local label="browser specs"
	[[ $1 != *-backend ]] || label="root suites"
	printf '%-7s %-14s' "${1%-*}" "$label"
}

# The recap's lines of each run, and the runs to make: those the record does
# not hold.
declare -A lines=() seen=() told=()
todo=() suites=() specs=()
for run in "${order[@]}"; do
	if ((recording)) && passed="$(jq -er --arg run "$run" '(.[$run] // empty) | "\(.finished // "earlier") at \((.commit // "an unnamed commit")[0:8])"' <<<"$runs" 2>/dev/null)"; then
		lines[$run]="  $ok $(name_of "$run") kept, passed $passed"
		continue
	fi
	todo+=("$run")
	if [[ $run == *-backend ]]; then suites+=("$run"); else specs+=("$run"); fi
done

# run_one RUN VMS: one of the six, on VMS free VMs or, with none, on as many
# as it plans itself. What it tests was built before the lanes started
# (LINUXIO_VM_BUILT). Its exit code and the seconds it took go to RUN.result.
run_one() {
	local run=$1 vms=$2 logs="$log_dir/$1" distro=${1%-*} begun=$EPOCHSECONDS code=0
	if ! { rm -rf "$logs" && mkdir -p "$logs"; }; then
		echo "1 0" >"$log_dir/$run.result"
		return
	fi
	(
		((lanes == 1)) || exec >"$logs/output.log" 2>&1
		LINUXIO_VM_BUILT=1 LINUXIO_VM_RESULTS_DIR="$logs/results" "$make_cmd" --no-print-directory "test-vm-${run#*-}" \
			DISTRO="${distro#ubuntu}" LINUXIO_VM_LOG_DIR="$logs" ${vms:+"VMS=$vms"}
	) || code=$?
	echo "$code $((EPOCHSECONDS - begun))" >"$log_dir/$run.result"
}

# lane NAME RUN...: the runs of a lane, one after another, in a shell of its
# own. It takes Ctrl-C back, which a background command of a shell without job
# control ignores: the target running stops with it, and then the lane.
lane() {
	local name=$1 run vms
	shift
	trap 'stopped=1' INT
	for run in "$@"; do
		((stopped == 0)) || break
		vms=""
		if ((lanes == 2)); then
			if [[ $name == suites ]]; then
				vms=2
			elif [[ -s "$log_dir/suites.done" ]]; then
				vms=$planned
			else
				vms=$((planned - 2))
			fi
			echo "$EPOCHSECONDS $vms" >"$log_dir/$run.started"
		fi
		run_one "$run" "$vms"
	done
	echo ended >"$log_dir/$name.done"
}

# What two lanes show on the terminal comes from this shell alone, so the
# lines that stay and the status lines below them never cross: say prints
# lines that stay, and status draws one line for each run under way, over the
# ones it drew before. Without a terminal there are no status lines.
status_rows=0
say() {
	((status_rows == 0)) || printf '\e[%dA\e[J' "$status_rows"
	status_rows=0
	printf '%s\n' "$@"
}
status() {
	local run begun took last columns=80 line
	local -a rows=()
	[[ -t 1 ]] || return 0
	read -r _ columns < <(stty size </dev/tty 2>/dev/null) || true
	for run in "${todo[@]}"; do
		[[ -z ${seen[$run]:-} && -s "$log_dir/$run.started" ]] || continue
		read -r begun _ <"$log_dir/$run.started"
		took=$((EPOCHSECONDS - begun))
		# The latest line that is not a test's own output, without its colours.
		last="$(grep -av '^│' "$log_dir/$run/output.log" 2>/dev/null | tail -n 1 | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | tr -d '\r')"
		line="$(printf '  … %s %3dm %02ds  %s' "$(name_of "$run")" $((took / 60)) $((took % 60)) "$last")"
		# Cut to the terminal's width: a line that wraps would count as two.
		rows+=("${line:0:$((columns > 1 ? columns - 1 : 79))}")
	done
	((status_rows == 0)) || printf '\e[%dA\e[J' "$status_rows"
	status_rows=${#rows[@]}
	((status_rows == 0)) || printf '%s\n' "${rows[@]}"
}

# finish RUN: the recap's lines of a run that ended, and the record.
finish() {
	local run=$1 code took text part file total
	read -r code took <"$log_dir/$run.result"
	text="$(name_of "$run") $(printf '%3dm %02ds' $((took / 60)) $((took % 60)))"
	if ((code == 0)); then
		lines[$run]="  $ok $text"
		runs="$(jq -c --arg run "$run" --arg commit "$(git -C "$repo_root" rev-parse HEAD)" --arg finished "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson seconds "$took" \
			'.[$run] = {commit: $commit, finished: $finished, seconds: $seconds}' <<<"$runs" 2>/dev/null)"
	else
		failed=1
		lines[$run]="  $bad $text  $shown/$run/"
	fi
	for part in "specs test-vm-browser" "release-update test-vm-browser-release-update"; do
		read -r part file <<<"$part"
		total="$(grep -E '^[0-9]+ passed, ' "$log_dir/$run/$file.log" 2>/dev/null | tail -n 1)"
		[[ -n $total ]] || continue
		lines[$run]+=$'\n'"      $(printf '%-15s' "$part") $total"
		runs="$(jq -c --arg run "$run" --arg part "$part" --arg total "$total" 'if has($run) then .[$run][$part] = $total else . end' <<<"$runs" 2>/dev/null)"
	done
	((lanes == 1)) || say "${lines[$run]}"
	# Written as each one passes, so a later failure or Ctrl-C keeps it. The
	# write refuses a product that changed since the run began.
	if ((recording && code == 0)) && ! why="$(cd "$repo_root" && "$tested" write "$began" "$runs" 2>&1)"; then
		recording=0
		say "test-vm-all: this run is not recorded for a release: $why"
	fi
}

pids=()
if ((${#todo[@]})); then
	mkdir -p "$log_dir" || exit 1
	# Built once: two lanes that built in one checkout would replace files
	# under each other.
	"$make_cmd" --no-print-directory vm-all-build || {
		echo "test-vm-all: the build failed, so none of the runs was made" >&2
		exit 1
	}
	planned="$("$vm_script" plan)" || exit 1
	((planned < 6)) || lanes=2
	for run in "${todo[@]}"; do
		: >"$log_dir/$run.result"
		: >"$log_dir/$run.started"
	done
	: >"$log_dir/suites.done"
	# Ctrl-C reaches the targets running too; the lanes end once they stopped.
	trap 'stopped=1' INT
	if ((lanes == 2)); then
		echo "test-vm-all: $planned VMs at once: the root suites on 2, the browser specs on the other $((planned - 2)), and on all once the suites are done"
		echo "test-vm-all: each run's output is in output.log in its folder under $shown/"
		if ((${#suites[@]})); then
			lane suites "${suites[@]}" &
			pids+=("$!")
		else
			echo ended >"$log_dir/suites.done"
		fi
		if ((${#specs[@]})); then
			lane specs "${specs[@]}" &
			pids+=("$!")
		fi
	else
		lane all "${todo[@]}" &
		pids+=("$!")
	fi
fi
while ((${#pids[@]})); do
	alive=0
	for pid in "${pids[@]}"; do
		if kill -0 "$pid" 2>/dev/null; then alive=1; fi
	done
	for run in "${todo[@]}"; do
		if [[ -z ${told[$run]:-} && -s "$log_dir/$run.started" ]]; then
			told[$run]=1
			read -r _ vms <"$log_dir/$run.started"
			say "  – $(name_of "$run") started on $vms VMs"
		fi
		[[ -z ${seen[$run]:-} && -s "$log_dir/$run.result" ]] || continue
		seen[$run]=1
		finish "$run"
	done
	((lanes == 1)) || status
	((alive)) || break
	sleep 1
done
((status_rows == 0)) || say

recap=()
for run in "${order[@]}"; do
	recap+=("${lines[$run]:-  – $(name_of "$run") not run}")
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
