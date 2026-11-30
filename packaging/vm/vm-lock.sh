# shellcheck shell=bash
# The locks of the test VMs a target of mk/vm.mk acts on. The recipe sources
# this file and calls vm_lock or vm_keep_lock as its first line, ahead of the
# trap that stops the VMs, so a refused target stops nothing. They run in the
# recipe's own shell because the locks are held on descriptors that shell
# opens: they stay with it for the whole recipe. docs/development/development.md, "Test VM".
#
# Each VM is locked by its domain's name, so targets on different VMs, of any
# distribution or release, run side by side, and one on a VM another target
# holds is refused: it would revert, reboot or stop the VM under the first.
# The shell opens the lock file of every VM it may take (`locks` in
# linuxio-vm.sh) and the script takes the locks on those descriptors (`lock`,
# `pick`), keeps the VMs it holds in vm_set, closes the descriptors of the
# others and exports LINUXIO_VM_INDEX when it holds one. A lock file it cannot
# open refuses the target too. Starting a VM has a memory check of its own in
# the script (start_domain), and LINUXIO_VM_RUN, an ID for the target, is how
# the script tells a VM this target started before.
#
# Checkouts and worktrees from before the per-VM locks take
# ~/.cache/linuxio-vm/lock exclusively for every VM target. Every target here
# takes it shared, so an old target and a new one refuse each other and new
# ones run together. It can go once no checkout or worktree has the old
# mk/vm.mk.

# vm_lock SCRIPT lock N...: take the VMs N all or none.
# vm_lock SCRIPT pick WANT: pick free ones from 1 to MOST_VMS (pick in SCRIPT).
# Sets vm_set to the VMs taken; fails, saying why, when it takes none.
vm_lock() {
	local script=$1 mode=$2 want="" files n file fd pair
	local -a fds=()
	shift 2
	if [[ $mode == pick ]]; then
		want=$1
		set -- all
	fi
	mkdir -p "$HOME/.cache/linuxio-vm" || return 1
	exec 9>"$HOME/.cache/linuxio-vm/lock" || {
		echo "cannot open the lock $HOME/.cache/linuxio-vm/lock" >&2
		return 1
	}
	flock -n -s 9 || {
		echo "a VM target of a checkout without per-VM locks is running; wait for it to end" >&2
		return 1
	}
	files="$("$script" locks "$@")" || return 1
	while read -r n file; do
		exec {fd}>"$file" || {
			echo "cannot open the lock $file" >&2
			return 1
		}
		fds+=("$n:$fd")
	done <<<"$files"
	if [[ $mode == pick ]]; then
		vm_set="$("$script" pick "$want" "${fds[@]}")" || return 1
	else
		vm_set="$("$script" lock "${fds[@]}")" || return 1
	fi
	for pair in "${fds[@]}"; do
		if [[ " $vm_set " != *" ${pair%%:*} "* ]]; then
			fd=${pair#*:}
			exec {fd}>&-
		fi
	done
	[[ $vm_set == *" "* ]] || export LINUXIO_VM_INDEX=$vm_set
	unset LINUXIO_VM_NO_START
	export LINUXIO_VM_RUN="$$-$EPOCHREALTIME"
}

# vm_keep_lock SCRIPT N: make vm-ssh VM_KEEP=1 stops nothing, so on a running
# VM it takes no lock and may look into a VM another target holds; the script
# then refuses to start the VM should it stop meanwhile (LINUXIO_VM_NO_START).
# A VM that is off it starts, so then it takes the VM's lock like any target.
vm_keep_lock() {
	local script=$1
	if "$script" running; then
		unset LINUXIO_VM_RUN
		export LINUXIO_VM_NO_START=1
	else
		vm_lock "$script" lock "$2"
	fi
}
