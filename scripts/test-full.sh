#!/usr/bin/env bash
# make test-full: make test, the browser tests, the assistant agent install
# test and test-vm-all one after another, ending with each one's result and
# time, also kept in LOG_DIR/recap.log. See test-full in mk/quality.mk for
# what it runs and why.
# Usage: test-full.sh REPO_ROOT LOG_DIR BROWSER_LOG AGENT_LOG VM_ALL_LOGS BUILD
#   (MAKE from the environment; BUILD names the version and commit in recap.log)
set -uo pipefail

repo_root="$1" log_dir="$2" browser_log="$3" agent_log="$4" vm_all_logs="$5" build="$6"
make_cmd="${MAKE:-make}"
shown() { printf '%s' "${1#"$repo_root"/}"; }

# What two of the four need and no target installs unasked: Playwright's
# Chromium and libvirt for the test VMs. Both checks run, so every lack is
# named at once, before anything is built and before the last run's logs go.
if ! "$make_cmd" --no-print-directory -k check-frontend-browser check-vm-host; then
	echo "❌ test-full did not start: this host lacks the above" >&2
	exit 1
fi

failed=0 stopped=0 recap=() started="$(date '+%F %T')"
if [[ -t 1 && -z ${NO_COLOR:-} ]]; then ok=$'\e[32m✓\e[0m' bad=$'\e[31m✘\e[0m'; else ok=✓ bad=✘; fi
# Ctrl-C reaches the target running too; the loop ends once it has stopped.
trap 'stopped=1' INT
rm -rf "$log_dir" && mkdir -p "$log_dir" || exit 1
for target in test test-frontend-browser test-assistant-agent-integration test-vm-all; do
	name="$(printf '%-33s' "$target")"
	if ((stopped)); then
		recap+=("  – $name not run")
		continue
	fi
	case $target in
	test) log="$(shown "$log_dir")/test.log" ;;
	test-frontend-browser) log="$(shown "$browser_log")" ;;
	test-assistant-agent-integration) log="$(shown "$agent_log")" ;;
	test-vm-all) log="$(shown "$vm_all_logs")/" ;;
	esac
	begun=$EPOCHSECONDS code=0
	if [[ $target == test ]]; then
		"$make_cmd" --no-print-directory test 2>&1 | tee "$log_dir/test.log" || code=$?
	else
		"$make_cmd" --no-print-directory "$target" || code=$?
	fi
	took=$((EPOCHSECONDS - begun))
	line="$name $(printf '%3dm %02ds' $((took / 60)) $((took % 60)))  $log"
	if ((code == 0)); then
		recap+=("  $ok $line")
	else
		failed=1
		recap+=("  $bad $line")
	fi
done
printf '%s\n' "" "test-full" "${recap[@]}"
printf '%s\n' "test-full of $build, started $started, ended $(date '+%F %T')" "${recap[@]}" |
	sed 's/\x1b\[[0-9;]*m//g' >"$log_dir/recap.log"
echo "recap kept in $(shown "$log_dir")/recap.log"
((stopped == 0)) || exit 130
exit "$failed"
