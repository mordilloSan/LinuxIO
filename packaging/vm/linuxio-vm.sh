#!/usr/bin/env bash
# Disposable LinuxIO test VM on qemu:///system, driven by mk/vm.mk
# (docs/development/development.md, "Test VM"). It is hard-wired to the domain linuxio-e2e
# and its linuxio-e2e-* volumes in the linuxio-e2e pool, and never changes or
# deletes any other domain,
# volume or network; it reads the names of the
# running domains only to find the test VMs among them (check_memory). State
# (image cache, SSH key, login) lives in ~/.cache/linuxio-vm.
#
# LINUXIO_VM_DISTRO=fedora selects a VM on Fedora instead of Ubuntu, the
# default: the domain linuxio-e2e-fedora, its linuxio-e2e-fedora-* volumes and
# ~/.cache/linuxio-vm-fedora, beside Ubuntu's. A profile below holds what
# differs between distributions.
#
# LINUXIO_VM_RELEASE=noble selects a second Ubuntu VM on Ubuntu 24.04 for the
# root tests on an older kernel: the domain linuxio-e2e-noble, its
# linuxio-e2e-noble-* volumes and ~/.cache/linuxio-vm-noble, beside the first.
# With LINUXIO_VM_DISTRO=fedora, LINUXIO_VM_RELEASE=44 selects the previous
# Fedora release (linuxio-e2e-fedora44); LINUXIO_VM_DISTRO=debian selects
# Debian 13 (linuxio-e2e-debian). Both are there for the package's install,
# upgrade and removal on the releases the package names besides the default
# ones (docs/development/development.md, "Test VM").
#
# LINUXIO_VM_INDEX=2..9 selects one more VM of the same release, so the browser
# specs run on several at once: the domain linuxio-e2e-2, its volumes and
# ~/.cache/linuxio-vm-2 (linuxio-e2e-fedora-2 and ~/.cache/linuxio-vm-fedora-2
# on Fedora). It shares only the image cache with the first.
#
# Usage: linuxio-vm.sh create | ensure | prepare [BUILD_DIR] |
#        install BUILD_DIR | repo-publish BUILD_DIR VERSION [NOTE] | start |
#        ssh [COMMAND] | ip | password |
#        reboot | power-cut | off-for SECONDS | throttle DISK BYTES_PER_SEC |
#        nic-attach | nic-detach | nic-mac | scsi-attach | scsi-detach |
#        stop | reset | update | destroy | existing | locks N...|all |
#        lock N:FD... | pick WANT N:FD... | plan | fresh NAME | running | host-check |
#        test DIR [SUITE...] | each VMS COMMAND [ARGS]
set -euo pipefail

readonly DISTRO="${LINUXIO_VM_DISTRO:-ubuntu}"
# SEED_BASE gives each release ports of its own for the first-boot seed, VM N
# taking SEED_BASE+N, so first boots of any VMs can run side by side.
case "${DISTRO}/${LINUXIO_VM_RELEASE:-}" in
ubuntu/ | ubuntu/resolute) readonly RELEASE=resolute VERSION=26.04 FIRST_DOMAIN=linuxio-e2e SEED_BASE=8398 ;;
ubuntu/noble) readonly RELEASE=noble VERSION=24.04 FIRST_DOMAIN=linuxio-e2e-noble SEED_BASE=8408 ;;
# A Fedora release's Cloud Base images never change once it ships, so the
# version names the compose too; the first boot upgrades the packages.
fedora/ | fedora/45) readonly RELEASE=45 VERSION=45-1.4 FIRST_DOMAIN=linuxio-e2e-fedora SEED_BASE=8418 ;;
fedora/44) readonly RELEASE=44 VERSION=44-1.7 FIRST_DOMAIN=linuxio-e2e-fedora44 SEED_BASE=8428 ;;
# Debian's cloud images are rebuilt with each point release under the same
# name, as Ubuntu's are; the checksum is read again at every create.
debian/ | debian/trixie) readonly RELEASE=trixie VERSION=13 FIRST_DOMAIN=linuxio-e2e-debian SEED_BASE=8438 ;;
*)
	echo "linuxio-vm: unknown distribution '${DISTRO}' release '${LINUXIO_VM_RELEASE:-}' (ubuntu, with resolute or noble; fedora, with 45 or 44; or debian)" >&2
	exit 1
	;;
esac
# The profile: where the cloud image and its checksum file are published, the
# first-boot seed, the package manager, the packages the suites add, the
# script that assembles LinuxIO's package and the one that publishes it into
# a signed repository, with the tools both need (in the seed too; install and
# repo-publish add them to a VM made before they were), and where the
# distribution reads a repository's source file.
# Neither checksum file's signature is checked: it comes over HTTPS from the
# distribution's own server, and Fedora's image from one of its mirrors.
# Only Debian's profile sets a video device; the other images boot without one.
VIDEO_DEVICE=""
case $DISTRO in
ubuntu)
	readonly IMAGE_NAME="ubuntu-${VERSION}-server-cloudimg-amd64.img"
	readonly IMAGE_URL="https://cloud-images.ubuntu.com/releases/${RELEASE}/release/${IMAGE_NAME}"
	readonly SUMS_URL="https://cloud-images.ubuntu.com/releases/${RELEASE}/release/SHA256SUMS"
	readonly SEED_TEMPLATE=user-data.yaml.in PKG=apt
	# zram-tools is LinuxIO's first choice where it exists.
	readonly ZRAM_DEFAULT=zram-tools GENERATOR_PACKAGE=systemd-zram-generator
	# Docker's own packages, as LinuxIO's Capability Manager installs them
	# (use_docker_packages); the Debian and Fedora VMs keep their
	# distribution's Docker, so both are run.
	readonly DOCKER_SOURCE=docker
	readonly COMPOSE_PACKAGE=docker-compose-plugin BUILDX_PACKAGE=docker-buildx-plugin
	readonly PACKAGE_SCRIPT=package-deb.sh PACKAGE_TOOLS="debhelper apt-utils gnupg"
	readonly REPO_SCRIPT=repo-apt.sh REPO_FAMILY=apt REPO_SOURCE=linuxio.sources
	readonly REPO_SOURCE_DEST=/etc/apt/sources.list.d/linuxio.sources
	;;
debian)
	# The generic image, with the full kernel a server installs, not the
	# genericcloud one built for clouds.
	readonly IMAGE_NAME="debian-${VERSION}-generic-amd64.qcow2"
	readonly IMAGE_URL="https://cloud.debian.org/images/cloud/${RELEASE}/latest/${IMAGE_NAME}"
	readonly SUMS_URL="https://cloud.debian.org/images/cloud/${RELEASE}/latest/SHA512SUMS"
	readonly SEED_TEMPLATE=user-data.yaml.in PKG=apt
	# Its GRUB draws on gfxterm, and with no video device the VM resets at
	# every "Booting `Debian GNU/Linux'"; a VGA card with no display is enough.
	VIDEO_DEVICE="<video><model type='vga'/></video>"
	readonly ZRAM_DEFAULT=zram-tools GENERATOR_PACKAGE=systemd-zram-generator
	# Debian's docker-compose is Compose v2, the plugin included.
	readonly DOCKER_SOURCE=distribution
	readonly COMPOSE_PACKAGE=docker-compose BUILDX_PACKAGE=docker-buildx
	readonly PACKAGE_SCRIPT=package-deb.sh PACKAGE_TOOLS="debhelper apt-utils gnupg"
	readonly REPO_SCRIPT=repo-apt.sh REPO_FAMILY=apt REPO_SOURCE=linuxio.sources
	readonly REPO_SOURCE_DEST=/etc/apt/sources.list.d/linuxio.sources
	;;
fedora)
	readonly IMAGE_NAME="Fedora-Cloud-Base-Generic-${VERSION}.x86_64.qcow2"
	readonly IMAGE_URL="https://download.fedoraproject.org/pub/fedora/linux/releases/${RELEASE}/Cloud/x86_64/images/${IMAGE_NAME}"
	readonly SUMS_URL="https://dl.fedoraproject.org/pub/fedora/linux/releases/${RELEASE}/Cloud/x86_64/images/Fedora-Cloud-${VERSION}-x86_64-CHECKSUM"
	readonly SEED_TEMPLATE=user-data-fedora.yaml.in PKG=dnf
	# Fedora has no zram-tools; the image comes with zram-generator.
	readonly ZRAM_DEFAULT=zram-generator GENERATOR_PACKAGE=zram-generator
	readonly DOCKER_SOURCE=distribution
	readonly COMPOSE_PACKAGE=docker-compose BUILDX_PACKAGE=docker-buildx
	# The spec's systemd and SELinux macros, and what its %selinux_requires_min
	# asks rpmbuild for; then what signs the package and the repository.
	readonly PACKAGE_SCRIPT=package-rpm.sh PACKAGE_TOOLS="rpm-build systemd-rpm-macros selinux-policy-devel systemd-devel createrepo_c rpm-sign gnupg2"
	readonly REPO_SCRIPT=repo-rpm.sh REPO_FAMILY=rpm REPO_SOURCE=linuxio.repo
	readonly REPO_SOURCE_DEST=/etc/yum.repos.d/linuxio.repo
	;;
esac
readonly VIDEO_DEVICE
# The VM's signed package repository (repo-publish), PACKAGE_REPO/apt or
# PACKAGE_REPO/rpm, and the GnuPG home of its throwaway key in the VM user's
# home.
readonly PACKAGE_REPO=/srv/linuxio-repo REPO_GNUPGHOME=.linuxio-repository-gnupg
readonly INDEX="${LINUXIO_VM_INDEX:-1}"
if [[ ! $INDEX =~ ^[1-9]$ ]]; then
	echo "linuxio-vm: LINUXIO_VM_INDEX '${INDEX}' is not a number from 1 to 9" >&2
	exit 1
fi

# The domain of the VM numbered $1: the first has no number in its name.
domain_name() {
	if (($1 == 1)); then echo "$FIRST_DOMAIN"; else echo "${FIRST_DOMAIN}-$1"; fi
}

DOMAIN="$(domain_name "$INDEX")"
readonly DOMAIN
readonly VM_USER=linuxio-e2e
readonly VM_MEMORY_GIB=4 VM_VCPUS=4
# What the host keeps when VMs are counted against its free memory: the
# browsers of a run and whatever else grows while it lasts.
readonly HOST_RESERVE_MIB=1536
# What a run counts for a VM it takes, beyond the VM's memory: a running VM
# holds a little more than it was given, and the host's memory moves between
# the pick and the starts. With none, six VMs planned with the memory exactly
# there had the sixth refused at its start, 1.1 GiB short.
readonly VM_PLAN_MARGIN_MIB=512
# What a run that plans its own VMs takes of the host's threads (nproc:
# hyperthreads, not cores): PLAN_VMS for every PLAN_THREADS. The suites and
# the specs wait on reboots, throttled disks and timers, so a VM's 4 vCPUs
# share threads with another's, up to a point. Nine VMs on 12 threads kept the
# host 78 to 94% busy with a task waiting for a CPU 20 to 47% of the time and
# each file 14% longer than on six; one run of that passed whole (Fedora,
# 2026-12-10), and the next five failed 0, 1, 1, 7 and 4 tests, on waits and
# timeouts that a quiet host meets in time (2026-12-11). Eight on 12 still
# failed a different handful of waits in every full run (16, 5, 9 causes and
# 9 tests, 2026-12-11 to 13), and the browser specs alone on four passed all
# but one, which the rig caused (Fedora, 2026-12-14). One for every two
# threads, six on 12, is the plan.
readonly PLAN_VMS=1 PLAN_THREADS=2
# The VMs of a release are numbered 1 to 9.
readonly MOST_VMS=9
readonly SNAPSHOT=clean
# The snapshot of the build a browser run installed, which each of its spec
# files starts from (fresh).
readonly INSTALLED_SNAPSHOT=installed
# The pool of every disk of the test VMs, which scripts/setup-vm.sh defines on
# the folder make setup-vm was given (VM_POOL_DIR), where a drive kept for them
# is meant to be mounted: what a RAID sync, a balance or a replace writes stays
# off the host's own disk, and a full one pauses only the test VM that wrote.
readonly POOL=linuxio-e2e
# The libvirt network of the VM's network cards.
readonly NETWORK=default
readonly BASE_VOL="${DOMAIN}-base.qcow2"
readonly SYSTEM_VOL="${DOMAIN}-system.qcow2"
readonly DATA_VOLS=("${DOMAIN}-data1.qcow2" "${DOMAIN}-data2.qcow2" "${DOMAIN}-data3.qcow2" "${DOMAIN}-data4.qcow2")
# The guest's names of the data disks, in the order of DATA_VOLS.
readonly DATA_DEVS=(vdb vdc vdd vde)
readonly HOST_IP=192.168.122.1
readonly SEED_PORT=$((SEED_BASE + INDEX))
readonly SEED_URL="http://${HOST_IP}:${SEED_PORT}/"
# The state folder of the domain $1: SSH key, login, address, the ID of the
# target that last started it (run) and, while it holds a build install put
# there, the marker "installed".
state_of() { echo "${HOME}/.cache/linuxio-vm${1#linuxio-e2e}"; }
STATE="$(state_of "$DOMAIN")"
# The spec file that last started from the installed snapshot (fresh).
FRESH_FILE="${STATE}/spec-file"
readonly STATE
readonly IMAGE_DIR="${HOME}/.cache/linuxio-vm${FIRST_DOMAIN#linuxio-e2e}"
# The locks of the test VMs, one for each domain, which mk/vm.mk opens and
# lock and pick take (see there), and two short ones: "taking", held while a
# target takes its VMs, and "start", taken by every start of a test VM, of
# any release, around its memory check (start_domain).
readonly LOCK_DIR="${HOME}/.cache/linuxio-vm/locks"
readonly START_LOCK="${LOCK_DIR}/start"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
readonly REPO_ROOT
# Where `each` keeps the output of every VM, one file per VM and command.
readonly LOG_DIR="${LINUXIO_VM_LOG_DIR:-${REPO_ROOT}/.cache/test-logs}"
# Where `each` leaves the steps of the rows it drew, for the next `each` of the
# same make recipe to go on with them.
readonly ROWS="${LOG_DIR}/vm-rows"
# How wide a row may be: the terminal's width, read when `each` draws.
ROW_WIDTH=80
readonly SSH_OPTS=(
	-i "${STATE}/id_ed25519" -o IdentitiesOnly=yes -o BatchMode=yes
	-o UserKnownHostsFile="${STATE}/known_hosts" -o StrictHostKeyChecking=accept-new
	-o ConnectTimeout=5 -o ServerAliveInterval=15 -o LogLevel=ERROR
	# Fedora's sshd offers Kerberos, which a host's ssh_config may try first
	# and which waits on the host's name servers before the key is sent.
	-o PreferredAuthentications=publickey
	# The host's ssh_config may send the developer's LC_* to a VM without that locale.
	-o SetEnv=LC_ALL=C.UTF-8
)
SEED_PID=""
IP=""

