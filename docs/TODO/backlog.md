# Backlog

Every open item about the backend, the API, jobs, scheduled scripts, the
packages and consistency is here, once. What is built is described in
[the docs](../README.md), not here.

An item belongs here only if someone would hit it in normal use or it is a
safety matter: data loss, privilege, another local user. LinuxIO is server
administration software that other people install, so a second local user and
a session without sudo count.

What does not get an item, so that the list stays short enough to work
through:

- A finding that a few lines fix. It is fixed in the change that found it.
- A limit that is by design, or an edge case nobody is expected to hit. It is
  one line under "Known limits" in the doc that covers the feature, and is not
  repeated here.
- A change that was proposed and turned down. If it is likely to be proposed
  again it is one line in [Rejected](./rejected.md) with its reason.
- An observation with no consequence. It is written nowhere.

How to use it: take an item, fix it with a test, run the Make target
`AGENTS.md` asks for, and delete the item. Add a new item in the section it
belongs to, in the same shape.

Each item says how sure we are:

- **checked**: the code was read and the problem follows from it.
- **reported**: a scan or a review said so and nobody has re-read the code.
- **not verified**: seen once in a review or a test run and not explained.
- **needs a host**: only a real machine can confirm it.

The sections are in the order to work them. A number in brackets, such as
(audit 132), is the item's number in the old backend audit, for looking it up
in git.

## Storage safety

Each item here is data-safety work: it starts from what the kernel and
btrfs-progs do, gets an independent review, and adds a root test on loop
devices (`make test-btrfs-integration`, and `make test-vm-btrfs`
after a change that issues ioctls).

## Visible bugs

