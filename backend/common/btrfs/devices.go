package btrfs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// profileSpec is what LinuxIO knows of one block-group profile.
type profileSpec struct {
	flag       uint64 // its block-group flag bit; bgSingle, which no chunk carries, for single
	minDevices int    // fewest present devices it needs; 0 where LinuxIO does not judge it (raid5, raid6)
	copies     int    // copies kept of each block; 0 where it depends on the device count (raid5, raid6)
	rank       int    // order by disk failures survived, then by copies kept
	allowed    bool   // LinuxIO creates and converts to it; raid5 and raid6 never
}

// profiles is every profile the kernel reports. The allowed ones are mirrored
// by BTRFS_PROFILES in the frontend's btrfsShared.ts, whose test reads this
// table: keep each entry on one line with its field names.
var profiles = map[string]profileSpec{
	"single":  {flag: bgSingle, minDevices: 1, copies: 1, rank: 0, allowed: true},
	"dup":     {flag: bgDup, minDevices: 1, copies: 2, rank: 1, allowed: true},
	"raid0":   {flag: bgRaid0, minDevices: 2, copies: 1, rank: 0, allowed: true},
	"raid1":   {flag: bgRaid1, minDevices: 2, copies: 2, rank: 2, allowed: true},
	"raid1c3": {flag: bgRaid1c3, minDevices: 3, copies: 3, rank: 3, allowed: true},
	"raid1c4": {flag: bgRaid1c4, minDevices: 4, copies: 4, rank: 4, allowed: true},
	"raid10":  {flag: bgRaid10, minDevices: 4, copies: 2, rank: 2, allowed: true},
	"raid5":   {flag: bgRaid5, rank: 2},
	"raid6":   {flag: bgRaid6, rank: 3},
}

// progressInterval is how often blocking operations report; a variable so
// tests can poll quickly.
var progressInterval = 2 * time.Second

// MinDevices returns how many devices profile needs, and an error for a
// profile whose minimum LinuxIO does not know, so that an unknown profile
// never passes a device-count check.
func MinDevices(profile string) (int, error) {
	if n := profiles[profile].minDevices; n > 0 {
		return n, nil
	}
	return 0, fmt.Errorf("cannot determine minimum devices for profile %s", profile)
}

// ValidateProfiles checks requested data and metadata profiles against the
// device count; a nil profile is left as it is.
func ValidateProfiles(data, meta *string, deviceCount int) error {
	for _, p := range []*string{data, meta} {
		if p == nil {
			continue
		}
		if strings.EqualFold(*p, "raid5") || strings.EqualFold(*p, "raid6") {
			return errors.New("raid5 and raid6 are not supported")
		}
		if !profiles[*p].allowed {
			return fmt.Errorf("unsupported profile %s", *p)
		}
		n, err := MinDevices(*p)
		if err != nil {
			return err
		}
		if deviceCount < n {
			return fmt.Errorf("profile %s needs at least %d devices", *p, n)
		}
	}
	return nil
}

// FindFilesystem returns the mounted btrfs filesystem with uuid.
func FindFilesystem(ctx context.Context, uuid string) (BtrfsFilesystem, error) {
	filesystems, err := ListFilesystems(ctx)
	if err != nil {
		return BtrfsFilesystem{}, err
	}
	for _, fs := range filesystems {
		if fs.UUID == uuid {
			return fs, nil
		}
	}
	return BtrfsFilesystem{}, fmt.Errorf("btrfs filesystem %s %w", uuid, ErrFilesystemNotFound)
}

// ErrFilesystemNotFound is a filesystem FindFilesystem finds no mount of.
var ErrFilesystemNotFound = errors.New("not found")

// mountpointFor returns a mountpoint of the filesystem using only findmnt,
// which keeps status polling cheap.
func mountpointFor(ctx context.Context, uuid string) (string, error) {
	mounts, err := listMounts(ctx)
	if err != nil {
		return "", fmt.Errorf("list btrfs mounts: %w", err)
	}
	for _, m := range mounts {
		if m.UUID == uuid {
			return m.Mountpoint, nil
		}
	}
	return "", fmt.Errorf("btrfs filesystem %s not found", uuid)
}

func hasDevice(fs BtrfsFilesystem, id int) bool {
	return slices.ContainsFunc(fs.Devices, func(d BtrfsDevice) bool { return d.ID == id })
}

// deviceName fills a vol_args name, refusing paths the struct cannot hold.
func deviceName(args *volArgs, device string) error {
	if len(device) >= len(args.Name) {
		return fmt.Errorf("device path too long: %s", device)
	}
	copy(args.Name[:], device)
	return nil
}

// edgeWipeBytes is how much of each end of a device is zeroed before it
// joins a filesystem with force: it covers every known signature and
// partition table, as mkfs.btrfs does.
const edgeWipeBytes = 2 << 20

// wipeDeviceEdges zeroes the first and last edgeWipeBytes of device; a var
// so tests can stub it. It opens device exclusively, which the kernel
// refuses with EBUSY while it is mounted, an active swap or held (LVM, md,
// dm-crypt), or for a whole disk while one of its partitions is: the checks
// before it ran on an inventory read, and a device claimed since must not
// be zeroed. The claim ends when the file is closed, before any caller's
// next step, such as the add ioctl's own exclusive open.
var wipeDeviceEdges = func(device string) error {
	size, err := blockDeviceSize(device)
	if err != nil {
		return err
	}
	f, err := openExclusive(device, os.O_RDWR)
	if err != nil {
		return err
	}
	err = zeroEdges(f, size)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// zeroEdges zeroes the first and last edgeWipeBytes of f, a device of size
// bytes, and syncs.
func zeroEdges(f *os.File, size uint64) error {
	n := min(size, edgeWipeBytes)
	zeros := make([]byte, n)
	for _, off := range []uint64{0, size - n} {
		if _, err := f.WriteAt(zeros, int64(off)); err != nil {
			return fmt.Errorf("wipe %s: %w", f.Name(), err)
		}
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("wipe %s: %w", f.Name(), err)
	}
	return nil
}

// AddDevice adds device to the filesystem; force first wipes the
// signatures on it. Callers check that device is free.
func AddDevice(ctx context.Context, uuid, device string, force bool) error {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return err
	}
	var args volArgs
	if err := deviceName(&args, device); err != nil {
		return err
	}
	if force {
		if err := wipeDeviceEdges(device); err != nil {
			return err
		}
	}
	if err := fsIoctl(fs.Mountpoints[0].Mountpoint, iocAddDev, unsafe.Pointer(&args)); err != nil {
		return fmt.Errorf("add device %s: %w", device, err)
	}
	return nil
}