say() { echo "linuxio-vm: $*" >&2; }

# A step of this VM, for `each` to show while it runs: "NAME run EPOCH" when it
# begins, "NAME ok SECONDS" when it ends. Without `each` nothing is written.
step_note() { [[ -z ${LINUXIO_VM_STATUS:-} ]] || echo "$*" >>"$LINUXIO_VM_STATUS"; }

# Runs FUNCTION [ARGS] as the step NAME. A failure exits the script as before;
# `each` then shows the step that was running as failed.
step() {
	local name=$1 begun=$SECONDS
	shift
	step_note "$name run $EPOCHSECONDS"
	"$@"
	step_note "$name ok $((SECONDS - begun))"
}

die() {
	say "$*"
	exit 1
}

v() { virsh -c qemu:///system "$@"; }

# Only virsh's own "failed to get domain" means there is none: any other error
# stops the script, since ensure deletes and creates again what it misses.
domain_exists() {
	local name=${1:-$DOMAIN} err
	err="$(v dominfo "$name" 2>&1 >/dev/null)" && return 0
	[[ $err == *"failed to get domain"* ]] && return 1
	die "cannot look up ${name}: ${err}"
}

domain_state() { v domstate "$DOMAIN" 2>/dev/null; }

# vol_exists POOL VOL
vol_exists() { v vol-info --pool "$1" "$2" >/dev/null 2>&1; }

# delete_vols POOL VOL... deletes those that exist.
delete_vols() {
	local pool=$1 vol
	shift
	for vol in "$@"; do
		if vol_exists "$pool" "$vol"; then v vol-delete --pool "$pool" "$vol" >/dev/null; fi
	done
}

# The data volumes that are missing, made blank; fails when none was.
make_data_vols() {
	local vol made=1
	for vol in "${DATA_VOLS[@]}"; do
		if vol_exists "$POOL" "$vol"; then continue; fi
		v vol-create-as "$POOL" "$vol" 8G --format qcow2 >/dev/null || die "cannot create ${vol} in the ${POOL} pool"
		made=0
	done
	return "$made"
}

# shellcheck disable=SC2029 # the caller's command is meant for the VM's shell
vm_ssh() { ssh "${SSH_OPTS[@]}" "${VM_USER}@${IP}" "$@"; }

# use_docker_packages gives a VM whose profile runs Docker's own packages
# (DOCKER_SOURCE=docker) and whose Docker is still the distribution's, one
# created before the seed installed them, Docker's: docker-ce with its
# Compose and buildx plugins, from Docker's convenience script as LinuxIO's
# Capability Manager installs them. The distribution's packages go first, so
# the script finds no Docker to warn about.
use_docker_packages() {
	[[ $DOCKER_SOURCE == docker ]] || return 0
	vm_ssh dpkg -s docker-ce >/dev/null 2>&1 </dev/null && return 0
	say "${DOMAIN}: replacing the distribution's Docker with Docker's own packages"
	vm_ssh sudo bash -s <<'DOCKER'
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get -o DPkg::Lock::Timeout=600 -y -qq remove docker.io docker-compose-v2 docker-buildx containerd runc
curl -fsSL https://get.docker.com | sh
DOCKER
}

# vm_install PACKAGE... installs packages in the VM with the profile's
# package manager.
vm_install() {
	case $PKG in
	apt) vm_ssh "sudo apt-get update -qq && sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq $*" </dev/null ;;
	dnf) vm_ssh "sudo dnf install -y -q $*" </dev/null ;;
	esac
}

# The addresses the default network's DHCP server leased to the domain, the
# one that last answered first. A boot whose initrd also took a lease (seen
# after a power cut mid device replace) leaves a dead address listed.
lease_ips() {
	local last=""
	[[ -f "${STATE}/ip" ]] && last="$(<"${STATE}/ip")"
	v domifaddr "$DOMAIN" | awk -v last="$last" '$3 == "ipv4" {
		sub(/\/.*/, "", $4)
		if ($4 == last) print $4; else rest = rest $4 "\n"
	} END { printf "%s", rest }'
}

# Sets IP to the leased address that answers SSH.
wait_for_ssh() {
	local deadline=$((SECONDS + $1))
	while true; do
		for IP in $(lease_ips); do
			if vm_ssh true </dev/null 2>/dev/null; then
				echo "$IP" >"${STATE}/ip"
				return
			fi
		done
		((SECONDS < deadline)) || die "no SSH to ${DOMAIN} within $1 seconds"
		sleep 3
	done
}

wait_for_shut_off() {
	local deadline=$((SECONDS + $1))
	until [[ "$(domain_state)" == "shut off" ]]; do
		((SECONDS < deadline)) || die "${DOMAIN} did not shut down within $1 seconds"
		sleep 2
	done
}

# Start the domain if needed and wait until it answers SSH; sets IP. With
# LINUXIO_VM_NO_START, which make vm-ssh VM_KEEP=1 sets when it found the VM
# running and so took no lock, it refuses to start one.
connect() {
	domain_exists || die "${DOMAIN} does not exist; run make vm-create"
	# QEMU pauses a domain whose write the host could not take, which here is
	# a disk on a full pool; a start of it only says it is active.
	[[ "$(domain_state)" != paused ]] ||
		die "${DOMAIN} is $(v domstate "$DOMAIN" --reason 2>/dev/null | head -n 1): the drive of the ${POOL} pool ($(v pool-dumpxml "$POOL" 2>/dev/null | sed -n 's:.*<path>\(.*\)</path>.*:\1:p')) is likely full of what other test VMs hold; make vm-reset (with DISTRO= for theirs) makes their data disks new"
	if [[ "$(domain_state)" != running ]]; then
		[[ -z ${LINUXIO_VM_NO_START:-} ]] || die "${DOMAIN} stopped, and this command holds no lock to start it; run it again"
		say "starting ${DOMAIN}"
		start_domain
	fi
	note_run
	wait_for_ssh 300
}

gib() { printf '%d.%d GiB' $(($1 / 1048576)) $(($1 % 1048576 * 10 / 1048576)); }

# MemAvailable, read from LINUXIO_VM_MEMINFO when it names a file in place of
# /proc/meminfo, to see a refusal without filling the host.
available_kib() {
	local meminfo=${LINUXIO_VM_MEMINFO:-/proc/meminfo} kib
	kib="$(awk '$1 == "MemAvailable:" { print $2 }' "$meminfo")"
	[[ $kib =~ ^[0-9]+$ ]] || die "no MemAvailable in ${meminfo}"
	echo "$kib"
}

# The running test VMs, of every distribution and release, a "NAME KIB" line
# each: what it was given and has not touched yet (its memory less its RSS),
# since it will, or all of it when libvirt does not say.
untouched() {
	local vm_kib=$((VM_MEMORY_GIB * 1048576)) list name stats state actual rss
	local -a names=()
	list="$(v list --name)" || die "cannot list the running domains"
	mapfile -t names <<<"$list"
	for name in "${names[@]}"; do
		[[ $name == linuxio-e2e || $name == linuxio-e2e-* ]] || continue
		if stats="$(v dommemstat "$name" 2>/dev/null)"; then
			read -r actual rss < <(awk '$1 == "actual" { a = $2 } $1 == "rss" { r = $2 } END { print a + 0, r + 0 }' <<<"$stats")
			((actual > 0)) || actual=$vm_kib
		else
			# Stopped or gone since the list, it holds nothing; still running
			# (libvirt busy), it counts whole.
			state="$(v domstate "$name" 2>&1)" || true
			[[ $state != "shut off" && $state != *"failed to get domain"* ]] || continue
			actual=$vm_kib rss=0
		fi
		echo "$name $((actual > rss ? actual - rss : 0))"
	done
}

# check_memory [RESTART]: before a test VM starts, the host needs its memory
# free and HOST_RESERVE_MIB more, or only its memory when RESTART is 1 (see
# start_domain). Free is MemAvailable less what the running test VMs have not
# touched yet (untouched).
check_memory() {
	local restart=${1:-0} vm_kib reserve_kib need_kib avail_kib given_kib=0 free_kib vms name kib why
	local -a running=()
	vm_kib=$((VM_MEMORY_GIB * 1048576))
	reserve_kib=$((restart ? 0 : HOST_RESERVE_MIB * 1024))
	need_kib=$((vm_kib + reserve_kib))
	avail_kib="$(available_kib)"
	vms="$(untouched)"
	while read -r name kib; do
		[[ -n $name ]] || continue
		running+=("$name")
		given_kib=$((given_kib + kib))
	done <<<"$vms"
	free_kib=$((avail_kib - given_kib))
	if ((free_kib < need_kib)); then
		why="${VM_MEMORY_GIB} GiB for the VM, $(gib "$reserve_kib") kept for the host"
		((restart == 0)) || why="${VM_MEMORY_GIB} GiB for the VM, which this target started before"
		die "not enough memory to start ${DOMAIN}: it needs $(gib "$need_kib") (${why}) and $(gib $((free_kib > 0 ? free_kib : 0))) is free ($(gib "$avail_kib") available less $(gib "$given_kib") that running test VMs were given and have not used yet); test VMs running: ${running[*]:-none}"
	fi
}

# mk/vm.mk gives each target an ID of its own, LINUXIO_VM_RUN, which the rig
# commands its specs run inherit. STATE/run keeps the ID of the target that
# last started the VM or found it running.
note_run() { [[ -z ${LINUXIO_VM_RUN:-} ]] || echo "$LINUXIO_VM_RUN" >"${STATE}/run"; }

# Starts the domain once check_memory finds room for it. The check and the
# start hold START_LOCK, which every start of a test VM takes, so two starts
# side by side (two targets, or the VMs of one each) never count the same
# memory: the second sees the first running with its memory untouched. A VM
# this target started before or found running (a power cut, an off-for, a
# boot after a spec powered it off, the reset before the release-update spec)
# needs only its own memory: the reserve went to the target's browsers, and
# the VM's memory was the target's already.
start_domain() {
	local restart=0
	if [[ -n ${LINUXIO_VM_RUN:-} && "$(cat "${STATE}/run" 2>/dev/null)" == "$LINUXIO_VM_RUN" ]]; then restart=1; fi
	mkdir -p "${START_LOCK%/*}"
	# Not for a VM made when the data disks were in its clean snapshot. The
	# definition lacks one when a reset or a new snapshot was cut before it put
	# them back.
	if has_clean_snapshot; then
		if make_data_vols; then
			say "${DOMAIN}: data disks it lacked were made blank; make vm-reset when it kept a pool on them"
		fi
		attach_data_disks
	fi
	(
		flock -w 120 7 || die "another test VM took more than 120 seconds to start"
		check_memory "$restart"
		v start "$DOMAIN" >/dev/null
	) 7>"$START_LOCK"
	note_run
}

stop_seed() {
	if [[ -n $SEED_PID ]]; then
		kill "$SEED_PID" 2>/dev/null || true
		wait "$SEED_PID" 2>/dev/null || true
		SEED_PID=""
	fi
}

# The cloud image, checked against the SHA-256 in the release's checksum file
# (Ubuntu's SHA256SUMS lines read "SUM *NAME", Fedora's CHECKSUM ones
# "SHA256 (NAME) = SUM"); a cached copy is reused while it still matches. The
# VMs of a release share the copy, so one create at a time looks at it, and
# keeps it locked on fd 8 until it has uploaded it: a create beside it that
# found a newer image would otherwise replace the file under the upload.
fetch_image() {
	local sum image="${IMAGE_DIR}/${IMAGE_NAME}"
	mkdir -p "$IMAGE_DIR"
	chmod 700 "$IMAGE_DIR"
	exec 8>"${IMAGE_DIR}/image.lock"
	flock 8
	sum="$(curl -fsSL "$SUMS_URL" | awk -v f="$IMAGE_NAME" '
		$2 == "*" f || $2 == f { print $1 }
		$1 == "SHA256" && $2 == "(" f ")" && $3 == "=" { print $4 }')"
	# Debian publishes SHA-512 sums only.
	local check
	if [[ $sum =~ ^[0-9a-f]{64}$ ]]; then
		check=sha256sum
	elif [[ $sum =~ ^[0-9a-f]{128}$ ]]; then
		check=sha512sum
	else
		die "${IMAGE_NAME} is not listed once in ${SUMS_URL}"
	fi
	if echo "${sum}  ${image}" | "$check" --check --status >/dev/null 2>&1; then return; fi
	say "downloading ${IMAGE_NAME}"
	curl -fL --progress-bar -o "${image}.part" "$IMAGE_URL"
	echo "${sum}  ${image}.part" | "$check" --check --status || die "${IMAGE_NAME} does not match ${SUMS_URL##*/}"
	mv "${image}.part" "$image"
}

write_seed() {
	local seed="${STATE}/seed" hash key
	hash="$(openssl passwd -6 -stdin <"${STATE}/password")"
	key="$(cat "${STATE}/id_ed25519.pub")"
	rm -rf "$seed"
	mkdir -p "$seed"
	printf 'instance-id: %s\nlocal-hostname: %s\n' "$DOMAIN" "$DOMAIN" >"${seed}/meta-data"
	# The seed's Docker lines end with the source they belong to: the
	# profile's are kept, the other's dropped.
	local drop="# distribution Docker"
	[[ $DOCKER_SOURCE == docker ]] || drop="# Docker's own packages"
	sed -e "s|@PASSWORD_HASH@|${hash}|" -e "s|@SSH_KEY@|${key}|" -e "s|@SEED_URL@|${SEED_URL}|" \
		-e "s|@COMPOSE_PACKAGE@|${COMPOSE_PACKAGE}|" -e "/${drop}\$/d" \
		"${REPO_ROOT}/packaging/vm/${SEED_TEMPLATE}" >"${seed}/user-data"
}

