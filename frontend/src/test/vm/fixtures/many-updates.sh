#!/bin/bash
# Run as root in the test VM. Installs version 1.0 of 150 packages named
# linuxio-e2e-many-NNN and serves 2.0 of each from a local apt source, so
# PackageKit answers the update list with a burst of signals far longer than
# the list's signal buffer. "remove" as the first argument undoes it.
# Where the host has dnf the packages are RPMs, built as the subpackages of
# one spec, and PackageKit is told to read the repository again.
set -euo pipefail

repo=/srv/linuxio-e2e-many-repo
list=/etc/apt/sources.list.d/linuxio-e2e-many.list
count=150

if command -v dnf >/dev/null; then
	repo_file=/etc/yum.repos.d/linuxio-e2e-many.repo
	if [[ "${1:-}" == remove ]]; then
		rpm -qa 'linuxio-e2e-many-*' | xargs -r rpm -e
		rm -rf "$repo" "$repo_file"
		pkcon -p refresh force >/dev/null
		exit 0
	fi
	work="$(mktemp -d)"
	trap 'rm -rf "$work"' EXIT
	for version in 1.0 2.0; do
		{
			printf 'Name: linuxio-e2e-many\nVersion: %s\nRelease: 1\nSummary: LinuxIO e2e packages of a long update list\nLicense: MIT\nBuildArch: noarch\n%%description\nLinuxIO e2e packages of a long update list.\n' "$version"
			for n in $(seq -w 1 "$count"); do
				printf '%%package -n linuxio-e2e-many-%s\nSummary: LinuxIO e2e package %s of a long update list\n%%description -n linuxio-e2e-many-%s\nLinuxIO e2e package %s of a long update list.\n%%files -n linuxio-e2e-many-%s\n' "$n" "$n" "$n" "$n" "$n"
			done
		} >"${work}/many.spec"
		rpmbuild -bb --quiet --define "_topdir ${work}/rpmbuild" "${work}/many.spec" >/dev/null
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
	rpm -qa 'linuxio-e2e-many-*' | xargs -r rpm -e
	rpm -i "${work}"/rpmbuild/RPMS/noarch/linuxio-e2e-many-*-1.0-1.noarch.rpm
	rm -rf "$repo"
	mkdir -p "$repo"
	cp "${work}"/rpmbuild/RPMS/noarch/linuxio-e2e-many-*-2.0-1.noarch.rpm "$repo/"
	cp "${work}/key.asc" "${repo}/RPM-GPG-KEY"
	createrepo_c -q "$repo"
	printf '[linuxio-e2e-many]\nname=LinuxIO e2e, many updates\nbaseurl=file://%s\nenabled=1\ngpgcheck=1\ngpgkey=file://%s/RPM-GPG-KEY\nmetadata_expire=0\n' "$repo" "$repo" >"$repo_file"
	pkcon -p refresh force >/dev/null
	exit 0
fi

if [[ "${1:-}" == remove ]]; then
	mapfile -t installed < <(dpkg-query -W -f '${Package}\n' 'linuxio-e2e-many-*' 2>/dev/null || true)
	if ((${#installed[@]} > 0)); then
		dpkg --purge "${installed[@]}" >/dev/null
	fi
	rm -rf "$repo" "$list"
	apt-get update -qq
	exit 0
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
rm -rf "$repo"
mkdir -p "$repo"
for n in $(seq -w 1 "$count"); do
	name="linuxio-e2e-many-${n}"
	for version in 1.0 2.0; do
		dir="${work}/${name}_${version}"
		mkdir -p "${dir}/DEBIAN"
		cat >"${dir}/DEBIAN/control" <<CONTROL
Package: ${name}
Version: ${version}
Architecture: all
Maintainer: LinuxIO e2e <e2e@localhost>
Description: LinuxIO e2e package ${n} of a long update list
CONTROL
		dpkg-deb --root-owner-group --build "$dir" "${work}/${name}_${version}.deb" >/dev/null
	done
	deb="${name}_2.0.deb"
	cp "${work}/${deb}" "${repo}/"
	{
		dpkg-deb --field "${repo}/${deb}"
		echo "Filename: ./${deb}"
		echo "Size: $(stat -c %s "${repo}/${deb}")"
		echo "SHA256: $(sha256sum "${repo}/${deb}" | cut -d' ' -f1)"
		echo
	} >>"${repo}/Packages"
done

dpkg -i "${work}"/linuxio-e2e-many-*_1.0.deb >/dev/null
echo "deb [trusted=yes] file:${repo} ./" >"$list"
apt-get update -qq
