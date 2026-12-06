#!/usr/bin/env bash
# Install and set up what the test VMs need on this host
# (docs/development/development.md, "Test VM"): QEMU with KVM, libvirt and its
# client, then what packaging/vm/linuxio-vm.sh counts on and a fresh libvirt
# does not always have: its daemon running, this user in the libvirt group,
# the default NAT network and the default storage pool, and the pool of the
# VMs' data disks on a tmpfs of its own, all active now and at boot.
# Everything that needs root runs through SUDO.
#
# It only adds: a network or a pool that exists is started and set to start
# at boot, never redefined, an /etc/fstab line of the tmpfs is left as it is,
# and no domain or volume is touched. A second run changes nothing and ends
# with the same report.
#
# Usage: SUDO=sudo setup-vm.sh
set -euo pipefail

fail() {
	echo "❌ setup-vm: $*" >&2
	exit 1
}

# The test VMs are x86_64 KVM domains started by the system's libvirt.
[[ "$(uname -m)" == x86_64 ]] || fail "the test VMs are x86_64 KVM domains; this host is $(uname -m)"
[[ -d /run/systemd/system ]] || fail "libvirt's daemon is started by systemd, which does not run here (on WSL: systemd=true under [boot] in /etc/wsl.conf, then wsl --shutdown)"

sudo_cmd=()
user="$(id -un)"
if [[ $EUID -ne 0 ]]; then
	read -r -a sudo_cmd <<<"${SUDO-sudo}"
else
	# Run as root through sudo, the VMs are still the caller's to drive.
	user="${SUDO_USER:-}"
fi

ID="" ID_LIKE=""
# shellcheck disable=SC1091
[[ ! -r /etc/os-release ]] || . /etc/os-release
case " ${ID} ${ID_LIKE} " in
*" debian "* | *" ubuntu "*)
	install=(apt-get install -y)
	packages=(
		# the hypervisor and its disk tool
		qemu-system-x86 qemu-utils
		# the daemon behind qemu:///system, virsh, and the default network
		# with the DHCP server it runs
		libvirt-daemon-system libvirt-clients libvirt-daemon-config-network dnsmasq-base
		# what the VM script calls besides virsh
		curl openssl python3 openssh-client
	)
	# One daemon for every driver; it brings its sockets up with it.
	units=(libvirtd.service)
	;;
*" fedora "* | *" rhel "*)
	install=(dnf install -y)
	packages=(
		qemu-kvm
		libvirt-daemon-kvm libvirt-client libvirt-daemon-config-network
		curl openssl python3 openssh-clients
	)
	# A daemon per driver, each started by its socket.
	units=(virtqemud.socket virtnetworkd.socket virtstoraged.socket virtnodedevd.socket virtnwfilterd.socket virtsecretd.socket virtinterfaced.socket)
	;;
*) fail "knows the Debian and RHEL families; /etc/os-release says ${ID:-nothing}" ;;
esac

run() {
	echo "+ ${sudo_cmd[*]:+${sudo_cmd[*]} }$*"
	"${sudo_cmd[@]}" "$@"
}
# virsh as root, since this shell is not in the libvirt group before the next
# login. Reads are not echoed.
v() { "${sudo_cmd[@]}" virsh -c qemu:///system "$@"; }
# `--name` lists carry no translated words, unlike net-info and pool-info.
active() { grep -qx -- "$2" <<<"$(v "$1-list" --name)"; }
defined() { grep -qx -- "$2" <<<"$(v "$1-list" --all --name)"; }

[[ ${install[0]} != apt-get ]] || run apt-get update
run "${install[@]}" "${packages[@]}"

for unit in "${units[@]}"; do
	# A release that has dropped or not yet split a driver has no such unit.
	[[ -n "$(systemctl list-unit-files --no-legend "$unit" 2>/dev/null)" ]] || continue
	run systemctl enable --now "$unit"
done
[[ "$(v uri 2>/dev/null)" == qemu:///system ]] ||
	fail "libvirt is installed and virsh still cannot reach qemu:///system as root; see: systemctl status ${units[0]}"

if ! defined net default; then
	xml=/usr/share/libvirt/networks/default.xml
	[[ -r $xml ]] || fail "no network named default, and no ${xml} to define it from"
	run virsh -c qemu:///system net-define "$xml"
fi
run virsh -c qemu:///system net-autostart default
active net default || run virsh -c qemu:///system net-start default

if ! defined pool default; then
	run virsh -c qemu:///system pool-define-as default dir --target /var/lib/libvirt/images
	run virsh -c qemu:///system pool-build default
fi
run virsh -c qemu:///system pool-autostart default
active pool default || run virsh -c qemu:///system pool-start default

# The data disks of the test VMs are in memory: a RAID sync or a balance
# writes every member in full, which wears the host's disk and can fill it.
# The size is the most they hold together, and what is not filled yet counts
# as spent memory when a VM starts (packaging/vm/linuxio-vm.sh); change it in
# /etc/fstab.
ram_pool=linuxio-e2e-ram ram_dir=/var/lib/libvirt/linuxio-e2e-ram
if ! grep -Eq "^[^#]*[[:space:]]${ram_dir}[[:space:]]" /etc/fstab; then
	run mkdir -p "$ram_dir"
	# A line of its own even where the file's last one has no newline.
	run sh -c "printf '\\ntmpfs %s tmpfs size=25%%,mode=0711 0 0\\n' '${ram_dir}' >>/etc/fstab"
	# systemd makes its mount units from the file as it was at boot.
	run systemctl daemon-reload
fi
mountpoint -q "$ram_dir" || run mount "$ram_dir"
defined pool "$ram_pool" || run virsh -c qemu:///system pool-define-as "$ram_pool" dir --target "$ram_dir"
run virsh -c qemu:///system pool-autostart "$ram_pool"
active pool "$ram_pool" || run virsh -c qemu:///system pool-start "$ram_pool"

getent group libvirt >/dev/null || fail "the libvirt packages made no libvirt group"
if [[ -z $user ]]; then
	echo "⚠️  Run as root with no SUDO_USER: add the user who runs the VM targets to the libvirt group (usermod -aG libvirt USER)" >&2
elif [[ " $(id -nG "$user") " != *" libvirt "* ]]; then
	run usermod -aG libvirt "$user"
fi

# The VM script serves cloud-init's seed from the network's own address.
grep -q "ip address='192.168.122.1'" <<<"$(v net-dumpxml default)" ||
	echo "⚠️  The default network is not on 192.168.122.1, the address packaging/vm/linuxio-vm.sh serves the VMs' first boot from" >&2
[[ -e /dev/kvm ]] ||
	echo "⚠️  No /dev/kvm: the test VMs need KVM. Turn on virtualisation in the firmware, or nested virtualisation where this host is a VM itself (on WSL: nestedVirtualization=true under [wsl2] in .wslconfig)" >&2

echo "✅ libvirt is ready for the test VMs."
if [[ -n $user && $EUID -ne 0 && " $(id -nG) " != *" libvirt "* ]]; then
	echo "   ${user} is in the libvirt group from the next login: log out and in again (on WSL: wsl --shutdown from Windows), then make check-vm-host"
else
	echo "   Next: make check-vm-host"
fi