// RemoveDevice removes device id, refusing when the remaining devices are
// too few for any current profile. It blocks until data has been moved off,
// reporting the share of the device's allocation freed since this call: the
// kernel has no progress for a removal, and a resumed one starts again at 0
// for what is left. Canceling ctx cancels the removal in the kernel (5.14
// and later).
func RemoveDevice(ctx context.Context, uuid string, id int, report func(float64)) error {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return err
	}
	if err = checkRemovable(fs, id); err != nil {
		return err
	}
	mnt := fs.Mountpoints[0].Mountpoint
	held := fs.Devices[slices.IndexFunc(fs.Devices, func(d BtrfsDevice) bool { return d.ID == id })].UsedBytes
	args := volArgsV2{Flags: devSpecByID}
	putU64(args.Name[:], 0, uint64(id))
	done := make(chan error, 1)
	go func() { done <- blockingIoctl(mnt, iocRmDevV2, unsafe.Pointer(&args)) }()
	// A cancel sent before the removal claimed the pool is lost with
	// ENOTCONN.
	cancel := func() bool {
		cancelErr := rmDevCancel(mnt)
		lost := errors.Is(cancelErr, unix.ENOTCONN)
		if cancelErr != nil && !lost {
			slog.Warn("btrfs device removal not canceled", "uuid", uuid, "device", id, "error", cancelErr)
		}
		return !lost
	}
	err = waitOp(ctx, done, cancel, func() (float64, bool) { return removalPercent(mnt, id, held) }, report)
	switch {
	case errors.Is(err, unix.ECANCELED):
		return fmt.Errorf("removal of device %d canceled", id)
	case err != nil:
		return fmt.Errorf("remove device %d: %w", id, err)
	}
	return nil
}

// removalPercent is the share of the held bytes device id had allocated that
// its removal has freed: the kernel frees them chunk by chunk. It is unknown
// for a device that held nothing or has left the pool.
func removalPercent(mnt string, id int, held uint64) (float64, bool) {
	info := devInfoArgs{DevID: uint64(id)}
	if held == 0 || fsIoctl(mnt, iocDevInfo, unsafe.Pointer(&info)) != nil {
		return 0, false
	}
	return 100 * float64(held-min(info.BytesUsed, held)) / float64(held), true
}

// checkRemovable refuses removing device id when the remaining devices are
// too few for any current profile.
func checkRemovable(fs BtrfsFilesystem, id int) error {
	if !hasDevice(fs, id) {
		return fmt.Errorf("device %d not found in filesystem %s", id, fs.UUID)
	}
	// Fail closed: inventory only logs a failed space read, leaving
	// Allocation empty, and an unknown profile has no known minimum.
	seen := map[string]bool{}
	for _, a := range fs.Allocation {
		for k := range strings.SplitSeq(a.Kind, "+") {
			seen[k] = true
		}
	}
	if !seen["data"] || !seen["metadata"] {
		return fmt.Errorf("cannot determine current profiles of %s", fs.UUID)
	}
	// A missing device holds no data copy, so only present devices count.
	remaining := 0
	for _, d := range fs.Devices {
		if !d.Missing && d.ID != id {
			remaining++
		}
	}
	for _, a := range fs.Allocation {
		n, err := MinDevices(a.Profile)
		if err != nil {
			return err
		}
		if remaining < n {
			return fmt.Errorf("cannot remove device %d: %s profile %s needs at least %d devices", id, a.Kind, a.Profile, n)
		}
	}
	return nil
}

// ResumeRemove removes device id again after an interruption stopped its
// removal; the chunks already moved stay moved and the kernel skips them. A
// device no longer in the pool means the removal had finished.
func ResumeRemove(ctx context.Context, uuid string, id int, report func(float64)) error {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return err
	}
	// Inventory skips a device it failed to read, which would look removed.
	if !fs.HealthKnown {
		return fmt.Errorf("could not read the devices of pool %s", uuid)
	}
	if !hasDevice(fs, id) {
		return nil
	}
	if fs.Degraded {
		return fmt.Errorf("pool %s is degraded; removal not resumed", uuid)
	}
	return RemoveDevice(ctx, uuid, id, report)
}

// waitOp waits for a blocking kernel operation running in another
// goroutine, reporting its progress every interval and canceling it when
// ctx ends; the operation's own error is returned. cancel reports whether
// the kernel took it: one sent before the operation claimed the pool is
// lost, so it is sent again every interval until one is taken.
func waitOp(ctx context.Context, done <-chan error, cancel func() (taken bool), poll func() (percent float64, running bool), report func(float64)) error {
	ticker := time.NewTicker(progressInterval)
	defer ticker.Stop()
	ctxDone := ctx.Done()
	lost := false
	for {
		select {
		case err := <-done:
			return err
		case <-ctxDone:
			ctxDone = nil // then wait for the operation to return
			lost = !cancel()
		case <-ticker.C:
			if lost {
				// Not once the operation ended: the pool may be another's.
				select {
				case err := <-done:
					return err
				default:
				}
				lost = !cancel()
			}
			if pct, running := poll(); running {
				report(pct)
			}
		}
	}
}

// Replace copies device id onto newDevice and makes it the member in its
// place, reporting progress until done; canceling ctx cancels the replace.
// Callers check that newDevice is free. A source that is missing, one that
// dropped out included, is avoided: the copy reads the other mirrors
// (replaceReadAvoid), as btrfs replace start -r asks, rather than failing a
// read of a dead disk for every block first. So is the disk an automatic
// rebuild of that device left in its slot unverified, which is what its
// alert says to replace: it may hold stale copies no checksum finds, and a
// copy read from it first would carry them onto the new disk.
//
// The replace is recorded before it starts (recordReplace), learns its
// target once it runs (learnTarget), and a replace that fails settles its
// record (endReplace): one whose new disk went away, or that the kernel ended
// by forcing the pool read-only, keeps it, marked, and its failure says what
// LinuxIO's next mount of the pool does with that disk (endedFailure).
func Replace(ctx context.Context, uuid string, id int, newDevice string, report func(float64)) error {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(fs.Devices, func(d BtrfsDevice) bool { return d.ID == id })
	if i < 0 {
		return fmt.Errorf("device %d not found in filesystem %s", id, uuid)
	}
	avoid := fs.Devices[i].Missing
	if !avoid {
		states, stateErr := loadPoolStates()
		if stateErr != nil {
			return fmt.Errorf("read whether device %d is the disk of an unverified rebuild: %w", id, stateErr)
		}
		rec := states[uuid].Rebuild
		avoid = rec != nil && rec.ID == uint64(id)
	}
	rec, recorded, err := recordReplace(ctx, fs, fs.Devices[i], newDevice, fs.Devices[i].Missing)
	if err != nil {
		return err
	}
	if recorded {
		report = rec.learningReport(ctx, uuid, fs.Mountpoints[0].Mountpoint, report)
	}
	err = replaceDevice(ctx, fs, id, newDevice, avoid, report)
	if err != nil {
		err = endedFailure(err, fs.Mountpoints[0].Mountpoint, newDevice, id, recorded && endReplace(ctx, uuid, rec, err))
	}
	return err
}

