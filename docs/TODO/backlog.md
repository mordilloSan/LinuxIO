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
devices (`make test-btrfs-integration`, and `make vm-test-btrfs-integration`
after a change that issues ioctls).

- A replace from the pool details whose target disk drops out mid-copy
  fails its check ([Btrfs](../btrfs.md#devices-and-profiles), Replace
  device) but, unlike the automatic rebuild, leaves no record, so nothing
  handles that disk when it comes back carrying the replace target's
  superblock (devid 0). Since 7.1 the kernel has finished the replace onto
  the missing disk, and while that disk is connected every later mount of
  the pool fails with `EUCLEAN` ("replace without active item, run 'device
  scan --forget' on the target device", `btrfs_init_dev_replace`), LinuxIO's
  boot check and **Mount degraded** included; 7.0 instead takes the replace
  up at the next mount past every extent, leaving the disk's stale copies in
  the member. Both are shown by `TestBtrfsRebuildProofIntegration`
  (`targetFailsMidReplace`) in the test VM, on 7.0 and on Fedora's 7.3.4.
  Worse, since 7.1, when the disk being replaced is still present the finish
  also takes it out of the pool and erases its superblocks
  (`btrfs_dev_replace_finishing` scratches a writeable source), so a
  two-disk raid1 is left with one copy; read in 7.3.4's source, not run.
  LinuxIO cancels a replace as soon as its target disk goes, which keeps
  the kernel from that finish. Still open, decided 2026-11-25: a replace
  from the pool details keeps a record as the rebuild does, which
  LinuxIO's next mount acts on, since after the cancel too the disk comes
  back with the target's superblock and the mount is refused. **checked**

- Since 7.1 a replace whose target disk drops out mid-copy leaves the
  kernel corrupting its own memory ([Btrfs](../btrfs.md#known-limits)): the
  finish onto the missing disk leaves one more disk on the pool's
  allocation list than it counts writable, and every recalculation of free
  space then writes 32 bytes past an array (`alloc_virtual_chunk`); after
  an unmount, a scan of the returned disk frees a device still on that
  list. Seen with `slub_debug` on Fedora's 7.3.4 in the test VM, during
  LinuxIO's degraded mount in `TestBtrfsAutoRebuildIntegration` ("dies
  again") and with `btrfs` and `mount` alone; two of five runs without it
  ended with the guest crashed. The automatic rebuild reaches it when its
  disk drops out again, and so does a replace from the pool details.
  LinuxIO now cancels such a replace within two seconds, and says to
  restart the server, which the cancel needs too on these kernels: it
  leaves the kernel's count of the pool's writable disks one short, so the
  pool gets no new chunk and cannot be mounted read-write again
  (`btrfs_remove_bdev` takes a replace target off a count it was never
  in). Open: neither bug is
  reported upstream (the steps are `btrfs replace start`, the target
  removed from its bus mid-copy, `umount`, the disk back and scanned,
  `mount`), and a replace the kernel continued at a mount is watched
  without the cancel. **checked**

## Visible bugs

- A plain SMB or NFS share makes the folders missing on its path by path, as
  root (`mkdirShareDir`, `backend/bridge/handlers/shares/nfs.go`): a local
  user who may write a folder on that path can swap the next one for a link
  between the check and the `MkdirAll`, and root makes and opens up folders
  where the link points. Refused inside a shared folder; elsewhere it should
  go through handles, as the file browser's operations do
  ([Privilege pattern](../privilege_pattern.md)). **checked**

- A `swapoff` can wake the OOM killer inside a memory-limited cgroup (a
  container, or a unit with a memory limit, whose pages are in swap) although
  the host has free memory and the room check passes: the kernel charges each
  page it reads back to the cgroup that owns it, and the room check reads only
  the host's `MemAvailable`. Seen in the test VM (Ubuntu 26.04, kernel 7.0): a
  unit with `MemoryMax=256M` and about 800 MB in swap was killed by the memory
  cgroup's OOM killer the moment `swapoff` started, and `swapoff` itself
  failed with `Cannot allocate memory` and left the file swapping. It applies
  to the drain, Resize, Remove and the switch to compressed memory alike, and
  older releases had it in the drain and the switch too. Decided 2026-11-29:
  a check per cgroup that names the containers and units at risk, shown as a
  warning in the confirm. **checked**

## Tests that are missing

## Needs the owner

## Needs a real machine or a measurement

- A shared folder or a plain SMB share on Fedora with SELinux enforcing:
  LinuxIO neither labels the folder `samba_share_t` nor sets
  `samba_export_all_rw`, so by the policy `smbd` is refused a folder on a
  pool ([Shared Folders](../shared-folders.md)). Read from the policy, not
  run: `shared-folders.spec.ts` skips Fedora. Run it there; decided
  2026-11-29: the boolean (`samba_export_all_rw`), once the run shows the
  denials.
- The Gemini CLI and Codex profiles (`GEMINI_CLI_HOME`, `CODEX_HOME`,
  [Assistant](../AI-assistant.md#profile)) were read from the pinned packages
  and not run: a sign-in at each vendor from the Assistant should land in
  `~/.local/share/linuxio/profiles/<id>` and leave `~/.gemini` and `~/.codex`
  as they were. Neither has run in its profile folder either: whether its file
  tools reach the home through `--include-directories` (Gemini CLI) and
  `additionalDirectories` (Codex), and whether Codex reads no project settings
  from a folder added that way.

- The automatic btrfs rebuild onto a disk that comes back
  ([Btrfs](../btrfs.md#missing-disks)) ran only on the test VM's virtio
  disks, on 7.0 and 7.3, whose serials the rig sets. A SATA or SAS disk
  pulled and reseated on a real machine (its WWN as udev reads it, `sd`
  naming while the pool holds the dead disk, a hot-plug that resets the link
  rather than removing the disk) is not run.

- Docker's wait for published host IPs
  ([Bridge Configuration Storage](../config-storage.md#wait-for-published-host-ips))
  has its boot test in the test VM, where a unit adds the late address and a
  plain bridge holds the other. Not run on a real machine: a Netplan host
  whose card appears late (turn the setting on, reboot, and confirm the
  container that publishes on the address starts), and a host whose address
  a bridge handoff by LinuxIO moved to a bridge (`systemd-analyze blame`
  must not show `docker.service` waiting 30 s).

- The monitoring daemon's NVIDIA paths, inherited from Beszel: the library is
  called under the GPU manager's lock (whether a slow call holds readers up),
  NVML memory is read only above 0% utilisation (kept so an idle laptop GPU
  can stay in D3cold, so an idle GPU shows the memory of its last busy read),
  an entry is never removed, and the size of the process list entry is
  unchecked against the driver's header
  (`backend/monitoring/internal/collector/gpu/nvml.go`). **needs a host**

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