# cloud-init reads the seed over HTTP: the host has no ISO tools. The server
# runs only until the first boot finishes or this script exits.
start_seed() {
	python3 -m http.server --bind "$HOST_IP" --directory "${STATE}/seed" "$SEED_PORT" >"${STATE}/seed.log" 2>&1 &
	SEED_PID=$!
	local tries=0
	until curl -fsS -o /dev/null "${SEED_URL}meta-data" 2>/dev/null; do
		kill -0 "$SEED_PID" 2>/dev/null || die "seed server failed: $(cat "${STATE}/seed.log")"
		((++tries < 20)) || die "seed server did not answer on ${SEED_URL}"
		sleep 0.5
	done
}

# The data disks carry a serial, as real disks do, so udev gives each one an
# identity (ID_SERIAL, /dev/disk/by-id/virtio-linuxio-vdb): LinuxIO's hot spare
# and its automatic rebuild recognise a disk by it (docs/btrfs.md). It names
# the slot, not the volume, and is at most 20 bytes, virtio's limit.
serial_of() { echo "linuxio-$1"; }

# The OS id LinuxIO's VM pages read for a guest's logo (libvirt metadata, the
# same element a VM created in LinuxIO carries), so the VM cards show Ubuntu's
# or Fedora's mark instead of a plain screen.
readonly OS_METADATA="<metadata><linuxio xmlns='https://linuxio.local/libvirt/v1' os='${DISTRO}'/></metadata>"

# The definition of the data disk $1, 0 to 3. Zeroes written to it take no
# room (detect_zeroes), so the first sync of a RAID over blank members does
# not fill the pool with them.
data_disk_xml() {
	local path
	path="$(v vol-path --pool "$POOL" "${DATA_VOLS[$1]}")"
	echo "<disk type='file' device='disk'><driver name='qemu' type='qcow2' discard='unmap' detect_zeroes='unmap'/><source file='${path}'/><target dev='${DATA_DEVS[$1]}' bus='virtio'/><serial>$(serial_of "${DATA_DEVS[$1]}")</serial></disk>"
}

# Puts the data disks its definition lacks into the stopped domain. Each
# takes the PCIe root port it had when the domain was defined with them, the
# lowest free one, so the guest's names and the free port of a hot plug stay.
attach_data_disks() {
	local i have
	have="$(v domblklist "$DOMAIN" --inactive)" || die "cannot list the disks of ${DOMAIN}"
	for i in "${!DATA_VOLS[@]}"; do
		if grep -q "^ *${DATA_DEVS[i]} " <<<"$have"; then continue; fi
		v attach-device "$DOMAIN" /dev/stdin --config >/dev/null <<<"$(data_disk_xml "$i")"
	done
}

# take_snapshot NAME DESCRIPTION takes the snapshot NAME of the stopped domain,
# in place of the one it has, with the data disks out of its definition, and
# puts them back. A snapshot inside a data disk would go when a reset makes
# the disk new and the revert would fail for the lack of it, and libvirt takes
# an internal snapshot of every disk of the definition or of none. A revert
# therefore brings back a definition without them (revert_to). Between the
# delete and the create the VM has no such snapshot: if the create fails for
# the clean one, make vm-destroy and make vm-create bring one back. A run cut
# before the disks are back leaves them to the next start (start_domain).
take_snapshot() {
	local dev snapshots
	for dev in "${DATA_DEVS[@]}"; do
		v detach-disk "$DOMAIN" "$dev" --config >/dev/null
	done
	snapshots="$(v snapshot-list "$DOMAIN" --name)" || die "cannot list the snapshots of ${DOMAIN}"
	if grep -qx "$1" <<<"$snapshots"; then v snapshot-delete "$DOMAIN" "$1" >/dev/null; fi
	v snapshot-create-as "$DOMAIN" "$1" --description "$2" >/dev/null
	attach_data_disks
}

# revert_to NAME brings back the system disk of the snapshot NAME and a
# definition without the data disks (take_snapshot), which are then made new
# and put back: four blank disks, whatever the VM kept on them. The domain is
# left shut off.
revert_to() {
	if [[ "$(domain_state)" != "shut off" ]]; then v destroy "$DOMAIN" >/dev/null; fi
	v snapshot-revert "$DOMAIN" "$1"
	scsi_detach
	delete_vols "$POOL" "${DATA_VOLS[@]}"
	make_data_vols || true
	attach_data_disks
}

define_domain() {
	local disks path i
	path="$(v vol-path --pool "$POOL" "$SYSTEM_VOL")"
	disks="<disk type='file' device='disk'><driver name='qemu' type='qcow2' discard='unmap'/><source file='${path}'/><target dev='vda' bus='virtio'/></disk>"
	for i in "${!DATA_VOLS[@]}"; do
		disks+="$(data_disk_xml "$i")"
	done
	v define /dev/stdin >/dev/null <<EOF
<domain type='kvm'>
  <name>${DOMAIN}</name>
  ${OS_METADATA}
  <memory unit='GiB'>${VM_MEMORY_GIB}</memory>
  <vcpu>${VM_VCPUS}</vcpu>
  <sysinfo type='smbios'>
    <system><entry name='serial'>ds=nocloud;s=${SEED_URL}</entry></system>
  </sysinfo>
  <os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <boot dev='hd'/>
    <smbios mode='sysinfo'/>
  </os>
  <features><acpi/><apic/></features>
  <cpu mode='host-passthrough'/>
  <clock offset='utc'/>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <on_crash>destroy</on_crash>
  <devices>
    ${disks}
    <interface type='network'><source network='${NETWORK}'/><model type='virtio'/></interface>
    <serial type='pty'/>
    <console type='pty'/>
    <rng model='virtio'><backend model='random'>/dev/urandom</backend></rng>
    ${VIDEO_DEVICE}
  </devices>
</domain>
EOF
}

create() {
	if domain_exists; then die "${DOMAIN} already exists; run make vm-destroy first"; fi
	for vol in "$BASE_VOL" "$SYSTEM_VOL" "${DATA_VOLS[@]}"; do
		if vol_exists "$POOL" "$vol"; then die "volume ${vol} already exists; run make vm-destroy first"; fi
	done
	# Before the download, so a host without room is told at once; the first
	# boot checks again (start_domain).
	check_memory
	mkdir -p "$STATE"
	chmod 700 "$STATE"
	fetch_image
	[[ -f "${STATE}/id_ed25519" ]] || ssh-keygen -q -t ed25519 -N '' -C linuxio-e2e-rig -f "${STATE}/id_ed25519"
	(umask 077 && head -c 18 /dev/urandom | base64 >"${STATE}/password")
	rm -f "${STATE}/known_hosts" "${STATE}/installed"
	write_seed

	say "uploading the base image to the ${POOL} pool"
	v vol-create-as "$POOL" "$BASE_VOL" "$(stat -c %s "${IMAGE_DIR}/${IMAGE_NAME}")" --format qcow2 >/dev/null
	v vol-upload --pool "$POOL" "$BASE_VOL" "${IMAGE_DIR}/${IMAGE_NAME}"
	exec 8>&-
	v vol-create-as "$POOL" "$SYSTEM_VOL" 25G --format qcow2 --backing-vol "$BASE_VOL" --backing-vol-format qcow2 >/dev/null
	make_data_vols || true
	define_domain

	trap stop_seed EXIT
	trap 'exit 130' INT TERM
	start_seed
	say "first boot: cloud-init installs the packages (several minutes)"
	start_domain
	wait_for_ssh 600
	# As root: Fedora's cloud-init keeps its state from other users, and its
	# status then waits for ever. The key that lets SSH in and the sudo rule
	# are written together.
	if ! vm_ssh sudo cloud-init status --wait >/dev/null; then
		vm_ssh 'sudo cloud-init status --long; sudo tail -n 40 /var/log/cloud-init-output.log' >&2 || true
		die "cloud-init failed; inspect with make vm-ssh, then make vm-destroy"
	fi
	stop_seed

	# Later boots need no seed; the snapshot is taken shut off, so a revert
	# boots fresh with a correct clock.
	vm_ssh 'sudo touch /etc/cloud/cloud-init.disabled && sync'
	v shutdown "$DOMAIN" >/dev/null
	wait_for_shut_off 180
	take_snapshot "$SNAPSHOT" "cloud-init done, LinuxIO not installed"
	say "${DOMAIN} is ready (snapshot ${SNAPSHOT}); next: make vm-install"
}

# A VM ready to use: nothing to do when it has its clean snapshot. Otherwise
# what is left of it (volumes without a domain, a first boot that was cut, a
# VM made when the data disks were in its clean snapshot) goes, and it is
# created.
ensure() {
	if has_clean_snapshot; then return; fi
	# Before anything goes: create would only then find no memory.
	check_memory
	if domain_exists; then say "${DOMAIN} has no ${SNAPSHOT} snapshot or keeps its data disks in it, so it is created again"; fi
	destroy
	create
}

# Whether the domain has a clean snapshot taken without the data disks
# (take_snapshot): one with them is of a VM made before the rig took them out.
has_clean_snapshot() {
	local snapshots xml
	domain_exists || return 1
	snapshots="$(v snapshot-list "$DOMAIN" --name)" || die "cannot list the snapshots of ${DOMAIN}"
	grep -qx "$SNAPSHOT" <<<"$snapshots" || return 1
	xml="$(v snapshot-dumpxml "$DOMAIN" "$SNAPSHOT")" || die "cannot read the ${SNAPSHOT} snapshot of ${DOMAIN}"
	[[ $xml != *"dev='${DATA_DEVS[0]}'"* ]]
}

# What make test-vm-browser and test-vm-backend do to each VM before their
# tests: create it when it is missing or its first boot was cut, revert it to
# clean and, given BUILD_DIR, install that build. test-vm-backend gives none:
# its suites bring their own test binaries. A VM whose number is in
# LINUXIO_VM_CLEAN gets none either: a browser run keeps it for the
# release-update spec, which installs LinuxIO itself. In make test-vm-browser
# (LINUXIO_VM_FRESH) a VM given the build is then shut down and keeps it in
# the installed snapshot, which each spec file starts from (fresh).
prepare() {
	local build_dir=${1:-}
	[[ -z $build_dir || -x "${build_dir}/linuxio" ]] || die "no LinuxIO build in '${build_dir}'"
	if has_clean_snapshot; then
		step_note "ready ok 0"
	else
		step created ensure
	fi
	step reset reset
	if [[ -n $build_dir && " ${LINUXIO_VM_CLEAN:-} " != *" ${INDEX} "* ]]; then
		step install install "$build_dir"
		if [[ ${LINUXIO_VM_FRESH:-} == 1 ]]; then step snapshot keep_installed; fi
	fi
}

# The installed snapshot of the build install put in the VM: the VM is shut
# down for it, as for the clean one, and the next start boots it. FRESH_FILE
# is left empty: no spec file has started from it yet.
keep_installed() {
	v shutdown "$DOMAIN" >/dev/null
	wait_for_shut_off 180
	take_snapshot "$INSTALLED_SNAPSHOT" "LinuxIO installed by make test-vm-browser, which each spec file starts from"
	: >"$FRESH_FILE"
}

# install BUILD_DIR installs the build in BUILD_DIR as a package: the VM
# assembles the profile's package (DEB or RPM) from it with this checkout's
# packaging, as a release's image does, checks it against the build
# (package-contents.sh) and installs it with apt or dnf, over any LinuxIO
# package already there. The package's version is LINUXIO_VM_PACKAGE_VERSION
# (mk/vm.mk exports make's PACKAGE_VERSION), or this checkout's. LinuxIO runs
# when it is done.
install() {
	local build_dir=${1:-}
	[[ -n $build_dir && -x "${build_dir}/linuxio" ]] || die "no LinuxIO build in '${build_dir}'"
	connect
	# A build put here outside a browser run is not the installed snapshot's:
	# fresh leaves the VM alone until prepare takes it again. Inside one
	# (LINUXIO_VM_FRESH) the file stays: prepare empties it once the snapshot
	# is taken, and a spec that installs a build (jobs-needrestart.spec.ts)
	# must not end the reverts of every file after it on its VM, which then
	# ran on what the others left (memory-swap.spec.ts met another spec's pool
	# on its disk, 2026-12-18).
	[[ ${LINUXIO_VM_FRESH:-} == 1 ]] || rm -f "$FRESH_FILE"
	push_checkout "$build_dir"
	install_package
	: >"${STATE}/installed"
}

# The version of the package install assembles: LINUXIO_VM_PACKAGE_VERSION,
# or this checkout's.
package_version() {
	local version=${LINUXIO_VM_PACKAGE_VERSION:-}
	if [[ -z $version ]]; then
		version="$("${REPO_ROOT}/packaging/scripts/package-version.sh")" ||
			die "cannot tell this checkout's package version; give PACKAGE_VERSION"
	fi
	echo "$version"
}

# The tools that assemble and publish LinuxIO's package, for a VM made before
# the seed had them.
package_tools() {
	# shellcheck disable=SC2086 # one package a word
	if ! vm_has_packages $PACKAGE_TOOLS; then
		say "installing the tools that assemble the package (${PACKAGE_TOOLS})"
		vm_install "$PACKAGE_TOOLS"
	fi
}