// endedFailure adds to err, the failure of a replace from the pool details of
// device id onto newDisk in the pool mounted at mnt, what LinuxIO's next
// mount does with that disk when its record stays marked with its target
// learned (marked, endReplace) and the disk went away or the kernel forced
// the pool read-only, and, on a pool forced read-only, how the pool gets
// writable again.
func endedFailure(err error, mnt, newDisk string, id int, marked bool) error {
	if marked && (errors.Is(err, ErrReplaceTargetGone) || errors.Is(err, ErrReplaceReadOnly)) {
		err = clearedAtNextMount(err)
	}
	if endedReadOnly(err, mnt) {
		err = fmt.Errorf("%w; %s", err, readOnlyWayOut(newDisk, id, marked))
	}
	return err
}

// clearedAtNextMount adds to err, the failure of a replace whose new disk
// may carry its target's superblock and whose record stays marked, what
// LinuxIO does with that disk.
func clearedAtNextMount(err error) error {
	return fmt.Errorf("%w; LinuxIO keeps a record of that disk: when it next mounts the pool with the disk connected, it first erases the superblock the replace left on it, if the pool still holds the copy the replace was made from", err)
}

// endedReadOnly reports whether err ends a replace that ran on a pool the
// kernel forced read-only, the pool mounted at mnt: the ioctl's own EROFS
// mid-copy (ErrReplaceReadOnly), or a new disk that went away whose cancel the
// read-only pool refused, or whose cancel's own commit failed on it (7.0 with
// another disk of the pool missing).
func endedReadOnly(err error, mnt string) bool {
	if errors.Is(err, ErrReplaceReadOnly) {
		return true
	}
	if !errors.Is(err, ErrReplaceTargetGone) {
		return false
	}
	readOnly, roErr := poolReadOnly(mnt)
	return roErr == nil && readOnly
}

// readOnlyWayOut is how a pool the kernel forced read-only during the replace
// of device id onto newDisk gets writable again: only a mount, LinuxIO's.
// With erases, that mount first erases what the replace left on newDisk and
// cancels the replace the kernel then suspends (a rebuild's record, or a
// marked replace record that learned its target: eraseUnverifiedTarget,
// settleUnfinishedReplaces); without, the disk is disconnected first, since
// mounted with it the kernel would continue the replace onto it past the
// writes it missed, and the replace the kernel suspends is canceled by hand.
// With no record LinuxIO's mount does not ask for degraded by itself, which
// the kernel wants while a started replace's target is away.
// newDisk is the node the disk had, which may name another disk by now.
func readOnlyWayOut(newDisk string, id int, erases bool) string {
	if erases {
		return fmt.Sprintf("the pool stays read-only until it is mounted again: unmount it, mount it from the Disks page (Storage → Advanced), then replace device %d", id)
	}
	return fmt.Sprintf("the pool stays read-only until it is mounted again, and mounted with the disk the replace went onto (it was %s) the kernel would continue the replace onto it past the writes it missed: unmount the pool, disconnect that disk, mount the pool from the Disks page (Storage → Advanced), or by hand with -o degraded if the kernel refuses that mount for the replace's missing disk, cancel the replace the kernel then holds suspended (btrfs replace cancel on the pool's mount point), then replace device %d", newDisk, id)
}

// replaceDevice is Replace on fs, reading the source only when no other copy
// exists when avoidSource is set.
func replaceDevice(ctx context.Context, fs BtrfsFilesystem, id int, newDevice string, avoidSource bool, report func(float64)) error {
	uuid, mnt := fs.UUID, fs.Mountpoints[0].Mountpoint
	args := devReplaceArgs{Cmd: replaceCmdStart}
	if len(newDevice) >= 1024 {
		return fmt.Errorf("device path too long: %s", newDevice)
	}
	target := watchReplaceTarget(uuid, mnt, id, newDevice)
	// The start time of the kernel's last replace before this one: a
	// refusal leaves it, as a replace the kernel starts does not.
	_, _, prior, priorErr := replaceStatusOf(mnt)
	putU64(args.Params[:], replaceSrcDevID, uint64(id))
	if avoidSource {
		putU64(args.Params[:], replaceContReading, replaceReadAvoid)
	}
	copy(args.Params[replaceTgtDevName:], newDevice)
	done := make(chan error, 1)
	go func() {
		ioctlErr := blockingIoctl(mnt, iocDevReplace, unsafe.Pointer(&args))
		// The kernel copies Result back only on success; a refusal it
		// returns instead, such as a running replace, is a code.
		var code kernelCode
		switch {
		case errors.As(ioctlErr, &code):
			if msg, refused := replaceResults[uint64(code)]; refused {
				ioctlErr = errors.New(msg)
			}
		case ioctlErr == nil:
			if msg, refused := replaceResults[args.Result]; refused {
				ioctlErr = errors.New(msg)
			}
		}
		done <- ioctlErr
	}()
	cancel := func() bool {
		canceled, cancelErr := cancelReplace(mnt)
		if cancelErr != nil {
			slog.Warn("btrfs replace not canceled", "uuid", uuid, "device", id, "error", cancelErr)
		}
		return canceled || cancelErr != nil
	}
	err := waitOp(ctx, done, cancel, func() (float64, bool) {
		state, pct, _, statusErr := replaceStatusOf(mnt)
		running := statusErr == nil && state == replaceStateStarted
		if running {
			target.cancelIfGone()
		}
		return pct, running
	}, report)
	if err != nil {
		switch {
		case target.canceled, target.refused != nil:
			return target.failure(err)
		case errors.Is(err, unix.ECANCELED):
			return fmt.Errorf("replace of device %d canceled", id)
		case errors.Is(err, unix.EROFS) && priorErr == nil && startedSince(mnt, prior):
			return fmt.Errorf("replace of device %d: %w (%w)", id, ErrReplaceReadOnly, err)
		}
		return fmt.Errorf("replace device %d: %w", id, err)
	}
	forgetReplacedDisk(ctx, uuid, id)
	return nil
}

// replaceTarget watches the new disk of a running replace, to cancel the
// replace when that disk goes away, whether LinuxIO started the replace
// (replaceDevice) or follows one it did not start (resumeReplace). Left
// alone the kernel copies on and then installs the dead target: 7.0 aborts
// the commit and forces the pool read-only, and 7.1 and later finish the
// replace onto the missing disk, take a source still present out of the pool
// and erase its superblocks, and corrupt kernel memory from then on
// (docs/btrfs.md, Missing disks). A cancel has the kernel destroy the target
// and keep the source.
//
// A kernel that marks a gone disk missing (7.1) also takes the target off
// its count of writable disks, where a target was never counted (super.c
// btrfs_remove_bdev), and a cancel leaves that count one short until the
// kernel forgets the pool: it allocates no new chunk, and a read-write
// mount of the pool is refused (EACCES). Only a restart puts that right, so
// the failure says so.
type replaceTarget struct {
	uuid, mnt string
	// device is the target's path, "" when the kernel names none.
	device string
	id     int
	// link is where the kernel links the target's block device while it
	// copies, under the pool's devices (sysfs.c btrfs_sysfs_add_device); ""
	// when the link is not watched.
	link                 string
	canceled, miscounted bool
	// gone is set once the target was seen gone, and warned once that a
	// cancel failed; later polls log at Debug.
	gone, warned bool
	// refused is the kernel's refusal of the cancel on a read-only pool
	// (EROFS), which no later cancel gets past until the pool is mounted
	// again: nothing is sent after it.
	refused error
}

