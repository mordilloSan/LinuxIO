# Rejected

Changes that were proposed and turned down, each with its reason, listed once
so that they are not raised again. A limit that is by design is under "Known
limits" in the doc that covers the feature, not here. What is still open is in
the [backlog](./backlog.md).

## WireGuard, after interfaces went through their unit (2026-11-23)

- `NoNewPrivileges=no` for the root job host, so that it can run a tool its
  distribution confines with AppArmor (Ubuntu's `wg-quick`). No: the flag is
  also what keeps the commands the root host runs as the signed-in admin
  (npm for a capability, `claude plugin`) away from `sudo`. Such a tool is
  started through its unit instead ([WireGuard Interfaces](../wireguard.md)).
- Adding rules to Ubuntu's AppArmor profile for `wg-quick`
  (`/etc/apparmor.d/local/wg-quick`). No: it belongs to another package and
  to the administrator, and loosens the profile for everyone on the host.
- Taking the WireGuard writes out of the job host. No: every write is a job
  ([Jobs](../jobs.md)), and the host would still be unable to run the tool.

## File browser, after the link fix

- Running a file browser change as the session user when the path is inside
  folders that user owns, so that the user's own folder links are followed.
  Decided 2026-11-18: no. The refusal names the folder the link points to
  and offers to open it, so this is a convenience only, and it would change
  who a root file operation runs as.

## Docker startup

- Waiting for a network card instead of an IP address before Docker starts.
  A later address on the same card would need no edit, but the card is picked
  by name, its name would be a second free-text value in a shell line root
  runs at boot, and a bridge handoff moves the address off the card, so the
  handoff would have to rewrite the drop-in inside the network manager's
  rollback window
  ([Bridge Configuration Storage](../config-storage.md#wait-for-published-host-ips)).

## Indexer, decided with the rework of 2026-11-22

- No indexer daemon, with the root bridge reading and writing the database.
  It moves SQLite and the index writes into the bridge, takes the sandbox
  away from scoped scans, and loses the one place that orders updates and
  scans ([Filesystem Indexer](../indexer.md#full-index)).
- A filesystem watcher for the index. It needs a root process that always
  runs, and `CAP_SYS_ADMIN` for fanotify on whole filesystems; the indexer
  runs on demand. A folder is refreshed when it is opened instead.
- An index schedule that adapts to how often files change. It needs a process
  that always runs.

## Without sudo

- File browser search for a session without sudo. Decided 2026-11-13: search
  stays admin-only. The index covers the whole host and only root can reach
  it (`packaging/systemd/linuxio-indexer.socket`,
  `backend/indexer/internal/daemon/middleware.go`), so it would need a root
  component that filters every result by what the user may list, and a
  mistake there leaks file names.

## Storage and jobs

- Leaving a data pool on one disk to systemd's unmount, without
  `x-systemd.device-bound=false` on its line ([Pools](../btrfs.md#pools)).
  Decided 2026-11-20: no. With the disk gone, I/O errors on a dead mount are
  safer than writes that land unnoticed on the system disk, and one rule for
  every pool keeps the line right when a second disk is added.
- A scrub continued from its saved progress, a job's or a pool resync's, or
  issued again after a freeze, has limits that are kept on purpose; "Scrub
  progress" and "Missing disks" in [Btrfs](../btrfs.md#scrub-progress) give
  each with its reason. A resync continues only within its episode: after a
  degraded mount LinuxIO made or saw, or a scrub started between two of its
  attempts, it starts over. It stays a scheduled run rather than a resumable
  job, which would need an owner and a timer-started job. The dev
  extent where a disk stopped is read and counted twice, and a power cut
  loses up to a minute. `btrfs scrub status` does not show LinuxIO's scrubs.
  A disk interrupted three times in a row before it moves is aborted. A scrub
  is refused when a disk cannot be read, or while a record whose last save
  failed still says "running". A job host that dies without a reboot is not
  resumed, as for every job ([Jobs](../jobs.md)). No test suspends to RAM:
  the test VM wakes at once from every suspend after its first, so one was
  checked by hand on kernel 7.0 (the scrub was interrupted, issued again and
  finished); a frozen cgroup and a frozen filesystem are tested.

- Reporting the two kernel bugs a replace hits when its target disk drops
  out ([Btrfs](../btrfs.md#known-limits)) to linux-btrfs. Decided
  2026-11-30: the owner does not send the reports. LinuxIO's cancel of such
  a replace and its restart message stay as they are.

## One thing named in many places, with no silent consequence

Convert one when touching its file:
touching its file:

- Sets: job settings, the monitoring settings form, indexer status fields,
  alert notification settings, journal filters, archive formats, compose file
  names, UnitInfo properties, GPU collector sources, transfer kinds, palette
  roles, editor languages, syslog priorities, Docker prune kinds, the accounts
  toast constant, view-mode surface ids.
- The same rule on both sides, in step today: notification kinds and levels,
  btrfs compression algorithms, filesystem label limits and minimum sizes, VM
  image presets, scheduled-run kinds, Docker auto-update defaults, the stream
  flags and opcodes of the binary protocol, the Claude relay limits, the
  run-record drop-in units and socket paths.
- Fallbacks that cannot run (theme primary and secondary, view and storage
  mode in `useConfig.ts`, the dock gradient range, the alternative field names
  in `NetworkInterfaceEditor.tsx`) and the monitoring summary's fallback to a
  mirror of the same stats: dead code, removed when the file is touched.

## From the backend audit of October 2026

- SHA-256 of the bridge binary on every login (audit 48): about 50 ms is not
  worth a cache keyed on inode metadata.
- Lazy marshal of the collector hand-off (audit 55): the eager marshal is what
  detaches the sample from later changes to `data`.
- Context as the first parameter across `filebrowser/services` (audit 96):
  about 57 call and test sites for no user value.
- `hostcmd.LookPath` everywhere (audit 97): the sbin fallback would make
  `smartctl` and `dmidecode` "found" on a non-root Debian bridge, turning
  "feature unavailable" into permission errors.
- Logging `component`/`subsystem` attributes (audit 102) and `sort.Slice` to
  `slices.Sort*` (audit 108): convert when touching a file.

## Sign-in where SELinux is enforcing

See [Process & Systemd Architecture](../process-systemd-architecture.md#selinux).

- Dropping `pam_selinux.so open` from the PAM file: every session then runs
  as `unconfined_service_t`, so a user an admin confined to `user_u` or
  `staff_u` gets an unconfined session.
- `SELinuxContext=` on `linuxio-auth@.service`: systemd creates the listening
  socket of `linuxio-auth.socket` in that context, and the policy refuses
  `init_t` an `unconfined_t` socket, so the auth socket fails as installed
  and takes the web server with it. It looked fine as a drop-in on a running
  system.

## Packages

See [Packages, installation and updates](../packaging.md).

- `skip_if_unavailable=False` in `linuxio.repo`, so that dnf fails on a
  LinuxIO repository it cannot read. Decided 2026-11-22: no. With it every
  dnf transaction on the host, an unattended upgrade among them, fails while
  the repository is unreachable, and Fedora sets the opposite for every
  repository that is not its own. Refresh Sources reports the repository
  instead ([LinuxIO's own update](../packaging.md#linuxios-own-update)).
- The libvirt hook under `/usr` with a link in `/etc` made at first install,
  like the banner's links: it would deliver every fix and honour a deleted
  link on both families, but a program started through a link runs under the
  SELinux label of the file it points to, not of `/etc/libvirt/hooks`, and
  that needs a Fedora VM running a bridged VM beside Docker to check.
- A bootstrap installer script, or a package that installs the repository's
  source file: the source file is one download into the package manager's
  folder, and running a downloaded script as root is what the packages
  replaced.
- Taking over a script install (v0.54 or earlier) in the package, or links
  left in `/usr/local/bin`: the package refuses one and the administrator
  removes it with its own uninstall script; a migration would have to take
  over files the script wrote under `/etc` and `/usr/local`.
- Choosing a free port at install, or rewriting the packaged socket unit for
  another port: a socket drop-in changes the port and survives every upgrade.
- A build image of LinuxIO's own with the build libraries in it, to pin
  those too: within one release the distribution keeps them compatible, and
  the image would be one more thing to build, store and move.

## Docker updates

See [Docker Updates](../docker-updates.md#rebuilding-a-built-service).

- Rebuilding Compose services built on the host in the scheduled pass,
  unattended: a build puts live an image that has never run, differs from
  night to night wherever its inputs are not pinned, and competes for memory
  and disk with the services that are running. A rebuild is a page action an
  administrator watches.

## Shared folders

- Applying a shared folder's access table to what is already inside it, as a
  job or as a choice when saving. Decided 2026-11-29: no. The dialog already
  says so when a change lowers access, a file's owner can give themselves the
  access back whatever the table says, and the contents can belong to a
  program that checks its own permissions
  ([Shared Folders](../shared-folders.md#change-stop-sharing)).

## Watched conditions

See [Watched conditions](../watched-conditions.md).

- Editable limits, or a level of its own per check, as TrueNAS has: the
  levels grid already decides where each level goes, a check with three
  levels has no single one to change, and every number field needs validating
  and explaining.
- Moving btrfs health into the runner: it works, runs on its own timer, and
  its alerts are described with the filesystem.
- Checks for a network link that went down and for an unhealthy container:
  both raise often on a healthy host. Either can be added as a check if it is
  wanted.
- Raising the alerts from the bridge or from `linuxio-monitoring`: the bridge
  exists only while someone is signed in, and the daemon would become a
  writer of the alert store.

## End-to-end tests (2026-12-07)

- Cockpit's test framework (its Python `testlib`, its `bots` images and its
  own browser driver) in place of the Playwright specs and the VM rig: the
  rig already gives a clean VM per run, a browser and SSH, and what Cockpit
  has beyond that was added to it (a journal check after every test, a count
  of the routes a run completed;
  [Development](../development/development.md#browser-specs)). A second
  framework would mean every spec written twice.
- A test VM for every distribution of the two families (Linux Mint, Pop!_OS,
  RHEL, CentOS Stream, Rocky Linux, AlmaLinux), decided on 2026-11-17 and
  dropped: Ubuntu, Debian and Fedora cover the two packages, both package
  managers, AppArmor and SELinux, and each more VM is a full run to keep
  passing.
