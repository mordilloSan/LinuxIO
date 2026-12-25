# Development targets and overrides

The repository Makefile is the supported entry point for setup, checks, tests,
builds, and packaging. `Makefile` owns the public variables, validation and
`.PHONY`; targets live in `mk/{toolchain,go,frontend,auth,quality,install,vm}.mk`
and the longer shell programs behind them in `scripts/`.

- [Prerequisites](#prerequisites): every dependency, and the two targets that
  install them
- [Initial setup](#initial-setup): from a clone to an installed LinuxIO
- [Running the checks](#running-the-checks): focused targets, `make test`,
  `make test-full`, the browser tests
- [Development loop](#development-loop): hot reload and the VS Code tasks
- [Builds and packages](#builds-and-packages): binaries, `make reinstall`,
  the DEB and RPM, the signed repositories
- [Test VM](#test-vm): the disposable VMs for root, kernel, systemd and reboot
  checks
- [Overrides](#overrides): the variables a command line or the environment
  may set
- [Releases](#releases), [Dependency updates](#dependency-updates),
  [Distro and WireGuard icons](#distro-and-wireguard-icons)
- [Target index](#target-index)

## Prerequisites

Two targets install what development and `make test` need:

```sh
make setup-system   # the distribution's packages, with apt or dnf through sudo
make setup          # Node, the Go tools and the frontend packages, without root
```

Two more install what the browser tests and the test VMs need, and with them
`make test-full` has everything:

```sh
make setup-frontend-browser   # Playwright Chromium, a download into ~/.cache/ms-playwright
make setup-vm                 # QEMU and libvirt for the test VMs, through sudo
```

Only git, to clone the repository, and GNU Make have to be there first
(`sudo apt install git make`, or `sudo dnf install git make`).

### What `make setup-system` installs

`scripts/setup-system.sh` reads the family from `/etc/os-release` and installs
the packages below. It is the only setup step that uses `sudo`
(`SUDO=...` gives another command). The required packages are installed
together and a failure stops it. The optional ones never stop it: one that a
release does not carry is named at the end.

| Needed for | Debian, Ubuntu | Fedora, RHEL | |
| --- | --- | --- | --- |
| The build: Make, the C compiler, PAM and systemd headers | `build-essential`, `pkg-config`, `libpam0g-dev`, `libsystemd-dev` | `gcc`, `make`, `pkgconf-pkg-config`, `pam-devel`, `systemd-devel` | required |
| nvm's download, and the version from git | `ca-certificates`, `curl`, `git` | the same | required |
| `check-docs` (part of `make test`) and `update-build-pins` | `ripgrep`, `jq` | the same | required |
| `make package-deb` or `make package-rpm`, and `make reinstall` | `debhelper` | `rpm-build`, `systemd-rpm-macros`, `selinux-policy-devel` | required |
| Go, only when no `go` is on PATH | `golang-go` | `golang` | required |
| Checking and formatting shell scripts | `shellcheck`, `shfmt` | `ShellCheck` (Fedora packages no `shfmt`) | optional |
| `test-auth-pam`, which skips without them | `libpam-wrapper`, `libnss-wrapper`, `libuid-wrapper` | `pam_wrapper`, `nss_wrapper`, `uid_wrapper` | optional |
| `analyze-auth` | `cppcheck`, `clang-tools`, `clang-tidy`, `bear` | `cppcheck`, `clang-tools-extra`, `bear` | optional |

Any Go from 1.21 on works, since Go fetches the exact version `go.mod` pins.
A Go already on PATH is left alone; linux-toolbox and <https://go.dev/dl/>
give the current release where the distribution's is older than 1.21.

### What `make setup` installs

`make setup` needs no root and writes only under your home folder and the
checkout. `make test` and `make build` run it themselves.

| What | Version | Where |
| --- | --- | --- |
| Node.js, through nvm | `NODE_VERSION` in `packaging/build/pins.env` | `NVM_DIR` (`~/.nvm`) |
| golangci-lint, modernize, deadcode, govulncheck, actionlint | their `*_VERSION` in `packaging/build/pins.env` | `GO_TOOLS_DIR` (`~/.go`) |
| The frontend's npm packages | `frontend/package-lock.json` | `frontend/node_modules` |

The build reaches Node through the pinned version's own folder
(`~/.nvm/versions/node/v<version>/bin`) and never changes nvm's default or the
`~/.nvm/versions/node/current` link, so the Node your shells use stays yours.

`make setup-frontend` installs only the frontend packages.
`make check-c-build-deps` names a missing C compiler, `libsystemd-dev` or
`libpam-dev` without installing anything.

### What `make setup-vm` installs

`scripts/setup-vm.sh` installs what the [Test VM](#test-vm) needs on this host
and sets it up, through `sudo` like `setup-system`:

| | Debian, Ubuntu | Fedora, RHEL |
| --- | --- | --- |
| The hypervisor | `qemu-system-x86`, `qemu-utils` | `qemu-kvm` |
| libvirt, `virsh` and the default network | `libvirt-daemon-system`, `libvirt-clients`, `libvirt-daemon-config-network`, `dnsmasq-base` | `libvirt-daemon-kvm`, `libvirt-client`, `libvirt-daemon-config-network` |
| What the VM script calls besides `virsh` | `curl`, `openssl`, `python3`, `openssh-client` | `curl`, `openssl`, `python3`, `openssh-clients` |

It then starts libvirt now and at boot (`libvirtd.service` on Debian and
Ubuntu, the per-driver `virt*d.socket` units on Fedora), defines the `default`
NAT network and the storage pool `linuxio-e2e` of the VMs' disks when they
are missing, starts both and sets them to start at boot, and adds you to the
`libvirt` group. The pool is the folder `VM_POOL_DIR` names
(`make setup-vm VM_POOL_DIR=/mnt/vms`), `/var/lib/libvirt/linuxio-e2e` when it
is not given; mount a drive kept for the VMs there first ([The VM](#the-vm)).
It only adds: a network or pool that exists is never redefined, and no domain
or volume is touched. A second run changes nothing, and one given a
`VM_POOL_DIR` other than the folder of the pool that exists fails, with the
commands that move it (every test VM is destroyed first, since a pool that is
undefined takes nothing with it and the rig finds a VM's volumes by the pool).

The group reaches your shells at the next login, so log out and in again
before the first VM target; on WSL that is `wsl --shutdown` from Windows. WSL
also needs systemd (`systemd=true` under `[boot]` in `/etc/wsl.conf`), which
the script checks before it installs, and nested virtualisation for
`/dev/kvm`, which it names at the end when it is missing.

`make check-vm-host` says whether the host is ready, and names each thing that
is not with what fixes it: `virsh` reaching `qemu:///system`, the `default`
network and pool being active, and `/dev/kvm`.

### What none of them installs

- `systemd-analyze`, which `check-systemd` (part of `make test`) needs: it
  comes with systemd.
- Playwright Chromium, for the browser tests, is not part of `make setup`,
  since it is a large download only they use: `make setup-frontend-browser`
  downloads it. `make check-frontend-browser` says whether the Chromium of the
  Playwright version in `package.json` is there; `test-frontend-browser`,
  `test-vm-browser` and `test-vm-browser-rerun` run it first, so a missing
  browser is one line naming the target instead of every spec failing to
  launch.
- Docker with its Compose plugin, optional. With `docker` on PATH, `make test`
  also runs the two Compose validation tests in
  `backend/bridge/handlers/docker/compose_test.go`, which skip without it.
  `make test-docker-update-integration` needs a running Docker daemon with
  Compose; the test VM's `docker` suite runs the same tests in a VM and needs
  no Docker on the host.

The package itself needs only PAM, polkit, PackageKit and systemd
([Packages](../packaging.md#installing)). Docker and the other optional host
capabilities are installed after sign-in from LinuxIO Capability Manager;
Docker's entry runs Docker's convenience script and streams its output.

## Initial setup

```sh
git clone https://github.com/mordilloSan/LinuxIO
cd LinuxIO
make setup-system
make setup
make build
make reinstall
```

The webserver embeds `backend/webserver/web/frontend/`, which is gitignored and
holds the Vite build. Without it no Go package that imports the webserver
compiles, so `make dev-prep` creates empty placeholder files there when they
are missing. The Go check targets (`golint`, `test-go`, `test-backend`,
`check-backend`, `deadcode`, `test`) and `make dev` run it themselves. The
build targets do not, so a release binary never embeds a placeholder beside a
real Vite build; run `make dev-prep` or `make build-vite` before
`make fastbuild` on a fresh checkout or after `make clean`.

## Running the checks

Prefer focused targets when working on one area:

```sh
make check-frontend
make check-backend
make test-frontend-browser
```

Primary user-facing validation targets have a `-quiet` form. It prints a short
summary and saves the complete output under `quiet_log_dir` (default:
`.cache/test-logs`):

```sh
make check-backend-quiet
make test-quiet quiet_failure_lines=80
```

`make test` is the whole check of the tree on this machine: lint, types, the
frontend and backend unit tests, the C auth tests, deadcode, the packaging
fixtures, and `check-docs`, `check-make-vars`, `check-actions` (actionlint)
and `check-systemd` (`systemd-analyze verify` of the units). It leaves out what
needs a browser, the network or the test VMs.

`make test-full` runs everything: `make test`, `test-frontend-browser`,
`test-assistant-agent-integration` and `test-vm-all`, one after another. Like
`test-vm-all`, a failure does not stop it, it ends with each one's result and
time and fails when one failed, Ctrl-C ends it once the target running stops,
and it takes no `SUITES`, `PLAYWRIGHT_ARGS` or `DISTRO`. It runs as long as
`test-vm-all` and a few minutes more, and it is the owner's to run.

Before anything is built it runs `check-frontend-browser` and `check-vm-host`,
both of them, and does not start when either fails: a host with no Playwright
Chromium or no libvirt is told so at once, with the target that installs each
(`setup-frontend-browser`, `setup-vm`), and the last run's logs stay.
`test-vm-all` starts with `check-vm-host` in the same way.

Its recap names each one's log and is also kept in
`.cache/test-logs/test-full/recap.log`, beside `make test`'s output
(`test.log`), which `make test` does not keep itself; the folder is emptied as
`test-full` starts. `test-frontend-browser` and
`test-assistant-agent-integration` write every line, whether run alone or by
`test-full`, to `.cache/test-logs/test-frontend-browser.log` and
`.cache/test-logs/test-assistant-agent-integration.log`, replaced by each run;
`test-vm-all` keeps its own in `.cache/test-logs/test-vm-all/`.

`test-packages` is not in it, since it checks packages a release build
assembles.

Do not invoke `go test`, Vitest, TypeScript, linters, or formatters directly;
use the corresponding Make target.

### Browser tests

The browser tests serve the built frontend on `127.0.0.1:4174`. A failed run can
leave its `vite preview --config config/browser.vite.config.ts` alive, and the
next run then fails with "already used"; several sessions working in the same
checkout meet the same port. Before `make test-frontend-browser-quiet`, look
with `ss -ltn | rg 4174` and `pgrep -af 'vite preview'`, and stop only a
leftover preview:

```sh
pkill -f '^node .*vite preview --config config/browser.vite.config.ts'
```

The `^node` anchor matters: without it `pkill -f` also matches the shell that
runs it. The spec files run side by side on half the CPUs (Playwright's
default), each file's tests in order; every page mocks its own backend, so they
share only the preview server. Two runs at once slow each other down, so a
timing assertion that fails while a second browser log in `.cache/test-logs`
starts within seconds of yours is rerun when the machine is quiet, or alone
with `PLAYWRIGHT_ARGS="--workers=1"`;
`PLAYWRIGHT_ARGS="<spec> --repeat-each 2"` confirms the spec is stable.

On a terminal the run keeps Playwright's colours (`NO_COLOR=1` turns them off);
its log, `.cache/test-logs/test-frontend-browser.log`, is always without them.
`test-assistant-agent-integration` colours its result lines the same way.

## Development loop

For frontend hot reload, start the backend through systemd and run `make dev`.
Vite serves on port `3000` by default and proxies backend requests to port
`8090`. Go/backend or bridge changes are rebuilt and installed with
`make reinstall`.

`make dev` starts only the Vite development server and tails LinuxIO logs. The
backend still runs through systemd. `make dev-stop` stops Vite from any
terminal, and every running `make dev` exits once Vite is gone; interrupting
`make dev` stops Vite only when that run started it.

### VS Code integration

`.vscode/tasks.json` defines `make dev` and `make dev-stop` as tasks. `make dev`
runs in its own terminal that is never revealed automatically (`reveal:
"never"`), so the log tail stays available without taking over the panel, and
that closes when `make dev` exits, for example after `make dev-stop`.

`.vscode/dev-status/` is an optional workspace extension that adds a status bar
dot: green while the Vite pid in `frontend/.vite-dev.pid` is alive, grey
otherwise. Hovering it shows links to start or stop the dev server (by running
the two tasks) and to show the `make dev` terminal. It only activates in a
checkout that has `scripts/dev.sh`. Install it once on the machine that runs the
VS Code server, then run `Developer: Reload Window`:

```sh
make dev-status-install     # symlink the extension into the extensions directory
make dev-status-uninstall   # remove the symlink
```

Both targets only touch the `linuxio.linuxio-dev-status-*` symlink, so the
extension always runs from the checkout. Install is safe to repeat. The target
directory is `VSCODE_EXTENSIONS_DIR`, which defaults to
`~/.vscode-server/extensions` when it exists and `~/.vscode/extensions` otherwise.

The extension also ships the key bindings, because VS Code has no
workspace-level `keybindings.json` and a repo cannot carry bindings any other
way. They apply only while the extension is active in a LinuxIO checkout (the
`linuxioDevStatus.active` context), so installing it is all a contributor does;
a binding of the same key in the user's own `keybindings.json` wins over them.

| Key | Command | Does |
| --- | --- | --- |
| `Ctrl+Shift+1` | `linuxioDevStatus.start` | Runs the `make dev` task. |
| `Ctrl+Shift+2` | `linuxioDevStatus.stop` | Runs the `make dev-stop` task. |
| `Ctrl+Shift+3` | `linuxioDevStatus.reinstall` | Asks for the sudo password in a masked prompt, then runs `make reinstall` in a visible terminal. |

`make reinstall` calls `sudo` from the Makefile, and `sudo` caches credentials
per terminal, so priming it first would not help. The reinstall command instead
runs `make reinstall SUDO='sudo -A'` (`SUDO` defaults to `sudo` in
`mk/install.mk`) with `SUDO_ASKPASS` pointing at
`.vscode/dev-status/askpass.sh`, which prints `$LINUXIO_SUDO_PASSWORD`. That
variable is set only in the task's environment: the password is never written
to disk, put on a command line or shown in the terminal, but the build tools
that `make` starts inherit it. A wrong password fails the task, and you press
`Ctrl+Shift+3` again. Changing a binding or command needs the extension's
`version` bumped in `package.json`, then `make dev-status-install` and a window
reload, because the symlink name carries the version.

## Builds and packages

### Build targets

Built binaries land in `build/` (`BIN_DIR`); the recipes are in `mk/go.mk`
and `mk/auth.mk`:

| Target | Output | Notes |
|--------|--------|-------|
| `make build-cli` | `linuxio` | Go |
| `make build-backend` | `linuxio-webserver` | Go; embeds version + **bridge SHA-256** |
| `make build-bridge` | `linuxio-bridge` | Go; `CGO_ENABLED=1`, so `os/user` finds SSSD and LDAP users |
| `make build-auth` | `linuxio-auth` | C; hardened flags (RELRO, PIE, FORTIFY, stack-clash, LTO), links `libpam` + `libsystemd` |
| `make build-docker-update` | `linuxio-docker-update` | Go; scheduled Docker updater |
| `make build-indexer` | `linuxio-indexer` | Go + SQLite; FTS5 enabled, extension loading left out |
| `make build-monitoring` | `linuxio-monitoring` | Go + SQLite; `CGO_ENABLED=1`, plus the `glibc` tag on amd64 for NVML |
| `make build-worker` | `linuxio-worker` | Go; the timer jobs and unit hooks systemd starts with a word |

`make build-binaries` (used by `make build` and `make fastbuild`) builds all
eight: `build-go-binaries` builds every Go binary, hashing the freshly built
`linuxio-bridge` and passing it as `BRIDGE_SHA256` into the webserver build so
the pin always matches, then `build-auth` builds the C helper, and
`third-party-notices` writes `build/THIRD_PARTY_NOTICES.md`, the notices the
packages install, from the programs and the frontend bundle
([Packages](../packaging.md#third-party-notices)). `make print-binaries` lists
the shipped-binary names that the release workflow and the package tests
consume. Only `common/version.Version` is stamped into the binaries that
report a version, at link time.

### Development install

`make reinstall` installs this checkout as a package, the way a release
installs: it runs `make fastbuild`, picks the DEB or the RPM from
`/etc/os-release` (the Debian or the RHEL family), assembles it as you from
those programs (below) and installs it with `apt-get install --reinstall` or
`dnf install` (`dnf reinstall` for the version already installed). Only the
package manager and a closing `systemctl start linuxio.target` run through
`SUDO` (`sudo` unless overridden). The package restarts LinuxIO when it was
running and leaves a stopped one stopped; the start brings that one up. The
package refuses to install over a LinuxIO that the install script of v0.54 or
earlier put in ([Refusing a script install](../packaging.md#refusing-a-script-install)).

### Packages

`make package-root DESTDIR=<empty folder>` stages the tree both packages
install, and `make package-deb` and `make package-rpm` assemble the DEB and
the RPM from the programs in `build/` into `build/packages/`
(`PACKAGES_DIR`), at `PACKAGE_VERSION` (from git; `PACKAGE_VERSION=...` on the
command line gives another, such as a higher one to try an upgrade with).
None of them builds a program; each runs as you and fails with the name of
the package to install when its tool is missing (debhelper, rpm-build), so a
Debian-family host assembles its RPM in a Fedora test VM. `make
test-packages` (`test-packages-quiet`) checks every LinuxIO package in
`PACKAGES_DIR` against `build/`, and `make test-packaging-scripts`, part of
`make test`, runs the host-independent fixtures of the packaging scripts and
files. What the scripts lay out, what the packages do when they are
installed, upgraded and removed, and what each check holds them to is in
[Packages, installation and updates](../packaging.md#how-the-packages-are-built).

### Signed repositories

`make repo-apt` and `make repo-rpm` add the packages in `PACKAGES_DIR` to the
signed repositories a release publishes, `build/repo/apt` and
`build/repo/rpm` (`REPO_DIR`): `packaging/scripts/repo-apt.sh` (the pool,
`apt-ftparchive` metadata with SHA-256 sums only and by-hash copies, each
package's changelog under `changelogs/` and the `Changelogs` field that
names it, `InRelease` and `Release.gpg`, and `linuxio.sources` with the
public key in `Signed-By`) and `packaging/scripts/repo-rpm.sh` (each RPM
signed with `rpmsign`, `createrepo_c` metadata with an `updateinfo` advisory
per package, `repomd.xml.asc`, `RPM-GPG-KEY-linuxio` and `linuxio.repo` with
`gpgcheck=1` and `repo_gpgcheck=1`); the changelogs are the packages' own
([Packages](../packaging.md#changelog)). A package
already there stays, the metadata is made again over all of them, and a
version already published with other contents is refused. They sign with
`REPO_SIGNING_KEY`, a key the caller's GnuPG keyring already holds, and never
create, import or print one; `REPO_BASE_URL` is the address `REPO_DIR` is
published at, without the `apt/` or `rpm/` each adds. The test VMs publish
with the same scripts and a throwaway key (`linuxio-vm.sh repo-publish`,
below). `packaging/scripts/tests/repo-fixtures.sh`, part of
`make test-packaging-scripts`, checks their arguments everywhere and, where
the tools are installed, a round trip with a key of its own.

## Test VM

`mk/vm.mk` drives a disposable Ubuntu 26.04 VM (or Fedora 45, with
`DISTRO=fedora`, below) for checks that need root, a
real kernel, systemd or Docker. `packaging/vm/linuxio-vm.sh` does the work on
`qemu:///system`, so it needs `virsh`, membership in the `libvirt` group, the
`default` NAT network (`192.168.122.1`), `curl`, `openssl` and `python3`, but no
`sudo`. `make setup-vm` installs and sets up all of it, once, with `sudo`
([What `make setup-vm` installs](#what-make-setup-vm-installs)), and
`make check-vm-host` says what is missing. It touches only the `linuxio-e2e*` domains and their `linuxio-e2e*`
volumes in the `linuxio-e2e` pool. Its state (the cloud image cache, the SSH key
and the login) lives in `~/.cache/linuxio-vm`.

### Commands

```sh
make check-vm-host          # whether this host has what the VMs need, and what to run when not
make test-vm-browser        # everything below that a browser run needs, in one go
make test-vm-backend        # the same for the root suites, shared out between the VMs
make test-vm-all            # both of the above on Ubuntu, Debian and Fedora, side by side where the host has the VMs
make vm-create              # download and check the image, first boot, snapshot "clean"
make vm-create VM=2         # one more VM
make vm-install             # make build-nocheck, then package this build in the VMs and install it
make vm-ssh CMD='systemctl is-active linuxio.target'
make test-vm-browser-rerun  # the Playwright specs in frontend/src/test/vm, on the VMs as they are
make test-vm-btrfs
make vm-stop                # shut the VMs down; what is installed stays
make vm-reset               # revert every disk to "clean" and stop the VMs
make vm-update              # upgrade the packages in "clean" and take the snapshot again
make vm-update-build        # this tree again with a version of its own, for the update checks
make vm-destroy             # delete the first VM and its volumes; the cache stays
```

Each is described in the sections below.

### The VM

While it runs, a VM takes up to 4 GiB of RAM and 4 vCPU. Its disks are
sparse qcow2 files: a 25 GiB system disk and four 8 GiB data disks
(`vdb`–`vde`) for storage tests. Each data disk carries a serial,
`linuxio-vdb` to `linuxio-vde`, which udev reports as `ID_SERIAL`, as a real
disk's: the btrfs hot spare and the automatic rebuild recognise a disk by it.

Every disk of a test VM, the system disk, the data disks and the SCSI disks
below, is in the pool `linuxio-e2e`, on the folder `make setup-vm` was given
(`VM_POOL_DIR`, `/var/lib/libvirt/linuxio-e2e` by default); libvirt keeps the
folder in the pool's definition (`virsh pool-dumpxml linuxio-e2e`), and the rig
names only the pool. A drive kept for the test VMs is meant to be mounted on
that folder (ext4 or XFS rather than btrfs, since qcow2 files fragment on a
copy-on-write filesystem): a RAID's first sync,
a balance or a replace writes every member in full, which on the host's own
disk wears it and has filled it. Nothing checks that the drive is mounted;
without it the folder is on the host's disk.

- A stopped VM reverted to `clean` has blank data disks. The `clean` snapshot
  is taken with the data disks out of the definition, since libvirt takes an
  internal snapshot of every disk of a domain or of none and a reset makes
  the data disks new. `make vm-reset` reverts the system disk, makes the data
  disks new and puts them back into the definition, each on the PCIe root
  port it had.
- Zeroes written to a data disk take no room (`detect_zeroes='unmap'`), so
  the first sync of a RAID over blank members leaves the volumes thin.
- A write to a full pool pauses the VM that wrote, as libvirt does for any
  disk with no room, and its test times out; VMs whose disks are in other
  pools are not touched. A rig command for a paused VM says that it is
  paused, why (`virsh domstate --reason`) and that the pool's drive is likely
  full, and `df` on the pool's folder shows it. `make vm-reset
  DISTRO=...` makes the data disks of a distribution's VMs new.
- What a test deletes from a pool stays in the volume until the pool is
  trimmed, and a disk a replace swapped out keeps its copy until it is
  discarded: without either `jobs-phase3.spec.ts`, then one file with the
  scrubs and the resync, peaked at 9.0 GiB on its VM's data disks and left
  7.0 GiB there (Ubuntu, 2026-12-07; 11 GiB on Fedora). The three files it
  is now (`jobs-phase3.spec.ts`, `jobs-phase3b.spec.ts`,
  `jobs-phase3c.spec.ts`) trim the pool after each test (`trimPool`) and the
  replace check discards the swapped-out disk (`blkdiscard`), which made
  that a peak of 7.9 GiB, in the resync test, and 2.1 GiB between tests and
  at the end.

A VM whose `clean` snapshot holds its data disks is created again by the next
test target that picks it, and `make vm-reset` refuses it until then
(`make vm-destroy`, then `make vm-create`).

The rig's `scsi-attach` adds three more data disks to the running domain for
the btrfs rebuild tests (`BTRFS_REBUILD_DISKS=scsi`, below): a virtio-scsi
controller and three new, blank 8 GiB volumes, `linuxio-e2e…-scsi1.qcow2` to
`-scsi3.qcow2`, each disk a SCSI target of its own with a WWN
(`0x5525400e20000001` to `…3`) and a serial (`linuxio-scsi1` to `-scsi3`).
The guest names them `sda` to `sdc` and udev reads them as a SAS disk's:
`ID_WWN` and `ID_WWN_WITH_EXTENSION` are the WWN, `ID_SERIAL` is udev's
`3` followed by the WWN (from the disk's device identification page), and the
serial is `ID_SCSI_SERIAL`; it prints `/dev/disk/by-id/wwn-0x…` for each once
udev has them. They are attached live only, never to the definition, so a
shutdown or a revert to `clean` leaves the VM without them; `scsi-detach`,
which the suite runs once its tests pass, the revert and `make vm-destroy`
delete the volumes, and the next `scsi-attach` makes them new. The
controller takes the domain's one free PCIe root port, which `nic-attach`
(below) also takes, so the two are not used on one VM at once.

The domain also carries LinuxIO's own libvirt metadata, `os="ubuntu"` or
`os="fedora"`, the element a VM created in LinuxIO has, so the dashboard and
VM pages show the distribution's logo and not a plain screen. A VM created
before it existed gets it at its next `make vm-reset`, in the same way.

### Full runs

`make test-vm-browser` is the whole browser run in one command. It builds
LinuxIO and the update build the update checks publish (`vm-update-build`,
[Jobs](../jobs.md#tests)), picks free VMs (below), creating the ones it
needs, reverts each to `clean`, installs the build in each and runs the specs
on all of them at once. `jobs-update.spec.ts`, the Playwright project
`release-update`, runs alone on a VM reverted to `clean`, since that file
installs LinuxIO itself from the VM's signed repository and leaves the VM
changed. A run of six VMs or more keeps its last VM clean for it and runs it
beside the specs, its output shown after theirs
(`test-vm-browser-release-update.out` in the log folder); a smaller run
reverts its first VM again and runs it after them, with the other VMs shut
down. The file is four of a run's hundred or so minutes of tests, so a VM
that does nothing else costs more than those four minutes until the run has
about six. A run narrowed with `PLAYWRIGHT_ARGS` skips that file, and one
narrowed to `--project=release-update` reverts its VMs, installs nothing and
runs that file alone. At the end it shuts the VMs down. `make test-vm-backend` is
the same for the root suites, without the install. A VM needs 4 GiB of free
memory (`MemAvailable`, after 1.5 GiB kept for the host and its browsers), and
a run that plans its own takes one VM for every two of the host's threads
(`nproc`, hyperthreads and not cores), though a VM has 4 vCPUs: the VMs share
threads, since they wait much of the time (below).
So a host with 12 threads runs six with 29 GiB free and three with 15 GiB;
nine is the most, the numbers a release has, and `test-vm-backend` takes no
more than it has suites. A test VM that already runs, or that another target
holds, takes one from the count, so runs side by side divide the threads.
`VMS=2` asks for two and overrides the plan, with the memory checked and one
ceiling: a run takes no more VMs than leave the host with as many test VMs
as it has threads, those that run or that another target holds counted. A
run that asked for more takes what is left and says so in its first line,
and one that finds the host at that number already takes none and fails.
`VM=` names VMs a run already used and is not counted against it. Both work
from a host with no VM yet; the first run waits for each VM's first boot.

The specs wait on reboots, throttled disks and timers, so more CPUs for a VM
gain nothing and more VMs do, until the host's threads are busy. Nine VMs on
12 threads (Fedora, 2026-12-10, 34 spec files) kept the host 78 to 94% busy
while they worked, a task waited for a CPU 20 to 47% of the time
(`/proc/pressure/cpu`), every spec passed and each file took about 14% longer
than on six VMs; the memory available stayed above 22 GiB and the disk was
never the limit. That run passed whole, but the five full runs at nine VMs
the next day failed 0, 1, 1, 7 and 4 tests, each on a wait or a timeout that
a quiet host meets in time (2026-12-11). Eight VMs on 12 threads, the plan
after that, still failed a different handful of waits in every full run: the
four from 2026-12-11 to 13 failed on 16 tests, on 5, on 9 causes and on 9
tests, most of them a wait that ran out, and the disk was then the limit too
(a VM took 159 s to install 150 small packages). The browser specs alone on
four VMs passed all but one test, which the rig itself caused (Fedora,
2026-12-14, 28 minutes against 21 on six VMs beside the root suites). So a
run plans one VM for every two threads, six on 12.

Playwright runs one worker for each VM, and a VM takes the next spec file when
it is free, so which files follow each other on a VM changes with the number
of VMs and their timing. Each spec file therefore starts from the build as it
was installed, never from what another file left: after installing the build,
`test-vm-browser` shuts each VM down and takes a second snapshot,
`installed`, beside `clean`, and before a file's `beforeAll` the rig reverts
the VM to it, with four blank data disks, and boots it
(`linuxio-vm.sh fresh`). Every file, the first on a VM too, then waits for
the VM's boot to finish (`systemctl is-system-running --wait`): a sign-in, a
hostname saved or a Docker network made while the boot ran took longer than
their tests allow (2026-12-11). Each spec file is a Playwright project of its own,
`specs-NAME` (`playwright.vm.config.ts`, selected with `--project=specs-*`),
since a worker runs the tests of one project: every file starts in a new
worker, whose first fixture (`freshVm` in `vm.ts`) asks for the revert. It is
skipped for the first file after the snapshot, which finds the VM as it was
taken, and for a file that started on this VM last: Playwright goes on with a
file in a new worker after a failure, and that file's later tests build on
its earlier ones. The VM's state folder keeps the file that last started, in
`spec-file`. On Ubuntu and Debian the install of the build refreshes the
package index first (`apt-get update`), so the `installed` snapshot holds
today's: the clean snapshot's index names versions the archive drops when a
security update replaces them, and three specs that install packages met a
404 for one (2026-12-18). On Fedora the install sets
`skip_if_unavailable=True` for Fedora's own `fedora` and `updates`
repositories, which turn it off, in
`/etc/dnf/repos.override.d/99-linuxio-e2e.repo`: a mirror behind the metalink failed the dnf and PackageKit refreshes of
three specs (2026-12-25), where the VM now goes on without that repository,
as it does for every other one. A build installed outside a browser run (`make vm-install`)
removes that file, so the rig leaves such a VM alone; inside a run it stays.
Until 2026-12-18 it went there too, and `jobs-needrestart.spec.ts`, which
installs a build, ended the reverts of every file after it on its VM: on
Ubuntu `memory-swap.spec.ts` then met the pool of `jobs-phase4.spec.ts` on
the disk it wanted blank. A revert and a boot cost about 30 to 40 seconds a file, some
three minutes of a run of eight VMs. Before, a file started on whatever the
file before it on that VM left: the resync check of `jobs-phase3c.spec.ts`
met the pool `btrfs-rebuild.spec.ts` had rebuilt onto other disks, and
failed (2026-12-11). The other way round, a test that leant on what an
earlier file left fails once it is gone: the scrubs of `jobs-phase3b.spec.ts`
ran long enough to be cancelled only on the data other files had written,
and now write their own.

The longest spec file sets the floor of a browser run, since a file runs
whole on one VM. In that run the other eight VMs were done after 10 to 12
minutes and then waited seven more for `jobs-phase3.spec.ts`, one file of 17
minutes. It is three files since (`jobs-phase3b.spec.ts`,
`jobs-phase3c.spec.ts`), each under six minutes on a VM of its own, which
leaves `jobs-phase2.spec.ts` the longest at about eight. A file that grows
past the others is split the same way, between tests that need nothing from
each other, and what they share goes to `vm.ts`.

The full runs are long: a distribution's browser specs are about 100 minutes
of tests, which six VMs share, the root suites about 7 on three VMs, and
either holds every VM it runs on, up to nine, meanwhile. An agent therefore runs only the suite
(`SUITES=...`) or the spec file (`PLAYWRIGHT_ARGS=...`) its change needs and
leaves the full runs to the owner (`AGENTS.md`).

### Several VMs

The VMs are numbered from 1: `linuxio-e2e`, then `linuxio-e2e-2` with its
`linuxio-e2e-2-*` volumes and `~/.cache/linuxio-vm-2`, up to 9. They share only
the image cache. `VM=2` on a target names one of them. `vm-create`,
`vm-destroy` and `vm-ssh` act on one VM, the first unless `VM` names another;
`vm-install`, `vm-reset`, `vm-update`, `vm-stop` and `test-vm-browser-rerun`
act on every VM that exists, side by side (any of 1 to 9, so a gap left by
`vm-destroy` does not hide the VMs after it), on VMs 1 to `VMS` when `VMS` is
given, or on those `VM` names, one or a list (`VM='2 3'`). The test targets
pick their VMs (below) unless `VM` names them. A run prints the VMs it used, as
the `VM` that names them again: `test-vm-browser-rerun` and `vm-ssh` after a
`test-vm-browser` take that `VM`, since the other VMs do not have the build.

### What a run prints

What a run prints says which VM did what. A command run on several VMs
(`prepare`, `reset`, `install`, `stop` and so on) shows one row per VM with its
steps as they end, colour-coded `vm1`, `vm2`, `vm3`; each VM's own output goes
to `.cache/test-logs/vm-N-COMMAND.log`, and the end of it is shown when that VM
fails. On a terminal the rows go on from one command to the next of the same
target, so `test-vm-backend` keeps one row per VM from `ready` to `stop`; a
failure, or anything else printed, starts new rows below. A row wider than the
terminal drops its oldest steps for `…`, and the cursor is hidden while the
rows are redrawn.

The specs' reporter (`frontend/config/vm-reporter.ts`) puts the VM on every
result, and prints what a spec writes under its own test once that test ends,
so lines of two VMs never mix. On a terminal a board under the results shows
each VM's test, with the number its result line will carry, its file and how
long it has run; in a log or a pipe the results come alone. The run ends with a
table for each VM (tests, passed, failed, skipped, when it finished), a
timeline of which file ran on which VM, and each failure with its error, its
code and its trace.

Every line, without colour, is also in `.cache/test-logs/test-vm-browser.log`.
`LINUXIO_VM_LOG_DIR` moves these logs to another folder; `test-vm-all` gives
each of its four runs one.

### Locks

Each VM has a lock, `~/.cache/linuxio-vm/locks/DOMAIN`. A target takes the
locks of the VMs it acts on, without waiting, as its recipe begins: after its
prerequisites (`build-nocheck`, `vm-update-build`, `ensure-go`,
`setup-frontend`) and after make has asked the script how many VMs exist, but
before it touches a VM, so a refused target may have built something but has
reverted, booted or stopped nothing. The recipe's shell opens the lock files
(`packaging/vm/vm-lock.sh`, which the recipe sources) and the script takes the
locks on those descriptors, so they stay with the shell for the whole recipe, and every step of the recipe (prepare, install, the
specs, the release-update spec on its VM, the trap that stops the VMs,
each VM's row and log) acts on the VMs it locked.

Targets on different VMs, of any distribution or release, run side by side, as
many as the host has memory for; a target that needs a VM another target holds
is refused with the name of that VM, since it would revert, reboot or stop the
VM under the first. A target that needs several VMs takes all of them or none,
under a short lock (`locks/taking`) so that no other target finds part of them
held: refused for one, it stops nothing and leaves the others free. A lock file
it cannot open refuses it too.

`make vm-ssh VM_KEEP=1` on a running VM takes no lock, since it stops nothing,
so it can look into a VM another target holds; on a VM that is off it takes the
VM's lock to start it, like any target, and should the VM stop while it runs
without the lock, it refuses to start it again.

A checkout or worktree whose `mk/vm.mk` is older than these locks takes
`~/.cache/linuxio-vm/lock` alone for any VM target, and one older than
commit `0042b2a6` (2026-11-17) takes no lock at all, so nothing keeps its
targets away from any other. Targets with the per-VM locks take the old lock
shared, so a target of a checkout with the old lock is refused while one of
them runs, and the other way round, while they run beside each other. The
shared lock can go once no checkout with the old lock is left.

### How a run picks its VMs

A test target given no `VM` (`test-vm-backend`, `test-vm-browser` and the
`test-vm-<suite>` targets) picks its VMs. It first tries the lock of each of VMs 1 to
9, so it sees every VM of its release other targets hold, then takes, in order,
the free ones that exist and are off and hold no installed build, then those
that hold one (`install` leaves `installed` in the VM's state folder; a revert,
a create and a destroy remove it), then numbers that do not exist yet, which it
creates (a first boot takes a few minutes), until it has what it wants: one for
a `test-vm-<suite>` run, and for the others as many as the host's threads allow,
two VMs for every three threads, less the test VMs that run or that other targets hold
(`test-vm-backend` no more than it has suites), or `VMS`.

It takes a VM only when the memory has room for it: 4.5 GiB for each of the
run's VMs (its 4 GiB and half a GiB of margin, since a running VM holds a
little more than it was given and the host's memory moves between the pick and
the starts) and 1.5 GiB kept for the host, where other test VMs count as spent
(what the running ones have not used yet, and 4 GiB for each one another target
holds that is off or still being created, since its target will start it).
Without the margin a run that
planned six VMs with the memory exactly there had the sixth refused at its
start, 1.1 GiB short.

A VM that runs with no target holding it was left up to look at (`VM_KEEP=1`,
or a target killed before its trap), so it is left alone. Picking and locking
are one step under `locks/taking`, so two targets started at once never take
the same VM.

Its first line says what it took, why no more and the memory it counted, and
the run goes on with what it got: `linuxio-vm: VM 2 for this run; in use:
linuxio-e2e; memory: 14.4 GiB available, less 4.0 GiB for other test VMs and
1.5 GiB kept for the host; VM=2 names it again`, or `VM 2 for this run, 1 of 3
wanted (another VM needs 4.5 GiB and 3.5 GiB is left); ...`. With none it
fails, naming the busy VMs and what the memory check found. A first line that
takes a VM holding a build says so (`VM 1 held an installed build, which the
revert removes`).

A picked VM's state is unknown, so a `test-vm-<suite>` run reverts it to `clean`
first (and creates it when it is missing), as the full runs do. With `VM=N` a
suite runs on that VM as it is, and is refused when another target holds it;
`VM` with a list is for the targets that act on several. `make vm-create VM=4`
creates a VM ahead of the run that would want it.

### Memory check before a start

Before the script starts a VM that is not running (a first boot in `vm-create`,
a target that starts a stopped VM, a spec's `power-cut` or `off-for`, or its
boot after it powered the VM off), it checks the host's memory, since targets
side by side could otherwise start more VMs than the host holds. A first start
needs the VM's 4 GiB and the 1.5 GiB kept for the host free, where what running
test VMs of any distribution or release were given and have not used yet (their
memory less their RSS) counts as spent, and a running one whose numbers libvirt
does not give counts whole. A restart of a VM that the same target started
before or found running needs only its 4 GiB: the reserve is for the run's
browsers, which have it by then.

Make gives each target an ID, `LINUXIO_VM_RUN`, which the specs' rig calls
inherit, and the VM's state folder keeps, in `run`, the ID of the target that
last started it or found it running. When the VM does not fit, the script fails
before starting it, saying what it needs, what is free and which test VMs are
running. Starts take a short lock (`locks/start`) around the check, so two at
once never count the same memory, and `vm-create` also checks before its
download. A `test-vm-browser` run that has the release-update spec after the
specs shuts its other VMs down before that spec boots the first one again
(not with `VM_KEEP=1`).

`LINUXIO_VM_MEMINFO=FILE` makes the check read `FILE` in place of
`/proc/meminfo`, to see a refusal without filling the host.

### Known limits

- `test-vm-browser-rerun` does not revert a VM between files, so a rerun of
  several files on one VM can still meet what an earlier file left; a rerun
  of one file cannot.
- A run counts the memory when it picks, and each start checks again: a
  start can still be refused, failing the run, when more memory went
  elsewhere meanwhile than the pick's margin of half a GiB for each VM. A
  busy VM that is off, or still being
  created, counts as 4 GiB to come even when its target only stops or
  reverts it, so a run beside `vm-reset` may take fewer VMs than the host
  holds. Only a run that plans its own number is
  held to the threads: one given `VMS` or `VM`, and a `test-vm-<suite>` run's one
  VM, start whatever else runs, with the memory checked.
- `make test-vm-all` in two lanes shows one status line for each run under
  way, not the rows of each VM, which are in the run's `output.log`. It
  plans its VMs once, as it starts: VMs that another target takes afterwards
  come on top, within what the memory check of each start allows.
- A VM paused by a full pool does not end the run: the test that filled it
  fails at its own timeout, and each test after it on that VM fails at once
  with the rig's line that the VM is paused.
- A rig command a spec starts is ended after 20 minutes (`rig` in `vm.ts`),
  so one that is stuck fails its test and does not hold the run. What held
  the run of 2026-12-08 for four hours was not found.
- Picking counts the VMs of its own release only: a VM of another release
  or distribution that another target holds and has not started yet is not
  counted, so one of the two can be refused at its start.
- Only `install` (`make vm-install`, the browser runs) marks a VM as holding
  a build. The indexer suite installs LinuxIO itself and
  leave no mark, so such a VM is picked like a clean one; it is reverted
  first either way.
- A VM a test target creates stays, stopped, and joins the VMs that the
  targets without `VM` act on (`vm-reset`, `vm-install` and so on);
  `make vm-destroy VM=N` removes it.
- A VM left running with no target holding it is not picked until
  `make vm-stop VM=N` shuts it down, and what it has not used yet counts as
  spent meanwhile.
- A restart can still be refused when other targets started VMs while this
  one was off (during an `off-for`, or after a spec powered it off); the VM
  then stays off and the specs after it on that VM fail. A restart counts on
  no reserve, so it can also take what another target's first start counted
  on, and a VM that a target created counts as started by it, so its next
  boot in that target is a restart.
- Every program a target starts inherits the lock descriptors, so a target
  killed with SIGKILL whose child lives on (the seed server of a first boot,
  a Playwright browser) leaves its VMs locked until that child ends.
  `lslocks` names it, by the lock file `~/.cache/linuxio-vm/locks/DOMAIN`.
- Targets started from one checkout share its `.cache` (the suite binaries
  and their queue, the logs, the Playwright results), so targets that run
  side by side are started from separate checkouts or worktrees, as
  `AGENTS.md` asks of any two Make runs.

### Creating and updating a VM

`vm-create` downloads the cloud image (checked against the release's
`SHA256SUMS`, Fedora's `CHECKSUM`), and boots it once with
`packaging/vm/user-data.yaml.in` (`user-data-fedora.yaml.in` on Fedora).
cloud-init reads its seed over HTTP from a server on `192.168.122.1:8399` (8400
for VM 2, and so on; from 8409 for `VM_RELEASE=noble` and 8419 for Fedora, so
that first boots of any VMs can run at once) that runs only during that boot.
It creates the user `linuxio-e2e` with passwordless sudo and installs
`btrfs-progs`, the tools that assemble and publish the package, and what the
DEB depends on (`libnss-systemd`, `libpam0g`, `packagekit`, `polkitd`), and
`jq`, which the specs read job records with, so an install of the package needs
no download, and upgrades every package.

Docker is Docker's own packages (`docker-ce` with `docker-compose-plugin` and
`docker-buildx-plugin`), from Docker's convenience script (`get.docker.com`) as
LinuxIO's Capability Manager installs it, so the Ubuntu VMs run the Docker a
host that installed it through LinuxIO has, where the Debian and Fedora VMs
keep their distribution's; the seed's Docker lines end with the source they
belong to, and `write_seed` keeps the profile's (`DOCKER_SOURCE`). Docker's
packages are whatever Docker published when the VM was created or last updated,
not a pinned version.

The VM is then shut down and snapshotted as `clean`, without LinuxIO. A change
to the seed's packages reaches a VM only when it is created again
(`vm-destroy`, then `vm-create`); `vm-update` upgrades what `clean` already
has, and gives an Ubuntu VM created with the distribution's `docker.io`
Docker's packages in its place.

The seed switches `apt-daily.timer` and `apt-daily-upgrade.timer` off, so the
VM never upgrades itself: an unattended upgrade that a power-cut check
interrupts leaves dpkg broken for the specs after it. `vm-update` is how its
packages are brought up to date instead. It reverts to `clean`, runs `apt-get
dist-upgrade`, switches the two timers off (a VM created before the seed did so
still has them on) and takes `clean` again; run it now and then, since a long
list of waiting updates also slows the Updates page. The kernel is upgraded
with the rest, so the kernel tests then run on the new one. On Fedora it runs
`dnf upgrade`; Fedora upgrades nothing by itself.

### Installing a build

`vm-install` (and the install of `test-vm-browser`) copies the build (the
programs and their `THIRD_PARTY_NOTICES.md`), `packaging/` and `LICENSE` into
the VM, which assembles the profile's package from them, as a release's image
does: the DEB with `package-deb.sh` on Ubuntu, the RPM with `package-rpm.sh` on
Fedora, at `PACKAGE_VERSION`, its changelog the fixture release notes
`packaging/scripts/tests/release-notes.md`, which the update spec reads on the
Updates page. It runs `package-contents.sh` on it, fails there when the check
does, and installs it with `apt-get install --reinstall` or `dnf install` (`dnf
reinstall` for the version installed), over a LinuxIO package of the same or an
older version; then it starts `linuxio.target`, so LinuxIO runs.

The tools that assemble a package (`debhelper`; `rpm-build`,
`systemd-rpm-macros`, `selinux-policy-devel` and `systemd-devel`) come with the
seed, `vm-update` adds them to `clean`, and the install adds them to a VM that
lacks them.

`linuxio-vm.sh repo-publish BUILD_DIR VERSION [NOTE]`, which the update specs
run, publishes a build into the VM's signed package repository as a release
does: the VM assembles the package as `vm-install` does, at VERSION, and the
release's own `repo-apt.sh` or `repo-rpm.sh` adds it to the packages already in
`/srv/linuxio-repo/apt` (or `rpm`) and signs the metadata (and the RPM).

The signing key is a throwaway one the first publish makes in the VM (`gpg
--batch`, no passphrase) under `~/.linuxio-repository-gnupg` of the VM's user;
it never leaves the VM and goes with `vm-reset`. apt, dnf and PackageKit read
the repository in place through `file://`, PackageKit's apt and dnf backends
included (seen on Ubuntu 26.04 and Fedora 45), so no server runs; the apt
changelogs alone are named `copy://`, since apt's `file:` method leaves a
fetched changelog where `apt changelog` and PackageKit do not look.

The publish copies the repository's `linuxio.sources` or `linuxio.repo`, which
carries the public key and turns every signature check on, to
`/etc/apt/sources.list.d` or `/etc/yum.repos.d`; it installs nothing.

NOTE is appended as a comment to the copy of `packaging/selinux/linuxio.cil`
that package is assembled from, so it carries a changed SELinux module. The
tools (`apt-utils` and `gnupg`; `createrepo_c`, `rpm-sign` and `gnupg2`) are in
the profile's list with the assembling tools.

### Starting, stopping and keeping a VM

Every target that needs the VM starts it if it is stopped and shuts it down
when it ends, passed or failed (`vm-install`, `vm-ssh`, the `test-vm-*` and the
`test-vm-<suite>` ones), so no VM runs unused.

What was installed and the journal stay on its disks only until a target
reverts it: a stopped VM may be reverted by any test target that picks it (one
that holds a build after the others). To keep one, leave it running with
`VM_KEEP=1`, which a pick never takes, or name it with `VM=N` in your own next
target before another run takes it.

`VM_KEEP=1` on a target leaves the VM up, to look at a failure while its
processes still run, or to run several `vm-ssh` commands against one boot;
`make vm-stop` then shuts it down. `vm-reset` leaves it stopped, without
LinuxIO; run `vm-install` again after a reset.

`make vm-ssh` without `CMD` opens a shell. The user can `sudo` without a
password. Make expands `$` in `CMD`, so write `$$`.

### Units, PAM and SELinux: verify after a reboot

A change to a systemd unit or socket, a PAM file or SELinux policy counts as
working only when it is seen as the package installs it and again after a
reboot, so that every socket and service starts with it. Every target shuts the
VM down when it ends (not with `VM_KEEP=1`), so the next one (`make vm-ssh
CMD=...`) boots it afresh under its lock. The script's own `reboot`
(`packaging/vm/linuxio-vm.sh reboot`) takes no lock: it is for a spec, or for a
VM a target of yours holds. A drop-in or an edit made on a running VM shows
less: `SELinuxContext=` on `linuxio-auth@.service` let sign-in pass that way,
because its socket was already listening, and as installed systemd could not
create the socket at all (`docs/process-systemd-architecture.md`, "SELinux").

### Other releases and distributions

`VM_RELEASE=noble` on a `vm-*` target selects a second VM on Ubuntu 24.04
(kernel 6.8): the domain `linuxio-e2e-noble`, its `linuxio-e2e-noble-*`
volumes and `~/.cache/linuxio-vm-noble`, beside the first one. It is there for
`make test-vm-btrfs VM_RELEASE=noble`, the root btrfs tests on a
kernel before 6.19, where a signal does not abort a scrub or a replace. The
test program is built without cgo, so it runs on the older glibc. The browser
specs run there too (`make vm-install VM_RELEASE=noble`, then
`make test-vm-browser-rerun VM_RELEASE=noble PLAYWRIGHT_ARGS=...`): sign-in,
the scheduled-script specs and `package-repository.spec.ts` were run on it,
and the DEB's removal, purge and install again were checked there by hand
([Packages](../packaging.md#removal)).

Two more VMs are there for the package on the releases it names besides the
default ones: `DISTRO=fedora VM_RELEASE=44` selects Fedora 44, the previous
Fedora release (the domain `linuxio-e2e-fedora44`, the
`Fedora-Cloud-Base-Generic-44-1.7` image), and `DISTRO=debian` selects
Debian 13 (`linuxio-e2e-debian`, Debian's `debian-13-generic-amd64.qcow2`
from `cloud.debian.org`, checked against the SHA-512 in its `SHA512SUMS`,
and the Ubuntu seed with the distribution's Docker, `docker.io` with
Debian's `docker-compose` and `docker-buildx`, where the Ubuntu VMs run
Docker's own packages). The Debian VM has a VGA card with no display: its
GRUB draws on `gfxterm`, and without a video device the VM resets at every
"Booting `Debian GNU/Linux'". Debian is in the apt family for the rig and the
specs.

On Fedora 44 `package-repository.spec.ts` and the RPM's removal and install
again are what was run; no other suite or spec is written for it, so name one
with `SUITES` or `PLAYWRIGHT_ARGS`.

#### Debian

`DISTRO=debian` runs every root suite and every spec, the same lists as
Ubuntu, and `make test-vm-all` runs both. What differs there, found on
Debian 13 (kernel 6.12, Docker 26.1.5 with Compose 2.26.1) on 2026-12-07:

- A user's `PATH` has no `/usr/sbin`, where `sysctl`, `swapon` and `smbd`
  are. The rig's `ssh` adds it, so a spec's command finds them as on Ubuntu.
- The seed installs `mdadm` and `jq`, which Debian's image lacks; without
  `mdadm` the btrfs suite's md tests skip. A seed is read at a VM's first
  boot only, so a Debian VM made before 2026-12-07 still lacks `mdadm`:
  `make vm-destroy DISTRO=debian VM=N`, and the next run makes it again.
- Compose 2.26.1 refuses `--progress=json` for every command
  ([Docker Updates](../docker-updates.md#compose-services)).
- A replace whose new disk goes while another disk is missing ends canceled
  with the pool read-only, where 7.0 holds it started
  (`TestBtrfsReplaceReadOnlyIntegration` takes either).
- There is no `wsdd-server` or `wsdd` package, so `shared-folders.spec.ts`
  checks that the Windows discovery setting stays off and that a save asking
  for it is refused ([Shared Folders](../shared-folders.md#known-limits)).
- `wg-quick` has no AppArmor profile, so `wireguard.spec.ts` runs it from the
  job host as on Fedora.
- libvirt's default network keeps `192.168.122.0/24`, the test VM's own
  network on this host, and cannot start; `virtual-machines.spec.ts` gives it
  another subnet. Ubuntu's package moves it aside at install.
- `capability-install.spec.ts` uses `zram-tools`, as on Ubuntu.

#### Fedora

`DISTRO=fedora` on a `vm-*` or `test-vm-*` target selects the Fedora VMs
instead of Ubuntu's: the domain `linuxio-e2e-fedora` (`linuxio-e2e-fedora-2`
and so on), its `linuxio-e2e-fedora-*` volumes and
`~/.cache/linuxio-vm-fedora`, beside the Ubuntu VMs, which keep their names
when `DISTRO` is not given. Each has a lock of its own, so a target on a
Fedora VM runs beside one on an Ubuntu VM. What differs between
distributions is a profile at the top of the script: the cloud image, where its checksum is
published, the first-boot seed, the package manager the suites install with,
and the packages they install. Fedora's is:

- the Fedora Cloud Base image (`Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2`)
  from `download.fedoraproject.org`, which sends it from a mirror, checked
  against the SHA-256 in the release's `CHECKSUM` file read from
  `dl.fedoraproject.org`. The script does not check the signature of either
  distribution's checksum file. A Fedora release's images do not change once
  it ships, so a new release is a new version in the profile.
- `packaging/vm/user-data-fedora.yaml.in`: the user in `wheel` with
  passwordless sudo, `moby-engine` (Fedora's Docker) started and enabled,
  `docker-compose` and `docker-buildx`, `btrfs-progs`, `mdadm` (in Ubuntu's
  image already; the btrfs suite's md tests skip without it), `jq` (which
  the specs read job records with; Fedora 44's image lacks it), the RPM tools
  that assemble the package, `pam`, `polkit` and `PackageKit` (what the RPM requires),
  `dnf5-plugin-automatic` (Fedora's automatic update, which LinuxIO's
  scheduled system update drives; its timer stays off), every package
  upgraded, and
  `dnf-makecache.timer` off. SELinux stays enforcing. Fedora's root
  filesystem is btrfs.
- `dnf` where Ubuntu has `apt`, in `vm-update` and in the suites.
- The test binaries the suites copy into the VM user's home are labelled
  `bin_t` where SELinux is on (`push_test`): a test that starts its own
  binary as a systemd unit, as `TestBtrfsReplicateIntegration` does, fails
  with `203/EXEC` on a file labelled `user_home_t`.
- Fedora's `sshd` offers Kerberos, which a host's `ssh_config` may have
  `ssh` try before the key, and that step waits on the host's name servers:
  on 2026-12-08 two logins took 10 s each and failed a spec's 20 s wait. The
  rig's `ssh` signs in with the key only (`PreferredAuthentications`).
- The root filesystem compresses, so a file of zeros is read back at once
  whatever the cap on reads, and its free room moves between two reads: a
  spec that needs a copy to last writes random data, and one that reads a
  largest size takes it from the page at the moment it checks it.

Fedora runs every root suite and every spec, as Ubuntu and Debian do; what
skips there, and on the others, is in
[What skips, and why](#what-skips-and-why).

What the specs allow in the journal check there
([The journal check](#the-journal-check)): the denial of `rsync_t` and of
`smbd_t` that `rsync.spec.ts` and `shared-folders.spec.ts` are about, and
`nnp_transition` to `passwd_t`, which every password LinuxIO sets logs
([backlog](../TODO/backlog.md)). `kmscon`, Fedora 45's console, reading
`/run/issue` at boot is in the noise list, and so is the rig's own SSH connection early in a boot, refused `/home` while it still reads as unlabeled. A container that writes to a folder
of the host mounts it with `:z` (`docker-shutdown.spec.ts`).

##### What the first runs on Fedora showed

The root suites needed three things of the rig and none of LinuxIO:
`cloud-init status` as root (Fedora's cloud-init keeps its state from other
users), its default `zram0` switched off the way Fedora documents before the
memory suite, and a swap file made by btrfs and labelled `swapfile_t`.
Signing in needed two things of LinuxIO: a PAM file of the RHEL family's own
(`packaging/etc/pam.d/linuxio.rhel`), since the Debian one includes
`common-*` files the RHEL family does not have, and an SELinux domain for
`linuxio-auth`, which the installer loads
([Process & Systemd Architecture](../process-systemd-architecture.md#selinux)).
The runs, as they were made while the profile was built:

| Target, with `DISTRO=fedora` | Result |
|---|---|
| `make vm-create` | Passes; the first boot takes about 2½ minutes |
| `make vm-install` | Passes: `linuxio.target` active, the dashboard answers on 8090, no SELinux denial |
| `make test-vm-backend SUITES=relay` | Passes |
| `make test-vm-backend SUITES='filebrowser userconfig' VMS=1` | Passes |
| `make test-vm-memory` | Passes with zram-generator: `TestMemoryIntegration`, and the drain with 2 GiB (the cancel left 1806 of 2063 MiB parked, the rest drained in 13 s) and capped (280 MiB in 2 min 13 s) |
| `make test-vm-memory`, with the host checks (same day) | Passes after `make vm-reset DISTRO=fedora`, with the swap file held off at boot by a drop-in in place of the mask, which had kept `swap.target`, and with it zram, from starting at boot: after each reboot `swap.target` is active and zram the only swap. Also passing: Fedora's default zram alone and beside the swap file, `TestMemoryIntegration` with the generator's units for drop-ins in four folders and the zswap compressor refused with `ENOENT`, the status without sudo under TuneD 2.28, both drains (1806 MiB left after the cancel, drained in 12 s; capped, 279 MiB in 2 min 14 s), the drain through a `UUID=` alias, and `TestMemoryRebootIntegration` with fstab naming the swap file by its path and through a link |
| `make test-vm-backend SUITES=packagekit VMS=1` (same day) | Passes: with PackageKit's cache made cold by a dnf transaction outside it, Resolve returns an empty result, and the install refreshes once and installs `hello` |
| `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=capability-install.spec.ts` (same day, before `linuxio.rhel`) | Fails at sign-in, and `login.spec.ts` the same way: PAM cannot open the Debian `common-*` files the PAM file included (`PAM _pam_load_conf_file: unable to open config for common-auth`) |
| `make test-vm-browser-rerun VMS=1 PLAYWRIGHT_ARGS=capability-install.spec.ts`, with those includes changed to `password-auth` by hand and SELinux permissive in the VM, on the first sign-in after the VM booted (same day, before `linuxio.rhel`) | Passes: the install showed "Refreshing the package lists", then installed `zram-generator`, 3 s in all; no zram started, and the Memory overflow dialog named zram-generator as the provider |
| `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=login.spec.ts`, with `packaging/etc/pam.d/linuxio.rhel` installed (same day) | Fails one step later: PAM authenticates and opens the session, and SELinux denies the bridge's exec the `transition` to the user's context ([Process & Systemd Architecture](../process-systemd-architecture.md#selinux)). A wrong password and a user in `/etc/linuxio/disallowed-users` are refused by PAM (`pam_unix`, `pam_listfile`) |
| `make test-vm-browser-rerun VMS=1 PLAYWRIGHT_ARGS=login.spec.ts`, then `PLAYWRIGHT_ARGS=capability-install.spec.ts`, with SELinux enforcing and, made in the VM, first `pam_selinux.so open` removed from the PAM file and then a `SELinuxContext=` drop-in on `linuxio-auth@.service` with its socket already listening (same day) | Both pass under each change with no denial: `zram-generator` installed in 2 s and in 3 s, both without a refresh, later in a boot that had seen other sign-ins; no zram started, and the dialog named zram-generator as the provider |
| `make test-vm-browser VMS=1 VM_KEEP=1 PLAYWRIGHT_ARGS='login.spec.ts capability-install.spec.ts'`, with `SELinuxContext=-unconfined_u:unconfined_r:unconfined_t:s0-s0:c0.c1023` in `linuxio-auth@.service` as installed (same day) | Fails before any sign-in: systemd creates `linuxio-auth.socket`'s listening socket in that context, SELinux denies `init_t` the `create`, the socket fails with Permission denied and `linuxio-webserver.socket` with it, so port 8090 refuses connections. The VM run above added the drop-in while the socket was already listening (under [Rejected](../TODO/rejected.md#sign-in-where-selinux-is-enforcing)) |
| `make test-vm-browser-rerun VMS=1 VM_KEEP=1 PLAYWRIGHT_ARGS='login.spec.ts capability-install.spec.ts'`, with an SELinux module that gives `linuxio-auth` a domain of its own loaded in the VM, after a reboot (same day) | Both pass, three times: with the module compiled from a `.te`, with the CIL generated from it on a VM reverted to clean, and with the hand-written CIL now in `packaging/selinux/linuxio.cil`. No denial of LinuxIO's; `linuxio-auth` and its listening socket run as `linuxio_auth_t`, the bridges as `unconfined_t`; a `user_u` and a `staff_u` user are refused |
| `make test-vm-browser VMS=1 VM_KEEP=1 PLAYWRIGHT_ARGS='login.spec.ts capability-install.spec.ts'`, with the installer loading `packaging/selinux/linuxio.cil`, then a reboot and `make test-vm-browser-rerun` with the same specs (same day) | Both pass as installed and again after the reboot. `ausearch -ts boot` shows no denial; the contexts and the refusals (a wrong password, a user in `/etc/linuxio/disallowed-users`, a `user_u` and a `staff_u` user) are those of [Process & Systemd Architecture](../process-systemd-architecture.md#selinux), and the SSH banner shows at an interactive login. On the same VM with the module removed and `linuxio-auth` relabelled `bin_t` (sign-in refused), `make vm-install` made the next sign-in work without a reboot; the installer run in a transient unit with the in-app updater's sandbox (`ProtectSystem=full` and its `ReadWritePaths`) found the module up to date and relabelled the binary, and with another version of the module in the store did not try the load (`/etc/selinux` read-only), named the command that loads it, relabelled the binary and went on, the older module and its policy staying loaded; with the banner's optional block naming a type the policy lacks, the module loaded, sign-in worked after a reboot and only the banner kept `var_run_t`; `uninstall.sh` left no module and no file of its types |
| `make test-vm-backend SUITES=indexer` (2026-11-23) | Passes, with the scan unit run as packaged: the scanner takes its turn with the daemon over the socket and ends with `Result=success` |
| `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=indexer.spec.ts` (2026-11-23) | Passes: Index filesystem from the page starts the scan unit through the bridge, a file made outside LinuxIO is found once its folder is opened, and a rename is found at its new path |
| `make test-vm-backend SUITES='btrfs docker network'`, kernel `7.3.4-300.fc45` (2026-11-24) | `network` passes. `docker` failed `TestDockerUpdateComposeRebuildIntegration`: Compose 5.7.1 decides by the platform manifest's digest and left the container on the image `compose up --build` made, whose index differs from the rebuilt one only in its attestations (Compose 2.40 on Ubuntu compares the image ID and recreates it); passes, with the rest of the suite, since the `up` of an update, a rebuild and a rollback takes `--force-recreate` ([Docker updates](../docker-updates.md#compose-services)). `btrfs`: `TestBtrfsReplicateIntegration` failed with `203/EXEC`, systemd refusing a unit whose binary is labelled `user_home_t`, and passes since `push_test` labels the test binaries `bin_t`; `TestBtrfsArrayMemberIntegration` and the md leg of `TestBtrfsUnreadyIntegration` skipped without `mdadm`, and pass since the Fedora seed installs it; `TestBtrfsRebuildProofIntegration` and `TestBtrfsAutoRebuildIntegration` fail on how 7.3 handles a pulled disk ([Backlog](../TODO/backlog.md#storage-safety)); every other test of `./common/btrfs` and `./bridge/handlers/storage` passes |
| `make test-vm-browser VMS=3 PLAYWRIGHT_ARGS='btrfs-rebuild.spec.ts docker-host-ip-wait.spec.ts jobs-phase3.spec.ts jobs-phase4b.spec.ts jobs-journal.spec.ts'`, then the three tests that failed on something else again on reverted VMs (same day) | `jobs-journal.spec.ts`, `jobs-phase4b.spec.ts`, `docker-host-ip-wait.spec.ts` and `jobs-phase3.spec.ts` pass. `btrfs-rebuild.spec.ts` fails: the page never shows "Disk dropped out" for the pulled disk ([Backlog](../TODO/backlog.md#storage-safety)). In the first run two tests failed on a trace file deleted under them and one timed out on the pool the failed rebuild left on its VM; all three pass on reverted VMs |
| `make test-vm-btrfs BTRFS_INTEGRATION_RUN='^TestBtrfsRebuildProofIntegration$'`, kernel `7.3.4-300.fc45` (2026-11-24, later) | The not-missing leg passes once it converts the `single` chunks written while the kernel had the member missing, as the resync does; `targetFailsMidReplace` then fails: the replace whose target was pulled finished "from `<missing disk>`", a new replace onto the returned disk succeeded and the plain mount the leg expects refused succeeded ([Backlog](../TODO/backlog.md#storage-safety)) |
| `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=btrfs-rebuild.spec.ts` (same day, later) | The page never showed "Disk dropped out" because since 7.1 the pulled disk is missing, and its failed writes put "Errors" ahead of "Degraded"; with a missing disk's counters read as degraded, the first dropout passes every page step. After the reboot, the second dropout (the mount's source disk) got no automatic rebuild within five minutes ([Backlog](../TODO/backlog.md#storage-safety)) |
| `make test-vm-btrfs BTRFS_INTEGRATION_RUN='^TestBtrfs(AutoRebuild\|RebuildProof)Integration$'`, kernel `7.3.4-300.fc45` (2026-11-25) | With LinuxIO asking the mount for its pool when mountinfo shows the source as `<missing disk>` ([Btrfs](../btrfs.md#missing-disks)), a new leg pulls the mount's source disk and LinuxIO finds the pool and rebuilds onto the disk. Left to finish a replace whose target was pulled, this kernel corrupts its own memory: two of five runs ended with the guest crashed, and booted with `slub_debug=FZPU` the kernel reported writes past a 32-byte array from then on, and a write to a freed device with `btrfs` and `mount` alone ([Btrfs](../btrfs.md#known-limits)). With LinuxIO cancelling the replace when its disk goes, "dies again" passes: the kernel logs the replace canceled, the pool stays writable, the failure asks for a restart, and once the kernel has forgotten the pool (the test's stand-in for the restart; before it the mount is refused with `EACCES`) LinuxIO's mount erases the disk and a replace makes the pool whole. The proof leaves out its two legs that pull a replace's target on a kernel that marks a gone disk missing; `LINUXIO_REBUILD_PROOF_PHASE=targetgone` runs them, showing the degraded mount refused with `EUCLEAN` while the kernel knows the finished replace's target and mounting once it forgets it. The pair passes on Ubuntu's 7.0.0-44, where the cancel still leaves the pool read-only and LinuxIO's mount cancels the suspended replace |
| `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=btrfs-rebuild.spec.ts` (2026-11-25) | Passes in 4 minutes: after the reboot the second dropout pulls the mount's source disk, and the automatic rebuild and the resync run as for the first |
| `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS='shared-folders.spec.ts rsync.spec.ts'` (2026-11-29) | Both pass with SELinux enforcing: the page says SELinux blocks Samba and the rsync service, an SMB client is refused at tree connect and the rsync module's read with `Permission denied`, and after **Allow Samba** and **Allow rsync** both read and write as on Ubuntu. Before the WS-Discovery stop was moved ahead of smbd's restart, `wsdd.service` (bound to `smb.service`) was still running, disabled, after a save that hid the server from Windows ([Shared Folders](../shared-folders.md#the-smb-service)). After a shutdown and a boot both booleans were still on and an SMB client wrote in an unlabelled folder of the pool with no denial |
| `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=docker-host-ip-wait.spec.ts`, the spec with a second network card from the rig's `nic-attach` (2026-11-29; on Ubuntu the same target without `DISTRO`, twice) | All five pass on both, Fedora's fourth without LinuxIO's bridge handoff. The card, matched by its MAC in a NetworkManager profile (a Netplan file on Ubuntu), is attached while `docker.service` waits in `ExecStartPre`: Docker is active 1.9 s after it (1.6 s on Ubuntu). With no card the wait ends with status 124 after 30 s and the unit succeeds; with the card there at boot it costs nothing. Three things found on the way: the NetworkManager handoff refused every profile for its `proxy` setting (fixed), then fails at `CheckpointCreate` ([Backlog](../TODO/backlog.md#visible-bugs)); Fedora's moby-engine 29.9.3 starts a container whose port failed to bind once without that port until it is created again ([Bridge Configuration Storage](../config-storage.md#wait-for-published-host-ips)); and the rig's `reboot` returned 45 s into the new boot, waiting out a connection the old boot accepted as it went down, and returns at about 10 s now |
| `make test-vm-btrfs BTRFS_REBUILD_DISKS=scsi BTRFS_INTEGRATION_RUN='^TestBtrfs(AutoRebuild\|Member)Integration$'`, kernel `7.0.0-44` (six runs) and with `DISTRO=fedora`, kernel `7.3.4-300.fc45` (three runs), each on a VM reverted to clean; the same without `BTRFS_REBUILD_DISKS` once on Ubuntu (2026-11-30) | The rig's SCSI disks are `sda` to `sdc` in the guest, with `ID_WWN` and `ID_WWN_WITH_EXTENSION` `0x5525400e2000000N` and `ID_SERIAL` `35525400e2000000N` on both distributions, which the rebuild records; a disk deleted from its SCSI host under the mounted pool comes back from a scan as `sdd`, its old name still held. On Fedora every leg passes in one run of three. On Ubuntu the five legs before "dies again" pass in every run, and "dies again" ends on a pool the kernel forced read-only at the target's delete, before LinuxIO's cancel, in all four runs that reached it. Four runs (two on Ubuntu, two on Fedora) refused the returned disk at a "dies again" leg's first sighting as having no WWN or serial, which the next run read ([Backlog](../TODO/backlog.md#storage-safety), both). The virtio run passes all eight legs with the rig's wait for udev's entry of a returned disk (`udevadm wait`), which replaces a settle that the SCSI probe showed returning before udev had read the disk |
| `make test-vm-btrfs BTRFS_REBUILD_DISKS=scsi BTRFS_INTEGRATION_RUN='^TestBtrfs(AutoRebuild\|RebuildProof\|Member)Integration$'`, kernel `7.0.0-44` (two runs), with `DISTRO=fedora` and `'^TestBtrfs(AutoRebuild\|Member)Integration$'`, kernel `7.3.4-300.fc45` (two runs), and `make test-vm-btrfs` on the virtio disks once on each, every run on a VM reverted to clean (2026-11-30, later) | Everything passes. On 7.0 with the SCSI disks the pool goes read-only at the target's delete in every "dies again" leg and in the proof's `targetFailsMidReplace`: the rebuild fails with `ErrReplaceReadOnly` and the way out, the replace from the pool details keeps its record marked, and LinuxIO's mount erases the returned target, cancels the suspended replace and ends whole, scrubbing clean ([Btrfs](../btrfs.md#missing-disks)); before the record was kept, the instrumented proof showed **Mount degraded** let the kernel finish the replace onto the stale disk, with four tree blocks a scrub found missing on it. The first "dies again" leg plugs the disk with udev's queue held over the entry an earlier disk left (on 7.0 udev's own, `disk/by-diskseq/22`; on 7.3.4 written by the leg) and the health run waits instead of refusing it. `TestBtrfsReplaceReadOnlyIntegration` stages the read-only end on two `scsi_debug` disks and passes on 7.0; it skips on 7.3.4 |
| `make test-vm-browser DISTRO=fedora VMS=1 PLAYWRIGHT_ARGS=network-bridge-nm.spec.ts`, then `make test-vm-browser-rerun DISTRO=fedora VM=1` with `network-bridge-nm.spec.ts` three times and `docker-host-ip-wait.spec.ts` once, each but the last after `make vm-reset` and `make vm-install`; on Ubuntu the same with `VM=1` and `docker-host-ip-wait.spec.ts` twice, then `network-bridge-nm.spec.ts` (2026-11-30) | The NetworkManager handoff runs on Fedora 45 (NetworkManager 1.58) with its checkpoint on the member card and flag `0x02` alone. The first run found the start then failing at `AddConnection2` ("ipv6.addresses: can't set property of type 'a(ayuay)' from value of type 'aav'"): godbus's `Store` re-signs the deprecated IPv6 arrays of structs, and the bridge's copies now leave `addresses` and `routes` out ([VM Bridge Networking](../vm-bridge-networking.md#networkmanager)). From then on all five pass every time: confirmed (and after a reboot), reverted, NetworkManager's rollback at 95 s with LinuxIO saying reverted at 150 s, a bridge on a card with no profile, and the handoff of cloud-init's `enp1s0` under the browser. `docker-host-ip-wait.spec.ts` passes on Fedora with the handoff (`docker.service` 1.07 s at the boot after it). Ubuntu's first run failed three tests on things the change does not reach: the third read a 32 s wait from the unit's whole-second wall-clock times against a bound of 31 while Docker was active 30.86 s after its start, and in the boot after the fourth's handoff the initrd took the VM's lease (`zzzz-dracut-default.network`) and the system got `.192`, where neither the rig's `reboot` nor the browser (the fifth) looked; the rerun on a reverted VM passes all five. `network-bridge-nm.spec.ts` skips on Ubuntu |

### Every suite and spec on every distribution

`make test-vm-all` makes six runs of one build: the root suites and the
browser specs on Ubuntu, on Debian and on Fedora. It builds once before them
(`vm-all-build`: LinuxIO, the update build and every suite's test binaries),
and the six build nothing themselves (`LINUXIO_VM_BUILT`). A failure does not
stop it, since none of the six needs another (each reverts its VMs, and each
distribution has VMs of its own). Each distribution's VMs stay as their run
left them.

On a host that plans six VMs or more (`linuxio-vm.sh plan`: one for every
two threads, as many as the memory has room for, nine at most) the six go in
two lanes side by side, each lane one distribution after another:

- the root suites on two VMs, about nine minutes for each distribution on a
  quiet host and fourteen beside the specs;
- the browser specs on the others (four of six on 12 threads), and on every
  VM once the root suites are done.

So Debian's root suites run while Ubuntu's browser specs still do, and no
more VMs run at once than a single run would plan. Each run is told how many
VMs to take (`VMS=2`) and picks free ones itself, creating what is missing,
so the two lanes share the plan whichever picks first, and a VM that another
target holds is passed over. Told which VMs to take, a run failed in its
first second when another target held one of them (2026-12-11). The root suites alone would leave four of
six VMs unused for their nine minutes, and the browser specs gain little
from the last two VMs, which is why the two are run together and not the
three distributions: the plan is what the host carries, whatever
distribution they are. Each run's output goes to `output.log` in its folder.
The terminal shows a line as each run starts and ends and, below those, one
line for each run under way, drawn again every second: how long it has run
and the latest line of its output, a test's own output left out. Only the
script's own shell writes to the terminal, so the lines that stay and the
status lines never cross, and a line is cut to the terminal's width, since
one that wrapped would be counted as two. Without a terminal there are no
status lines.
`scripts/test-vm-all.sh` shares the runs out, and
`packaging/scripts/tests/test-vm-all-fixtures.sh` checks it against a make
that only waits (`make test-packaging-scripts`).

On a smaller host the six go one after another, their output on the
terminal, each planning its own VMs.

Each writes its logs to a folder of its own,
`.cache/test-logs/test-vm-all/DISTRO-backend` or `DISTRO-browser`, emptied as
it starts, so one distribution's logs do not overwrite another's. A browser
run's screenshots, traces and error context go in `results/` there
(`LINUXIO_VM_RESULTS_DIR`) instead of `.cache/playwright/vm-results`, which
Playwright empties as each run starts; the release-update spec's go in the
folder beside it, `results-release-update/` (`vm-results-release-update`),
since it may start while the specs still write theirs.

The run ends with a recap of the six: each one's result and time, the folder
of each one that failed, and the totals line of each browser run (the specs and
the release-update spec). It fails when one of the six failed. Ctrl-C ends it
once the targets running stop, and the recap shows the rest as not run. It
takes no `SUITES`, `PLAYWRIGHT_ARGS` or `DISTRO`.

On a release branch (`dev/vX.Y.Z`) with everything committed, each of the
six that passes is written to `packaging/vm/tested.json`, which a release
needs ([Releases](./releases.md#the-vm-test-record)), and the ones that file
already holds for the same product are not run again: the recap shows them
as kept, with when and at which commit they passed. So after a failure that
a spec or the rig explains, the fix is committed and `make test-vm-all` runs
only what failed; deleting the file makes all six run. The run's first line
says when it will not be recorded, and why: another branch, changes that are
not committed, or no `jq`. The six test what the tree held when the run
built, so the same is looked at as each of them is written, and a change of
the product or a file left changed meanwhile ends the recording, with a line
that says so. A change made and undone before a run ends is not seen.

### What skips, and why

A test that a distribution cannot run skips itself there and says why, and a
run's totals count it. Every skip today but the last below is for something
the distribution or its kernel does not have (Ubuntu 26.04, Debian 13, Fedora
45, 2026-12-08); a skip for a test nobody has written for a distribution yet
goes in [the plan](../TODO/e2e-testing.md) as well.

Three specs take a Fedora difference into the test so that they run there:
`jobs-phase2.spec.ts` builds its packages as signed RPMs (Fedora's rpm
installs nothing unsigned), `swap-files.spec.ts` first takes away Fedora's
default zram and works on its btrfs root, and the copy of
`jobs-phase5a.spec.ts` is of random data onto a filesystem of its own, since
on Fedora's btrfs a copy within one filesystem is a clone and zeros compress
to nothing, and either ends too soon to leave a record. One does it for the
other two: `memory-swap.spec.ts` moves a swap file, which LinuxIO offers only
on btrfs, so on Ubuntu and Debian it makes a btrfs filesystem on a data disk
and mounts a subvolume of it on LinuxIO's swap folder, and skips nothing.

The thing under test does not exist there:

| Where | What skips | Why |
|---|---|---|
| Ubuntu, Debian | The five tests of `network-bridge-nm.spec.ts` | They are LinuxIO's bridge handoff through NetworkManager, which owns the network on Fedora. Ubuntu and Debian render theirs with Netplan, and that path is the fourth test of `docker-host-ip-wait.spec.ts` |
| Ubuntu, Debian | The last step of `jobs-update.spec.ts` | It checks that an update loads the package's SELinux module. The DEB carries none: those two run AppArmor |
| Fedora | `jobs-needrestart.spec.ts` | needrestart is a Debian and Ubuntu tool that apt runs after an install; Fedora has neither it nor the hook |
| Ubuntu, Debian | "Allow Samba turns the SELinux boolean on, now and for the next boot" in `shares.spec.ts` | SELinux is Fedora's. Ubuntu and Debian run AppArmor, so the Shares page has no notice and no button to press |
| Fedora | "Optional at boot is written for the card and taken back" in `network-interfaces.spec.ts` | The setting is Netplan's `optional`. A NetworkManager profile has none, and the page shows no switch for a card it configures |
| Fedora | The cancel test of `capability-install.spec.ts` | Fedora's PackageKit backend (dnf5) does nothing on a cancel and runs the install to its end, so there is no cancelled install to check ([Jobs](../jobs.md), Known limits) |
| Ubuntu, Debian | `TestSwapFileMoveIntegration`, and the compressed-folder case of `TestSwapFileBlocksIntegration` | Both are about a swap file on btrfs, and those two have an ext4 root |

The kernel does not do it:

| Where | What skips | Why |
|---|---|---|
| Debian | "a scrub in a frozen job host goes on by itself" in `jobs-phase3b.spec.ts` | Before kernel 6.19 a frozen job host does not interrupt a scrub, so there is nothing to recover from; Debian 13 has 6.12 |
| Fedora | `TestBtrfsReplaceReadOnlyIntegration` | It needs the kernel to force a pool read-only when the new disk of a replace goes. Fedora's 7.3 marks the disk missing and keeps the pool writable, which the suite's SCSI legs cover |

A bug of LinuxIO's stands in the way, and the skip goes when it is fixed:

| Where | What skips | Why |
|---|---|---|
| Fedora | "the connection switch brings the card back" in `network-interfaces.spec.ts` | The page shows a card that NetworkManager disconnected as enabled, so its switch only disables again ([Backlog](../TODO/backlog.md#visible-bugs)). The test before it disables the card from the page and connects it again with `nmcli` |

### Browser specs

`test-vm-browser-rerun` runs the specs against the VMs as they are, which is
what a rerun of one file wants (`PLAYWRIGHT_ARGS=jobs-phase4`). It signs in at
`https://<vm-ip>:8090` as `linuxio-e2e`, with the VM's password in its state
directory (`~/.cache/linuxio-vm/password` for the first). `PLAYWRIGHT_ARGS`
applies to `test-vm-browser` too. Both run the spec files' projects
(`--project=specs-*`) unless `PLAYWRIGHT_ARGS` names a project
(`--project=release-update` runs `jobs-update.spec.ts`). Only
`test-vm-browser` reverts a VM to the `installed` snapshot before each file
([Full runs](#full-runs)); a rerun leaves the VMs as they are.

The browsers run on the host, and a test VM that starts, stops or takes a
card adds or removes a network interface there. Chromium fails every request
in flight when the host's addresses change (`ERR_NETWORK_CHANGED`), about a
second after a new interface is up, and a page that lost a script that way
stays on its loader ([backlog](../TODO/backlog.md)). With several VMs
reverted between spec files this happens to some page in a run, so the
`context` of `./vm` loads such a page again once its load has ended and
prints a line that it did, unless the test has made a `goto` since, which
the reload would interrupt. A `goto` made a moment after that reload is
aborted by it, and is made again once the reload has loaded. A document lost
the same way fails its `goto`,
which is made again, twice at most, with the same line, once the browser
shows its own error page (a `goto` made before is interrupted by that
page): with two lanes of VMs starting and stopping (`make test-vm-all`) it
met a sign-in after a power cut. A context a spec makes itself with
`browser.newContext()` is given the same with `reloadOnNetworkChange`, as
`accounts.spec.ts` does for the user's own browser. A `goto` gives up after
60 s (`navigationTimeout`) rather than waiting for the test's end: one that
the page's own redirect crossed, after a sign-in the reboot had ended, never
finished.

#### The journal check

A spec takes `test` and `expect` from `./vm`, not from `@playwright/test`:
that `test` ends every test with a look at the VM's journal since the test
before it, and the test fails when the journal has an SELinux or AppArmor
denial (`avc: denied`, `apparmor="DENIED"`, and the audit log's AVC lines
where there is one), a core dump or a segfault, or a Go `panic:` or
`fatal error:`. A test that failed anyway gets the lines as an attachment,
`journal trouble`, instead of a second failure. The check does not read
LinuxIO's own error lines: many specs cause one on purpose. What a file's
`afterAll` logs is read by the first test of the next file on that VM, which
also allows what the file before it allowed; the last file's is not read.

A line a spec causes on purpose is allowed in that spec, with the reason
beside it:

```ts
// Ubuntu's wsdd profile refuses the /dev/null systemd hands the service.
test.use({ allowedJournal: /apparmor="DENIED".* profile="\/usr\/bin\/wsdd" / });
```

A distribution's own profile refusing its own program, or its own service
crashing, with LinuxIO not involved, is in `DISTRIBUTION_NOISE` in `vm.ts`:
on Ubuntu 26.04 `who`, which needrestart runs after every dpkg run,
`systemd-detect-virt`, and `fwupd-refresh`, whose timer catches up at the
boot each spec file starts from and which sometimes aborts; on Fedora 45 the
console at boot, the rig's SSH connection early in a boot (`/home` still
unlabeled, or `/run/issue` not yet labeled), and `rpcbind`,
which asks at its start for a port its policy refuses and which
`storage-mounts.spec.ts` leaves enabled. Nothing else goes there.

#### Routes a run completed

The rig's install turns verbose logging on (`linuxio verbose enable`), so the
bridge logs every route it completes, and the journal check also collects
those. Each test leaves the routes it saw in
`.cache/vm-routes/<distribution>/<spec>/<test>.txt`, and a run ends with two
lines: how many of the mutation, duplex and call routes of
`frontend/src/api/generated/route-metadata.ts` the specs run so far completed,
and where the others are listed
(`.cache/vm-routes/<distribution>/never-completed.txt`, one `<mode> <route>`
a line). The count adds up over runs, so one spec file run by itself adds to
it; delete `.cache/vm-routes` to start over, which a renamed or deleted test
needs, since its file stays. The root suites call the Go code and not the
routes, so they count for nothing here. A route in that list has no spec
that completes it; [the plan](../TODO/e2e-testing.md) says which are still
to write.

The same check collects the Error lines (priority 3 and worse) that
LinuxIO's own programs logged during a test, as `<program>: <message>`, less
those the spec's `allowedJournal` or `DISTRIBUTION_NOISE` match. It does not
fail on them yet. Each test leaves its lines in a `.errors` file beside its
routes, written also when empty, so a test run again takes its old lines
away. `grep -r . --include='*.errors' .cache/vm-routes/<distribution>` lists
them with the spec and the test they came from.

#### What the specs leave behind

The specs leave their schedules behind, and the Schedules table renders only
the rows near what is visible, in the order of the definition files (by ID, so
a new schedule lands anywhere). The helpers in `vm.ts` (`createSchedule`,
`runNow`, `clickInScheduleRow`) scroll the table to the row, so leftover
schedules do not hide a spec's own; a spec that reads `scheduleRow` directly
must do the same.

The specs reach the VM through `linuxio-vm.sh`: `ssh`, and for host events
`reboot` (an orderly ACPI reboot), `power-cut` (`virsh destroy`, then `start`)
and `off-for SECONDS` (an orderly shutdown, the domain off for that long, then
a boot), each of which waits for the next boot, and `nic-attach` and
`nic-detach` (a second network card, below). Each look for the next boot gives
up after 10 s, so a connection the old boot accepted as it went down no longer
holds `reboot` until 45 s into the new boot (three missed server-alive checks);
it returns about 10 s in. `reboot` first waits until the
boot is 40 s old, and `power-cut` and `off-for` keep the domain off for what is
missing: libvirt's DHCP server offers an address without its 3 s ping when it
pinged it in the last 30 s, which is fast enough for the initrd's DHCP client
to take the VM's address, and the system then gets another. That wait did not
keep a VM on its address in a full run (2026-12-12, a `reboot` in
`docker-host-ip-wait.spec.ts` with two lanes of VMs booting; why is not
known), so neither side counts on it: the wait for the next boot looks at
every address the VM was leased and keeps the one that answers, and each
test's `baseURL` is the address the rig finds then (`linuxio-vm.sh ip`), not
the one the run began with. A change of address costs the test it happens in.
Before any of the three, the rig reads the ID of the boot it is about to end,
for up to a minute: a VM busy with a balance did not give it in 10 s.

Each returns once the new boot answers SSH, before the boot has ended: the root
job host starts only after `linuxio-btrfs-degraded.service`, which takes 12 s
in some boots of a VM with a pool (those where udev held the pool's mount
back), and a mutation of a session signed in before that waits 10 s for it in
the bridge and then answers `503` (`docs/jobs.md`). `jobs-phase5b.spec.ts`,
which may follow a file that ends with a reboot, waits for the host before each
save of its page, however long the boot.

What a spec does to the VM, for the ones that leave it changed or reboot it:

- `jobs-phase2.spec.ts` removes its slow package's source when it ends (an
  apt source, which PackageKit fails every refresh with while it has no
  Release file, or a dnf repository on Fedora, where the packages are signed
  RPMs since Fedora's rpm installs nothing unsigned), installs Docker's
  Compose plugin, creates a btrfs pool on `vdb` and
  `vdc` and reboots the VM, so run `vm-reset` and `vm-install` before reusing
  it for other checks.
- A disk that drops out needs no rig command: `jobs-phase3c.spec.ts` takes a
  data disk off the guest's PCI bus (`/sys/bus/pci/devices/<function>/remove`)
  and brings it back under its name with `/sys/bus/pci/rescan`, while the
  domain keeps it.
- `ui-actions.spec.ts` is not a jobs spec: a session without sudo, the "Open
  the real folder" action, a toast's page link on Docker, and the navbar's
  Reboot and Power Down. It creates and removes a user without sudo (`e2e-ui`),
  a folder `/srv/e2e-link` and two busybox containers, reboots the VM and
  powers it off (the rig's `ssh` starts a domain that is shut off).
- `docker-host-ip-wait.spec.ts` is the boot test of Docker's wait for published
  host IPs ([Bridge Configuration
  Storage](../config-storage.md#wait-for-published-host-ips)). It gives the VM a
  second network card with the rig's `nic-attach` and takes it away with
  `nic-detach` (`nic-mac` prints its MAC): virtio, on the first card's
  `default` network, with a MAC derived from the VM's seed port so that a
  configuration can name it before it exists. The card is attached to the
  running domain only, never to its definition, so a reboot keeps it and a
  shutdown, a power-cut or a revert to `clean` removes it; `nic-detach` waits
  until the guest has let it go and does nothing when no card is attached. A
  Netplan file on Ubuntu (`/etc/netplan/60-e2e-lan.yaml`), and on Fedora a
  NetworkManager profile with a `.link` file, match the card by its MAC, name
  it `e2e-lan` and give it the static address `192.0.2.10`; `arp_ignore=1` in
  the guest keeps this host from reaching the VM's SSH address through the
  second card. A busybox container publishes a port on that address, and the
  VM reboots four times: without the setting, with it while the card comes
  during Docker's `ExecStartPre`, with it and no card, and with the card there
  after LinuxIO's bridge handoff moved the address to `e2e-br`. On Ubuntu it
  waits 30 s between the handoff and that reboot: Netplan's apply has the first
  card ask for its lease again, with the DHCP server's ping described above,
  and a boot within 30 s of it loses the VM's address to the initrd. The spec
  detaches the card and removes its files, the handoff's bridge and profiles,
  the container and the ARP setting, and leaves the setting off; a run that
  stops between its save and its last test leaves it on, and the next run
  switches it off first.
- `network-bridge-nm.spec.ts` runs LinuxIO's NetworkManager bridge flows on
  Fedora ([VM Bridge Networking](../vm-bridge-networking.md#networkmanager))
  and skips on Ubuntu. On the same second card, profile and `.link` file, with
  the address `192.0.2.20` (the two specs run at the same time on two VMs of
  one network, and NetworkManager refuses a bridge an address another host
  answers for), it hands the address to `e2e-br` and confirms, then reboots;
  reverts a handoff; leaves one unconfirmed for NetworkManager's 90 s rollback;
  creates a bridge on the card with no profile and deletes the bridge's
  profiles; and hands the address the browser reaches the VM on from the card
  cloud-init configured to `e2e-mgmt`, confirms, and puts it back from a
  transient unit. Each case reads the address, the bridge port, the profiles
  and NetworkManager's checkpoints with `ip`, `nmcli` and `busctl`. It detaches
  the card and removes its files and profiles.
- `network-interfaces.spec.ts` presses the Network page's own controls on the
  same second card, which starts with the address `192.0.2.30`: Automatic
  (the card takes a lease on the first card's network), Manual with
  `192.0.2.31`, a gateway, a DNS server and an MTU of 1400, "Optional at
  boot", the connection switch, Create bridge on the card left with no
  address (`e2e-br`), and the Restore of the libvirt hook in that dialog
  ([VM Bridge Networking](../vm-bridge-networking.md#tests)). It reads each
  result with `ip` and with `netplan get` or `nmcli`. While the card is
  attached an iptables rule in the guest drops SSH that comes in on it: on
  DHCP the card holds an address the rig would otherwise take for the VM's
  when the first one missed an answer, and lose with the card. On Ubuntu and
  Debian each save is a `netplan apply`, which has the first card ask for its
  lease again, as above; the spec does not reboot. The VM's Docker does not
  load `br_netfilter`, without which the dialog says nothing of the hook, so
  the hook's test loads it and unloads it; the VM has no libvirt, so the
  restart of its daemons is not seen there. The spec detaches the card and
  removes its files, the bridge and its profiles and the rule.
- `docker-shutdown.spec.ts` is the reboot test of stopping containers before
  shutdown ([Docker Shutdown](../docker-shutdown.md)). It turns live restore and
  the setting on from the page, runs three busybox containers (an
  `unless-stopped` one that ignores SIGTERM and records the stop signal Docker
  sends it, an `always` one and one without a policy) and reboots the VM once,
  then turns the setting off. It puts back the `daemon.json` it found and
  removes the unit and the containers.
- `capability-install.spec.ts` installs zram from Capabilities
  ([Capabilities](../capabilities.md#zram)), and on Ubuntu cancels a second
  install while apt holds dpkg back for 30 s, through an apt drop-in it always
  removes, to check that the job waits for PackageKit's transaction. It reads
  the distribution from `LINUXIO_VM_DISTRO` (`vmDistro` in `vm.ts`), takes the
  zram tool out with that distribution's package manager first, and leaves zram
  and its tool as the clean image has them: on Ubuntu no zram tool and no swap,
  with the apt timers stopped until the next boot; on Fedora `zram-generator`
  with its default `zram0` swapping.
- `shared-folders.spec.ts` and `rsync.spec.ts` read a shared folder over SMB
  and the rsync module from the VM itself
  ([Shared Folders](../shared-folders.md), [Rsync Backups](../rsync-backups.md)).
  Each installs what it needs with the distribution's package manager, and on
  Fedora, where those packages leave Samba, Avahi and wsdd stopped, starts
  them; there each turns its SELinux boolean off before the test and has the
  page's button turn it on ([SELinux](../shared-folders.md#selinux)). The
  shared folder's users and folder are removed; the packages, the boolean and
  the stopped rsync module's configuration stay until the VM is reverted.
- `shares.spec.ts` makes, changes and removes a plain NFS export and a plain
  SMB share of two folders it makes in `/srv`, from the Shares page's
  **Share an existing folder**, and reads each on the VM
  ([Shared Folders](../shared-folders.md#tests)). It installs the NFS and
  Samba servers, which stay, with `rpcbind`, `nfs-server` and Samba running,
  and ends the NFS mount daemon with `systemctl kill` before the first save,
  which starts it again. On Fedora it turns `samba_export_all_rw` off, has
  **Allow Samba** turn it on, and turns it off again when it ends. A user it
  adds to Samba's list is taken out from the Accounts page; the user and the
  folders go when it ends.
- `accounts.spec.ts` creates a group and a user from the Accounts page,
  edits the user and changes its password, locks and unlocks it, takes it
  out of the group and puts it back, ends the session of the user signed in
  from a second browser, and deletes both. `host-identity.spec.ts` changes
  the hostname, the time zone and the time servers and puts each back, and
  with the time service off sets the clock three minutes ahead and back.
  `services.spec.ts` starts, restarts, reloads, stops, enables, disables,
  masks, unmasks and resets two units of its own in
  `/usr/local/lib/systemd/system`, which it removes. `docker-objects.spec.ts`
  creates a network, a volume and a container, connects and disconnects the
  network, reads on the Logs tab a line the container writes while the tab
  follows, runs a command in the shell its card's Terminal button opens,
  restarts, pauses, stops, kills and removes the container, and
  deletes the network, the volume and an image. `file-operations.spec.ts`
  downloads a 5 MB file and compares its digest, and compresses, extracts,
  moves, deletes and restores from the Trash in a folder of the test user's
  home. `logs.spec.ts` writes one line to the journal with `logger` and reads
  it on the Logs page while that follows. None leaves anything behind but
  that line.
- `virtual-machines.spec.ts` installs libvirt from Settings > Capabilities,
  creates a VM from an empty disk image it imports, starts, suspends, resumes
  and forces it off, opens its console and counts the page among the clients
  of QEMU's VNC server, sets autostart, edits it and deletes it with and
  without its disk. libvirt stays installed until the VM is reverted.
- `swap-files.spec.ts` creates, resizes and removes LinuxIO's swap file from
  the Memory overflow dialog and then switches to compressed memory. On
  Ubuntu and Debian it leaves the VM with no swap and no zram tool; on Fedora
  it first takes the default zram away and at the end puts it back, as the
  clean image has it.
- `memory-swap.spec.ts` sets the eagerness slider, drains and moves a swap
  file from the same dialog ([Memory overflow](../memory.md#tests)). It
  makes a 256 MiB swap file with a line in `/etc/fstab`: `/swap.img` on
  Fedora, where it also turns the default zram off, and on Ubuntu and Debian
  on a btrfs filesystem it makes on `vdb`, mounted on `/srv/e2e-memory-swap`
  with a subvolume of it on `/var/lib/linuxio/swap`, since Move is offered
  only on btrfs. A transient unit, `linuxio-e2e-parked.service`, holds 64 MiB
  of data that the tests park in swap. At the end it removes the swap files
  and their lines, unmounts and wipes the disk, puts `vm.swappiness` and
  `/etc/sysctl.d/90-linuxio-memory.conf` back as they were, and starts
  Fedora's zram again.
- `indexer.spec.ts` presses Index filesystem and follows the scan unit
  (`linuxio-indexer-index.service`) to its result, which is the one path from
  the page through the bridge and systemd to the scanner and the daemon
  ([Filesystem Indexer](../indexer.md#full-index)). It then makes a file outside
  LinuxIO, opens its folder and finds the file by search, and renames it
  through LinuxIO. It scans the whole VM, and creates and removes
  `/srv/e2e-indexer`. It also checks that a file made and one deleted in the VM
  appear and go in an open folder without a reload ([File Browser Live
  Listing](../filebrowser-live-listing.md)). Its last test saves Settings >
  Indexer twice ([Filesystem Indexer](../indexer.md#tests)): a scan policy
  with the interval `0`, which disables and stops
  `linuxio-indexer-index.timer`, then the policy taken back with `6h`, which
  writes the timer's drop-in and starts it again. It puts
  `/etc/linuxio/indexer/config.yaml` back, removes the drop-in and restarts
  the timer, enabled as the package leaves it.
- `power.spec.ts` works the Power tab of Settings, which is TuneD's. The test
  VMs have no TuneD, and the tab shows only where it is installed, so the
  file installs `tuned` with the distribution's package manager and stops
  `tuned.service`. From the page it starts TuneD, applies another profile
  (`balanced`), turns TuneD off, which ends the tunings and leaves the daemon
  running, and starts it again, which takes the recommended profile. It reads
  each with `tuned-adm active` and `systemctl`, and removes the package when
  it ends, since TuneD sets `vm.swappiness` and other sysctls while it runs.
- `trash-size.spec.ts` moves a folder of the test user's home to the Trash
  through the page and follows what the Trash takes on disk, which is read
  from the index and so needs the daemon: the question and the toast name the
  folder's size, `filebrowser.trash_usage` grows by it, the Trash button and
  the Trash show it, and an emptied Trash takes nothing
  ([Trash](../trash.md#disk-space)). It scans the whole VM and empties the test
  user's Trash.
- `wireguard.spec.ts` creates an interface `wge2e` through the page's create
  dialog, setting its port, CIDR and NIC under Advanced, checks that the first
  device's QR code opens with `iface` and `qr` in the URL, then calls the
  WireGuard routes for it and checks the link, `wg-quick@wge2e.service` and the
  kernel log for AppArmor refusals ([WireGuard
  Interfaces](../wireguard.md#tests)). It installs `wireguard-tools`, runs
  `wg-quick` by hand for the cases where the unit and the interface disagree,
  reboots the VM once, and removes the interface; the package stays installed.
  It turns IPv4 forwarding off before the create, before one up and under the
  running interface, and `conf/default`'s for one up, makes a network namespace
  `wge2e-peer` for the peer that pings through the tunnel, runs the connection
  check through the route and from the card's dialog, with forwarding on and
  off, and checks that each check leaves no device peer, link
  (`linuxio.check`), namespace or listed peer behind, and disables Docker's
  units for the reboot, enabling them again after it (their names are kept in
  `/var/tmp/wge2e-docker-disabled` meanwhile, for the clean-up of the next run
  after one that was cut short); forwarding is on when it ends.
- `wireguard-peers.spec.ts` presses the WireGuard page's controls for an
  interface that exists ([WireGuard Interfaces](../wireguard.md#tests)). It
  makes an interface `wgpeers` with one device through the route (port
  51997, `10.96.0.1/24`), then from the page adds a device, edits it, turns
  it off and on, downloads its configuration and deletes it; changes the
  interface's address, DNS, MTU and port in its edit dialog, which restarts
  it; and turns start at boot on and off. It reads the `[Peer]` sections of
  `/etc/wireguard/wgpeers.conf` and the exported files as root and prints
  public keys and addresses only, with `wg show`, `ip`, `iptables -S` and
  `systemctl`. It does not reboot. It installs `wireguard-tools`, which
  stays, and removes the interface, its unit's state, its files, its
  firewall rules and `/etc/sysctl.d/90-linuxio-wireguard.conf`; IPv4
  forwarding stays on, as LinuxIO left it.
- `docker-actions.spec.ts` has the Docker routes the other Docker specs
  leave out ([Docker Updates](../docker-updates.md#tests)). From the page: a
  container's command edited in its details, which recreates it; a container
  updated from its card's badge, for which the spec tags the image of
  `busybox:1.35` as `busybox:1.36`, so that the registry's digest for the tag
  is not the image's; Start All and Prune All on the dashboard; and a stack
  deleted with its folder from the Stacks tab. Six routes no page calls are
  called as routes: `stop_all_running` (the page stops containers one by
  one), `compose_up`, `compose_stop`, `compose_restart` and `compose_down`
  (the page runs a stack's actions through `docker.compose`) and
  `clear_icon_cache`. Start All, the stop-all route and Prune All act on
  every container of the VM, so the file counts on the other specs leaving
  none; its prune takes stopped containers and unused networks, never
  images. It waits for an update's job to end before it removes the updated
  container: the original stays parked as `linuxio-update-backup-<id>` until
  the replacement has run ten seconds, and a container removed sooner leaves
  it behind. The restart route is checked by what it is: an `up` that applies
  a compose file changed since, which leaves a service whose definition did
  not change running as it was. It makes `~/docker`, which Create Stack
  offers a folder under and a clean VM does not have, and removes its
  containers, stack, network and the two images.
- `alerts.spec.ts` raises what a person dismisses and dismisses it
  ([Alerts](../alerts.md#tests)): a transient unit left failed, two wrong
  passwords on the sign-in page, and one power cut, after which the VM stays
  booted. A listener in the VM (`e2e-alerts-hook.service`, on
  `127.0.0.1:18090`) takes the post of Send test. It puts
  `/var/lib/linuxio/notifications.json` and the test user's `config.yaml`
  back and removes the listener and the unit. For the power cut it installs
  `wtmpdb` on Ubuntu and Debian, without which neither keeps a record of its
  boots ([Backlog](../TODO/backlog.md#visible-bugs)), and purges it when it
  ends.
- `settings.spec.ts` works two tabs of the Settings page: Theme mode, read
  in the user's `ui.yaml`, and Monitoring
  ([Monitoring](../monitoring.md#tests)), where it changes the collector
  interval and adds and removes a listener on port 45876, which restarts
  `linuxio-monitoring` twice. It puts
  `/etc/linuxio/monitoring/config.yaml` back as it was, with one restart
  more.
- `storage-pools.spec.ts` works a pool of its own, `e2e-store`, on data disks
  the shared `e2e` pool does not hold ([Btrfs](../btrfs.md#tests)): it renames
  it, sets its quotas, compression and scrub schedule, creates, limits and
  deletes subvolumes, takes, rolls back to and deletes a snapshot, runs and
  removes a snapshot rule, adds, grows and removes a disk, stops a balance and
  a scrub it started in a shell, unmounts it and mounts it again from Disks,
  and destroys it. The shared pool gets a hot spare and loses it again, and
  receives the copies of a replication job, which the file deletes. It reads
  the disks themselves (`blkid -p`) to tell which are blank, since udev's
  record of a disk LinuxIO has just written can be a moment behind. It
  installs `btrfsmaintenance` for the schedule and removes it when it ends,
  since its timers would balance and scrub in the middle of later specs; it
  trusts this VM's own SSH host key for replication and forgets it. The disks
  are blank when it ends.
- `storage-disks.spec.ts` takes one blank data disk
  ([Storage Disks](../storage-disks.md#tests)): Initialize, and a
  partition created, formatted, mounted and deleted from the Partitions tab; a
  logical volume created, resized and deleted on the LVM page, in a volume
  group the file makes with `vgcreate`; and an md mirror the file makes with
  `mdadm`, which gets a spare, has a member marked failed and removed and
  another replaced, and is checked. It names its disk in
  `/var/tmp/e2e-storage-disk`, so the clean-up of a run cut short finds it,
  and leaves the disk blank. `mdadm`, `lvm2`, `gdisk` and `smartmontools` stay
  installed. The rig's disks, virtio and SCSI alike, have no SMART (`smartctl`:
  "device lacks SMART capability"), so its last test is that a self-test of
  such a disk fails before anything is started; no spec runs one to its end.
- `storage-mounts.spec.ts` mounts an NFS export and an SMB share of the VM
  itself, at `127.0.0.1`, from the Mounts page, makes each read-only and
  removes it. It installs the NFS and Samba servers and clients, which stay,
  with `rpcbind`, `nfs-server` and Samba running; the export
  (`/etc/exports.d/e2e-mounts.exports`), the share (a section of its own in
  `smb.conf`, between two marks), its user and both folders go when it ends.

### Root suites

The `test-vm-<suite>` targets are the root suites, one for each suite:
`test-vm-memory`, `test-vm-btrfs`, `test-vm-indexer`, `test-vm-docker`,
`test-vm-packagekit`, `test-vm-relay`, `test-vm-userconfig`,
`test-vm-filebrowser` and `test-vm-network` (made from `vm_suites` in
`mk/vm.mk`, so a new suite gets its target with its name), each with a
`-quiet` form. Each builds its test binaries on
the host into `.cache/vm`, static so they also run on the older glibc of
`VM_RELEASE=noble`, and the script's `test` command copies them into the VM,
prints its kernel version and runs them as root, with the test patterns of the
matching host target. Without `VM` a suite picks a free VM and reverts it to
`clean` first; with `VM=N` it runs on that VM as it is.

`test-vm-backend` runs every root suite. It picks as many free VMs as the CPUs and the memory
allow, one for each suite at most, creates the ones it needs and reverts each
to `clean` so the run starts from a known state; it installs no build, since
the suites bring their own test binaries.

The suites wait in one queue, longest first, and each VM takes the next when it
is free: memory (about 9 minutes, with four reboots), btrfs (3), indexer (just
under 2, most of it the indexer's idle timeout), docker (1½), packagekit (under
½, most of it the first boot), then relay, userconfig, filebrowser and network,
seconds each. On three VMs the run takes about as long as memory, plus the
LinuxIO build the indexer suite needs.

`SUITES='docker relay'` runs only those. With one VM (`VMS=1`) they run one
after another on it, the later ones on what the earlier left; the indexer
suite, whose script refuses a VM that already holds LinuxIO's state, reverts
the VM to clean first when another suite ran on it before, as btrfs does
whenever a run has two VMs. The first failure
ends that VM's suites; the other VMs take what is left of the queue. With more
than one VM each one's output is in `.cache/test-logs/vm-N-test.log`.

Five of the suites:

- `indexer` is the disposable-host smoke test
  ([Indexer](../indexer.md#disposable-host-smoke-test)). It needs the
  LinuxIO build, so the target runs `build-nocheck` first; the suite
  copies the checkout's packaging and the build in and assembles the
  package there as `vm-install` does, and the script installs it with apt
  or dnf, checks socket activation, idle exit and the index timer, and
  removes it again.
- `docker` is `test-docker-update-integration`: real Compose replacements,
  which pull alpine images from Docker Hub. On Ubuntu it runs Docker's own
  packages, which bring the Compose and buildx plugins; Debian's
  `docker.io` and Fedora's `moby-engine` come without them, so the seed
  installs them (`docker-compose` and `docker-buildx`). The suite installs
  them in a VM created before the seed did, and gives an Ubuntu VM still
  on `docker.io` Docker's packages, downloaded at every run until
  `vm-update` keeps them in its snapshot. With buildx Compose builds
  through Bake, as it does on a host that has Docker's own packages; a
  host without buildx is covered by the unit tests' recorded build output
  only.
- `network` adds dummy and macvlan links and a network namespace as root
  (`TestVirtualChildrenByParentSeesOtherNamespaces`).
- `userconfig` has a root bridge create config files for another user's
  IDs (`TestOwnedConfigArtifactsCanTargetDifferentIDsWhenPrivileged`).
- `packagekit` is `TestInstallByNameRefreshesAColdCacheIntegration`
  (`bridge/handlers/packages`): an install by name through the real
  PackageKit while its cache is cold, which must refresh the package lists
  once and install the package, GNU `hello`, which the suite removes before
  and after. With PackageKit stopped, the suite removes apt's lists and
  binary caches on Ubuntu, and on Fedora removes PackageKit's own cache and
  makes a dnf transaction outside it (`hello` installed and removed),
  after which its dnf backend finds nothing until a refresh; without that
  transaction it fetches a cache itself. Both backends answer an empty
  result, not PackageKit's package-not-found error. Run it with
  `make test-vm-packagekit`, and `DISTRO=fedora`.

#### btrfs and file browser

`test-vm-btrfs` builds the `common/btrfs` and
`bridge/handlers/storage` test binaries on the host, prints the VM's kernel
version and runs the same tests as `test-btrfs-integration`, as root in the VM.

With `BTRFS_REBUILD_DISKS=scsi` it first attaches the SCSI disks
(`scsi-attach`, above), and the rebuild tests take them in place of `vdc`,
`vdd` and `vde` (`LINUXIO_REBUILD_DISKS`, their WWN links), failing rather than
skipping when one is missing, not blank or without a WWN or serial. They pull
such a disk by deleting its SCSI device in the guest
(`/sys/bus/scsi/devices/H:C:T:L/delete`, the SCSI layer's `scsi_remove_device`,
which libata and the SAS transport also end in when a disk's link goes) and
bring it back with a scan of its address (`/sys/class/scsi_host/hostH/scan`),
as a hot-plug scan does. The hypervisor's own detach and attach
(`virsh detach-disk` and `attach-device --live`) end in the same remove and add
in the guest, the disk being gone already when the guest flushes its cache
(`Synchronize Cache(10) failed: ... DID_BAD_TARGET`), as on a real pull; it was
run by hand under a mounted pool, while only the guest can pull a disk at the
moment a test needs it, mid-copy. `TestBtrfsRebuildProofIntegration` takes them
too, and passes on them on Ubuntu's 7.0; its reboot phases need the virtio
disks, since a shutdown removes the SCSI ones.

A disk plugged back is ready for the tests once udev's entry for its device
number carries the disk's own `disk/by-diskseq` link and no `ID_PROCESSING`
(`waitUdevEntry`): `udevadm wait` takes the entry a disk removed earlier left
under that number for the new disk's
([Btrfs](../btrfs.md#losing-and-returning-disks)). The "dies again" leg plugs
its disk with udev's event queue stopped (`udevadm control --stop-exec-queue`)
and starts it again, in a cleanup too, so a failed run never leaves the guest's
udev stopped.

`BTRFS_INTEGRATION_RUN` applies to the storage test binary too, and the rig
fails a pattern that matches none of a binary's tests, so a run narrowed to the
rebuild names one of the storage tests as well:
`make test-vm-btrfs BTRFS_REBUILD_DISKS=scsi BTRFS_INTEGRATION_RUN='^TestBtrfs(AutoRebuild|Member)Integration$$'`.

`test-vm-filebrowser` does the same for the file browser's root-only
ownership tests (`test-filebrowser-root`).

One root test has no VM target, since the rig's disks have no SMART:
`make test-smart-integration SMART_DEVICE=sda` runs a self-test of a real
drive of the host it is typed on
([Storage Disks](../storage-disks.md#tests)).

#### Memory

`test-vm-memory` builds the `bridge/handlers/memory` test binary on
the host and runs the memory suite (`suite_memory` in
`packaging/vm/linuxio-vm.sh`) as root in the VM: the swap files LinuxIO
creates, resizes, removes and moves, the modes and the drain, through the
routes' own functions on the real kernel and systemd (see [Memory
overflow](../memory.md#tests) for what each test checks).

Each test the suite names must pass: the rig fails a run whose `-test.run`
pattern matches no test (go test passes one) and, through `memory_test`, a
named test that skipped, so a renamed or deleted test never passes silently.

With `ZRAM_PROVIDER=zram-generator` it installs `systemd-zram-generator`
instead and refuses a VM that has zram-tools, which LinuxIO prefers: run `make
vm-reset` first.

The suite needs a zram tool and a swap file in `/etc/fstab`, so the first run
installs `zram-tools` with apt and disables the `zramswap.service` its package
starts, and, when `/etc/fstab` has no `/swap.img` (the clean Ubuntu image has
no swap at all), creates a 1 GiB `/swap.img`, adds it to fstab and starts it
(`swap_file`); it makes it again after each step that removes it.

On Fedora, which has no zram-tools, `zram-generator` is the default and comes
with the image, and so does a `zram0` that swaps from boot
(`zram-generator-defaults`); Ubuntu's `systemd-zram-generator` brings such a
default too. Where that vendor file (`/usr/lib/systemd/zram-generator.conf`) is
there, the suite first puts the default back as a fresh image has it: no
`/swap.img`, no `/etc/systemd/zram-generator.conf`, and `zram0` started again
from the vendor file. It runs `TestMemoryDefaultZramIntegration` there, and
again once `/swap.img` swaps beside it. The other tests start from `/swap.img`
alone, so the suite then switches the default off the way Fedora documents,
which is also where LinuxIO's disk mode leaves it: an empty
`/etc/systemd/zram-generator.conf`, a reload, then a stop of `dev-zram0.swap`
and its setup service. A stop alone does not hold: while a configuration names
the device, systemd starts it again as soon as it is reset.

Fedora's root is btrfs with `/var` a subvolume of its own, so `/swap.img` is
made with `btrfs filesystem mkswapfile` (a file without copy-on-write) in the
subvolume of `/`, which, unlike `mkswap`, leaves the file with its folder's
SELinux type: the suite labels it `swapfile_t`.

LinuxIO is not installed in the VM, so the tests make `/var/lib/linuxio` (0755,
as its tmpfiles entry does) where they need it and remove it after.

In order the suite runs `TestSwapFileBlocksIntegration`
(`LINUXIO_RUN_SWAPFILE_BLOCKS_INTEGRATION=1`), `TestMemoryIntegration`, the
resize, leftover, missing-file and move tests (the move only on a btrfs root;
elsewhere it may skip), then the status read without sudo: it puts a 0600 file
of root's without a swap header in fstab, has
`TestMemoryStatusAsRootIntegration` write root's status to
`/var/tmp/linuxio-memory-root-status.json`, installs TuneD (`tuned`) and starts
it, and runs `TestMemoryStatusWithoutRootIntegration` and
`TestReadFolderFSWithoutRootIntegration` as a system user without sudo it
creates, `linuxio-e2e-nosudo`, from a copy of the test binary in `/var/tmp`;
TuneD is then stopped and disabled, and the user, the file, its line and the
copies removed.

It then makes the data disk `vdb` a swap partition with a `noauto` fstab entry
at priority 10, started only for `TestSwapPartitionIntegration`
(`LINUXIO_MEMORY_PARTITION=/dev/vdb`) and stopped when it ends, passed, failed
or interrupted; a `vdb` that holds anything but swap, as after a storage check,
is refused: run `make vm-reset` first.

`TestMemoryLimitedCgroupIntegration` then parks 256 MiB on `/swap.img` from a
cgroup with a memory limit, which the status must list, and
`TestMemoryDrainIntegration` runs twice on `/swap.img`: once with 768 MiB
parked on it, and once with 320 MiB and the test's reads from the disk capped
at 2 MiB a second, where the drain has to take more than 90 seconds. The drain,
limit, resize and partition tests run in a cgroup of their own,
`/sys/fs/cgroup/linuxio-drain-test`, which they remove; the read cap goes on
the whole disk under the swap file (`io.max` takes no partition).

Last come the reboots (the script's `reboot`, orderly):
`TestSwapFilesRebootIntegration` in the phases `create`, `resized` and
`removed`, and `TestSwapModesRebootIntegration` in `zram`, `zswap` and `disk`
(`LINUXIO_MEMORY_REBOOT_PHASE`), with a reboot between two phases.

At the start the suite removes what a cut run left (`memory_leftovers`): the
tests' files and their fstab lines, LinuxIO's own swap file and `vdb` swapping.

The whole target takes about nine minutes on Ubuntu and seven on Fedora. These
changes stay in the VM until `make vm-reset` reverts its disks.

#### Relay

`test-vm-relay` builds the `bridge/cmd` test binary on the host and runs
the bridge-to-job-host relay tests (`jobs_relay_test.go`) as root in the VM.
The tests serve a host in-process and the relay dials it without starting its
socket unit, which as root would call systemd, so they also run as the invoking
user; as root the in-process host is the root host.

## Overrides

Override values on the command line (`make test GO_TEST_FLAGS=-count=1`) or in
the environment. The lowercase names used internally are implementation
details; the uppercase aliases below are kept for CI and existing scripts.

A variable on the command line that LinuxIO does not read fails before any
target runs (`unknown variable on the command line: PLAYWRIGHT_ARG`), so a
misspelt name stops the run instead of the target running unnarrowed: the
whole browser suite, for `PLAYWRIGHT_ARG=` in place of `PLAYWRIGHT_ARGS=`. `command_line_vars` in
the `Makefile` lists the accepted names, and `make help-overrides` prints them;
a new variable that a person, a script or a recipe sets on the command line is
added there. Make's own variables (`.SHELLFLAGS`) pass, and so does
`__BASH_MAKE_COMPLETION__`, which bash-completion sets when it asks make for
the targets on Tab; the environment is not checked. `make check-make-vars`, part of `make test`, holds every make
command line in the repository to the list (workflows, scripts, recipes that
call `$(MAKE)`, docs and code comments, untracked files included) and checks
that make refuses a name outside it; it cannot see a variable a tool adds by
itself, such as the `CC` and `CXX` that scan-build passes in `analyze-auth`.

### Repository and artifact paths

| Variable | Default | Purpose |
| --- | --- | --- |
| `REPO_ROOT` | Makefile directory | Repository root. |
| `FRONTEND_DIR` | `$(REPO_ROOT)/frontend` | Frontend project directory. |
| `BACKEND_DIR` | Auto-detected `backend/` or repository root | Go module directory. |
| `CACHE_DIR` | `$(REPO_ROOT)/.cache` | Make caches, logs, and analysis artifacts. |
| `BIN_DIR` | `$(REPO_ROOT)/build` | Built binary output directory. |
| `PACKAGES_DIR` | `$(BIN_DIR)/packages` | Where `package-deb`, `package-rpm` and `reinstall` put the packages, and where `test-packages`, `repo-apt` and `repo-rpm` read them; `make clean` removes the LinuxIO packages in it. |
| `RELEASE_NOTES` | none | The release notes (Markdown) `package-deb` and `package-rpm` write into the packages' changelog; without them it names the version alone. |
| `REPO_DIR` | `$(BIN_DIR)/repo` | The signed repositories `repo-apt` and `repo-rpm` add to, `apt/` and `rpm/`. |
| `REPO_SIGNING_KEY` | none | The key in the GnuPG keyring that `repo-apt` and `repo-rpm` sign with; required by both. |
| `REPO_BASE_URL` | none | Where `REPO_DIR` is published; the repository files point apt and dnf at it. Required by `repo-apt` and `repo-rpm`. |
| `GO_TOOLS_DIR` | `$(HOME)/.go` | Installed Go tool binaries. |
| `NVM_DIR` | `$(HOME)/.nvm` | Node Version Manager installation. |
| `VITE_DEV_LOG` | `$(FRONTEND_DIR)/.vite-dev.log` | Vite log file. |
| `VITE_DEV_PID` | `$(FRONTEND_DIR)/.vite-dev.pid` | Vite PID file. |
| `quiet_log_dir` | `$(CACHE_DIR)/test-logs` | Full logs created by `*-quiet` targets. |

Paths are quoted by the recipes. Keep overrides confined to the repository or
an intentional user-local tool directory.

### Toolchains and commands

| Variable | Default | Purpose |
| --- | --- | --- |
| `GO_VERSION` | `go.mod` version | Go version used for builds; Go fetches it when the installed one differs. |
| `NODE_VERSION` | the pin in `packaging/build/pins.env` | Node version installed by `ensure-node` and put first on the build's PATH, a full `x.y.z` release. |
| `NVM_VERSION` | `0.40.2` | NVM installer release. |
| `GOOS` | `linux` | Go target operating system; LinuxIO validates this as `linux`. |
| `GOARCH` | Host architecture | Go target architecture (`amd64` or `arm64`). |
| `GOAMD64` | `v3` | amd64 microarchitecture level. |
| `GO_TOOLCHAIN` | `go$(GO_VERSION)` | `GOTOOLCHAIN` passed to every Go command. |
| `GO_BIN` | `go` on PATH | Go executable; useful for CodeQL integration. |
| `CC` | `cc` | C compiler for the authentication helper. |
| `sha256_cmd` | `sha256sum` | SHA-256 command; use `shasum -a 256` where required by a host. |
| `setsid_cmd` | `setsid` | Session launcher used to terminate complete validation process groups. |
| `GOLANGCI_LINT` | `$(GO_TOOLS_DIR)/bin/golangci-lint` | golangci-lint executable. |
| `GOLANGCI_LINT_VERSION` | the pin in `packaging/build/pins.env` | golangci-lint version installed by Make. |
| `MODERNIZE` | `$(GO_TOOLS_DIR)/bin/modernize` | modernize executable. |
| `MODERNIZE_VERSION` | the pin in `packaging/build/pins.env` | modernize version installed by Make. |
| `DEADCODE` | `$(GO_TOOLS_DIR)/bin/deadcode` | deadcode executable. |
| `DEADCODE_VERSION` | the pin in `packaging/build/pins.env` | deadcode version installed by Make. |
| `GOVULNCHECK` | `$(GO_TOOLS_DIR)/bin/govulncheck` | govulncheck executable. |
| `GOVULNCHECK_VERSION` | the pin in `packaging/build/pins.env` | govulncheck version installed by Make. |
| `ACTIONLINT` | `$(GO_TOOLS_DIR)/bin/actionlint` | actionlint executable, which `check-actions` runs. |
| `ACTIONLINT_VERSION` | the pin in `packaging/build/pins.env` | actionlint version installed by Make. |
| `SUDO` | `sudo` | The command `setup-system`, `setup-vm` and `reinstall` run the package manager through. |
| `GOLANGCI_LINT_OPTS` | `--modules-download-mode=mod` | Additional golangci-lint options. |

Go is not installed by `make setup`: any Go 1.21 or newer on PATH works
(`make setup-system` installs the distribution's when there is none, and
linux-toolbox installs the current one to `/usr/local/go`), and `GOTOOLCHAIN` makes Go download the exact
version `go.mod` pins. `SKIP_ENSURE_GO=1` is accepted for compatibility.
`CODEQL_ACTION_GO_BINARY` is honored automatically when present.

### Test, analysis, and build behavior

| Variable | Default | Purpose |
| --- | --- | --- |
| `GO_TEST_PKGS` | `./...` | Go packages (relative to `backend/`) for `test-go`, for example `./bridge/handlers/filebrowser/...`. |
| `GO_BENCH`, `GO_BENCH_TIME` | `.`, `1x` | The benchmarks `bench-go` runs in `GO_TEST_PKGS` and for how long. It runs without the race detector `test-go` uses, which slows code several times over and says nothing about speed. |
| `GO_TEST_FLAGS` | empty | Extra flags for backend tests; `-count=1` disables Go test caching. `test-go` builds with the `sqlite_fts5` and `sqlite_omit_load_extension` tags `build-indexer` uses and, on amd64, the `glibc` tag `build-monitoring` uses, so the indexer's FTS5 search and the NVML collector are tested; `golint-only` adds `glibc` too. A `-tags` given here replaces both. |
| `PLAYWRIGHT_ARGS` | empty | Extra arguments for the browser suite, such as one spec path. |
| `VITEST_MAX_WORKERS` | `8` | Maximum Vitest workers; lower this on memory-constrained hosts. |
| `VITEST_FILE` | empty | Frontend-relative test/spec file for a focused Vitest run. |
| `VITEST_TEST_NAME` | empty | Vitest test-name regex, optionally combined with `VITEST_FILE`. |
| `GO_BUILD_EXTRA_ENV` | empty | Extra environment assignments for Go builds. |
| `GO_BUILD_TAGS` | empty | Additional Go build tags. |
| `DEADCODE_PARALLEL` | `auto` | Deadcode scheduling: `auto`, `0` (serial), or `1` (parallel). |
| `DEADCODE_CACHE` | `1` | Reuse content-addressed deadcode results; set `0` to rescan. |
| `LTO` | `1` | Enable link-time optimization for the C helper. |
| `STRIP` | `1` | Strip unneeded symbols from the C helper. |
| `WERROR` | `0` | Treat C compiler warnings as errors. |
| `VERBOSE` | `true` | Enable verbose frontend tooling output. |
| `quiet_failure_lines` | `40` | Failure-tail length for `*-quiet` targets; `0` suppresses the tail. |
| `LOC_INCLUDE_EXT` | `js,jsx,ts,tsx,css,scss,html,go` | Extensions counted by `make cloc`. |

### Development server inputs

| Variable | Default | Purpose |
| --- | --- | --- |
| `VITE_DEV_PORT` | `3000` | Vite development server port (`1`–`65535`). |
| `DEV_LOG_LINES` | `25` | Number of LinuxIO log lines shown by `make dev`. |
| `VSCODE_EXTENSIONS_DIR` | `~/.vscode-server/extensions` if present, else `~/.vscode/extensions` | Where `make dev-status-install` and `make dev-status-uninstall` manage the status bar extension symlink. |

### Target-specific inputs

These are consumed by particular targets rather than global defaults:

- `BRIDGE_SHA256` supplies the bridge digest embedded by `build-backend`.
- `PACKAGE_VERSION` is the version `package-deb`, `package-rpm`,
  `reinstall` and the test VMs' install give the package; from git unless
  given.
- `LINUXIO_CWRAP_LIBDIR` points `test-auth-pam` at wrapper libraries installed
  outside standard system library directories.
- `SMART_DEVICE` names the drive `test-smart-integration` tests, by its
  kernel name (`sda`, `nvme0n1`); the target refuses to run without it.
- `CFLAGS`, `LDFLAGS`, `GOOS`, and `GOARCH` remain standard toolchain
  overrides and are passed through where applicable.

## Releases

A release is always made from a `dev/vX.Y.Z` branch: merging its pull request
into `main` starts the release workflow (`.github/workflows/release.yml`),
which tags the merge commit, builds the packages and publishes them. See
[releases.md](releases.md).

## Dependency updates

Dependabot (`.github/dependabot.yml`) opens the routine updates as pull
requests into `main`. Each week, it opens at most one grouped pull request for
GitHub Actions (`ci(deps): …`) and one each for the Go modules in `backend/`
and the npm packages in `frontend/` (`build(deps): …`). The grouped pull
requests hold minor and patch versions; a new major version arrives in a pull
request of its own. A version must be at least seven days old before
Dependabot proposes it; security updates skip that wait. The targets below
are for updating by hand.

Run `make update-deps` in a terminal to choose frontend upgrades. Nothing is
preselected: use Space to select packages and Enter to apply. Select related
packages such as `vitest` and `@vitest/coverage-v8` together.
The picker offers the highest stable version (`--target greatest --pre 0`),
even when the registry’s `latest` tag points to an older release.
The picker only edits `package.json`; the target handles installation and
auditing once, without a second install prompt.

When the selection changes `package.json`, the target installs dependencies,
runs an audit, applies `npm audit fix` only if the audit fails, and reports
any remaining vulnerabilities. A clean audit skips fixes. Audit fixes
can also update dependencies outside the selection. Selecting nothing skips
installation and audit fixes; Go dependencies are not updated by this target.

`make audit-fix-frontend` runs `npm audit fix` alone, with no picker, for a
security alert on a transitive package whose fix the existing version ranges
already allow. Without `--force` it never moves a package to a new major
version, and it prints no commit message.

After a successful update the target prints a suggested Conventional Commits
message built from the `package.json` changes: `chore(deps): update dependency
<name> to v<version>` for one package, or a `chore(deps): update N frontend
dependencies` subject with one line per package for several. It never creates
the commit.

Run `make update-go-deps` to update all Go dependencies, including test
dependencies, with `go get -u -t ./...`, followed by `go mod tidy`.
To update specific modules instead, pass explicit versions or `@latest`:

```sh
make update-go-deps GO_MODULES='golang.org/x/net@latest golang.org/x/sys@latest'
```

Required transitive dependencies may also change.

When `go.mod` changes, the target prints a suggested commit message in the
same shape as `make update-deps`: `chore(deps): update module <path> to
<version>` for one direct module, or a `chore(deps): update N Go dependencies`
subject with one line per direct module, Go version or toolchain change.
Indirect-only changes give `chore(deps): update indirect Go modules`.

Run `make update-build-pins` to move what a release is built from: the two
build images' digests, Node, the Go check tools and the commit each GitHub
Action is pinned to (`packaging/build/pins.env`, `.github/workflows`). It
shows what changed and prints a commit message, and changes nothing when all
are current ([Releases](./releases.md)).

Run `make update-agent-pins` to move the Assistant's agents (the `Version` of
each agent in `backend/bridge/internal/acpagents/acpagents.go`) to what the
ACP registry lists. It saves the release notes in between to
`.cache/agent-pins/release-notes.md`, shows the diff and prints a commit
message ([AI Assistant](../AI-assistant.md#agents)).

A moved Claude pin is checked by recording the subagent chat again with
`make record-subagent-trace` (`frontend/scripts/record-subagent-trace.mjs`):
a real chat on the owner's Claude login, so the owner runs it. It installs
the pinned adapter in `.cache/subagent-trace/agent` with npm, so the one the
installed LinuxIO runs is untouched. It replaces
`frontend/src/test/assistantSubagentTrace.json` and the version in its test's
header only when the sessions, marks and stopped subagent are what the tests
replay; what else the model did differently is then updated in the unit test
and the browser spec by hand
([AI Assistant](../AI-assistant.md#recording-a-subagent-chat)).

## Distro and WireGuard icons

The existing icon generator bundles the literal IDs in
`frontend/src/icons/distro.ts`, including distro aliases and a Linux fallback.
It also picks up WireGuard's existing capability icon. The Simple Icons package
is a development dependency; only selected logos enter the generated bundle.
Keep distro IDs explicit so the scanner can discover them. Ubuntu is the one
distro drawn from Material Design Icons (`mdi:ubuntu`): a filled disc with the
circle of friends cut out, so it reads like Fedora's filled logo instead of
Simple Icons' bare symbol.

The VM pages tint these one-colour logos with the brand colour from
`OS_BRAND_COLORS` (`frontend/src/theme/colors.ts`, keyed by Iconify id, the
Simple Icons hex). A brand that is black or dark navy (AlmaLinux, Alpine,
CentOS, Slackware, SUSE) has no entry and keeps the text colour, since it would
vanish on a dark card. System Overview's avatar stays in the card's primary
colour, as every dashboard card's does.

## Target index

`make help` prints the common targets only (the `help_common` list in the
`Makefile`); `make help-full` (or `make help FULL=1`) prints every target a
person runs, and `make help-<group>` those of one section: `setup`, `checks`,
`test`, `vm`, `dev`, `build`, `install` or `other`. `make help --full` is not
possible, because Make parses dashed words itself. `make help-overrides`
prints the few variables a person sets, with an example of each, and then
every name a command line may set.

The index is generated from the `## text` beside each target
(`scripts/help.awk`), so it is not repeated here. A target that only another
target, a workflow or `scripts/lanes.sh` runs has a plain `# text` in place of
the `## text` and is in no list. It stays callable, and Tab completion still
offers it:

- tool installers: `ensure-node`, `ensure-go`, `ensure-golint`,
  `ensure-modernize`, `ensure-deadcode`, `ensure-govulncheck`,
  `ensure-actionlint`, `setup-frontend`, `dev-prep`, `check-c-build-deps`
- the lanes of `make test`, without their setup: `lint-only`, `tsc-only`,
  `test-frontend-only`, `golint-only`, `deadcode-only`, `test-backend`,
  `test-auth`, `test-auth-protocol`, `test-auth-pam`
- the workflows' own: `ci-frontend-deps`, `lint-ci`, `tsc-ci`,
  `test-frontend-ci`, `print-binaries`, `print-bin-dir`, `test-packages`,
  `repo-apt`, `repo-rpm`
- the parts of a build: `build-vite`, `build-binaries`, `build-go-binaries`,
  `build-backend`, `build-bridge`, `build-auth`, `build-cli`,
  `build-docker-update`, `build-worker`, `build-claude-relay`,
  `build-indexer`, `build-monitoring`, `third-party-notices`, `package-root`

A new target gets a `## text` when a person is meant to type it, and a `# text`
otherwise.

### What a pull request runs

The `Check` workflow (`.github/workflows/lint-test.yml`) runs the parts of
`make test` through the same targets, one job each:

| Job | Target |
| --- | --- |
| `lint-backend` | `make golint`, then fails when it rewrote a file |
| `lint-frontend`, `typescript-checks`, `frontend-tests` | `make lint-ci`, `make tsc-ci`, `make test-frontend-ci` |
| `backend-tests` | `make test-backend` |
| `auth-analysis` | `make analyze-auth` |
| `repo-checks` | `make check-docs check-make-vars check-actions check-systemd test-packaging-scripts` |
| `host-tests` | `make test-docker-update-integration` and `make test-filebrowser-root`, which need Docker and root and no test VM |
| `vm-tests` | On a pull request from `dev/v*` into `main` only: `scripts/vm-tested.sh check`, which reads the record of the six runs of `make test-vm-all` ([Releases](./releases.md#the-vm-test-record)) |

The dead-code scan of `make test` is informational and has no job. A check
added to `make test` gets a job here, or a place in `repo-checks`.

No job starts a test VM: the `test-vm-*` targets, the browser specs
(`test-frontend-browser`, whose screenshots are compared with ones made on the
development machine) and the assistant agent install test (which needs
`claude` on the PATH) are run from a checkout.