// watchReplaceTarget prepares the watch of a replace of device id of the
// pool mounted at mnt onto device, which must still be there: the link's
// name is the device's own, which a path through links resolves to only
// while the disk exists. A device outside /dev is not watched by its link,
// and neither is one whose name a link that reaches nothing bears already,
// such as the one a member that dropped out left: it would read as the
// target gone.
func watchReplaceTarget(uuid, mnt string, id int, device string) *replaceTarget {
	t := &replaceTarget{uuid: uuid, mnt: mnt, id: id, device: device, link: targetLink(uuid, device)}
	if linkDangles(t.link) {
		t.unwatchLink()
	}
	return t
}

// watchFollowedTarget prepares the watch of the running replace of device
// id of the pool mounted at mnt that LinuxIO follows rather than started:
// one the kernel continued at a mount, or the automatic rebuild's in the
// boot it started in. Its target is the kernel's own, devid 0, never a path
// from a request, which a reboot may have given to another disk.
//
// A target already gone when the follow starts is canceled at the first
// poll, as one that goes during the copy is: the kernel would finish the
// replace onto it all the same. Since 7.1 the kernel marks such a target
// missing and names it "<missing disk>", which cancelIfGone reads. 7.0 does
// not, and keeps naming it by its path, whose link then reaches nothing. A
// fresh replace does not trust a link that dangles before it starts, since
// it can be the one a member that dropped out left under the name its new
// disk now has. Here such a link counts as the target gone unless the
// target's path is a device something holds, as the kernel holds a
// replace's target until the replace ends: an exclusive open of it is then
// refused with EBUSY, and only the link is left unwatched. Any other
// failure of that open counts as the target gone too, where linkGone and
// verifyReplaced call such a failure a check that could not be made: a
// cancel taken in error costs the copy made so far, while a gone target
// left to the kernel costs, since 7.1, a source still present and the
// kernel's memory.
func watchFollowedTarget(uuid, mnt string, id int) *replaceTarget {
	t := &replaceTarget{uuid: uuid, mnt: mnt, id: id}
	path, ok, err := replaceTargetPath(mnt)
	if err != nil {
		slog.Warn("btrfs replace target not watched by its link, its path could not be read", "uuid", uuid, "device", id, "error", err)
	}
	if !ok {
		return t
	}
	t.device, t.link = path, targetLink(uuid, path)
	if linkDangles(t.link) && errors.Is(deviceNotBusy(path), unix.EBUSY) {
		t.unwatchLink()
	}
	return t
}

// targetLink is where the kernel links the block device at device under
// pool uuid's devices, "" for a device outside /dev.
func targetLink(uuid, device string) string {
	if name := sysfsName(canonicalPath(device)); name != "" {
		return filepath.Join(sysFSBtrfs, uuid, "devices", name)
	}
	return ""
}

// unwatchLink stops watching a link that reached nothing before the watch
// began. The kernel's mark of the target missing is still read where the
// kernel has an entry for the target (devinfo/0), which it may lack when its
// own link to the target could not be made under a name already taken.
func (t *replaceTarget) unwatchLink() {
	slog.Warn("btrfs replace target not watched by its link, a link of its name reaches nothing already", "uuid", t.uuid, "device", t.id, "target", t.device)
	t.link = ""
}

// cancelIfGone cancels the replace when the target's block device went
// away, as its link reaching nothing or the kernel marking the target
// missing (7.1) says, and is called at every poll while the replace runs: a
// cancel the kernel did not take, or that failed, is sent again at the next,
// save one the kernel refused because the pool is read-only (refused).
func (t *replaceTarget) cancelIfGone() {
	if t.canceled || t.refused != nil {
		return
	}
	marked := replaceTargetMarkedMissing(t.uuid)
	if !marked && !linkDangles(t.link) {
		return
	}
	t.miscounted = t.miscounted || marked
	if !t.gone {
		t.gone = true
		slog.Warn("btrfs replace target went away, canceling the replace", "uuid", t.uuid, "device", t.id, "target", t.device)
	}
	canceled, err := cancelReplace(t.mnt)
	switch {
	case errors.Is(err, unix.EROFS):
		t.refused = err
		slog.Warn("btrfs replace not canceled, the pool is read-only", "uuid", t.uuid, "device", t.id, "error", err)
	case err != nil && !t.warned:
		t.warned = true
		slog.Warn("btrfs replace not canceled", "uuid", t.uuid, "device", t.id, "error", err)
	case err != nil:
		slog.Debug("btrfs replace not canceled again", "uuid", t.uuid, "device", t.id, "error", err)
	}
	t.canceled = canceled
}

// failure words the end of a replace whose target went away: canceled, as
// the kernel reports it (err, ECANCELED when as asked), or not, when the
// kernel refused the cancel; err is nil when the kernel reported no end.
func (t *replaceTarget) failure(err error) error {
	onto, ended := "", "canceled"
	if t.device != "" {
		onto = " onto " + t.device
	}
	if t.refused != nil {
		ended = "not canceled"
	}
	failure := fmt.Errorf("replace of device %d%s %s: %w", t.id, onto, ended, ErrReplaceTargetGone)
	if t.refused != nil {
		failure = fmt.Errorf("%w (the kernel refused the cancel: %w)", failure, t.refused)
	}
	if err != nil && !errors.Is(err, unix.ECANCELED) {
		failure = fmt.Errorf("%w (the kernel ended it with: %w)", failure, err)
	}
	if t.miscounted {
		failure = fmt.Errorf("%w; restart the server soon: until then the kernel miscounts this pool's disks, so the pool may run out of space early and cannot be mounted again", failure)
	}
	return failure
}

// replaceTargetMarkedMissing reports whether the kernel marked the target of
// pool uuid's running replace, device ID 0, missing. A cancel removes the
// kernel's entry for device ID 0 (seen in the test VM on 7.0 and 7.3.4), so
// the mark of a target an earlier replace lost is not read for a later one.
func replaceTargetMarkedMissing(uuid string) bool {
	data, err := os.ReadFile(filepath.Join(sysFSBtrfs, uuid, "devinfo", "0", "missing"))
	return err == nil && strings.TrimSpace(string(data)) == "1"
}