# assemble_package VERSION assembles the package from ~/linuxio/build into
# ~/linuxio/packages, alone there, and checks it against the build; the
# assembler's own output goes to ~/linuxio/packages.log, shown when it fails.
# Its changelog carries the fixture release notes
# (packaging/scripts/tests/release-notes.md), which the Updates page shows.
assemble_package() {
	package_tools
	say "assembling LinuxIO ${1} with ${PACKAGE_SCRIPT}"
	vm_ssh "bash -s -- $(printf '%q ' "$PACKAGE_SCRIPT" "$1")" <<'ASSEMBLE'
set -euo pipefail
script=$1 version=$2
cd ~/linuxio
rm -rf packages
packaging/scripts/"$script" --build-dir build --version "$version" --out-dir packages \
	--notes packaging/scripts/tests/release-notes.md >/dev/null 2>packages.log || {
	tail -n 40 packages.log >&2
	exit 1
}
bash packaging/scripts/tests/package-contents.sh packages/* build
ASSEMBLE
}

install_package() {
	local version
	version="$(package_version)"
	assemble_package "$version"
	vm_ssh "bash -s -- $(printf '%q ' "$PKG" "$version")" <<'INSTALL'
set -euo pipefail
pkg=$1 version=$2
file="$(echo ~/linuxio/packages/*)"
case $pkg in
apt)
	# The package index of the clean snapshot names versions the archive
	# drops when a security update replaces them, and a spec that installs a
	# package then meets a 404 (libarchive, in three specs, 2026-12-18). A
	# browser run takes its installed snapshot after this, so every spec file
	# starts with today's index. Without a network the index stays as it was.
	sudo apt-get -o DPkg::Lock::Timeout=600 -qq update </dev/null ||
		echo "apt-get update failed: the package index stays as the clean snapshot has it" >&2
	# --reinstall replaces the programs when the version is the one
	# installed; an administrator's change to a configuration file stays.
	sudo env DEBIAN_FRONTEND=noninteractive apt-get install --reinstall --allow-downgrades -y \
		-o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold \
		"$file" </dev/null
	;;
dnf)
	# Fedora's own repositories set skip_if_unavailable=False, so a mirror
	# that has not caught up with the metalink ("Usable URL not found",
	# updates, 2026-12-25) fails every dnf and PackageKit (dnf5 backend)
	# refresh the specs make. In the test VM they are skipped like every
	# other repository; dnf5 reads the override over /usr/share/dnf5/repos.d.
	printf '[fedora]\nskip_if_unavailable=True\n\n[updates]\nskip_if_unavailable=True\n' |
		sudo tee /etc/dnf/repos.override.d/99-linuxio-e2e.repo >/dev/null
	if [[ "$(rpm -q --qf '%{VERSION}' linuxio 2>/dev/null)" == "$version" ]]; then
		sudo dnf reinstall -y "$file" </dev/null
	else
		sudo dnf install -y "$file" </dev/null
		# dnf install leaves a newer package in place.
		[[ "$(rpm -q --qf '%{VERSION}' linuxio)" == "$version" ]] || sudo dnf downgrade -y "$file" </dev/null
	fi
	;;
esac
# The package restarts LinuxIO only if it ran; a test VM is left running it.
sudo systemctl start linuxio.target
# Verbose, so a bridge logs every route it completes: the specs count the
# routes they reached from the journal (frontend/src/test/vm/vm.ts).
sudo linuxio verbose enable >/dev/null
INSTALL
}

# repo-publish BUILD_DIR VERSION [NOTE] publishes the build in BUILD_DIR as
# LinuxIO VERSION into the VM's signed package repository, PACKAGE_REPO, the
# way a release does (docs/development/releases.md, "Repositories"): the VM assembles the package as install does, and the
# release's own script (repo-apt.sh or repo-rpm.sh) adds it to the packages
# already there and signs the metadata. NOTE, when given, is appended as a
# comment to the copy of packaging/selinux/linuxio.cil the package is
# assembled from, so the package carries a changed SELinux module.
#
# The signing key is a throwaway one, made in the VM by the first publish
# (batch, no passphrase) in REPO_GNUPGHOME, which belongs to the VM's user and
# never leaves the VM; make vm-reset takes it away with the repository. The
# repository is served by file:// from PACKAGE_REPO, which apt, dnf and
# PackageKit read in place, and its source file (linuxio.sources or
# linuxio.repo, which carry the public key and turn every signature check on)
# is copied to where the distribution reads it, so the next apt update, dnf
# transaction or refresh of the Updates page sees the new version. Nothing is
# installed: the specs install and update from the repository themselves.
repo_publish() {
	local build_dir=${1:-} version=${2:-} note=${3:-}
	[[ -n $build_dir && -x "${build_dir}/linuxio" ]] || die "no LinuxIO build in '${build_dir}'"
	[[ -n $version ]] || die "usage: repo-publish BUILD_DIR VERSION [NOTE]"
	[[ $note != *$'\n'* ]] || die "the SELinux note is one line"
	connect
	push_checkout "$build_dir"
	if [[ -n $note ]]; then
		printf '; %s\n' "$note" | vm_ssh 'cat >> linuxio/packaging/selinux/linuxio.cil'
	fi
	assemble_package "$version" >&2
	say "publishing LinuxIO ${version} into ${PACKAGE_REPO}/${REPO_FAMILY}"
	vm_ssh "bash -s -- $(printf '%q ' "$REPO_SCRIPT" "${PACKAGE_REPO}/${REPO_FAMILY}" "$REPO_GNUPGHOME" "$REPO_SOURCE" "$REPO_SOURCE_DEST")" <<'PUBLISH' >&2
set -euo pipefail
script=$1 out=$2 gnupghome=$3 source=$4 dest=$5
export GNUPGHOME="${HOME}/${gnupghome}"
uid='LinuxIO test repository <repository@linuxio.invalid>'
if ! gpg --batch --list-secret-keys "=${uid}" >/dev/null 2>&1; then
	install -d -m 0700 "$GNUPGHOME"
	gpg --batch --quiet --passphrase '' --quick-gen-key "$uid" rsa3072 sign never
fi
key="$(gpg --batch --with-colons --list-secret-keys "=${uid}" | awk -F: '$1 == "fpr" { print $10; exit }')"
[[ -n $key ]] || { echo "no test repository key in ${GNUPGHOME}" >&2; exit 1; }
if [[ ! -d $out ]]; then
	sudo install -d -m 0755 -o "$(id -u)" -g "$(id -g)" "$out"
fi
~/linuxio/packaging/scripts/"$script" --packages-dir ~/linuxio/packages --key "$key" --base-url "file://${out}" --out-dir "$out"
sudo install -m 0644 -o root -g root "${out}/${source}" "$dest"
PUBLISH
}

# vm_has_packages PACKAGE...: whether the VM has every PACKAGE installed.
vm_has_packages() {
	case $PKG in
	apt) vm_ssh "for p in $*; do dpkg-query -W -f='\${db:Status-Status}' \"\$p\" 2>/dev/null | grep -qx installed || exit 1; done" </dev/null ;;
	dnf) vm_ssh "rpm -q $* >/dev/null" </dev/null ;;
	esac
}

# push_checkout BUILD_DIR puts what the package scripts read in ~/linuxio,
# from the checkout, packaging/ and LICENSE, and the build in ~/linuxio/build,
# the programs and their THIRD_PARTY_NOTICES.md.
push_checkout() {
	local -a files=(LICENSE packaging)
	tar -C "$REPO_ROOT" -cf - "${files[@]}" |
		vm_ssh 'rm -rf linuxio && mkdir -p linuxio/build && tar -C linuxio -xf -'
	# Not the packages and repositories make put beside the programs
	# (PACKAGES_DIR, REPO_DIR).
	tar -C "$1" --exclude=./packages --exclude=./repo -cf - . | vm_ssh 'tar -C linuxio/build -xf -'
}

# The root test suites of the test-vm-<suite> targets and test-vm-backend, one
# suite_NAME function each; mk/vm.mk lists them. Make builds their test
# binaries on the host into DIR and passes the test name patterns it shares
# with the host targets; a suite copies its binaries into the VM and runs them
# as root. `test DIR SUITE...` runs the named suites in turn. `test DIR` takes
# them one at a time from DIR/queue, which make wrote longest first, until it
# is empty: the VMs of a run share the queue, so the one that is free takes
# the next suite. The first failure ends the VM's run, and the others take
# what is left.
#
# TestMemoryDrainIntegration's second run caps its reads from the disk at this
# many bytes a second, so the swapoff has to outlast the 90 seconds systemd
# gives a swap unit; TestSwapFileResizeIntegration caps its reads the same
# way to cancel a resize while the file goes off.
readonly DRAIN_READ_BPS=2097152

tests() {
	local dir=${1:-} suite
	[[ -n $dir ]] || die "usage: test DIR [SUITE...]"
	shift
	if (($# > 0)); then
		for suite in "$@"; do
			run_suite "$dir" "$suite"
		done
		return
	fi
	[[ -f "${dir}/queue" ]] || die "no suite queue in ${dir}"
	while true; do
		suite="$(take_suite "${dir}/queue")"
		[[ -n $suite ]] || break
		run_suite "$dir" "$suite"
	done
	[[ -n $IP ]] || say "the queue was empty before ${DOMAIN} took a suite"
}

# take_suite QUEUE prints the first suite in QUEUE and removes it, under a lock
# so two VMs never take the same one; nothing once the queue is empty.
take_suite() {
	(
		flock 8
		head -n 1 "$1"
		sed -i 1d "$1"
	) 8>>"$1.lock"
}

# run_suite DIR SUITE boots the VM before its first suite, so a VM the queue
# has nothing for never starts. SUITES_RUN counts the suites this VM has run
# in this command, for a suite that needs the VM as clean left it.
SUITES_RUN=0
run_suite() {
	local kernel
	declare -F "suite_$2" >/dev/null || die "unknown suite '$2'"
	if [[ -z $IP ]]; then
		step start connect
		kernel="$(vm_ssh uname -r </dev/null)"
		echo "VM kernel: ${kernel}"
	fi
	step "$2" "suite_$2" "$1"
	SUITES_RUN=$((SUITES_RUN + 1))
}

# push_test DIR NAME copies DIR/NAME.test into the VM user's home. Where
# SELinux is on (Fedora), the copy is labelled bin_t: a test that starts it
# as a systemd unit (TestBtrfsReplicateIntegration) is otherwise refused by
# the policy, since systemd may not run a file of a home folder
# (user_home_t), and the unit fails with 203/EXEC.
push_test() {
	[[ -f "$1/$2.test" ]] || die "no test binary $1/$2.test"
	vm_ssh "cat > $2.test && chmod +x $2.test && { ! command -v selinuxenabled >/dev/null || ! selinuxenabled || chcon -t bin_t $2.test; }" <"$1/$2.test"
}

# run_test NAME PATTERN TIMEOUT [VAR=VALUE...] runs the tests of ./NAME.test
# that PATTERN matches, as root and with those variables. A pattern that
# matches no test fails, since go test passes it: a test renamed or deleted
# never passes silently. With RUN_TEST_PASS set to a test's name, that test
# must also have passed, not skipped.
run_test() {
	local name=$1 pattern=$2 timeout=$3 vars="" log rc=0
	shift 3
	(($# == 0)) || vars="$(printf '%q ' "$@")"
	log="$(mktemp)"
	vm_ssh "sudo env ${vars}./${name}.test -test.run $(printf %q "$pattern") -test.count=1 -test.v -test.timeout=${timeout}" </dev/null | tee "$log" || rc=$?
	if ((rc == 0)) && grep -q '^testing: warning: no tests to run' "$log"; then
		say "${name}.test ran no test for ${pattern}"
		rc=1
	fi
	if ((rc == 0)) && [[ -n ${RUN_TEST_PASS:-} ]] && ! grep -q -- "^--- PASS: ${RUN_TEST_PASS} (" "$log"; then
		say "${RUN_TEST_PASS} did not pass: it skipped"
		rc=1
	fi
	rm -f "$log"
	return "$rc"
}

# memory_test TEST TIMEOUT [VAR=VALUE...] runs one test of memory.test, which
# must pass: each test the memory suite names runs on a VM the suite set up
# for it, so a skip there is a failure.
memory_test() {
	local test=$1
	shift
	RUN_TEST_PASS=$test run_test memory "^${test}\$" "$@"
}

# The tests of test-btrfs-integration, on the VM's kernel. With
# LINUXIO_VM_BTRFS_REBUILD_DISKS=scsi the rebuild tests take the SCSI disks
# (scsi-attach) in place of vdc, vdd and vde, and the disks go afterwards.
suite_btrfs() {
	local name links
	local -a vars=(LINUXIO_RUN_BTRFS_INTEGRATION=1)
	case ${LINUXIO_VM_BTRFS_REBUILD_DISKS:-} in
	"") ;;
	scsi)
		links="$(scsi_attach)"
		vars+=("LINUXIO_REBUILD_DISKS=${links}")
		;;
	*) die "unknown BTRFS_REBUILD_DISKS '${LINUXIO_VM_BTRFS_REBUILD_DISKS}' (scsi, or none for vdc, vdd and vde)" ;;
	esac
	for name in btrfs storage; do
		push_test "$1" "$name"
		run_test "$name" "${LINUXIO_VM_BTRFS_RUN:?mk/vm.mk sets it}" 20m "${vars[@]}"
	done
	[[ -z ${LINUXIO_VM_BTRFS_REBUILD_DISKS:-} ]] || scsi_detach
}

# The memory suite (backend/bridge/handlers/memory, docs/memory.md "Tests"):
# the root tests of the swap files LinuxIO creates, resizes and removes, of
# the modes and of the drain, through the routes' own functions on the real
# kernel and systemd. It needs a zram tool and a swap file in fstab: the
# first run installs one and adds a 1 GiB /swap.img (swap_file), and
# make vm-reset undoes both. In order:
# - Where the zram tool comes with a default zram (Fedora's, and Ubuntu's
#   systemd-zram-generator), TestMemoryDefaultZramIntegration starts from it,
#   without and then with /swap.img. zram is then switched off
#   (zram_default_off), so the rest starts from /swap.img alone.
# - TestSwapFileBlocksIntegration drives the blocks under the routes.
# - TestMemoryIntegration switches to zram and back, which removes /swap.img
#   and makes LinuxIO's file in its place, and puts /swap.img back.
# - The resize, leftover, missing-file and move tests each leave /swap.img
#   as they found it; the move skips on a root that is not btrfs.
# - status_without_root reads the status as a user without sudo.
# - TestSwapPartitionIntegration runs beside the data disk vdb, used whole as
#   a swap partition at priority 10 with a noauto fstab entry, so it swaps
#   only for the test; it stops swapping when the test ends, passed, failed
#   or interrupted. A vdb that holds anything but swap is another check's and
#   is refused.
# - TestMemoryLimitedCgroupIntegration parks 256 MiB on /swap.img from a
#   cgroup with a memory limit, which the status must list.
# - TestMemoryDrainIntegration parks data on /swap.img twice: 768 MiB, then
#   320 MiB read back at DRAIN_READ_BPS.
# - Last, the reboots: TestSwapFilesRebootIntegration (create and resize,
#   then remove, each followed by a reboot) and TestSwapModesRebootIntegration
#   (zram, then zswap with LinuxIO's file, each followed by a reboot), with
#   /swap.img made again after each.
suite_memory() {
	local -r run=(LINUXIO_RUN_MEMORY_INTEGRATION=1)
	local -r drain=("${run[@]}" LINUXIO_MEMORY_DRAIN_DEVICE=/swap.img)
	zram_install
	push_test "$1" memory
	memory_leftovers
	if vm_ssh test -e /usr/lib/systemd/zram-generator.conf </dev/null; then
		default_zram
		memory_test TestMemoryDefaultZramIntegration 10m "${run[@]}"
		swap_file
		memory_test TestMemoryDefaultZramIntegration 10m "${run[@]}"
	fi
	swap_file
	zram_default_off
	RUN_TEST_PASS=TestSwapFileBlocksIntegration run_test memory '^TestSwapFileBlocksIntegration$' 10m LINUXIO_RUN_SWAPFILE_BLOCKS_INTEGRATION=1
	memory_test TestMemoryIntegration 30m "${run[@]}"
	memory_test TestSwapFileResizeIntegration 20m "${run[@]}"
	memory_test TestSwapFileLeftoverTemporaryIntegration 10m "${run[@]}"
	memory_test TestSwapFileRemoveMissingIntegration 5m "${run[@]}"
	if [[ "$(vm_ssh stat -f -c %T / </dev/null)" == btrfs ]]; then
		memory_test TestSwapFileMoveIntegration 10m "${run[@]}"
	else
		run_test memory '^TestSwapFileMoveIntegration$' 10m "${run[@]}"
	fi
	swap_file
	status_without_root
	trap vdb_swap_off EXIT
	partition_setup
	memory_test TestSwapPartitionIntegration 20m "${run[@]}" LINUXIO_MEMORY_PARTITION=/dev/vdb
	trap - EXIT
	vdb_swap_off
	swap_file
	memory_test TestMemoryLimitedCgroupIntegration 10m "${drain[@]}"
	memory_test TestMemoryDrainIntegration 30m "${drain[@]}" LINUXIO_MEMORY_DRAIN_MIB=768
	memory_test TestMemoryDrainIntegration 30m "${drain[@]}" LINUXIO_MEMORY_DRAIN_MIB=320 \
		LINUXIO_MEMORY_DRAIN_READ_BPS="$DRAIN_READ_BPS" LINUXIO_MEMORY_DRAIN_MIN_SECONDS=90
	reboot_phases TestSwapFilesRebootIntegration create resized removed
	swap_file
	reboot_phases TestSwapModesRebootIntegration zram zswap disk
	swap_file
}

# reboot_phases TEST PHASE... runs TEST with LINUXIO_MEMORY_REBOOT_PHASE set
# to each PHASE in turn, with an orderly reboot of the VM between two.
reboot_phases() {
	local test=$1 first=1 phase
	shift
	for phase in "$@"; do
		((first)) || reboot_vm
		first=0
		memory_test "$test" 10m LINUXIO_RUN_MEMORY_INTEGRATION=1 LINUXIO_MEMORY_REBOOT_PHASE="$phase"
	done
}

# memory_leftovers undoes what a memory run cut short can leave on a VM it
# ran on (VM=N): the files the tests make and their fstab lines, LinuxIO's
# own swap file, and vdb swapping.
memory_leftovers() {
	vm_ssh sudo bash -s <<'LEFTOVERS'
set -euo pipefail
pkill -x memory.test || true
for path in /var/lib/linuxio/swap/swapfile /linuxio-it-second.swap /linuxio-it-noheader.swap \
	/linuxio-blocks-it.swap /linuxio-blocks-it-c/swapfile /swap.img.linuxio-resize /linuxio-it-second.swap.linuxio-resize; do
	if grep -q "^${path}[[:space:]]" /proc/swaps; then swapoff "$path"; fi
	sed -i "\|^${path}[[:space:]]|d" /etc/fstab
	rm -f "$path"
done
sed -i '\|^/linuxio-it-missing.swap[[:space:]]|d' /etc/fstab
if grep -q '^/dev/vdb[[:space:]]' /proc/swaps; then swapoff /dev/vdb; fi
systemctl daemon-reload
LEFTOVERS
}

# A 1 GiB /swap.img in fstab, swapping. On a btrfs root (Fedora's) the swap
# file is made by btrfs, which leaves it without copy-on-write as swap needs.
# Unlike mkswap, btrfs does not label it for SELinux, so it is labelled
# swapfile_t, the type swapon is allowed to use. btrfs refuses a file that
# exists, so a /swap.img without its fstab line, as a cut run or default_zram
# leaves it, is removed first; one that swaps is refused.
swap_file() {
	vm_ssh sudo bash -s <<'SWAPFILE'
set -euo pipefail
if ! grep -qs '^/swap.img[[:space:]]' /etc/fstab; then
	if grep -q '^/swap.img[[:space:]]' /proc/swaps; then
		echo "/swap.img swaps without an fstab line: run make vm-reset first" >&2
		exit 1
	fi
	rm -f /swap.img
	if [[ $(stat -f -c %T /) == btrfs ]]; then
		btrfs filesystem mkswapfile --size 1g /swap.img >/dev/null
	else
		fallocate -l 1G /swap.img
		chmod 600 /swap.img
		mkswap /swap.img >/dev/null
	fi
	if command -v selinuxenabled >/dev/null && selinuxenabled; then chcon -t swapfile_t /swap.img; fi
	echo '/swap.img none swap sw 0 0' >>/etc/fstab
	systemctl daemon-reload
	systemctl start swap.img.swap
fi
SWAPFILE
}

# Fedora's default zram as a fresh image has it, where the zram tool comes
# with one (/usr/lib/systemd/zram-generator.conf): no swap file, no
# zram-generator.conf in /etc, and zram0 swapping at the size the vendor file
# sets. An earlier run changed all three, so /swap.img is taken away and out
# of fstab (swap_file makes it again), the file in /etc and LinuxIO's copy
# of it are removed, and zram0 is stopped, reset and started again from the
# vendor file.
default_zram() {
	vm_ssh sudo bash -s <<'DEFAULT'
set -euo pipefail
[[ -e /usr/lib/systemd/zram-generator.conf ]] || exit 0
if grep -q '^/swap.img[[:space:]]' /proc/swaps; then swapoff /swap.img; fi
sed -i '\|^/swap.img[[:space:]]|d' /etc/fstab
rm -f /etc/systemd/zram-generator.conf /etc/systemd/zram-generator.conf.before-linuxio
systemctl daemon-reload
if grep -q '^/dev/zram0[[:space:]]' /proc/swaps; then systemctl stop dev-zram0.swap; fi
systemctl stop systemd-zram-setup@zram0.service
# The reset fails while udev still holds the device after the swapoff.
for _ in {1..20}; do
	[[ -e /sys/block/zram0/disksize && $(</sys/block/zram0/disksize) != 0 ]] || break
	echo 1 >/sys/block/zram0/reset 2>/dev/null || sleep 0.5
done
systemctl start dev-zram0.swap
for _ in {1..60}; do
	if grep -q '^/dev/zram0[[:space:]]' /proc/swaps; then exit 0; fi
	sleep 1
done
echo "zram0 did not start from /usr/lib/systemd/zram-generator.conf" >&2
exit 1
DEFAULT
}

# status_without_root compares the status a user without sudo reads with
# root's: TestMemoryStatusAsRootIntegration writes root's to a file, and
# TestMemoryStatusWithoutRootIntegration reads it as a system user without
# sudo, as the bridge of such a session does, with no sbin folder in PATH
# and TuneD running, then TestReadFolderFSWithoutRootIntegration runs as the
# same user. A 0600 file of root's without a swap header is put in fstab for
# it, whose header only root can read. TuneD is installed and started for
# this alone and stopped and disabled again, since its profile sets
# swappiness; the user, the file, its line and the copy of the test binary
# it runs are removed.
status_without_root() {
	vm_ssh test -x /usr/sbin/tuned-adm </dev/null || vm_install tuned
	vm_ssh sudo bash -s <<'NOHEADER'
set -euo pipefail
install -m 0600 -o root -g root /dev/null /linuxio-it-noheader.swap
truncate -s 256M /linuxio-it-noheader.swap
echo '/linuxio-it-noheader.swap none swap sw,nofail 0 0' >>/etc/fstab
systemctl daemon-reload
NOHEADER
	memory_test TestMemoryStatusAsRootIntegration 2m LINUXIO_RUN_MEMORY_INTEGRATION=1 \
		LINUXIO_MEMORY_STATUS_OUT=/var/tmp/linuxio-memory-root-status.json
	vm_ssh sudo bash -s -- "${LINUXIO_VM_ZRAM_PROVIDER:-$ZRAM_DEFAULT}" "$VM_USER" <<'STATUS'
set -euo pipefail
user=linuxio-e2e-nosudo test=/var/tmp/linuxio-memory-status.test root_status=/var/tmp/linuxio-memory-root-status.json
cleanup() {
	systemctl disable --now tuned.service >/dev/null 2>&1 || true
	userdel "$user" 2>/dev/null || true
	rm -f "$test" "$root_status" /linuxio-it-noheader.swap
	sed -i '\|^/linuxio-it-noheader.swap[[:space:]]|d' /etc/fstab
	systemctl daemon-reload
}
trap cleanup EXIT
id "$user" >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin "$user"
install -m 0755 "/home/$2/memory.test" "$test"
systemctl start tuned.service
profile=""
for _ in {1..30}; do
	profile=$(tuned-adm active 2>/dev/null | sed -n 's/^Current active profile: //p')
	if [[ -n $profile ]]; then break; fi
	sleep 1
done
cd /
# Each test must pass, not skip.
for name in TestMemoryStatusWithoutRootIntegration TestReadFolderFSWithoutRootIntegration; do
	out=$(sudo -u "$user" env -i PATH=/usr/bin:/bin LINUXIO_RUN_MEMORY_STATUS_WITHOUT_ROOT=1 LINUXIO_RUN_FOLDER_FS_WITHOUT_ROOT=1 \
		LINUXIO_MEMORY_ROOT_STATUS="$root_status" LINUXIO_MEMORY_TUNED_PROFILE="$profile" LINUXIO_MEMORY_ZRAM_PROVIDER="$1" \
		"$test" -test.run "^${name}\$" -test.count=1 -test.v -test.timeout=2m 2>&1) || {
		echo "$out"
		exit 1
	}
	echo "$out"
	grep -q -- "^--- PASS: ${name} (" <<<"$out" || {
		echo "${name} did not pass: it skipped or did not run" >&2
		exit 1
	}
done
STATUS
}

# After an interrupt a test can still be running in the VM, since ssh gives
# it no terminal to hang up: it and the processes it parked on vdb are ended
# first, so the swapoff does not pull their pages back under them.
vdb_swap_off() {
	vm_ssh sudo bash -s <<'SWAPOFF' || say "/dev/vdb still swaps in ${DOMAIN}: run make vm-reset"
set -euo pipefail
pkill -x memory.test || true
for _ in {1..30}; do
	pgrep -x memory.test >/dev/null || break
	sleep 1
done
systemctl stop dev-vdb.swap
SWAPOFF
}

# The profile's zram tool unless LINUXIO_VM_ZRAM_PROVIDER names one: zram-tools
# on Ubuntu, zram-generator on Fedora, which has no zram-tools. On Ubuntu
# zram-generator is the systemd-zram-generator package, the Fedora and RHEL
# path; LinuxIO uses it only when zram-tools is absent, so that needs a VM
# without zram-tools.
zram_install() {
	case ${LINUXIO_VM_ZRAM_PROVIDER:-$ZRAM_DEFAULT} in
	zram-generator)
		if vm_ssh test -x /usr/sbin/zramswap </dev/null; then
			die "zram-tools is installed and LinuxIO prefers it: run make vm-reset first"
		fi
		vm_ssh test -x /usr/lib/systemd/system-generators/zram-generator </dev/null || vm_install "$GENERATOR_PACKAGE"
		;;
	zram-tools)
		[[ $PKG == apt ]] || die "zram-tools is a Debian package: on ${DISTRO} use ZRAM_PROVIDER=zram-generator"
		if ! vm_ssh test -x /usr/sbin/zramswap </dev/null; then
			vm_install zram-tools
			# The package starts zramswap.service, which the test does itself.
			vm_ssh sudo systemctl disable --now zramswap.service </dev/null
		fi
		;;
	*) die "ZRAM_PROVIDER must be zram-tools or zram-generator" ;;
	esac
}

# TestMemoryIntegration starts from disk, so with zram-generator a zram device
# the generator swaps on from boot (Fedora's default zram0) is switched off. A
# stop alone does not hold: while a configuration names the device, systemd
# starts it again as soon as it is reset. So it is switched off the way Fedora
# documents, which is also where LinuxIO's disk mode leaves it: an empty
# /etc/systemd/zram-generator.conf, a reload, then the stop. The swap stops
# before its setup service: with no device configured nothing orders the two,
# and a reset while zram still swaps fails (EBUSY) and leaves the device set
# up, which the next zram start cannot configure. A device left that way, set
# up and not swapping, with its setup service stopped, is reset through sysfs
# as the generator's stop would have.
zram_default_off() {
	[[ ${LINUXIO_VM_ZRAM_PROVIDER:-$ZRAM_DEFAULT} == zram-generator ]] || return 0
	vm_ssh sudo bash -s <<'ZRAMOFF'
set -euo pipefail
zram0_set_up() { [[ -e /sys/block/zram0/disksize && $(</sys/block/zram0/disksize) != 0 ]]; }
if grep -q '^/dev/zram' /proc/swaps || zram0_set_up; then
	: >/etc/systemd/zram-generator.conf
	systemctl daemon-reload
	# With no device configured the swap unit is loaded only while it swaps.
	if grep -q '^/dev/zram0[[:space:]]' /proc/swaps; then systemctl stop dev-zram0.swap; fi
	systemctl stop systemd-zram-setup@zram0.service
	if zram0_set_up; then echo 1 >/sys/block/zram0/reset; fi
	sleep 2
	if grep -q '^/dev/zram' /proc/swaps || zram0_set_up; then
		echo "zram0 is still set up after it was switched off:" >&2
		cat /proc/swaps >&2
		exit 1
	fi
fi
ZRAMOFF
}

# partition_setup makes the data disk vdb a swap partition for
# TestSwapPartitionIntegration: used whole, with a noauto fstab entry at
# priority 10, ahead of /swap.img, so it swaps only for the test.
partition_setup() {
	vm_ssh sudo bash -s <<'PARTITION'
set -euo pipefail
kind=$(blkid -o value -s TYPE /dev/vdb || true)
if [[ -n $kind && $kind != swap ]]; then
	echo "/dev/vdb holds ${kind}, which another check put there: run make vm-reset first" >&2
	exit 1
fi
if [[ -z $kind ]]; then mkswap /dev/vdb >/dev/null; fi
if ! grep -qs '^/dev/vdb[[:space:]]' /etc/fstab; then
	echo '/dev/vdb none swap sw,noauto,pri=10 0 0' >>/etc/fstab
	systemctl daemon-reload
fi
systemctl start dev-vdb.swap
PARTITION
}

# TestInstallByNameRefreshesAColdCacheIntegration (bridge/handlers/packages)
# installs PACKAGEKIT_PACKAGE by name through PackageKit while its cache is
# cold, as on a host where nothing refreshed it, and expects one refresh of
# the package lists. GNU hello is small, in both distributions' main
# repositories, and nothing else needs it. The package is removed before and
# after, also after a cut run. The cache is made cold with PackageKit
# stopped, each way the test VM showed it to find nothing. On Ubuntu its apt
# backend reads apt's lists and binary caches, which are removed (a later
# apt-get update makes them again). On Fedora its dnf backend keeps a cache
# of its own under /var/cache/PackageKit and fetches one when there is none,
# but after a dnf transaction made outside it, here installing and removing
# the package, it finds nothing until a refresh.
readonly PACKAGEKIT_PACKAGE=hello

suite_packagekit() {
	push_test "$1" packages
	packagekit_remove
	vm_ssh sudo bash -s -- "$PKG" "$PACKAGEKIT_PACKAGE" <<'COLD'
set -euo pipefail
systemctl stop packagekit.service
if [[ $1 == apt ]]; then
	# rm, since Debian keeps a folder there (auxfiles) that -delete refuses.
	find /var/lib/apt/lists -mindepth 1 -maxdepth 1 ! -name lock ! -name partial -exec rm -rf {} +
	rm -f /var/cache/apt/pkgcache.bin /var/cache/apt/srcpkgcache.bin
else
	find /var/cache/PackageKit -mindepth 1 -maxdepth 1 -exec rm -rf {} +
	dnf install -y -q "$2" >/dev/null
	dnf remove -y -q "$2" >/dev/null
fi
COLD
	trap packagekit_remove EXIT
	run_test packages '^TestInstallByNameRefreshesAColdCacheIntegration$' 10m \
		LINUXIO_RUN_PACKAGEKIT_INTEGRATION=1 LINUXIO_PACKAGEKIT_TEST_PACKAGE="$PACKAGEKIT_PACKAGE"
	trap - EXIT
	packagekit_remove
}

# packagekit_remove takes PACKAGEKIT_PACKAGE out of the VM, if it is there.
packagekit_remove() {
	case $PKG in
	apt) vm_ssh "! dpkg -s $PACKAGEKIT_PACKAGE >/dev/null 2>&1 || sudo env DEBIAN_FRONTEND=noninteractive apt-get remove -y -qq $PACKAGEKIT_PACKAGE >/dev/null" </dev/null ;;
	dnf) vm_ssh "! rpm -q $PACKAGEKIT_PACKAGE >/dev/null 2>&1 || sudo dnf remove -y -q $PACKAGEKIT_PACKAGE >/dev/null" </dev/null ;;
	esac
}

# The file browser's root-only ownership tests of test-filebrowser-root.
suite_filebrowser() {
	local name
	for name in filebrowser filebrowser-services; do
		push_test "$1" "$name"
		run_test "$name" "${LINUXIO_VM_FILEBROWSER_RUN:?mk/vm.mk sets it}" 10m
	done
}

# The bridge-to-job-host relay tests (backend/bridge/cmd/jobs_relay_test.go).
# They serve a host in-process, so as root its owner and privileged rules are
# those of the root host; the relay dials it without starting a socket unit.
suite_relay() {
	push_test "$1" bridge-cmd
	run_test bridge-cmd "${LINUXIO_VM_RELAY_RUN:?mk/vm.mk sets it}" 10m
}

# The Docker update's real Compose runs (test-docker-update-integration),
# which pull alpine images from Docker Hub. The Ubuntu VMs run Docker's own
# packages, which bring the Compose and buildx plugins; Debian's docker.io
# and Fedora's moby-engine come without them, which the seed installs
# (docker-compose, and docker-buildx). A VM created before the seed did gets
# them here, and an Ubuntu VM still on docker.io gets Docker's packages
# (use_docker_packages) until make vm-update takes its snapshot again, so
# every VM builds through Bake, as Compose does on a host that has buildx.
suite_docker() {
	use_docker_packages
	vm_ssh sudo docker compose version >/dev/null 2>&1 </dev/null || vm_install "$COMPOSE_PACKAGE"
	vm_ssh sudo docker buildx version >/dev/null 2>&1 </dev/null || vm_install "$BUILDX_PACKAGE"
	push_test "$1" dockerupdate
	run_test dockerupdate "${LINUXIO_VM_DOCKER_RUN:?mk/vm.mk sets it}" 10m LINUXIO_RUN_DOCKER_INTEGRATION=1
}

# A macvlan link moved into another network namespace, still found from its
# parent (bridge/handlers/network/internal/hostbridge). The test adds dummy
# and macvlan links and a namespace, which belong on a VM, not a workstation.
suite_network() {
	push_test "$1" hostbridge
	run_test hostbridge '^TestVirtualChildrenByParentSeesOtherNamespaces$' 10m
}

# Config files a root bridge creates for another user's IDs
# (bridge/internal/userconfig).
suite_userconfig() {
	push_test "$1" userconfig
	run_test userconfig '^TestOwnedConfigArtifactsCanTargetDifferentIDsWhenPrivileged$' 10m
}

# The indexer's socket activation, idle exit and index timer under systemd
# (packaging/scripts/tests/systemd-indexer-smoke.sh). The VM assembles the
# package from the LinuxIO build make made, as install does; the script
# installs it, removes it again, and refuses a VM that already has LinuxIO.
# A suite before it on this VM leaves LinuxIO's state there (btrfs writes
# /var/lib/linuxio), which happens whenever a run has fewer VMs than the queue
# has suites ahead of this one: two VMs gave it the VM btrfs had used, on
# Ubuntu and on Debian (2026-12-11). Such a VM is reverted to clean first.
suite_indexer() {
	local build=${LINUXIO_VM_BUILD_DIR:?mk/vm.mk sets it}
	[[ -x "${build}/linuxio" ]] || die "no LinuxIO build in '${build}'"
	if ((SUITES_RUN > 0)); then
		say "${DOMAIN} ran another suite before this one; the indexer suite starts from clean"
		reset
		connect
	fi
	push_checkout "$build"
	assemble_package "$(package_version)"
	# shellcheck disable=SC2016 # expanded in the VM
	vm_ssh 'sudo env LINUXIO_SYSTEMD_SMOKE=1 LINUXIO_SYSTEMD_SMOKE_CONFIRM=disposable-linuxio-host LINUXIO_SMOKE_PACKAGE="$(echo ~/linuxio/packages/*)" bash linuxio/packaging/scripts/tests/systemd-indexer-smoke.sh' </dev/null
}

# Held to 10 s: right after a reboot the old boot can accept the connection as
# it goes down and never close it, and ssh would wait out three server-alive
# checks (45 s), long into the new boot.
boot_id() { timeout 10 ssh "${SSH_OPTS[@]}" "${VM_USER}@${IP}" cat /proc/sys/kernel/random/boot_id </dev/null; }

# The ID of the boot the VM is in, before that boot is ended. A VM busy with a
# balance did not give it within boot_id's 10 s (2026-12-12), and the timeout
# ends without a word, so this asks for a minute and says so.
current_boot() {
	local deadline=$((SECONDS + 60)) boot=""
	until boot="$(boot_id 2>/dev/null)" && [[ -n $boot ]]; do
		((SECONDS < deadline)) || die "${DOMAIN} did not give its boot ID within 60 seconds"
		sleep 1
	done
	echo "$boot"
}

# Waits until the VM answers SSH from a boot other than $1, at any address it
# was leased, and sets IP to that one: a boot can leave the VM on another
# address (boot_age_left), and the wait would end on the old one.
wait_for_boot() {
	local deadline=$((SECONDS + 300)) boot=""
	while true; do
		for IP in $(lease_ips); do
			if boot="$(boot_id 2>/dev/null)" && [[ -n $boot && $boot != "$1" ]]; then
				echo "$IP" >"${STATE}/ip"
				return
			fi
		done
		((SECONDS < deadline)) || die "${DOMAIN} did not boot again within 300 seconds"
		sleep 3
	done
}

# The seconds until this boot is 40 s old. libvirt's dnsmasq pings an address
# for 3 s before it offers it, longer than the initrd's DHCP client lives, but
# not again within 30 s of the last ping. A boot sooner than that after the
# last one (seen with a reboot 9 s and one 27 s into a boot) lets the initrd
# take the VM's address, the system gets the next one, and a spec's browser is
# left on an address nothing answers.
boot_age_left() {
	local up
	up="$(vm_ssh cut -d. -f1 /proc/uptime </dev/null)" || die "cannot read the uptime of ${DOMAIN}"
	echo $((up < 40 ? 40 - up : 0))
}

# An orderly reboot: the guest's systemd stops its services first. A boot
# less than 40 s old is waited for first (boot_age_left).
reboot_vm() {
	connect
	local boot left
	left="$(boot_age_left)"
	sleep "$left"
	boot="$(current_boot)"
	v reboot "$DOMAIN" >/dev/null
	wait_for_boot "$boot"
}

# A power loss: the domain stops at once, then boots again, staying off for
# what a boot less than 40 s old lacks (boot_age_left).
power_cut() {
	connect
	local boot left
	boot="$(current_boot)"
	left="$(boot_age_left)"
	v destroy "$DOMAIN" >/dev/null
	sleep "$left"
	start_domain
	wait_for_boot "$boot"
}

# An orderly shutdown, SECONDS with the domain off, then a boot: what a timer
# does with the time that passed while the host was down. The domain stays
# off longer when a boot less than 40 s old lacks more (boot_age_left).
off_for() {
	local seconds=${1:-}
	[[ $seconds =~ ^[0-9]+$ ]] || die "usage: off-for SECONDS"
	connect
	local boot left
	boot="$(current_boot)"
	left="$(boot_age_left)"
	v shutdown "$DOMAIN" >/dev/null
	wait_for_shut_off 180
	sleep "$((seconds > left ? seconds : left))"
	start_domain
	wait_for_boot "$boot"
}

# Caps a data disk's I/O in bytes per second (0 lifts the cap), in the
# running domain and in its definition, so the cap outlasts a power cut. The
# clean snapshot holds no cap, so a reset lifts it too.
throttle() {
	local disk=${1:-} rate=${2:-}
	[[ $disk =~ ^vd[b-e]$ && $rate =~ ^[0-9]+$ ]] || die "usage: throttle vdb|vdc|vdd|vde BYTES_PER_SEC"
	connect
	v blkdeviotune "$DOMAIN" "$disk" --total-bytes-sec "$rate" --live --config >/dev/null
}

# A second network card, which a spec attaches and detaches while the VM runs
# (nic-attach, nic-detach): virtio on the first card's network, with a MAC of
# its own derived from SEED_PORT (one per VM of every release), so a Netplan
# file or a NetworkManager profile matches it before it exists. It is attached
# live only and never to the definition: a reboot keeps it (the QEMU process
# stays), while a shutdown, a power-cut and a revert to clean (reset, which
# stops the domain and brings back the snapshot's definition) leave the VM
# without it. Both cards are on one network, so a guest that answers ARP for
# its SSH address on either card (Linux's default) can have this host send
# that traffic to the second card and lose the VM once the card goes; a spec
# that attaches it sets arp_ignore=1 in the guest first.
NIC_MAC="$(printf '52:54:00:e2:%02x:%02x' $((SEED_PORT >> 8)) $((SEED_PORT & 255)))"
readonly NIC_MAC

nic_attached() { v domiflist "$DOMAIN" | awk -v mac="$NIC_MAC" '$5 == mac { found = 1 } END { exit !found }'; }

nic_attach() {
	connect
	! nic_attached || return 0
	v attach-interface "$DOMAIN" --type network --source "$NETWORK" --model virtio --mac "$NIC_MAC" --live >/dev/null
}

# Nothing to do when the card is not attached or the domain is off. The guest
# releases the card after virsh returns, so this waits until it has.
nic_detach() {
	[[ "$(domain_state)" == running ]] && nic_attached || return 0
	v detach-interface "$DOMAIN" --type network --mac "$NIC_MAC" --live >/dev/null
	local deadline=$((SECONDS + 30))
	while nic_attached; do
		((SECONDS < deadline)) || die "${DOMAIN} did not release its second network card within 30 seconds"
		sleep 1
	done
}

# Three more data disks, on a SCSI bus, which the btrfs suite attaches for the
# rebuild tests (scsi-attach, scsi-detach): a virtio-scsi controller and three
# 8 GiB volumes, made new at each attach so they are blank, each disk a target
# of its own with LUN 0, as a SATA port or a SAS disk is. The guest names them
# sdX and udev reads each one's WWN (wwn_of) and serial from the disk, as a
# SAS disk's. They are attached live only, as the second network card is, so
# a shutdown or a revert to clean leaves the VM without them, and the revert,
# vm-destroy and scsi-detach delete the volumes. The controller takes the
# domain's one free PCIe root port, the one the second network card takes:
# the two do not go on one VM at once.
readonly SCSI_VOLS=("${DOMAIN}-scsi1.qcow2" "${DOMAIN}-scsi2.qcow2" "${DOMAIN}-scsi3.qcow2")
# libvirt's names of the disks, which the guest's need not be.
readonly SCSI_DEVS=(sda sdb sdc)
readonly SCSI_CONTROLLER="<controller type='scsi' index='0' model='virtio-scsi'/>"
# NAA 5 (IEEE registered) under QEMU's OUI 52:54:00, one for each disk.
wwn_of() { echo "5525400e2000000$1"; }

scsi_attached() { v dumpxml "$DOMAIN" | grep -q "<controller type='scsi'"; }

# Prints the guest's names of the disks, udev's links of their WWNs, once udev
# has processed them: what the rebuild tests take (LINUXIO_REBUILD_DISKS).
scsi_attach() {
	local i path links=""
	scsi_detach
	connect
	v attach-device "$DOMAIN" /dev/stdin --live >/dev/null <<<"$SCSI_CONTROLLER"
	for i in 1 2 3; do
		v vol-create-as "$POOL" "${SCSI_VOLS[i - 1]}" 8G --format qcow2 >/dev/null
		path="$(v vol-path --pool "$POOL" "${SCSI_VOLS[i - 1]}")"
		v attach-device "$DOMAIN" /dev/stdin --live >/dev/null <<EOF
<disk type='file' device='disk'><driver name='qemu' type='qcow2' discard='unmap' detect_zeroes='unmap'/><source file='${path}'/><target dev='${SCSI_DEVS[i - 1]}' bus='scsi'/><wwn>$(wwn_of "$i")</wwn><serial>linuxio-scsi${i}</serial><address type='drive' controller='0' bus='0' target='$((i - 1))' unit='0'/></disk>
EOF
		links+="/dev/disk/by-id/wwn-0x$(wwn_of "$i") "
	done
	vm_ssh "udevadm wait --settle --timeout=60 ${links}" </dev/null >&2 ||
		die "${DOMAIN} did not show its SCSI disks within 60 seconds"
	echo "${links% }"
}

# Nothing to detach when the domain is off; the volumes go either way. The
# guest releases the controller after virsh returns, so this waits until it
# has.
scsi_detach() {
	local dev deadline=$((SECONDS + 30))
	if [[ "$(domain_state)" == running ]]; then
		for dev in "${SCSI_DEVS[@]}"; do
			if v domblklist "$DOMAIN" | awk -v dev="$dev" '$1 == dev { found = 1 } END { exit !found }'; then
				v detach-disk "$DOMAIN" "$dev" --live >/dev/null
			fi
		done
		if scsi_attached; then
			v detach-device "$DOMAIN" /dev/stdin --live >/dev/null <<<"$SCSI_CONTROLLER"
			while scsi_attached; do
				((SECONDS < deadline)) || die "${DOMAIN} did not release its SCSI controller within 30 seconds"
				sleep 1
			done
		fi
	fi
	delete_vols "$POOL" "${SCSI_VOLS[@]}"
}

# Shut the domain down in order when it runs, keeping its disks as they are:
# the test targets end with this, so no VM runs unused.
stop() {
	domain_exists || return 0
	[[ "$(domain_state)" != "shut off" ]] || return 0
	v shutdown "$DOMAIN" >/dev/null
	wait_for_shut_off 180
	say "${DOMAIN} is stopped; the next VM target starts it"
}

# Back to the clean snapshot, with no LinuxIO and four blank data disks
# (revert_to). The installed snapshot of an earlier run stays until the next
# one takes it again, and FRESH_FILE goes, so fresh leaves this VM alone.
reset() {
	domain_exists || die "${DOMAIN} does not exist; run make vm-create"
	has_clean_snapshot || die "${DOMAIN} has no ${SNAPSHOT} snapshot or keeps its data disks in it; run make vm-destroy, then make vm-create"
	revert_to "$SNAPSHOT"
	rm -f "${STATE}/installed" "$FRESH_FILE"
	say "${DOMAIN} reverted to ${SNAPSHOT} and stopped; the next VM target starts it"
}

# fresh NAME: what a browser run's spec file asks before its beforeAll, NAME
# being its Playwright project (one a file, playwright.vm.config.ts). It
# reverts the VM to the installed snapshot that prepare took for this run,
# with blank data disks, and boots it, so a file never starts from what
# another file left (the resync check started on the pool btrfs-rebuild.spec.ts
# had rebuilt on other disks, 2026-12-11). FRESH_FILE holds the file that
# last started: nothing is done for the same file again (Playwright goes on
# with a file in a new worker after a failure), and the first file after the
# snapshot is not reverted. Either way a new file starts once the VM's boot
# has finished: a sign-in, a hostname or a Docker network made while it ran
# took longer than their tests allow (2026-12-11). Without FRESH_FILE (no
# snapshot of this run) or outside make test-vm-browser (LINUXIO_VM_FRESH),
# it does nothing: test-vm-browser-rerun runs on the VMs as they are.
fresh() {
	local name=${1:-} last
	[[ -n $name ]] || die "usage: fresh NAME"
	[[ ${LINUXIO_VM_FRESH:-} == 1 && -f $FRESH_FILE ]] || return 0
	last="$(<"$FRESH_FILE")"
	[[ $last != "$name" ]] || return 0
	if [[ -n $last ]]; then
		say "${DOMAIN}: ${name} starts from the ${INSTALLED_SNAPSHOT} snapshot, after ${last}"
		revert_to "$INSTALLED_SNAPSHOT"
	fi
	connect
	# "degraded", for a failed unit, exits 1 and still means the boot has ended.
	vm_ssh timeout 300 systemctl is-system-running --wait >/dev/null || true
	echo "$name" >"$FRESH_FILE"
}

# Bring the clean snapshot up to date: revert to it, upgrade every package,
# switch the unattended apt timers off (the seed does that for a new VM; one
# created before it did still has them on) and take the snapshot again. An
# unattended upgrade that a power-cut check interrupts leaves dpkg broken, and
# a long list of waiting updates slows the Updates page the specs open. Fedora
# upgrades nothing by itself; its seed switches dnf-makecache.timer off. An
# Ubuntu VM created with the distribution's docker.io gets Docker's own
# packages here (use_docker_packages), and keeps them in the new snapshot.
update() {
	reset
	connect
	say "upgrading the packages of ${DOMAIN} (several minutes)"
	case $PKG in
	apt)
		vm_ssh sudo bash -s -- "$PACKAGE_TOOLS" <<'UPGRADE'
set -euo pipefail
systemctl disable --now apt-daily.timer apt-daily-upgrade.timer
# A run the boot started holds the dpkg lock; let it end by itself.
while systemctl is-active apt-daily.service apt-daily-upgrade.service | grep -Eqx 'active|activating'; do
	sleep 2
done
export DEBIAN_FRONTEND=noninteractive
apt-get -o DPkg::Lock::Timeout=600 -qq update
apt-get -o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confold -y -qq dist-upgrade
# The tools that assemble LinuxIO's package, for a VM made before the seed had
# them.
# shellcheck disable=SC2086 # one package a word
apt-get -o DPkg::Lock::Timeout=600 -y -qq install $1
sync
UPGRADE
		use_docker_packages
		;;
	dnf) vm_ssh "sudo dnf upgrade -y -q --refresh && sudo dnf install -y -q ${PACKAGE_TOOLS} && sync" </dev/null ;;
	esac
	v shutdown "$DOMAIN" >/dev/null
	wait_for_shut_off 180
	take_snapshot "$SNAPSHOT" "cloud-init done, packages upgraded $(date -u +%F), LinuxIO not installed"
	say "${DOMAIN} is upgraded and stopped (snapshot ${SNAPSHOT} taken again); next: make vm-install"
}

destroy() {
	if domain_exists; then
		if [[ "$(domain_state)" != "shut off" ]]; then v destroy "$DOMAIN" >/dev/null; fi
		v undefine "$DOMAIN" --snapshots-metadata >/dev/null
	fi
	delete_vols "$POOL" "$BASE_VOL" "$SYSTEM_VOL" "${DATA_VOLS[@]}" "${SCSI_VOLS[@]}"
	rm -f "${STATE}/known_hosts" "${STATE}/installed" "$FRESH_FILE"
	say "${DOMAIN} and its volumes are gone; the image cache stays in ${IMAGE_DIR}"
}

# The numbers of the VMs of this release that exist, 1 to 9: what the targets
# that act on every VM act on. 1 when there is none, so the command that
# follows says to create it.
existing() {
	local n
	local -a found=()
	for n in {1..9}; do
		if domain_exists "$(domain_name "$n")"; then found+=("$n"); fi
	done
	echo "${found[*]:-1}"
}

# The locks of a target's VMs. The recipe's shell (vm_lock in vm-lock.sh)
# opens the lock file of each VM it may take, from `locks N...` (`locks all`
# for pick: VMs 1 to MOST_VMS), and passes N:FD for each to lock or pick, which
# take the locks on those descriptors, so the locks stay with make's shell for
# the whole recipe. Both take them without
# waiting and under the "taking" lock, so that no other target finds part of
# a set held, and print the numbers they took.
locks() {
	local n
	(($# > 0)) || die "no VM to lock"
	[[ $* != all ]] || set -- $(seq "$MOST_VMS")
	mkdir -p "$LOCK_DIR"
	for n in "$@"; do
		[[ $n =~ ^[1-9]$ ]] || die "VM '${n}' is not a number from 1 to 9"
		echo "$n ${LOCK_DIR}/$(domain_name "$n")"
	done
}

take_guard() {
	mkdir -p "$LOCK_DIR"
	exec 6>"${LOCK_DIR}/taking"
	flock -w 30 6 || die "another VM target held ${LOCK_DIR}/taking for 30 seconds"
}

# lock N:FD...: the VMs a target names, all or none.
lock_vms() {
	local pair taken
	local -a got=()
	take_guard
	for pair in "$@"; do
		if ! flock -n "${pair#*:}"; then
			for taken in "${got[@]}"; do flock -u "${taken#*:}"; done
			die "$(domain_name "${pair%%:*}") is in use by another VM target; wait for it to end"
		fi
		got+=("$pair")
	done
	echo "${got[@]%%:*}"
}

# pick WANT N:FD...: the VMs of a test run that names none. Under the taking
# lock it first tries the lock of every VM from 1 to MOST_VMS. What other
# targets hold counts as spent memory: what a running one has not touched yet
# (untouched), and 4 GiB for one that is off or still being created, since
# its target will start it. A VM that runs with no target holding it was left
# up to look at (VM_KEEP=1), so it is left alone. Then, while the memory has
# room for one more (4 GiB and VM_PLAN_MARGIN_MIB for each VM of the run,
# HOST_RESERVE_MIB for the host), it takes the free VMs that
# hold no build install put there, then those that do, which their reset
# loses, then numbers that do not exist yet, which prepare creates; each in
# order. WANT is a number, or plan for as many
# as the host's threads allow (plan:MAX for MAX at most): PLAN_VMS for every
# PLAN_THREADS, less one VM for each test VM that runs or that another target holds,
# and one at least. Either way it takes no more than leaves the host with as
# many test VMs as it has threads, those that run or are held counted, and
# none when they are that many already. It says on stderr what it took, why
# no more and the threads and memory it counted, and fails when it took none.
pick() {
	local want=${1:-} threads others=0 room vm_kib plan_kib reserve_kib avail_kib others_kib=0 vms pair n fd name kib left_kib short="" line memory cpus=""
	local -a busy=() plain=() built=() missing=() got=() new=() reverted=()
	local -A spent=() fds=()
	shift
	[[ $want =~ ^([0-9]+|plan(:[0-9]+)?)$ ]] || die "usage: pick WANT|plan[:MAX] N:FD..."
	vm_kib=$((VM_MEMORY_GIB * 1048576)) reserve_kib=$((HOST_RESERVE_MIB * 1024))
	plan_kib=$((vm_kib + VM_PLAN_MARGIN_MIB * 1024))
	take_guard
	avail_kib="$(available_kib)"
	vms="$(untouched)"
	while read -r name kib; do
		[[ -n $name ]] || continue
		spent[$name]=$kib
		others_kib=$((others_kib + kib))
		others=$((others + 1))
	done <<<"$vms"
	for pair in "$@"; do
		n=${pair%%:*} fd=${pair#*:}
		name="$(domain_name "$n")"
		if ! flock -n "$fd"; then
			busy+=("$name")
			[[ -n ${spent[$name]+x} ]] || others_kib=$((others_kib + vm_kib)) others=$((others + 1))
		elif [[ -n ${spent[$name]+x} ]]; then
			flock -u "$fd"
			busy+=("${name} (running with no target: VM_KEEP=1?)")
		elif ! domain_exists "$name"; then
			fds[$n]=$fd missing+=("$n")
		elif [[ -e "$(state_of "$name")/installed" ]]; then
			fds[$n]=$fd built+=("$n")
		else
			fds[$n]=$fd plain+=("$n")
		fi
	done
	threads="$(nproc)"
	if [[ $want == plan* ]]; then
		room=$((threads * PLAN_VMS / PLAN_THREADS - others))
		cpus="; CPUs: ${threads} threads, ${PLAN_VMS} VMs for every ${PLAN_THREADS}, ${others} other test VMs"
		[[ $want != plan:* ]] || room=$((${want#plan:} < room ? ${want#plan:} : room))
		want=$room
	fi
	((want >= 1)) || want=1
	# The ceiling for every run, a number asked for included: no more test
	# VMs on the host than it has threads.
	room=$((threads - others))
	((room >= 1)) || die "no VM for this run: ${others} other test VMs run or are held, and the host has ${threads} threads"
	if ((want > room)); then
		cpus+="; ${want} asked, ${room} at most: no more test VMs than the host's ${threads} threads, and ${others} others run or are held"
		want=$room
	fi
	for n in "${plain[@]}" "${built[@]}" "${missing[@]}"; do
		((${#got[@]} < want)) || break
		left_kib=$((avail_kib - others_kib - reserve_kib - ${#got[@]} * plan_kib))
		if ((left_kib < plan_kib)); then
			short="another VM needs $(gib "$plan_kib") and $(gib $((left_kib > 0 ? left_kib : 0))) is left"
			break
		fi
		got+=("$n")
		[[ " ${missing[*]} " != *" $n "* ]] || new+=("$n")
		[[ " ${built[*]} " != *" $n "* ]] || reverted+=("$n")
	done
	for n in "${!fds[@]}"; do
		[[ " ${got[*]} " == *" $n "* ]] || flock -u "${fds[$n]}"
	done
	exec 6>&-
	memory="$(gib "$avail_kib") available, less $(gib "$others_kib") for other test VMs and $(gib "$reserve_kib") kept for the host"
	((${#got[@]} > 0)) || die "no VM for this run:${busy[*]:+ in use: ${busy[*]};}${short:+ ${short}} (${memory})"
	line="VM ${got[*]} for this run${new[*]:+ (created first: ${new[*]})}${reverted[*]:+ (VM ${reverted[*]} held an installed build, which the revert removes)}"
	((${#got[@]} == want)) || line+=", ${#got[@]} of ${want} wanted${short:+ (${short})}"
	((${#busy[@]} == 0)) || line+="; in use: ${busy[*]}"
	line+="${cpus}; memory: ${memory}"
	if ((${#got[@]} == 1)); then line+="; VM=${got[0]} names it again"; else line+="; VM='${got[*]}' names them again"; fi
	say "$line"
	echo "${got[*]}"
}

# plan: how many VMs a run that started now would plan for itself, what pick
# plan takes when every VM of the release is free: PLAN_VMS for every
# PLAN_THREADS of the host less the test VMs that run, as many as the memory
# has room for, and MOST_VMS at most. It takes nothing: make test-vm-all asks
# it once and shares the VMs between its two lanes.
plan() {
	local vms name kib others=0 others_kib=0 room left
	vms="$(untouched)"
	while read -r name kib; do
		[[ -n $name ]] || continue
		others=$((others + 1)) others_kib=$((others_kib + kib))
	done <<<"$vms"
	room=$(($(nproc) * PLAN_VMS / PLAN_THREADS - others))
	left=$((($(available_kib) - others_kib - HOST_RESERVE_MIB * 1024) / ((VM_MEMORY_GIB * 1024 + VM_PLAN_MARGIN_MIB) * 1024)))
	((room <= left)) || room=$left
	((room <= MOST_VMS)) || room=$MOST_VMS
	echo $((room > 0 ? room : 0))
}

# Runs a command of this script for the VMs VMS ("2 3") side by side. Each VM's
# output goes to LOG_DIR/vm-N-COMMAND.log. On a terminal one row per VM shows
# its steps as they end and the one running; elsewhere a line per step that
# ends. A VM that fails has the end of its log shown, and each fails with it.
# A shell without job control makes a background command ignore Ctrl-C, which
# would leave these running after the target was stopped: each takes it back.
#
# On a terminal the rows go on from one each to the next within a make recipe
# (the same parent shell), so a VM keeps one row from prepare to stop: each
# that ends with every VM passed leaves its rows' steps in ROWS, and the next
# draws over those rows with the steps added. A failure prints below the rows
# and a command run outside each may print too, so either ends them. The
# cursor is hidden while the rows are redrawn.
each() {
	local n status_dir failed=0 begun=$EPOCHSECONDS alive tty=0 drawn=0 cursor=: columns
	local -a vms=() codes=() ended=() logs=() shown=()
	read -ra vms <<<"${1:-}"
	[[ ${#vms[@]} -gt 0 && $# -ge 2 ]] || die "usage: each VMS COMMAND [ARGS]"
	for n in "${vms[@]}"; do [[ $n =~ ^[1-9]$ ]] || die "VM '${n}' is not a number from 1 to 9"; done
	shift
	[[ -t 2 ]] && tty=1
	((tty == 0)) || cursor="printf '\\e[?25h' >&2"
	mkdir -p "$LOG_DIR"
	status_dir="$(mktemp -d)"
	# shellcheck disable=SC2064 # the directory is fixed now
	trap "rm -f -- '${status_dir}'/[1-9] '${status_dir}'/[1-9].code '${status_dir}'/[1-9].before; rmdir -- '${status_dir}'; ${cursor}" EXIT
	if ((tty)); then
		printf '\e[?25l' >&2
		read -r _ columns < <(stty size </dev/tty 2>/dev/null) || true
		ROW_WIDTH=$((${columns:-0} > 0 ? columns - 1 : 80))
		rows_take "${vms[*]}" "$status_dir" && drawn=1
	fi
	for n in "${vms[@]}"; do
		logs[n]="${LOG_DIR}/vm-${n}-${1}.log"
		: >"${status_dir}/${n}"
		# The exit code lands in N.code, so the loop below never asks after a
		# process ID that may since belong to another program.
		(
			trap - INT QUIT
			code=0
			LINUXIO_VM_INDEX=$n LINUXIO_VM_STATUS="${status_dir}/${n}" "$0" "$@" </dev/null >"${logs[n]}" 2>&1 || code=$?
			echo "$code" >"${status_dir}/${n}.code"
		) &
		shown[n]=0
	done
	while true; do
		alive=0
		for n in "${vms[@]}"; do
			if [[ -z ${codes[n]:-} && -s "${status_dir}/${n}.code" ]]; then
				codes[n]=$(<"${status_dir}/${n}.code")
				ended[n]=$EPOCHSECONDS
			fi
			[[ -n ${codes[n]:-} ]] || alive=1
		done
		if ((tty)); then
			((drawn == 0)) || printf '\e[%dA' "${#vms[@]}" >&2
			for n in "${vms[@]}"; do
				printf '\e[2K%s\n' "$(vm_row "$n" "$1" "${status_dir}/${n}" "${codes[n]:-}" "$begun" "${ended[n]:-}")" >&2
			done
			drawn=1
		else
			for n in "${vms[@]}"; do
				shown[n]=$(vm_new_lines "$n" "$1" "${status_dir}/${n}" "${codes[n]:-}" "$begun" "${ended[n]:-}" "${shown[n]}")
			done
		fi
		((alive)) || break
		sleep 1
	done
	wait
	for n in "${vms[@]}"; do
		((codes[n] == 0)) && continue
		failed=1
		say "$(vm_tag "$n") failed; the end of ${logs[n]#"$REPO_ROOT"/}:"
		tail -n 25 "${logs[n]}" | sed 's/^/    /' >&2
	done
	# Another target's command in this checkout may remove ROWS meanwhile:
	# the next each then starts new rows, and this one has not failed.
	if ((tty && failed == 0)); then
		{
			mkdir -p "$ROWS" &&
				for n in "${vms[@]}"; do
					vm_steps "$n" "$1" "${status_dir}/${n}" "${codes[n]}" "$begun" "${ended[n]}" >"${ROWS}/${n}"
				done &&
				echo "$PPID ${vms[*]}" >"${ROWS}/owner"
		} 2>/dev/null || true
	fi
	return "$failed"
}

# rows_take VMS DIR: when the each before this one in the same recipe left
# rows for VMS, gives each VM their steps in DIR/N.before and says so. They are
# taken once: an each that is stopped part-way leaves none for the next.
rows_take() {
	local owner n
	owner="$(cat "${ROWS}/owner" 2>/dev/null)" || return 1
	rm -f "${ROWS}/owner"
	[[ $owner == "$PPID $1" ]] || return 1
	for n in $1; do
		cp "${ROWS}/${n}" "$2/${n}.before"
	done
}

color() { [[ -t 2 && -z ${NO_COLOR:-} ]]; }
paint() { if color; then printf '\e[%sm%s\e[0m' "$1" "$2"; else printf '%s' "$2"; fi; }
# Teal, amber, violet, blue: the colours the VM reporter gives the same VMs.
vm_tag() {
	local -r colors=(80 215 141 75)
	paint "1;38;5;${colors[($1 - 1) % 4]}" "vm$1"
}
duration() { if (($1 < 60)); then echo "${1}s"; else printf '%dm %02ds' $(($1 / 60)) $(($1 % 60)); fi; }

# The steps of VM N as "STATE NAME SECONDS" lines, in order, after those of the
# each before (FILE.before). A command that reports no steps (stop, reset,
# install) is one step of its own name. A step that was running when the VM
# failed is failed.
vm_steps() {
	local command=$2 file=$3 code=$4 begun=$5 end_epoch=$6 name state value
	local -a names=()
	local -A states=() values=()
	[[ ! -f "${file}.before" ]] || cat -- "${file}.before"
	while read -r name state value; do
		[[ -n ${states[$name]:-} ]] || names+=("$name")
		states[$name]=$state
		values[$name]=$value
	done <"$file"
	if ((${#names[@]} == 0)); then
		names=("$command")
		if [[ -z $code ]]; then
			states[$command]=run values[$command]=$begun
		else
			states[$command]=$([[ $code == 0 ]] && echo ok || echo fail) values[$command]=$((end_epoch - begun))
		fi
	fi
	for name in "${names[@]}"; do
		state=${states[$name]} value=${values[$name]}
		if [[ $state == run ]]; then
			if [[ -z $code ]]; then
				value=$((EPOCHSECONDS - value))
			else
				state=fail value=$((end_epoch - value))
			fi
		fi
		echo "$state $name $value"
	done
}

vm_step_text() {
	local state=$1 name=$2 value=$3 label
	case $name in
	ready) label="ready" ;;
	*) label="$name $(duration "$value")" ;;
	esac
	case $state in
	ok) printf '%s %s' "$(paint 32 ✓)" "$label" ;;
	fail) printf '%s %s' "$(paint 31 ✘)" "$(paint 31 "$label")" ;;
	run) printf '%s %s' "$(paint 1 ▶)" "$label" ;;
	esac
}

# A row stays on one line of the terminal, since one that wrapped would throw
# the redraw off: when it is wider than ROW_WIDTH its oldest steps give way to
# an ellipsis, and the last one always shows.
vm_row() {
	local n=$1 head state name value plain
	local -a steps=() widths=()
	local -i total i=0
	head="$(vm_tag "$n")  $(printf '%-15s' "$(domain_name "$n")")"
	plain="vm${n}  $(printf '%-15s' "$(domain_name "$n")")"
	total=${#plain}
	while read -r state name value; do
		steps+=("  $(vm_step_text "$state" "$name" "$value")")
		plain="  $(NO_COLOR=1 vm_step_text "$state" "$name" "$value")"
		widths+=("${#plain}")
		total+=${#plain}
	done < <(vm_steps "$@")
	while ((total > ROW_WIDTH && i < ${#steps[@]} - 1)); do
		# The first step to go makes room for "  …" as well.
		((total -= widths[i] - (i == 0 ? 3 : 0), i += 1))
	done
	((i == 0)) || head+="  …"
	printf '%s' "$head" "${steps[@]:i}"
	echo
}

# For a log or a pipe: a line for each step of VM N that ended since the
# first PRINTED ones, then the number of steps that have ended.
vm_new_lines() {
	local n=$1 printed=$7 i=0 state name value
	while read -r state name value; do
		[[ $state != run ]] || continue
		i=$((i + 1))
		((i > printed)) || continue
		printf '%s  %-15s  %s\n' "$(vm_tag "$n")" "$(domain_name "$n")" "$(vm_step_text "$state" "$name" "$value")" >&2
	done < <(vm_steps "${@:1:6}")
	echo "$i"
}

# Why virsh does not answer on this host, in one line; nothing when it does.
# make setup-vm (scripts/setup-vm.sh) installs and sets up what is named here.
host_unreachable() {
	local user
	if ! command -v virsh >/dev/null 2>&1; then
		echo "libvirt is not installed (no virsh): run make setup-vm"
		return
	fi
	[[ "$(v uri 2>/dev/null)" != qemu:///system ]] || return 0
	user="$(id -un)"
	if [[ " $(id -nG) " == *" libvirt "* ]]; then
		echo "virsh cannot reach qemu:///system though this user is in the libvirt group: is libvirt running? make setup-vm starts it"
	elif [[ " $(id -nG "$user") " == *" libvirt "* ]]; then
		# id with a name reads the group database, without one this process.
		echo "virsh cannot reach qemu:///system: ${user} joined the libvirt group after this session began, so log out and in again (on WSL: wsl --shutdown from Windows)"
	else
		echo "virsh cannot reach qemu:///system: ${user} is not in the libvirt group, run make setup-vm"
	fi
}

# The rest of what a VM needs of the host, each lack on a line of its own, for
# make check-vm-host and the start of test-vm-all and test-full. The network
# and the pool are looked up in the lists of active ones, which carry no
# translated words.
host_check() {
	local lacks=0
	if ! grep -qx -- "$NETWORK" <<<"$(v net-list --name)"; then
		say "the libvirt network '${NETWORK}' is not active: run make setup-vm"
		lacks=1
	fi
	if ! grep -qx -- "$POOL" <<<"$(v pool-list --name)"; then
		say "the libvirt storage pool '${POOL}' is not active: run make setup-vm"
		lacks=1
	fi
	if [[ ! -e /dev/kvm ]]; then
		say "no /dev/kvm: the VMs are KVM domains (on WSL: nestedVirtualization=true under [wsl2] in .wslconfig)"
		lacks=1
	fi
	return "$lacks"
}

unreachable="$(host_unreachable)"
[[ -z $unreachable ]] || die "$unreachable"

# A command run outside each may print below the rows each drew, so it ends
# them (see each).
[[ ${1:-} == each || -n ${LINUXIO_VM_STATUS:-} ]] || rm -rf -- "$ROWS"

case "${1:-}" in
create) create ;;
ensure) ensure ;;
install) install "${2:-}" ;;
repo-publish) repo_publish "${2:-}" "${3:-}" "${4:-}" ;;
ssh)
	connect
	shift
	# Debian keeps /usr/sbin, where sysctl, swapon and smbd are, out of a
	# user's PATH; a command of the specs finds them as on Ubuntu and Fedora.
	if (($#)); then
		# shellcheck disable=SC2016 # the VM's shell expands it
		vm_ssh 'PATH=$PATH:/usr/sbin:/sbin;' "$@"
	else
		vm_ssh
	fi
	;;
start) connect ;;
ip)
	connect
	echo "$IP"
	;;
password) cat "${STATE}/password" ;;
reboot) reboot_vm ;;
power-cut) power_cut ;;
off-for) off_for "${2:-}" ;;
throttle) throttle "${2:-}" "${3:-}" ;;
nic-attach) nic_attach ;;
nic-detach) nic_detach ;;
nic-mac) echo "$NIC_MAC" ;;
scsi-attach) scsi_attach ;;
scsi-detach) scsi_detach ;;
stop) stop ;;
reset) reset ;;
update) update ;;
destroy) destroy ;;
existing) existing ;;
locks)
	shift
	locks "$@"
	;;
lock)
	shift
	lock_vms "$@"
	;;
pick)
	shift
	pick "$@"
	;;
plan) plan ;;
fresh) fresh "${2:-}" ;;
# Exits 0 when the VM is running: make vm-ssh VM_KEEP=1 locks one that is not.
running) [[ "$(domain_state)" == running ]] ;;
host-check) host_check ;;
prepare) prepare "${2:-}" ;;
test)
	shift
	tests "$@"
	;;
each)
	shift
	each "$@"
	;;
*) die "usage: $(basename "$0") create | ensure | prepare [BUILD_DIR] | install BUILD_DIR | repo-publish BUILD_DIR VERSION [NOTE] | start | ssh [COMMAND] | ip | password | reboot | power-cut | off-for SECONDS | throttle DISK BYTES_PER_SEC | nic-attach | nic-detach | nic-mac | scsi-attach | scsi-detach | stop | reset | update | destroy | existing | locks N...|all | lock N:FD... | pick WANT N:FD... | plan | fresh NAME | running | host-check | test DIR [SUITE...] | each VMS COMMAND [ARGS]" ;;
esac
