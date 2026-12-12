# Storage disks

## The Storage tabs

Storage is organised by what an administrator manages: **Overview**
(`/storage`), **Pools** ([Btrfs, Pool page](./btrfs.md#pool-page)),
**Shared folders** (`/storage/shares`), **Snapshots**
([Btrfs](./btrfs.md)) and **Advanced ▾**, a menu of **Disks**, **LVM**,
**Mounts** and **rsync**. Pools and Snapshots are listed only for a session
with administrator rights and the btrfs tools while a pool is mounted.

The **Overview** leads with one line: "Checking…" until the lists are read,
then how many problems need a look, "Could not read …" for a list that failed,
or "All pools and arrays are healthy" ("All arrays are healthy" for a session
that cannot read pools). *Worth a look* lists each thing with a link to where
it is fixed. Problems come first and count against the line: a pool whose
health is not Healthy (the health banner's own verdict), a pool found on disk
but not mounted, and an md array running without a disk. Advice follows and
does not: a pool that keeps one copy ("has one disk: a disk failure loses
it") and a pool no enabled replication job copies. Then the pools as cards,
with **Create pool**, and the shared folders with the protocols that share
each, a path counted once whatever its trailing slash. Pools, pools not
mounted and md arrays are read every ten seconds while the page is open.
Without the btrfs tools or administrator rights it says that pools need them.
It does not read SMART; a failing disk, an md array without a disk and a
full filesystem are the [watched conditions](./watched-conditions.md)' to
raise, and pool health reaches the bell from its own timer
(`linuxio-btrfs-health.timer`).

Old links still land: `/storage?drive=`, `?fs=` and `?raid=` redirect to the
Disks page with their selection, and `?pool=` to the pool's page.

## Disks

Storage → Advanced → Disks (`/storage/disks`) lists the physical drives with their SMART
details and, under **Storage space**, how they are used, as one graph in
three columns: every drive once on the left; what the drives build in the
middle (btrfs pools, md arrays, LVM and dm-crypt devices, the EFI boot set,
network servers); and every mounted volume on the right. An edge runs from a
drive to each thing one of its partitions feeds, labelled with the partition
suffix ("p2", or "1" on `sda1`); a whole disk used as a member has no label.
A mapped device on another mapped device (LVM on LUKS) is drawn once, as the
mounted device, with the layers in its caption. A drive with nothing on it
says **Nothing on it**; partitions nothing mounts or builds on are listed on
the drive's card. A btrfs pool's card gives what it stores and about how
much is free, each byte counted once (see [Btrfs, Space](./btrfs.md#space)),
and opens the pool's page on the Pools tab ([Btrfs, Pool page](./btrfs.md#pool-page)).

Edges into the same node share a lane in the gap before it, so a four-drive
array reads as one trunk with four branches. Node positions come from fixed
card heights, never from measuring the page; only the container width is
observed. Below 780px the columns stack as a list and the edges go.

### EFI boot

Two or more partitions with the EFI System Partition type GUID are drawn as
one **EFI boot** node fed by their drives, with the mounted copy's edge live
and the spare copies' edges plain. Its chips say how many of the firmware's
Boot#### entries point at one of the copies ("4 boot entries") and whether
every copy has one ("All bootable", "1 without entry", or "No firmware
entries" on a BIOS host or in a container); the caption names the mounted
copy. The node claims nothing about the copies' contents: checking that
would mean mounting them. A single ESP draws as a plain partition → volume.

## SMART self-tests

A drive's details offer a short and an extended SMART self-test
(`storage.run_smart_test`,
`backend/bridge/handlers/storage/smart_test_operation.go`). It is a job in
the root host ([Jobs](./jobs.md)) that runs `smartctl -t short|long` on the
whole disk (`sd*`, `hd*` or `nvme*n*`) and follows the drive with
`smartctl --json -a`, every 15 s for a short test and every minute for an
extended one. The test runs inside the drive; the job starts it and watches
it.

- Before it starts the test the job reads the drive and saves in its record
  who the drive is (model, serial number and WWN) and the drive's self-test
  log, which the drive keeps across power cycles; once `smartctl -t` started
  the test it saves that too.
- Cancel aborts the test in the drive (`smartctl -X`) only once `smartctl -t`
  started it, and only when `/dev/<name>` still reports the same model, serial
  number and WWN (a drive with neither serial number nor WWN is not aborted)
  and runs a test, of the job's kind where the drive says the kind. So a test
  smartd or an admin started, beside which `-t` was refused, or that started
  after the job's ended, runs on. A stop of the job host does not abort it.
- The job is picked up at the root host's next start after its host crashed
  or was stopped by hand, and at the next boot. It reads `/dev/<name>` again
  and takes it only when it reports the same model, serial number and WWN,
  and only when the job had recorded starting the test. It then follows a
  test the drive still runs (of the job's kind when the drive says which: an
  NVMe drive always does, an ATA drive when it logs the test it runs), or,
  when the drive's log gained exactly one ended test since, of the job's
  kind, ends with that test's result: completed, or failed with the drive's
  words for a failure or an abort. It never starts a test. When the drive cannot
  tell (no new test, more than one, one of another kind, a log that does not
  continue the saved one, a test a reset interrupted, as a reboot does on most
  drives) or is another drive, the job stays interrupted, with the reason in
  its error.
- An ATA drive whose test the host aborted or a reset interrupted reads
  aborted, which fails the job; smartctl reports neither as passed.

### Known limits

- After a reboot a drive is looked for on the same `/dev` name only; when the
  name is another drive's now, the job stays interrupted.
- A drive that reports neither a serial number nor a WWN is never picked up,
  and Cancel leaves its test running.
- A drive that does not say which kind of test it runs (an ATA drive that
  does not log its running test) has any test it runs, while its log shows no
  new result, followed as the job's.
- A job a reboot interrupted is read at boot and ends completed, failed or
  interrupted, the last with "interrupted by a reset" on most ATA drives,
  which a reboot resets.
- A test starts only when `smartctl --json -a` can read the drive first: the
  job fails before `-t` otherwise.

## Partitions

A plain disk's volumes name their partition. Partitions that nothing mounts
or builds on sit under their disk as **Not mounted**, with their filesystem
or **No filesystem** and their size. A partition is in use when it is
mounted (swap included), when it is the parent of another device (a RAID
array, an LVM physical volume, a dm-crypt mapping), or when it is a member of
a btrfs pool, mounted or not; only one member of a multi-device btrfs pool
reports the mount point, so membership comes from the pool listing. Without
pool access (unprivileged, or no btrfs tools) the other members of a mounted
multi-device pool show as not mounted. Partitions on a disk missing from the
drive list are not shown.

## Partition management

An expanded drive's **Partitions** tab shows the table type, or **No
partition table**, and lists the disk from start to end: partitions with
their size, filesystem and label and what uses them, and the free regions
between them. Its actions are for administrators.

| Row | Action | Enabled when |
|---|---|---|
| Free region (GPT disk) | **Create partition**: size, the whole region by default; optionally a filesystem and label, and with them **Mount after formatting** (mount point, **Mount at boot**) | the disk is not a btrfs pool's [hot spare](./btrfs.md#hot-spare) |
| Partition | **Format**: filesystem and label; **Overwrite existing data** when it already has one; the dialog names a member of an md array, LVM volume group or other set it erases | the partition is unused |
| Partition with a filesystem, not mounted | **Mount**: mount point, **Mount at boot** | not busy, and not a btrfs pool member (pools mount from the pool view) |
| Partition (GPT disk) | **Delete**: the confirmation names the partition, its size and its filesystem, and the md array, LVM volume group or other set it is a member of | the partition is unused |
| Disk | **Initialize disk**: an empty GPT replaces any table; the confirmation lists every partition that will be lost and names each member of an md array or LVM volume group it erases | the disk and all its partitions are unused and the disk is writable |

A disabled action's tooltip gives the reason, such as "Mounted at /srv",
"Used by /dev/md127", "In /etc/fstab", "Member of btrfs pool tank" or "Hot
spare of tank". A
partition whose signature makes it a member of a stopped md array or an
inactive volume group shows it under **Used by**, such as "Member of md array
host:data", without blocking anything; Format, Delete and Initialize name it
in their confirmation (see [Safety](#safety)). The
filesystems are ext4, xfs and btrfs on one device; multi-disk pools come from
the pool flow. A type whose `mkfs` is missing is listed as unavailable with a
link to install it (see [Filesystem tools](./capabilities.md#filesystem-tools)).
Labels are limited to 16 bytes for ext4, 12 for xfs and 255 for btrfs.
xfs needs a partition of at least 300 MiB and btrfs at least 109 MiB, the
smallest `mkfs.xfs` and `mkfs.btrfs` accept; the dialogs disable a type the
size is too small for, and the bridge refuses it before writing anything.
MBR partitions can be
formatted and mounted, but neither deleted nor added; **Initialize disk**
replaces the MBR with a GPT.

**Unmount** of a local filesystem offers **Also remove from /etc/fstab**, so a
partition mounted at boot can be released and deleted. Create and Format run
as tasks with steps (Partitioning, Trimming, Formatting, Mounting), because
discarding the whole partition can take minutes on a large SSD. The bridge
runs that trim itself, as 1 GiB `BLKDISCARD` calls on an exclusive open, so
the Trimming step shows its percent done, then runs `mkfs` with its
no-discard flag (`-E nodiscard`, `-K`). Pool creation trims its members the
same way. A device without discard support skips the step. Delete, Mount and
Initialize are calls.

### Safety

The bridge re-checks every action against a fresh inventory; the page's
disabled states are only hints. A device is in use when:

1. it, or for a disk one of its partitions, is mounted or an active swap;
2. it has holders (LVM, md, dm-crypt, multipath);
3. it is a member of a btrfs filesystem, mounted or not, or, while a disk
   of a mounted pool is dropped out, at that disk's old path or named by its
   own superblock as that pool's: it may be the disk, which the pool takes
   back when mounted again, or the automatic rebuild erases and replaces the
   member onto, its one taker ([Missing disks](./btrfs.md#missing-disks)). A
   leg of an md array, a multipath path or an LVM image that shows a pool's
   superblock is no member, and is refused by rule 2 while held and
   otherwise as the md, LVM or multipath member it is, which Format, Delete
   and Initialize erase only once the request confirms it (below), naming
   its array, not the pool;
4. `/etc/fstab` names it by path, `/dev/disk/by-*` link, `UUID=`,
   `PARTUUID=`, `LABEL=` or `PARTLABEL=`;
5. it is a btrfs pool's [hot spare](./btrfs.md#hot-spare), or a partition
   of one, while that pool is mounted or on a connected disk (`hotSpareOf`).

Format, Delete and Initialize refuse on all five, with the reason as a 409.
Mount refuses on all but the fourth, and on the fourth only with **Mount at
boot**, so a partition already in fstab can still be mounted for now. Create
needs a GPT disk that is not itself in use; its other partitions may be.
Create, Format, Delete and Initialize refuse a read-only disk. Format
overwrites any other signature only with **Overwrite existing data**.

These five are the check every operation that writes a device shares
(`deviceInUse` in `device_free.go`); only a btrfs Replace device in the
spare's own pool lifts the fifth. md RAID add and replace also refuse a
device with partitions, holders or any signature at all, naming a member of
a btrfs pool, md array or volume group and how to free it; btrfs pools add
their own rule (see [Which disks a pool may take](./btrfs.md#which-disks-a-pool-may-take)).

Nothing holds a member of a stopped md array or an inactive LVM volume
group, so rules 1 and 2 do not see it. **Format** (with **Overwrite existing
data**), **Delete** and **Initialize disk** are the deliberate ways to
destroy one, so each names it before acting: Format and Delete the
partition's own membership, Initialize every such member on the disk and its
partitions. The request lists what was named (`confirmMembers`: device, kind
and UUID, as the inventory reported them). The bridge refuses with a 409
when a member it finds is not confirmed, such as "/dev/sdb1: Member of md
array host:data; confirm erasing it to format /dev/sdb1", or a confirmed one
is gone, so a device that changed after the dialog opened is never destroyed
on the old confirmation. Delete leaves the data in place, but the set loses
the member all the same. The same holds for any other signature that names itself a
member (one ending in `_member`, such as `zfs_member`). A member of a btrfs
pool stays refused by rule 3; its pool is destroyed instead. A btrfs
signature that belongs to no pool the bridge can read cannot be destroyed as
a pool, so it is named and confirmed like the rest.

The inventory knows a member by the signature udev reported, and udev does
not probe a disk while LinuxIO holds its lock, nor before it gets to a
change. So once Format, Delete and Initialize hold the disk lock, which a
Format may wait minutes for behind another one, they check the request
again: against a fresh inventory, and against the md and LVM2 signatures
read from the devices themselves, the way libblkid reads them except for an
md 1.x checksum, checked as the kernel and mdadm compute it, kept to 32 bits
(`ReadMemberSignature` in `backend/common/btrfs/member.go`). A member
signature where udev reported none, or an md or LVM2 signature other than
the md, LVM2 or btrfs signature udev reported (another array, an md
superblock written over an old physical volume, or one over a stale btrfs
signature), has not been confirmed, so the request is refused with a 409
naming it, such as "/dev/sdb1: Member of md array a12b3c4d-...; confirm
erasing it to format /dev/sdb1": libblkid reads md before LVM2 and both
before any filesystem, as the read does. When a Format or Delete is refused
under the lock while the read found a member signature, it asks udev, once
the lock is released, to probe the partition again (it writes `change` to
its `uevent` file in sysfs), so the next inventory, and the dialog, name
what udev then finds; a refused Initialize needs no request, since closing
its writable open of the disk makes udev probe it. A member of another set
udev reported, such as a firmware RAID that holds an LVM2 label, stays what
the dialog confirms: the read cannot see that set, and libblkid reports it
first. One udev reported that the read does not find still needs its
confirmation. A place the read cannot get back, such as a
bad sector at the end of a failing disk, counts as holding no signature
there, and the bridge logs it. md add and replace, and a btrfs device add or
replace, read the device's signature the same way right before they write,
and refuse a member as they refuse one udev reported. A pool create reads
each whole disk again under its lock right before partitioning it, which
also refuses a disk the kernel by then lists partitions for (a 409), and
each member right before its trim and again right before `mkfs.btrfs`,
which starts only after the last trim. When a later member is refused, the
members trimmed before it stay discarded, and the create fails naming the
refused device.

The kernel backs these checks, so a stale inventory cannot cause a
destructive write:

- **Delete** reads the partition's signature through an exclusive open,
  which the kernel refuses while it is mounted or held, then asks the kernel
  to drop the partition (`BLKPG_DEL_PARTITION`) before touching the table. The kernel drops by number, so Delete first
  checks that the kernel's partition of that number has the GPT entry's
  start and size, and refuses with a 409 when the kernel has not re-read an
  edit made elsewhere. The kernel refuses with `EBUSY` while anything has
  the partition open; a udev probe holds it open briefly, so `EBUSY` is
  retried for about a second. Only then are the backup and primary GPT
  entries cleared, and if that write fails the partition is given back to the
  kernel.
- **Format** and **Mount** open the partition with `O_EXCL`, which the kernel
  refuses while it is mounted or held; Format's is its signature read.
  `mkfs` repeats that check: `mkfs.ext4` never gets the doubled `-F` that
  skips it.
- **Initialize** opens the disk with `O_EXCL`, which the kernel refuses while
  the disk or one of its partitions is mounted or held, and keeps it open
  until the new table is written, so meanwhile nothing can claim the disk
  or any partition of it (`bd_may_claim` in `block/bdev.c`). Under that
  claim it reads the signatures of the disk and of every partition, each
  partition through its own node, since the disk's page cache can hold an
  older copy of a partition's blocks, and checks them against the
  confirmation. Then it drops every partition from the kernel, which also
  catches a partition that is merely open. If one is busy, the ones already
  dropped are given back and nothing is written. Only then are the disk's
  edges zeroed and an empty GPT written, through the same open; the table
  is re-read (`BLKRRPART`) once it is closed, since a re-read from any other
  descriptor claims the disk itself (`disk_scan_partitions` in
  `block/genhd.c`). If the write fails, the dropped partitions are given
  back too.

Create and Delete edit one entry of the existing GPT in place. If a copy does
not validate, they refuse with the reason, such as "no valid GPT header at
LBA 1" or a bad checksum; if the two copies differ, with "partition table
copies differ; repair it first". They write the backup copy before the
primary. If the kernel refuses a new partition (`BLKPG_ADD_PARTITION`),
Create clears its entry again, so the space stays free. Initialize never
reads the old table: it writes a new one over the zeroed disk edges.
Partitions start and end on 1 MiB boundaries and are at
least 1 MiB; pool partitions keep their own minimum and slack (see
[Pools](./btrfs.md#pools)). A new partition's first and last 2 MiB are
zeroed, so a filesystem that used to live there does not show up again.
Delete does not wipe; the next create does, as in UDisks2.

Formatting picks the filesystem UUID and passes it to `mkfs`, so mounting and
fstab never wait for udev. **Mount at boot** writes
`UUID=<uuid> <path> <type> defaults,nofail 0 <pass>`, with pass 2 for ext4
and 0 for xfs and btrfs. Mount points follow the pool rules: an absolute,
clean path outside the system directories, not mounted, not already in
fstab when **Mount at boot** is on, and empty if it exists; a missing one is
created. Create, Format, Delete and Initialize hold the lock systemd-udevd
honours on the whole disk
([block device locking](https://systemd.io/BLOCK_DEVICE_LOCKING/)), so until
they finish udev neither probes the disk nor re-reads its table, which would
briefly remove every unused partition.

The page reads the inventory again as soon as a call answers, and the
inventory has a device's partition table and filesystem from udev's record,
which udev writes only once the lock is gone. Create, Format and Initialize
therefore answer only when udev has recorded what they wrote (the new
partition, also when its format or mount then failed; the formatted
partition; the initialized disk), or after 10 s, with a warning in the log
(`unlockThenSettle`): they look at the record's file before they unlock and
wait for udev to replace it, which it does by writing a new file over it.
udev comes back to an event the lock held off up to about a second after
the unlock on an idle host (systemd 257 to 262). While it handles the event
it first writes a record marked `E:ID_PROCESSING=1`, before its probe, and
in about half the tries that record had no partition table: only a new
record without the mark counts. Their own write is what makes udev look, so
nothing is asked of it. Delete
waits for nothing, since a partition that is gone is gone from sysfs at once.

### Known limits

- A Format or an Initialize that fails after it began to write does not
  wait for udev, so the page can show the device as it was until it is
  loaded again.
- An inventory read while udev handles an event of the device for another
  reason gets its in-progress record (`E:ID_PROCESSING=1`), and the page can
  show the device without its partition table or filesystem until it is
  loaded again.
- The md and LVM2 signature is read through an exclusive open of its own,
  closed just before Format, Delete, md add and replace, and a btrfs device
  add, replace or pool create write: `mkfs`, `mdadm` and the kernel open the
  device themselves, so a tool that claims it and writes a member signature
  in that moment is not seen. Initialize reads under the claim it writes
  with.
- Only md and LVM2 signatures are read from the device; any other member
  signature (`zfs_member`, a firmware RAID's), a btrfs signature of no pool
  the bridge can read, and, for md add and replace and a btrfs device add or
  replace, a filesystem are known only as udev reported them, so one udev
  has not reported yet is not seen.
- A device udev reports as something that is no member (a DRBD backing
  device, no type because libblkid found two signatures, or none for an md
  1.x superblock the kernel takes and libblkid misses: one whose checksum
  fold carries out of 32 bits, and with util-linux 2.39, as on Ubuntu
  24.04, any md 1.1 superblock of up to 128 member slots, which is what
  mdadm writes for up to 128 devices) while it carries an md or LVM2
  signature is refused by Format, Delete, Initialize, md add and a btrfs
  device add, and the dialog cannot confirm it, since it lists what udev
  reports; remove the signature with `wipefs`, `mdadm --zero-superblock`
  (which also finds what libblkid misses) or `pvremove`.
- Create and Delete write their GPT entry through a shared open of the disk:
  the kernel refuses an exclusive one while any partition of the disk is
  claimed, and the other partitions may be in use. The kernel's refusal to
  add an overlapping partition or drop an open one stands guard.

## Logical volumes

Storage → Advanced → LVM lists the logical volumes, volume groups and
physical volumes and has three actions on a logical volume: **Create LV** in
a volume group, with a name and a size (`lvcreate -L`), **Resize** to a new
size, and **Delete** (`lvremove`), which is refused while the volume is
mounted. It creates no volume group and no physical volume.

Resize of a volume on which `blkid -p` finds a filesystem is
`lvresize --resizefs`, which resizes the filesystem with it. `lvresize`
refuses that option on a volume that holds none, such as one just created,
and without it shrinks such a volume without asking, whatever else is on it
(a partition table, a virtual machine's disk). A volume with no filesystem
is therefore only grown, with `lvextend`, and a smaller size is refused.

## Inventory

`storage.get_topology` is a read-only, retry-safe bridge Call returning
`StorageTopologyInventory`: the block-device list (loop devices, RAM disks
and hidden multipath paths omitted; empty drives are listed, as lsblk
does; each device lists all its parents) and the current mount table. The bridge builds the list natively,
with no subprocess:

- `/sys/class/block` for devices, sizes, partition numbers and start offsets,
  parents (`slaves/`), holders and the transport.
- `/run/udev/data/b<major>:<minor>` for filesystem type, UUID and label,
  partition table type, PARTUUID, PARTLABEL, partition type (`partType`:
  the GPT type GUID, lowercase), model and serial.
- `/proc/self/mountinfo` for mount points, matched by `major:minor` or, for
  filesystems with an anonymous device such as btrfs, by source.
- `/proc/swaps` and `/etc/fstab` for the in-use rule and the `inFstab` flag.

Each device also reports `busy` (mounted, active swap, or used by a holder),
`member`, `hotSpareOf` and, for GPT disks, `freeRegions`. `member` is what
the device's signature makes it part of, whether that is mounted, running or
active or not: `btrfs` with the pool label and filesystem UUID, `md` with the array
name (`host:name`) and UUID, or `lvm` with the physical volume UUID and the
volume group, which udev knows only from LVM's own rule once the group is
complete (`LVM_VG_NAME_COMPLETE`). It comes from the udev database like the
filesystem type, so it needs no privilege and also names the members of a
mounted multi-device pool that no mount lists. `hotSpareOf` names the btrfs
pool (UUID, and label as udev reports it on the pool's disks) a disk is the
[hot spare](./btrfs.md#hot-spare) of, on the disk and its partitions, while
udev reports a member of that pool (the checks before a write also count a
pool the kernel mounts or a connected disk's superblock names); the
designations are read from
`/var/lib/linuxio/btrfs-spares.json`, which everyone may read, and a disk is
found by the WWN, serial and size recorded there. A check before a write
fails when the file cannot be read; `storage.get_topology` then logs it and
lists the devices without the marks.

The inventory also carries `bootEntries`: the firmware's Boot#### load
options whose device path names a GPT partition, read from
`/sys/firmware/efi/efivars` (world-readable; each file starts with a 4-byte
attribute word, then the `EFI_LOAD_OPTION`: attributes, path length, a
UTF-16 description and the device path, whose Hard Drive node carries the
partition GUID in mixed-endian order). Each entry has its id, label,
`partUUID`, whether it is active, whether it is the current boot, and its
position in `BootOrder` (-1 when unlisted). A BIOS host, a container or a
malformed entry yields none; nothing fails the inventory.

systemd does not promise the udev database format: udev(7) says only that
libudev provides access to it. A device udev has not probed yet (a brief window
after it appears) shows no filesystem until the next refresh. `lsblk` has the
same gap unless it runs as root.

`TestNativeInventoryMatchesLsblk` compares the inventory field by field with
`lsblk` on the machine running the test, and skips where `lsblk` or the udev
database is missing. `storage.get_drive_info` comes from the same reader,
filtered to disks, and reports the size in bytes. Volume and mount mutations
invalidate the inventory through the central operation invalidation map.

## Live activity

`monitoring.get_live` supplies each drive's read and write rate, shown on the
drive's row in Storage space. Every edge into something mounted or running
streams through the shared `AppTopologyEdge`: a dashed read stream towards
the volume in the chart rx colour and, while anything writes, a thinner
write stream back in the tx colour. Four tiers set the pace and brightness
from the larger of the two rates: idle (0 B/s: slow and faint, no write
stream), light (under 10 MB/s), medium (under 100 MB/s) and busy. A drive's
edges carry its own rates; a pool or array's edge to its volume carries the
sum of its members'. Edges into spare EFI copies, unmounted pools and
partitions nothing uses are plain lines. When a monitoring poll fails the
rates disappear and every live edge drops to idle, not to still; a sampler
that keeps answering with an old sample is not detected. **Pause animation**
freezes the streams in place, and reduced motion removes the animation while
keeping the lines and the numbers. The Docker topology draws its edges with
the same component: live for running containers, with the container's rx
and tx rates.

## Tests

`make test-btrfs-integration` checks the refusals of
[Partition management](#partition-management) against the real kernel on a
loop device, and that Format, Delete and Initialize refuse an md member udev
has not probed (`TestPartitionMemberIntegration`); it needs sudo.

In the test VM (`make test-vm-browser PLAYWRIGHT_ARGS=storage-`,
[Development](./development/development.md#browser-specs)),
`storage-disks.spec.ts` presses the page's own controls on a blank data disk
and reads the result on the VM: Initialize and a partition's Create, Format,
Mount and Delete; a logical volume's Create, Resize and Delete; and an md
mirror's Add disk, Mark failed, Remove, Replace and Check.
`storage-mounts.spec.ts` does the same for an NFS export and an SMB share of
the VM itself on the Mounts page: mount, new options, remove, with the SMB
password in a file only root reads. The rig's disks have no SMART, so of a
[self-test](#smart-self-tests) the spec checks only that one of such a disk
fails before anything is started.

A self-test of a real drive is `make test-smart-integration SMART_DEVICE=sda`
(`TestSmartSelfTestIntegration`), on a host with a drive that has SMART; it
needs sudo and smartmontools, and no test VM or CI job runs it. It runs the
job's own code: a short test to its end, which must be completed and be the
one new entry of the drive's self-test log, and an extended test that is
canceled once started, which the drive must stop and log as aborted. A
self-test only reads the drive. The short one takes about two minutes on most
drives. It passed on an NVMe drive (WD PC SN730) on 2026-12-10.