// replaceTargetPath returns the path the kernel names the target of the
// pool's replace by (DEV_INFO of devid 0), and whether it names one: a
// replace suspended for its missing target has none, and since 7.1 a target
// whose disk went away is "<missing disk>" (volumes.h btrfs_dev_name).
func replaceTargetPath(mnt string) (string, bool, error) {
	info := devInfoArgs{DevID: replaceTargetDevID}
	if err := fsIoctl(mnt, iocDevInfo, unsafe.Pointer(&info)); errors.Is(err, unix.ENODEV) {
		return "", false, nil
	} else if err != nil {
		return "", false, fmt.Errorf("device info of the replace target: %w", err)
	}
	path := cstring(info.Path[:])
	if path == "" || path == missingDiskName {
		return "", false, nil
	}
	return path, true, nil
}

// linkDangles reports whether link is there and reaches nothing, as the
// kernel's link to a block device that went away does (dropout.go). The
// kernel holds a replace's target until the replace ends, so its name
// passes to no other disk meanwhile.
func linkDangles(link string) bool {
	if link == "" || !linked(link) {
		return false
	}
	_, err := os.Stat(link)
	return errors.Is(err, os.ErrNotExist)
}

// ErrReplaceTargetGone is a replace canceled because its new disk went away
// while the kernel copied onto it.
var ErrReplaceTargetGone = errors.New("the new disk went away during the replace")

// ErrReplaceUnverified is a replace the kernel reported finished whose new
// disk is not working in the pool (see verifyReplaced).
var ErrReplaceUnverified = errors.New("the replace did not leave a working disk")

// ErrReplaceReadOnly is a replace whose ioctl ended with EROFS while the
// kernel still holds it as started: a commit mid-copy failed and the kernel
// forced the pool read-only. On a kernel that does not mark a disk that went
// away missing (7.0 as Ubuntu builds it, without CONFIG_BTRFS_EXPERIMENTAL's
// btrfs_remove_bdev), a member that dropped out, or is missing, already fails
// every commit's superblock write, and write_all_supers tolerates one failure
// in a pool of two: the new disk going away is the second, and the commit
// that del_gendisk's own sync makes aborts before the disk's link goes, so
// no watch of the link cancels first (docs/btrfs.md, Missing disks).
var ErrReplaceReadOnly = errors.New("the kernel forced the pool read-only during the replace (see dmesg), as it does when the new disk goes away while another disk of the pool is missing")

// startedSince reports whether the kernel holds the pool's replace as
// started with another start time than prior, the one it reported before
// LinuxIO asked for the replace: that replace ran, and the kernel still holds
// it after a commit that aborted mid-copy. A replace the kernel refused, as
// on a pool read-only already, leaves the start time of the last one, which
// after such an abort the kernel still holds as started too.
func startedSince(mnt string, prior time.Time) bool {
	state, _, started, err := replaceStatusOf(mnt)
	return err == nil && state == replaceStateStarted && !started.Equal(prior)
}

// poolReadOnly reports whether the filesystem mounted at mnt is read-only, as
// a transaction abort forces it; a var so tests can fake it.
var poolReadOnly = func(mnt string) (bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(mnt, &st); err != nil {
		return false, fmt.Errorf("statfs %s: %w", mnt, err)
	}
	return st.Flags&unix.ST_RDONLY != 0, nil
}

// ReplaceResult returns the refreshed filesystem once a replace ended,
// checking that newDevice took the slot and works (verifyReplaced), and then
// records the new disk for its devid (noteReplaced). The record Replace
// wrote is settled by the check (endReplace): cleared once the disk is
// verified, kept marked when the kernel's finish is not.
func ReplaceResult(ctx context.Context, uuid string, id int, newDevice string) (BtrfsFilesystem, error) {
	fs, err := verifyReplaced(ctx, uuid, id, newDevice)
	if err == nil {
		noteReplaced(ctx, uuid, id, newDevice)
	}
	if rec, ok := inFlightReplace(uuid, id, func(r replaceRecord) bool { return r.Device == newDevice }); ok {
		endReplace(ctx, uuid, rec, err)
	}
	return fs, err
}

// verifyReplaced checks that the replace of device id of pool uuid left a
// working disk, target when not empty, in its place, and returns the
// refreshed filesystem. The kernel's word is not enough: a target that dies
// during the copy is never noticed by it (scrub.c reads num_write_errors,
// which nothing raises, in 6.8, 7.0 and 7.1), so the copy runs to the end,
// the commit that installs the dead target cannot write its superblock and
// aborts, forcing a pool of two disks read-only, and the ioctl still returns
// success with the replace FINISHED and DEV_INFO naming the dead target (seen
// in the test VM on 7.0, docs/btrfs.md). Since 7.1 a target whose disk is
// pulled is marked missing (btrfs_remove_bdev), the commit skips it, and the
// replace finishes onto "<missing disk>" with the pool writable (seen on
// 7.3). So: the kernel says the last
// replace finished, the device is in the pool at target's path, in use and
// not dropped out (markDroppedOut, markUnopened), the pool is still
// writable, and the pool holds the target's block device: an exclusive open
// of it fails with EBUSY, as it does on every member the pool holds.
func verifyReplaced(ctx context.Context, uuid string, id int, target string) (BtrfsFilesystem, error) {
	mnt, err := mountpointFor(ctx, uuid)
	if err != nil {
		return BtrfsFilesystem{}, err
	}
	unverified := func(format string, a ...any) error {
		return fmt.Errorf("replace of device %d of pool %s: %s: %w", id, uuid, fmt.Sprintf(format, a...), ErrReplaceUnverified)
	}
	state, _, _, err := replaceStatusOf(mnt)
	if err != nil {
		return BtrfsFilesystem{}, err
	}
	if state != replaceStateFinished {
		return BtrfsFilesystem{}, unverified("the kernel reports it %s, not finished (see dmesg)", replaceStateName(state))
	}
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return BtrfsFilesystem{}, err
	}
	i := slices.IndexFunc(fs.Devices, func(d BtrfsDevice) bool { return d.ID == id })
	switch {
	case !fs.HealthKnown:
		return BtrfsFilesystem{}, fmt.Errorf("could not read the devices of pool %s to check its replace of device %d", uuid, id)
	case i < 0:
		return BtrfsFilesystem{}, unverified("the device is no longer in the pool")
	case target != "" && fs.Devices[i].Path != target:
		return BtrfsFilesystem{}, unverified("it ended without installing %s (see dmesg)", target)
	case fs.Devices[i].Missing && fs.Devices[i].Path == "":
		// 7.1 and later: the kernel finished the replace onto a disk that
		// went away before LinuxIO's cancel reached it (replaceDevice), and
		// from then on writes past an array whenever it recalculates the
		// pool's free space (docs/btrfs.md, Missing disks, Known limits).
		return BtrfsFilesystem{}, unverified("the device is missing from the pool; if its new disk went away during the replace, restart the server before doing anything else with the pool, since the kernel then corrupts its own memory until it is restarted")
	case fs.Devices[i].Missing:
		return BtrfsFilesystem{}, unverified("the new disk %s is not working in the pool", fs.Devices[i].Path)
	}
	readOnly, err := poolReadOnly(mnt)
	if err != nil {
		return BtrfsFilesystem{}, err
	}
	if readOnly {
		return BtrfsFilesystem{}, unverified("the pool went read-only, as when the new disk fails while the replace ends (see dmesg)")
	}
	// The pool holds the new disk when an exclusive open of it is refused; an
	// open that works, or a disk gone, says it does not. Any other failure is
	// a check that could not be made.
	path := fs.Devices[i].Path
	switch err := deviceNotBusy(path); {
	case errors.Is(err, unix.EBUSY):
	case err == nil:
		return BtrfsFilesystem{}, unverified("the pool does not hold the new disk %s: something else can claim it", path)
	case errors.Is(err, os.ErrNotExist), errors.Is(err, unix.ENXIO), errors.Is(err, unix.ENODEV):
		return BtrfsFilesystem{}, unverified("the pool does not hold the new disk %s: %v", path, err)
	default:
		return BtrfsFilesystem{}, fmt.Errorf("check that pool %s holds its new disk %s: %w", uuid, path, err)
	}
	return fs, nil
}

