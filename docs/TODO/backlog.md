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

## Tests that are missing

## Needs the owner

- Data space of a btrfs pool raises no alert: `btrfs/space` warns about
  metadata with nothing left to grow into, and the `filesystem` watched
  condition leaves btrfs out ([Watched conditions](../watched-conditions.md)).
  A pool that fills with files says nothing until writes fail. To decide: at
  which figure (`statfs` on btrfs is an estimate that moves with the
  profile), and under which key, since a subvolume mount has no device number
  that survives a reboot (the pool's UUID would).
- An alert that is resolved and raised again is delivered again, at once and
  without limit, since a resolve deletes the record. A user without sudo who
  can bring a watched condition and take it away (a full disk mounted and
  unmounted through udisks) can have an email sent every few minutes. To
  decide: a limit in the alert store on how often one key is delivered, which
  would hold for every source.
- A session whose bridge is killed (`kill -9` by its own user, the OOM
  killer) leaves `linuxio-auth@<n>.service` failed until `systemctl
  reset-failed`, one unit per time. The *Service failed* watched condition
  reports them as one alert, which then stays. `CollectMode=inactive-or-failed`
  on `linuxio-auth@.service` would drop them and with them the trace of a
  bridge that crashed; it is a change to the sign-in unit, to verify in the VM
  as installed and after a reboot.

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
