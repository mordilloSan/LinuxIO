#!/usr/bin/env bash
# Install the distribution packages LinuxIO's development needs, with apt or
# dnf through SUDO. What needs no root (Node, the Go tools, the frontend
# packages) is `make setup`; the test VMs' libvirt is `make setup-vm`, and
# Docker is not installed here (docs/development/development.md,
# "Prerequisites").
#
# The required packages are installed in one transaction and a failure ends
# the script. The optional ones are tried together and then one by one, so a
# package a release does not carry is named at the end and stops nothing.
#
# Usage: SUDO=sudo setup-system.sh
set -euo pipefail

fail() {
	echo "❌ setup-system: $*" >&2
	exit 1
}

sudo_cmd=()
if [[ $EUID -ne 0 ]]; then
	read -r -a sudo_cmd <<<"${SUDO-sudo}"
fi

ID="" ID_LIKE=""
# shellcheck disable=SC1091
[[ ! -r /etc/os-release ]] || . /etc/os-release
case " ${ID} ${ID_LIKE} " in
*" debian "* | *" ubuntu "*)
	install=(apt-get install -y)
	required=(
		# the build: make, the C compiler and what linuxio-auth links
		build-essential pkg-config libpam0g-dev libsystemd-dev
		# setup and versions: nvm's download, the version from git
		ca-certificates curl git
		# make test: check-docs, update-build-pins and the shell checks
		ripgrep jq
		# make package-deb and make localinstall
		debhelper
	)
	optional=(
		# shell scripts are checked and formatted with these
		shellcheck shfmt
		# make test-auth-pam, which skips without them
		libpam-wrapper libnss-wrapper libuid-wrapper
		# make analyze-auth
		cppcheck clang-tools clang-tidy bear
	)
	go_package=golang-go
	;;
*" fedora "* | *" rhel "*)
	install=(dnf install -y)
	required=(
		gcc make pkgconf-pkg-config pam-devel systemd-devel
		ca-certificates curl git
		ripgrep jq
		# make package-rpm and make localinstall
		rpm-build systemd-rpm-macros selinux-policy-devel
	)
	optional=(
		# Fedora packages no shfmt
		ShellCheck
		pam_wrapper nss_wrapper uid_wrapper
		cppcheck clang-tools-extra bear
	)
	go_package=golang
	;;
*) fail "knows the Debian and RHEL families; /etc/os-release says ${ID:-nothing}" ;;
esac

# A Go already on PATH stays the one in use: go.mod's version is fetched by Go
# itself, so the distribution's package is only a way to get a first one.
command -v go >/dev/null 2>&1 || required+=("$go_package")

run() {
	echo "+ ${sudo_cmd[*]:+${sudo_cmd[*]} }$*"
	"${sudo_cmd[@]}" "$@"
}

[[ ${install[0]} != apt-get ]] || run apt-get update
run "${install[@]}" "${required[@]}"

skipped=()
if ! run "${install[@]}" "${optional[@]}"; then
	for package in "${optional[@]}"; do
		run "${install[@]}" "$package" || skipped+=("$package")
	done
fi

# Go switches to go.mod's toolchain by itself from 1.21 on.
if command -v go >/dev/null 2>&1; then
	go_version="$(GOTOOLCHAIN=local go env GOVERSION 2>/dev/null | sed 's/^go//')"
	if [[ -n $go_version && $(printf '%s\n1.21\n' "$go_version" | sort -V | head -n1) != 1.21 ]]; then
		echo "⚠️  Go ${go_version} is older than 1.21: install a newer one from https://go.dev/dl/" >&2
	fi
fi

if ((${#skipped[@]})); then
	echo "⚠️  Not installed (optional): ${skipped[*]}" >&2
fi
echo "✅ System packages ready. Next: make setup"