// replaceStateName words a DEV_REPLACE status state.
func replaceStateName(state uint64) string {
	switch state {
	case replaceStateStarted:
		return "running"
	case replaceStateFinished:
		return "finished"
	case replaceStateCanceled:
		return "canceled"
	case replaceStateSuspended:
		return "suspended"
	}
	return "never started"
}

// replaceStatusOf returns the state of the pool's replace, its percent and
// when it started. The state persists, so it may be an earlier replace's end.
func replaceStatusOf(mnt string) (state uint64, pct float64, started time.Time, err error) {
	status := devReplaceArgs{Cmd: replaceCmdStatus}
	if err = fsIoctl(mnt, iocDevReplace, unsafe.Pointer(&status)); err != nil {
		return 0, 0, time.Time{}, fmt.Errorf("replace status: %w", err)
	}
	p := status.Params[:]
	return getU64(p, replaceStatusState), float64(getU64(p, replaceStatusPerMill)) / 10, time.Unix(int64(getU64(p, replaceStatusTimeStarted)), 0), nil
}

// cancelReplace cancels the pool's replace. The ioctl succeeds when there
// is none to cancel, such as one that has not claimed the pool yet, and says
// so in Result (dev-replace.c btrfs_dev_replace_cancel): canceled is then
// false. It succeeds too when the kernel refuses the cancel: ioctl.c
// btrfs_ioctl_dev_replace stores what btrfs_dev_replace_cancel returns in
// Result, a negative errno for a refusal (-EROFS on a read-only pool, seen
// in the test VM on 7.0 after the commit of a cancel aborted; the
// transaction's error for a suspended replace), which is returned as that
// errno, not as a cancel taken.
func cancelReplace(mnt string) (canceled bool, err error) {
	args := devReplaceArgs{Cmd: replaceCmdCancel}
	if err = fsIoctl(mnt, iocDevReplace, unsafe.Pointer(&args)); err != nil {
		return false, err
	}
	if refusal := int64(args.Result); refusal < 0 {
		return false, unix.Errno(-refusal)
	}
	return args.Result != replaceResultNotStarted, nil
}

// replaceSource returns the id of the device the pool's replace copies from,
// read from the replace item of the dev tree (struct btrfs_dev_replace_item,
// src_devid first). The kernel names none once the replace ended, or when a
// degraded mount lacked the source (dev-replace.c btrfs_run_dev_replace).
func replaceSource(mnt string) (id uint64, known bool, err error) {
	key := searchKey{TreeID: devTreeObjectID, MinType: devReplaceKey, MaxType: devReplaceKey, MaxTransid: ^uint64(0)}
	err = treeSearch(mnt, key, func(_ searchHeader, item []byte) {
		if len(item) >= 8 {
			id, known = getU64(item, 0), true
		}
	})
	if err != nil {
		return 0, false, fmt.Errorf("read the replace item: %w", err)
	}
	return id, known && id != ^uint64(0), nil
}

// checkReplaceSource refuses the pool's replace when the kernel says it
// copies from a device other than id: a pool runs one replace at a time, and
// it need not be the one a job is about.
func checkReplaceSource(mnt, uuid string, id int) error {
	src, known, err := replaceSource(mnt)
	switch {
	case err != nil:
		return err
	case known && src != uint64(id):
		return fmt.Errorf("pool %s is replacing device %d, not device %d", uuid, src, id)
	}
	return nil
}

// ResumeReplace follows the replace of device id that the kernel resumed at
// mount after a power loss, reporting progress until it ends. It never starts
// one: the request names the target by path, which a reboot may give to
// another disk. A running replace the kernel says copies from another device
// is refused. A replace already FINISHED counts only when it started no
// earlier than since, the job's start: the state persists, so it may be an
// earlier replace's. While it follows, it cancels the replace when the new
// disk goes away, or is gone already, as Replace does, and returns
// ErrReplaceTargetGone (watchFollowedTarget); on a read-only pool, which
// refuses the cancel, it returns that at once, with the refusal. When ctx
// ends it returns ctx.Err() and sends no cancel of its own: the replace runs
// on, and the caller decides whether to cancel it, unless the follow had
// sent its cancel for a gone disk in the poll before, which the kernel then
// carries out all the same.
//
// The record the job's first run wrote (Replace) learns its target while
// the follow runs, if the first run had not, and is settled as there
// (endReplace) once the replace is over: verified, canceled for a gone disk,
// finished unverified, or lost. It stays in flight while the replace may
// still go on: when ctx ends, the kernel suspended it, or its state could
// not be read.
func ResumeReplace(ctx context.Context, uuid string, id int, since time.Time, report func(float64)) error {
	rec, ok := inFlightReplace(uuid, id, func(r replaceRecord) bool { return r.Started >= since.Unix() })
	mnt, mntErr := mountpointFor(ctx, uuid)
	if ok && mntErr == nil {
		report = rec.learningReport(ctx, uuid, mnt, report)
	}
	err := resumeReplace(ctx, uuid, id, since, report, true)
	over := err == nil || errors.Is(err, ErrReplaceTargetGone) || errors.Is(err, ErrReplaceUnverified) || errors.Is(err, errReplaceLost)
	if !ok || !over || ctx.Err() != nil {
		return err
	}
	return endedFailure(err, mnt, rec.Device, id, endReplace(ctx, uuid, rec, err))
}

