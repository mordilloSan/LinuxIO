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

- Since 7.1 a replace whose target disk drops out mid-copy leaves the
  kernel corrupting its own memory ([Btrfs](../btrfs.md#known-limits)): the
  finish onto the missing disk leaves one more disk on the pool's
  allocation list than it counts writable, and every recalculation of free
  space then writes 32 bytes past an array (`alloc_virtual_chunk`); after
  an unmount, a scan of the returned disk frees a device still on that
  list. Seen with `slub_debug` on Fedora's 7.3.4 in the test VM, during
  LinuxIO's degraded mount in `TestBtrfsAutoRebuildIntegration` ("dies
  again") and with `btrfs` and `mount` alone, there and on 7.4-rc4; two of
  five runs without it ended with the guest crashed. The automatic rebuild
  reaches it when its disk drops out again, and so does a replace from the
  pool details. LinuxIO now cancels such a replace within two seconds, and
  says to restart the server after the cancel too: on these kernels it
  leaves the kernel's count of the pool's writable disks one short, so the
  pool gets no new chunk and cannot be mounted read-write again until the
  kernel forgets it (`btrfs_remove_bdev` takes a replace target off a count
  it was never in). Open: neither bug is reported upstream. Both are
  reproduced on `scsi_debug` disks (the steps are `btrfs replace start`,
  the target removed from its bus mid-copy, then for the first `umount`,
  the disk back and scanned, `mount`, and for the second `btrfs replace
  cancel`, `umount`, `mount`), and no report or fix was found in the
  linux-btrfs patchwork; the two reports are written for the owner to send
  to linux-btrfs. Once sent, their links go under Btrfs's Known limits and
  this item is deleted. **checked**

## Visible bugs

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

- The NetworkManager bridge handoff
  ([VM Bridge Networking](../vm-bridge-networking.md#networkmanager)) has
  never completed on a real NetworkManager. In the test VM (Fedora 45,
  NetworkManager 1.58) its start fails at `CheckpointCreate`: "the
  DISCONNECT_NEW_DEVICES flag can only be used with an empty device list",
  and the handoff asks for flags `0x02|0x04` on the member alone. Creating
  a bridge on an unused card makes the same call
  (`addNetworkManagerProfiles`) and was not run. Open, for
  the owner: a checkpoint of every device, which a rollback would apply to
  the management card and Docker's links too, or the member alone without
  `0x04`, leaving the new bridge to go with its deleted profile; either
  needs a revert run on a real host. It also refuses a profile that
  cloud-init wrote, whose origin `GetSettings` returns in a `user` setting
  (Fedora's cloud image, `cloud-init enp1s0`). `docker-host-ip-wait.spec.ts`
  leaves the handoff out on Fedora until this is fixed. **checked**

## Tests that are missing

## Needs the owner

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
  ([Btrfs](../btrfs.md#missing-disks)) ran only on the test VM's virtio
  disks, on 7.0 and 7.3, whose serials the rig sets. A SATA or SAS disk
  pulled and reseated on a real machine (its WWN as udev reads it, `sd`
  naming while the pool holds the dead disk, a hot-plug that resets the link
  rather than removing the disk) is not run.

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