- **checked**: a filesystem reached through two mounts is indexed twice.
  On a host whose root is a btrfs subvolume (`@`, Fedora's `root`), the top
  level LinuxIO mounts at `/run/linuxio/btrfs/<uuid>` for snapshots shows
  the root subvolume again, so every file counts and is found twice; a bind
  mount of a folder does the same. Only files with several links are told
  apart by device and inode (`handleFile` in
  `backend/indexer/internal/indexing/scan.go`). Leaving out
  `/run/linuxio/btrfs` takes sizes and search from everything browsed
  there, which is the owner's call
  ([Indexer](../indexer.md#fixed-policy-and-configuration)).

- **checked**: a reload, or a first open, of the Updates page while
  PackageKit runs a transaction leaves the whole page behind its loader,
  with nothing on it usable (the tray, the sidebar), until PackageKit
  answers. The route's loader waits for `updates.get_updates_basic`
  (`routes/_authenticated/updates/index.tsx`; the dashboard's loader asks
  for the same), and the 15 s limit of `getUpdatesBasic`
  (`backend/bridge/handlers/packages/updates.go`) covers only the collection
  of the answer: `CreateTransaction` and `GetUpdates` wait on D-Bus for as
  long as PackageKit is in dpkg. Seen in `jobs-phase2.spec.ts` on Ubuntu and
  Debian: the route completed after 21.9 s, at the transaction's end, in
  the runs where the tray could not be opened, and failed at 15 s in the
  others. A long update holds the page for as long as it runs.
- **checked**: a page that loses one of its scripts while it loads stays on
  its loader for good, with no error and no second try, until the person
  reloads it. The browser drops the requests in flight when the network of
  its own machine changes (`ERR_NETWORK_CHANGED`: a VPN that comes up, a
  Wi-Fi change, a container or VM starting there), and the same follows an
  update of LinuxIO in a tab opened before it, whose script names are gone.
  Nothing listens for `vite:preloadError` or for the failure of the entry
  script (`frontend/index.html`, `frontend/src/index.tsx`). Seen on the
  sign-in page in a VM run on 2026-12-08: 22 of 87 scripts lost, the loader
  shown for the three minutes the test waited.

- **checked**: an md array that nothing is mounted from or built on is
  not on the Disks page. The graph draws its middle column from the mounted
  volumes (`buildStorageGraph` in `storageGraph.ts` adds an array's node
  only for a volume whose source it is), and the array's members are not
  listed on their drive's card either, since they have a holder. A new
  array with no filesystem yet, or one whose filesystem is not mounted, can
  therefore not be selected, so its state, **Check**, **Add disk** and its
  members' actions are reached only through `/storage/disks?raid=<name>`
  (`storage-disks.spec.ts` mounts a filesystem on its array for this
  reason). To do: draw every array `storage.md_list` returns.

- **not verified**: in the second after a sign-in the pages a capability
  gates can go blank for a moment, and a dialog opened by then closes. Two
  capability scans run at a sign-in (`checking system capabilities` twice in
  the bridge's log), and around the answer of the second the Storage page
  lost its Pools and Snapshots tabs and its content for about half a second
  (`storage-disks.spec.ts` on Fedora, where a scan takes about a second,
  2026-12-09, twice; the screen recording of the run shows it). Not
  explained: which of the two scans the page waits for, and what empties the
  cached answer in between (`AuthProvider.tsx`, `useCapabilities.ts`). The
  spec signs in some seconds before it opens its first dialog.

- **checked**: **Restart** of a stack restarts nothing that did not
  change. It is `docker compose up` with `--remove-orphans` (`composeUp` in
  `background_operations.go`, action `restart`, and `ComposeRestart`), so
  that a changed compose file is applied: a service whose definition changed
  is created again, and every other one is left running as it was. Someone
  who presses Restart to bounce a service sees nothing happen
  (`docker-actions.spec.ts`, 2026-12-10: the container's `StartedAt` did not
  move). To decide: restart the containers as well (`compose restart` after
  the `up`), or call the action what it does.

- **checked**: **Create Stack** cannot be finished on a machine that has no
  `~/docker` yet. The dialog offers a folder under it, and
  `docker.validate_stack_directory` answers "Parent directory does not
  exist" (`compose.go`), so **Next** goes nowhere and nothing offers to make
  the folder (a clean test VM, 2026-12-10; `jobs-phase2.spec.ts` and
  `docker-actions.spec.ts` make it first). To do: create the Docker folder
  LinuxIO itself proposes, or offer to.

- **checked**: **Start All** on the Docker dashboard starts a container an
  update left parked. An update or an edit keeps the original stopped as
  `linuxio-update-backup-<id>` until its replacement has run ten seconds
  ([Docker Updates](../docker-updates.md#standalone-containers)), and
  `StartAllStopped` (`container.go`) starts every exited container, that one
  included, beside its replacement: the same ports and volumes twice. One is
  left behind only when the step is cut short (a crash, or the replacement
  removed by hand meanwhile, which is how a draft of `docker-actions.spec.ts`
  made one, 2026-12-10). To do: leave out the containers the update journal
  or the backup name marks, in the route and in the page's count.

- **not verified**: after an update a container's image is written with its
  registry: `busybox:1.36` became `docker.io/library/busybox:1.36` in
  `Config.Image` (`docker-actions.spec.ts`, 2026-12-10). Nothing broke; the
  Containers page then shows the longer name. Not read: where the reference
  is normalised, and whether a later check or a Compose file compares the
  two forms.

- **not verified**: a scheduled run can end completed with no saved output,
  though the journal had its lines: under Past runs the run then shows
  none. Seen in three full VM runs with eight VMs at work (Debian
  `jobs-phase4.spec.ts`, Ubuntu and Fedora `jobs-journal.spec.ts`,
  2026-12-11 and 12), in a first run and in one whose live view had just
  shown the line; not repeated on a single VM, quiet or with its cores and
  disk kept busy, where `journalctl --sync` took 0.3 s at most under a log
  flood and the read 6 ms. Seen twice more on 2026-12-13 (Ubuntu
  `jobs-phase4b.spec.ts`, Debian `jobs-phase4.spec.ts`). The end hook's
  `journalOutput` (`backend/common/scheduledrun/output.go`) did not read at
  all when the sync failed or took the whole limit, which a disk busy with
  eight VMs may explain; it now reads whatever the sync did. Whether that
  was the cause is not known: a read that finds no lines still saves no
  file and says nothing ([Jobs](../jobs.md#scheduled-runs)). Every check of
  a saved output now prints what the hook said when it is empty
  (`scheduledOutput`), so the next full run confirms it or names the step.
- **checked**: on a host NetworkManager configures, a connection disabled
  from the Network page cannot be enabled there again. The switch calls
  `nmcli device disconnect`, which leaves the card's link up, and the page's
  state of a card is read from the link alone (`interfaceState` in
  `backend/bridge/handlers/network/network.go`: up and running is 100,
  "Connected"), never from NetworkManager. So the card shows as connected
  with no address, its switch stays on "Enabled", and a second press
  disables again; `nmcli connection up` at the console is the way back. Seen
  on Fedora 45 in `network-interfaces.spec.ts` (2026-12-15): after the
  press, `nmcli` gives the device as `30 (disconnected)`, `ip` gives
  `UP,LOWER_UP`, and the switch still reads "Connection: Enabled" 15 s
  later; the test that enables from the page skips itself there. Netplan
  hosts are not affected, since there the switch takes the link down. The
  fix asks NetworkManager for the device's state where it manages the card,
  on a route every network page polls each second.
- **checked**: *Restart agent* on the Monitoring settings can say "Failed to
  restart linuxio-monitoring" although the daemon was restarted, and then
  keeps its "Restart required" notice. `RestartAgent`
  (`backend/bridge/handlers/monitoring/restart.go`) restarts the unit and
  asks the daemon for its status until it answers; the wait goes on only
  after a refused or reset connection or a missing socket
  (`isTransientCommandDialError`), and a connection that closes with no
  answer ends it. Seen once, in a full run on Ubuntu with six VMs busy
  (`settings.spec.ts`, 2026-12-18): the job logged `task failed: monitoring
  command request: Post "http://unix/api/v1/command": EOF` and the page
  showed no success for 90 s; alone on a VM the same test passed on all
  three distributions. The spec now takes either report and reads the
  restart on the VM. The fix lets the wait go on after such an end
  (`restart.go` or `client.go`, and its test).
- **checked**: an interval saved in Settings > Indexer leaves the index
  timer with nothing to wait for. The drop-in `indexer.set_timer_interval`
  writes (`backend/bridge/handlers/indexer/timer.go`) resets
  `OnUnitActiveSec` with an empty assignment before it sets the interval, and
  in a timer unit an empty assignment to any of the `On...Sec=` settings
  clears the whole list (systemd.timer(5)), the unit's `OnActiveSec=15min`
  with it. `OnUnitActiveSec` alone counts from the last start of the scan, so
  after the save, and after every boot, the timer is active with no next run,
  and no index runs until someone starts one by hand; it then repeats at the
  interval until the next boot. Seen on Ubuntu 26.04 (systemd 259) while
  writing `indexer.spec.ts` (2026-12-18): after a save of `6h`,
  `systemctl show -P TimersMonotonic` gives `{ OnUnitActiveUSec=6h ;
  next_elapse=0 }` and nothing else, and after a reboot with that drop-in
  `systemctl list-timers` shows no NEXT for the timer until
  `linuxio-indexer-index.service` is started by hand. A host that never saved
  an interval has no drop-in and is not affected. The fix writes the first
  run's line again after the reset (`timer.go`, its test, the sentence in
  [Indexer](../indexer.md#fixed-policy-and-configuration) and one assertion
  of the spec); a drop-in already saved stays as it is until the interval is
  saved again, unless the package's post-install step rewrites it.
- **checked**: leaving the Docker Logs tab, or turning its Live switch off,
  writes an Error line to the journal more often than not: `route failed:
  write frame: i/o deadline reached` for `docker.logs.follow_all`. Nothing
  shows on the page. When the page closes the stream the bridge sets the
  stream's write deadline to now, to wake a writer held by backpressure
  (`cancelForClientEnd` in `backend/bridge/internal/bridgeipc/query_context.go`),
  and `streamDockerLogsFollowAllChannel`
  (`backend/bridge/handlers/docker/logs_follow_all.go`) then returns the
  error of the close frame it writes back, which go-yamux refuses once a
  deadline has passed. The other followers end through
  `streamrelay.WriteErrorUnlessCanceled`, which drops that error. Seen on
  Ubuntu 26.04 while writing the Logs test of `docker-objects.spec.ts`
  (2026-12-18): four of five closes ended as failed, at priority 3, and one
  as completed. The fix drops the close frame's error as the helper does
  (`logs_follow_all.go` and its test); the spec's assertion then takes
  `route completed` alone, and the route counts in every run
  ([the plan](./e2e-testing.md#mutations-no-spec-completes)).
- **checked**: a VM's console opens right of centre, and in a window under
  1800 px wide its right side is off the screen, the Close button with it.
  `ConsoleDialog` (`routes/_authenticated/vm/-components/ConsoleDialog.tsx`)
  asks for no size class (`maxWidth={false}`) and gives the paper a width of
  up to 1200 px, but the dialog box around it keeps the 600 px `max-width`
  of the base `.app-dialog` rule (`components/ui/app-dialog.css`), stays
  centred, and the paper overflows it to the right. Seen in
  `virtual-machines.spec.ts` (2026-12-18, a 1280 px window): the dialog
  starts at 340 px, and a click on *Close console* waited four minutes for a
  button "outside of the viewport". Escape closes the dialog until the
  guest's screen is clicked and takes the keyboard; after that only a click
  on the backdrop does. The fix gives the box the paper's width
  (`ConsoleDialog.tsx`, through the dialog's `style`, as the developer
  tools' dialog does); the spec then presses *Close console* in place of
  Escape.
- **checked**: on a stock Ubuntu 26.04 or Debian 13 the dashboard never says
  *Unclean shutdown*. `FetchPreviousUncleanBoot`
  (`backend/bridge/internal/loginhistory/loginhistory.go`) reads the boots
  from `wtmpdb` or, without it, from `/var/log/wtmp`. The systemd of both has
  no `systemd-update-utmp.service`, so `wtmp` gets no boot record, and
  neither installs `wtmpdb`; the route then answers that all is well. Seen
  in the test VMs: no notice 30 s after a power cut on Ubuntu, and the
  notice after the same cut once `wtmpdb` was installed (`alerts.spec.ts`,
  2026-12-17, which installs it for that test). To decide: read the end of
  the boot before from the journal, which every supported host has
  (`loginhistory.go`, its test, a doc), or have the DEB recommend `wtmpdb`
  (the package's control data and a doc; it counts from the install on, and
  LinuxIO then reads logins from it too).

## Tests that are missing

## Needs the owner

- **checked**: on Debian 13 the Windows discovery capability cannot be
  installed. Its Install names `wsdd-server`, and Debian 13 has neither that
  package nor `wsdd` (`apt-cache madison` on the Debian test VM, 2026-12-07);
  it has `wsdd2`, another program with a unit of its own, `wsdd2.service`,
  which also answers LLMNR. The page then keeps "Show this server to Windows
  in Network" off, and a save that asks for it is refused with 409
  ([Shared Folders](../shared-folders.md#the-smb-service)). To decide: drive
  `wsdd2` on Debian (a third unit name, a package per distribution in the
  capability's Install, and a check from a Windows client), or say on the
  page that Debian has no package for it.

- **checked**: on Fedora every password LinuxIO sets logs an SELinux
  denial, `avc: denied { nnp_transition }` from `unconfined_service_t` to
  `passwd_t` (`accounts.spec.ts`, 2026-12-07). The job host runs with
  `NoNewPrivileges=yes`, under which SELinux refuses the program's own
  domain; it then runs in the job host's domain and the password is set. To
  decide: leave the line in the audit log, or give the transition in
  `packaging/selinux/linuxio.cil`, which adds a permission to a domain that
  is not LinuxIO's.

- **checked**: six Docker routes that need root are called by nothing on
  the page: `docker.stop_all_running` (the dashboard's Stop All stops the
  containers one by one with `docker.stop_container`),
  `docker.compose_up`, `compose_stop`, `compose_restart` and `compose_down`
  (a stack's buttons run `docker.compose` with an action) and
  `docker.clear_icon_cache` (no control clears the cache). They work, and
  `docker-actions.spec.ts` calls them as routes (2026-12-10). To decide:
  remove them and their contract entries, or give the icon cache a button
  and keep the rest for a reason written down.

## Needs a real machine or a measurement

- The Gemini CLI and Codex profiles (`GEMINI_CLI_HOME`, `CODEX_HOME`,
  [Assistant](../AI-assistant.md#profile)) were read from the pinned packages
  and not run: a sign-in at each vendor from the Assistant should land in
  `~/.local/share/linuxio/profiles/<id>` and leave `~/.gemini` and `~/.codex`
  as they were. Neither has run in its profile folder either: whether its file
  tools reach the home through `--include-directories` (Gemini CLI) and
  `additionalDirectories` (Codex), and whether Codex reads no project settings
  from a folder added that way.

- The automatic btrfs rebuild onto a disk that comes back
  ([Btrfs](../btrfs.md#missing-disks)) ran only in the test VM, on 7.0 and
  7.3: on virtio disks whose serials the rig sets, and on SCSI disks named
  `sd` with a WWN the rig sets, deleted from their SCSI host and scanned back.
  A real disk pulled and reseated on a real machine is not run: a SATA disk,
  whose identity udev reads through `ata_id` (`ID_SERIAL` from its model and
  serial number, the WWN from its IDENTIFY data) rather than `scsi_id`; a SAS
  disk's WWN as its firmware reports it; and a hot-plug that resets the link,
  where the disk may go and come several times or come back before the
  kernel has removed it, rather than one clean remove and scan.

- The monitoring daemon's NVIDIA library collector, inherited from Beszel
  (`backend/monitoring/internal/collector/gpu/nvml.go`,
  [Monitoring](../monitoring.md#known-limits)), has not run on a host with
  an NVIDIA GPU: whether the library answers `NVML_ERROR_GPU_IS_LOST` for a
  GPU that went off the bus, on which its entry is removed, and whether one
  plugged back is read again without a restart of the daemon; and the size
  of the process list entry, unchecked against the driver's header.
  **needs a host**

## Later, no plan yet

Do one of these only when something shows it is needed.

- Adopt a folder that already exists as a shared folder (a pool subvolume,
  shared or not), so it gets an access table
  ([Shared Folders](../shared-folders.md)). Applied to the top folder only by
  default, with a warning before saving when the folder is mounted into a
  container or holds files owned by system accounts: access applied to
  existing contents breaks a program that checks its own permissions
  (PostgreSQL refuses a data folder that is not `0700` or `0750`).
- Guest access to a shared folder: a **Guest** row in the access table, off
  by default, which needs Samba's global `map to guest`. Windows 11 refuses
  guest sign-in by default, so it often fails from Windows anyway.