// resumeReplace is ResumeReplace; note records the new disk for its devid
// once the finish is checked (noteReplaced), which the automatic rebuild does
// itself after its own check of the disk.
func resumeReplace(ctx context.Context, uuid string, id int, since time.Time, report func(float64), note bool) error {
	mnt, err := mountpointFor(ctx, uuid)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(progressInterval)
	defer ticker.Stop()
	state, pct, started, err := replaceStatusOf(mnt)
	var target *replaceTarget
	if err == nil && state == replaceStateStarted {
		if err = checkReplaceSource(mnt, uuid, id); err != nil {
			return err
		}
		target = watchFollowedTarget(uuid, mnt, id)
	}
	ours := !since.IsZero() && !started.Before(since.Truncate(time.Second)) // the kernel keeps whole seconds
	for err == nil && state == replaceStateStarted {
		ours = true
		target.cancelIfGone()
		if target.refused != nil {
			// A read-only pool takes no cancel, and may never end the
			// replace either: the follow ends here.
			return target.failure(nil)
		}
		report(pct)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		state, pct, _, err = replaceStatusOf(mnt)
	}
	switch {
	case err != nil:
		return err
	case target != nil && target.canceled && state == replaceStateCanceled:
		return target.failure(unix.ECANCELED)
	case target != nil && target.canceled && state != replaceStateFinished:
		return target.failure(fmt.Errorf("the replace %s", replaceStateName(state)))
	case state == replaceStateFinished && ours:
		// The request named the target by a path a reboot may have given to
		// another disk, so the check takes the disk the pool has in the slot.
		// A finish the cancel came too late for is checked the same way,
		// which refuses one onto a missing disk, as after Replace.
		fs, verifyErr := verifyReplaced(ctx, uuid, id, "")
		if verifyErr != nil {
			return verifyErr
		}
		if note {
			noteReplaced(ctx, uuid, id, fs.Devices[slices.IndexFunc(fs.Devices, func(d BtrfsDevice) bool { return d.ID == id })].Path)
		}
		forgetReplacedDisk(ctx, uuid, id)
		return nil
	case state == replaceStateSuspended:
		return fmt.Errorf("the kernel suspended the replace of device %d; remount the pool to continue it", id)
	}
	return fmt.Errorf("the replace of device %d %w", id, errReplaceLost)
}

// errReplaceLost is a replace a follow found ended without it: canceled,
// never started, or finished before the job.
var errReplaceLost = errors.New("did not survive the interruption; start it again")

// CancelReplace cancels the running replace of device id of filesystem uuid;
// the kernel destroys the target and keeps the source. A replace of another
// device is left running.
func CancelReplace(ctx context.Context, uuid string, id int) error {
	mnt, err := mountpointFor(ctx, uuid)
	if err != nil {
		return err
	}
	if err = checkReplaceSource(mnt, uuid, id); err != nil {
		return err
	}
	if _, err = cancelReplace(mnt); err != nil {
		return fmt.Errorf("cancel replace: %w", err)
	}
	return nil
}

// BalanceOptions selects what a balance rewrites: a nil profile keeps the
// current one, DataUsageMax limits data to chunks used at most that percent
// (which frees unallocated space), Soft converts only the chunks not already
// in the target profile, and no option at all balances everything.
type BalanceOptions struct {
	DataProfile     *string
	MetadataProfile *string
	DataUsageMax    *int
	Soft            bool
}

// Balance runs a balance to completion, reporting progress; canceling ctx
// cancels it. Converting metadata converts system chunks with it, as
// btrfs-progs does.
func Balance(ctx context.Context, uuid string, opts BalanceOptions, report func(float64)) error {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return err
	}
	if err = ValidateProfiles(opts.DataProfile, opts.MetadataProfile, len(fs.Devices)); err != nil {
		return err
	}
	if opts.DataUsageMax != nil && (*opts.DataUsageMax < 0 || *opts.DataUsageMax > 100) {
		return fmt.Errorf("usage filter %d is not a percentage", *opts.DataUsageMax)
	}
	// On a pool missing a disk the kernel writes every chunk it moves as
	// single on the disks present (btrfs_reduce_alloc_profile), so only a
	// convert, to a profile they hold, may run there.
	if fs.Degraded && opts.DataProfile == nil && opts.MetadataProfile == nil {
		return fmt.Errorf("pool %s is missing a disk: replace it before balancing, or change the profile to one the present disks hold: %w", uuid, errDiskMissing)
	}
	args := balanceArgsOf(opts)
	err = runBalance(ctx, fs.Mountpoints[0].Mountpoint, &args, report)
	if errors.Is(err, unix.EINPROGRESS) {
		return errors.New("a balance is already running")
	}
	return err
}

// balanceArgsOf is the BALANCE_V2 request for opts, checked by the caller.
func balanceArgsOf(opts BalanceOptions) balanceArgs {
	var args balanceArgs
	convert := uint64(balanceArgsConvert)
	if opts.Soft {
		convert |= balanceArgsSoft
	}
	if opts.DataProfile != nil {
		args.Flags |= balanceData
		args.Data.Flags |= convert
		args.Data.Target = profiles[*opts.DataProfile].flag
	}
	if opts.MetadataProfile != nil {
		args.Flags |= balanceMetadata | balanceSystem
		args.Meta.Flags |= convert
		args.Meta.Target = profiles[*opts.MetadataProfile].flag
		args.Sys = args.Meta
	}
	if opts.DataUsageMax != nil {
		args.Flags |= balanceData
		args.Data.Flags |= balanceArgsUsage
		args.Data.Usage = uint64(*opts.DataUsageMax)
	}
	if args.Flags == 0 {
		args.Flags = balanceData | balanceMetadata | balanceSystem
	}
	return args
}

var (
	// errBalancePaused ends a balance a pause stopped. The kernel keeps it
	// and resumes it at the next mount.
	errBalancePaused = errors.New("balance paused")
	// errBalanceCanceledElsewhere ends a balance canceled by another caller,
	// such as the cancel route, so its job ends canceled, not failed.
	errBalanceCanceledElsewhere = fmt.Errorf("%w: balance canceled", context.Canceled)
)

// runBalance issues BALANCE_V2 with args on mnt and waits for it, reporting
// progress. Canceling ctx cancels a running balance but never a paused one.
func runBalance(ctx context.Context, mnt string, args *balanceArgs, report func(float64)) error {
	done := make(chan error, 1)
	go func() { done <- blockingIoctl(mnt, iocBalanceV2, unsafe.Pointer(args)) }()
	cancel := func() bool {
		cancelRunningBalance(mnt)
		return true // sent once
	}
	err := waitOp(ctx, done, cancel, func() (float64, bool) {
		state, pct, progressErr := balanceProgressOf(mnt)
		return pct, progressErr == nil && state&balanceStateRunning != 0
	}, report)
	// The kernel copies the state back on ECANCELED, saying who stopped it.
	canceled := errors.Is(err, unix.ECANCELED)
	switch {
	case canceled && args.State&balanceStatePauseReq != 0:
		return errBalancePaused
	case canceled && args.State&balanceStateCancelReq != 0 && ctx.Err() == nil:
		return errBalanceCanceledElsewhere
	case canceled:
		return errors.New("balance canceled")
	case err != nil:
		return fmt.Errorf("balance: %w", err)
	}
	return nil
}

// PauseBalance pauses the running balance of filesystem uuid and returns
// once it stopped; the kernel keeps it and resumes it at the next mount. It
// reports whether there was a running balance to pause.
func PauseBalance(ctx context.Context, uuid string) (bool, error) {
	mnt, err := mountpointFor(ctx, uuid)
	if err != nil {
		return false, err
	}
	err = balanceCtl(mnt, balanceCtlPause)
	switch {
	case errors.Is(err, unix.ENOTCONN):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("pause balance: %w", err)
	}
	return true, nil
}

