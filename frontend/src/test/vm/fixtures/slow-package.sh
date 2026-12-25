#!/bin/bash
# Run as root in the test VM. Installs version 1.0 of linuxio-e2e-slow and
# serves 2.0 from a local apt source, so PackageKit offers an update whose
# postinst takes 20 seconds. The source names no changelog, as Docker's does
# not, and the package has a Homepage, which the Updates page links to then.
# "remove" as the first argument undoes it: the source has no Release file
# and no translations, and PackageKit fails every refresh while it is there.
#
# Where the host has dnf it does the same with RPMs: a repository
# PackageKit is told to read again, since it keeps a cache of its own, and a
# %post that sleeps under the name the DEB's postinst has, so the spec finds
# either with one pgrep. Each upgrade adds a line to
# /var/tmp/linuxio-e2e-slow.upgrades, where the DEB's are read from dpkg's log.
set -euo pipefail

repo=/srv/linuxio-e2e-repo
list=/etc/apt/sources.list.d/linuxio-e2e.list

if command -v dnf >/dev/null; then
	repo_file=/etc/yum.repos.d/linuxio-e2e.repo
	if [[ "${1:-}" == remove ]]; then
		rpm -e linuxio-e2e-slow 2>/dev/null || true
		rm -rf "$repo" "$repo_file"
		pkcon -p refresh force >/dev/null
		exit 0
	fi
	work="$(mktemp -d)"
	trap 'rm -rf "$work"' EXIT
	for version in 1.0 2.0; do
		cat >"${work}/slow.spec" <<SPEC
Name: linuxio-e2e-slow
Version: ${version}
Release: 1
Summary: LinuxIO e2e package whose upgrade takes 20 seconds
License: MIT
URL: https://linuxio-e2e.invalid/slow
BuildArch: noarch
%description
LinuxIO e2e package whose upgrade takes 20 seconds.
%post
if [ "\$1" -ge 2 ]; then
	echo upgraded >>/var/tmp/linuxio-e2e-slow.upgrades
	exec -a linuxio-e2e-slow.postinst sleep 20
fi
%files
SPEC
		rpmbuild -bb --quiet --define "_topdir ${work}/rpmbuild" "${work}/slow.spec" >/dev/null
	done
	# Fedora's rpm installs no package whose signature it cannot check, so the
	# packages are signed with a key made once in the VM and imported.
	export GNUPGHOME=/var/lib/linuxio-e2e-gnupg
	if ! gpg --batch --list-secret-keys '=LinuxIO e2e' >/dev/null 2>&1; then
		install -d -m 0700 "$GNUPGHOME"
		gpg --batch --quiet --passphrase '' --quick-gen-key 'LinuxIO e2e' rsa3072 sign never
	fi
	gpg --batch --armor --export '=LinuxIO e2e' >"${work}/key.asc"
	rpm --import "${work}/key.asc"
	rpmsign --addsign --define '_gpg_name LinuxIO e2e' "${work}"/rpmbuild/RPMS/noarch/*.rpm >/dev/null 2>&1
	# Taken out first: an install over 2.0 would be an upgrade and sleep.
	rpm -e linuxio-e2e-slow 2>/dev/null || true
	rpm -i "${work}/rpmbuild/RPMS/noarch/linuxio-e2e-slow-1.0-1.noarch.rpm"
	rm -rf "$repo"
	mkdir -p "$repo"
	cp "${work}/rpmbuild/RPMS/noarch/linuxio-e2e-slow-2.0-1.noarch.rpm" "$repo/"
	cp "${work}/key.asc" "${repo}/RPM-GPG-KEY"
	createrepo_c -q "$repo"
	printf '[linuxio-e2e]\nname=LinuxIO e2e\nbaseurl=file://%s\nenabled=1\ngpgcheck=1\ngpgkey=file://%s/RPM-GPG-KEY\nmetadata_expire=0\n' "$repo" "$repo" >"$repo_file"
	pkcon -p refresh force >/dev/null
	exit 0
fi

if [[ "${1:-}" == remove ]]; then
	dpkg --purge linuxio-e2e-slow >/dev/null
	rm -rf "$repo" "$list"
	apt-get update -qq
	exit 0
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
for version in 1.0 2.0; do
	mkdir -p "${work}/${version}/DEBIAN"
	cat >"${work}/${version}/DEBIAN/control" <<CONTROL
Package: linuxio-e2e-slow
Version: ${version}
Architecture: all
Maintainer: LinuxIO e2e <e2e@localhost>
Homepage: https://linuxio-e2e.invalid/slow
Description: LinuxIO e2e package whose upgrade takes 20 seconds
CONTROL
	# configure with a previous version is an upgrade.
	# shellcheck disable=SC2016 # expanded by the postinst, not here
	printf '#!/bin/sh\nif [ "$1" = configure ] && [ -n "$2" ]; then sleep 20; fi\n' >"${work}/${version}/DEBIAN/postinst"
	chmod 755 "${work}/${version}/DEBIAN/postinst"
	dpkg-deb --root-owner-group --build "${work}/${version}" "${work}/linuxio-e2e-slow_${version}.deb" >/dev/null
done

dpkg -i "${work}/linuxio-e2e-slow_1.0.deb" >/dev/null
rm -rf "$repo"
mkdir -p "$repo"
deb=linuxio-e2e-slow_2.0.deb
cp "${work}/${deb}" "${repo}/"
{
	dpkg-deb --field "${repo}/${deb}"
	echo "Filename: ./${deb}"
	echo "Size: $(stat -c %s "${repo}/${deb}")"
	echo "SHA256: $(sha256sum "${repo}/${deb}" | cut -d' ' -f1)"
} >"${repo}/Packages"
echo "deb [trusted=yes] file:${repo} ./" >"$list"
apt-get update -qq