// ResumeBalance continues a balance a shutdown interrupted. It resumes a
// paused one and follows one the kernel resumed at mount. With none, it runs
// the balance again unless this job had paused it: the kernel resumes a
// paused balance at mount, so one that is gone has ended.
func ResumeBalance(ctx context.Context, uuid string, opts BalanceOptions, paused bool, report func(float64)) error {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return err
	}
	// Inventory skips a device it failed to read, which hides a missing one.
	if !fs.HealthKnown {
		return fmt.Errorf("could not read the devices of pool %s", uuid)
	}
	if fs.Degraded {
		return fmt.Errorf("pool %s is degraded; balance not resumed: %w", uuid, errDiskMissing)
	}
	mnt := fs.Mountpoints[0].Mountpoint
	state, _, err := balanceProgressOf(mnt)
	switch {
	case errors.Is(err, unix.ENOTCONN) && paused:
		return nil
	case errors.Is(err, unix.ENOTCONN):
		// The chunks it already converted need no second pass.
		opts.Soft = opts.DataProfile != nil || opts.MetadataProfile != nil
		return Balance(ctx, uuid, opts, report)
	case err != nil:
		return err
	case state&balanceStateRunning != 0:
		return observeBalance(ctx, mnt, report)
	}
	err = runBalance(ctx, mnt, &balanceArgs{Flags: balanceResume}, report)
	if errors.Is(err, unix.EINPROGRESS) { // the kernel resumed it meanwhile
		return observeBalance(ctx, mnt, report)
	}
	return err
}

// observeBalance follows a balance another thread runs, such as the
// kernel's after a mount, until it ends; canceling ctx cancels it.
func observeBalance(ctx context.Context, mnt string, report func(float64)) error {
	ticker := time.NewTicker(progressInterval)
	defer ticker.Stop()
	ctxDone := ctx.Done()
	for {
		select {
		case <-ctxDone:
			ctxDone = nil // cancel once, then wait for the balance to end
			cancelRunningBalance(mnt)
		case <-ticker.C:
			state, pct, err := balanceProgressOf(mnt)
			switch {
			case errors.Is(err, unix.ENOTCONN):
				return ctx.Err() // it finished, or the cancel ended it
			case err != nil:
				return err
			case state&balanceStateRunning == 0:
				return errBalancePaused
			}
			report(pct)
		}
	}
}

// BalanceResult returns the refreshed filesystem once a balance ended,
// checking that the requested profiles are now the only ones.
func BalanceResult(ctx context.Context, uuid string, data, meta *string) (BtrfsFilesystem, error) {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return BtrfsFilesystem{}, err
	}
	for _, want := range []struct {
		kind   string
		target *string
	}{{"data", data}, {"metadata", meta}} {
		if want.target == nil {
			continue
		}
		present := slices.ContainsFunc(fs.Allocation, func(a BtrfsAllocation) bool { return a.Kind == want.kind })
		stale := slices.ContainsFunc(fs.Allocation, func(a BtrfsAllocation) bool { return a.Kind == want.kind && a.Profile != *want.target })
		if !present || stale {
			return BtrfsFilesystem{}, fmt.Errorf("balance ended without converting %s to %s (see dmesg)", want.kind, *want.target)
		}
	}
	return fs, nil
}

// balanceProgressOf reads the kernel's balance state on a mountpoint and how
// far it got: RUNNING while it runs, 0 while paused, ENOTCONN for none.
func balanceProgressOf(mnt string) (state uint64, percent float64, err error) {
	args, err := balanceStatusOf(mnt)
	if err != nil {
		return 0, 0, err
	}
	if args.Stat.Expected > 0 {
		percent = min(100, float64(args.Stat.Completed)*100/float64(args.Stat.Expected))
	}
	return args.State, percent, nil
}

// balanceStatusOf reads the kernel's balance on a mountpoint: its state and
// progress, and the flags and filters it was started with, as the kernel
// keeps them (ioctl.c btrfs_update_ioctl_balance_args); ENOTCONN for none.
func balanceStatusOf(mnt string) (balanceArgs, error) {
	var args balanceArgs
	if err := fsIoctl(mnt, iocBalanceProgress, unsafe.Pointer(&args)); err != nil {
		return balanceArgs{}, fmt.Errorf("balance progress: %w", err)
	}
	return args, nil
}

// cancelRunningBalance cancels the balance on mnt only while it runs and no
// pause is under way: a cancel deletes a paused balance, and a shutdown
// pauses the balance before it cancels the job's context.
func cancelRunningBalance(mnt string) {
	state, _, err := balanceProgressOf(mnt)
	if err == nil && state&(balanceStateRunning|balanceStatePauseReq) == balanceStateRunning {
		err = balanceCtl(mnt, balanceCtlCancel)
	}
	// ENOTCONN: the balance ended before the read or the cancel.
	if err != nil && !errors.Is(err, unix.ENOTCONN) {
		slog.Warn("btrfs balance not canceled", "mountpoint", mnt, "error", err)
	}
}

func balanceCancel(mnt string) error {
	if err := balanceCtl(mnt, balanceCtlCancel); err != nil {
		if errors.Is(err, unix.ENOTCONN) {
			return errors.New("no balance is running")
		}
		return fmt.Errorf("cancel balance: %w", err)
	}
	return nil
}

// BalanceCancel cancels the running balance.
func BalanceCancel(ctx context.Context, uuid string) error {
	mnt, err := mountpointFor(ctx, uuid)
	if err != nil {
		return err
	}
	return balanceCancel(mnt)
}

// GrowDevice resizes device id to the whole block device, as after
// replacing it with a bigger disk.
func GrowDevice(ctx context.Context, uuid string, id int) error {
	fs, err := FindFilesystem(ctx, uuid)
	if err != nil {
		return err
	}
	if !hasDevice(fs, id) {
		return fmt.Errorf("device %d not found in filesystem %s", id, uuid)
	}
	var args volArgs
	copy(args.Name[:], fmt.Sprintf("%d:max", id))
	if err := fsIoctl(fs.Mountpoints[0].Mountpoint, iocResize, unsafe.Pointer(&args)); err != nil {
		return fmt.Errorf("grow device %d: %w", id, err)
	}
	return nil
}

// SetLabel renames the filesystem.
func SetLabel(ctx context.Context, uuid, label string) error {
	if err := ValidateLabel(label); err != nil {
		return err
	}
	mnt, err := mountpointFor(ctx, uuid)
	if err != nil {
		return err
	}
	var buf [labelSize]byte
	copy(buf[:], label)
	return withLabelLock(ctx, func() error {
		if err := fsIoctl(mnt, iocSetFSLabel, unsafe.Pointer(&buf)); err != nil {
			return fmt.Errorf("set label: %w", err)
		}
		return nil
	})
}
