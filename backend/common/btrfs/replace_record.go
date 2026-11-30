package btrfs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A replace from the pool details keeps a record, as the automatic rebuild
// does (rebuild.go), so that LinuxIO's next mount of the pool can handle a
// new disk that went away mid-copy and comes back. That disk carries the
// replace target's superblock (devid 0; seen in the test VM on 7.0 and
// 7.3.4): the kernel blanks a target only while it can still reach it
// (dev-replace.c btrfs_destroy_dev_replace_tgtdev at a cancel or a failure;
// at a finish it rewrites it as the member). With it connected, a mount of
// the pool fails with EUCLEAN when the replace item the last commit wrote
// says finished or canceled ("replace without active item", dev-replace.c
// btrfs_init_dev_replace), and a read-write one continues the replace onto
// the disk from the item's cursor when it still says started, leaving the
// disk's stale copies below the cursor. After LinuxIO's cancel it still says
// started (seen on 7.0, whose cancel commit fails when the source is missing
// too, and on 7.3.4, unmounted right after; docs/btrfs.md, Missing disks).
// So the record is kept, marked, when the replace ended that way, and
// LinuxIO's mount erases the disk's superblock first (eraseUnverifiedTarget)
// while the pool still holds the copy the target was made from, mounts
// without it, degraded, and cancels the replace the kernel then suspends
// (settleUnfinishedReplaces).
//
// The health run's rebuild decision never reads these records, so nothing
// resumes, restarts, alerts on or shows a rebuild for them, and a rebuild's
// record and these can be on file together; its offline alert of an
// unmounted pool says what the mount would refuse (refusal).

// replaceRecord is a replace from the pool details of device ID onto the
// disk Disk, written before the replace starts. While Ended is empty the job
// that started the replace follows it, after a power loss too, and nothing
// acts on the record: a mount then finds a healthy target the kernel
// continues the replace onto. Ended says why the replace ended with Disk
// possibly still carrying its target's superblock; LinuxIO's mount of the
// pool then erases that superblock (planUnverifiedErase).
type replaceRecord struct {
	ID uint64 `json:"id"`
	// Disk is the new disk's hardware identity, which LinuxIO's mount finds
	// it by; Device its node when the replace started.
	Disk    BtrfsSpareDisk `json:"disk"`
	Device  string         `json:"device"`
	Started int64          `json:"started"`
	// Avoided is set when the member was missing when the replace started:
	// the copy came from the other disks. A member present but read around
	// (Replace's avoid) is not: the kernel still reads it for a chunk whose
	// only copy is there.
	Avoided bool `json:"avoided,omitzero"`
	// Prior is the start time the kernel reported for the pool's last replace
	// when the record was written, 0 for none: a replace whose start time
	// differs started after the record, whatever the clock did.
	Prior int64 `json:"prior,omitzero"`
	// Target is the device UUID the kernel gave the replace's target, and
	// ReplaceStarted the start time it gave the replace, both read once the
	// replace runs (learnTarget). Without them the record erases nothing.
	Target         string `json:"target,omitzero"`
	ReplaceStarted int64  `json:"replaceStarted,omitzero"`
	Ended          string `json:"ended,omitzero"`
}

// ours reports whether the pool's replace, which the kernel says started at
// started, is one started after the record rec was written.
func (rec replaceRecord) ours(started time.Time) bool {
	return started.Unix() != rec.Prior
}

// mine reports whether r is the record rec, which a write may have changed.
func (rec replaceRecord) mine(r replaceRecord) bool {
	return r.ID == rec.ID && r.Started == rec.Started
}

// recordReplace writes the record of a replace from the pool details of
// member m of the mounted pool fs onto newDevice, before the replace starts,
// and returns it; avoided says member m is missing. A new disk
// that is no whole disk udev reports with a WWN or serial, or whose identity
// another connected disk shares, gets none (ok false): LinuxIO's mount could
// not tell it by its identity, so the record would never erase anything, and
// one shared would refuse its mounts.
func recordReplace(ctx context.Context, fs BtrfsFilesystem, m BtrfsDevice, newDevice string, avoided bool) (rec replaceRecord, ok bool, err error) {
	disks, err := wholeDisks()
	if err != nil {
		return rec, false, err
	}
	disk, _ := diskOf(newDevice, disks)
	if _, n := findDisk(disk, disks); !disk.named() || n != 1 {
		return rec, false, nil
	}
	_, _, prior, err := replaceStatusOf(fs.Mountpoints[0].Mountpoint)
	if err != nil {
		return rec, false, err
	}
	rec = replaceRecord{ID: uint64(m.ID), Disk: disk, Device: newDevice, Started: time.Now().Unix(), Avoided: avoided, Prior: prior.Unix()}
	err = updatePoolStates(ctx, func(s map[string]poolState) {
		state := s[fs.UUID]
		state.Replaces = append(state.Replaces, rec)
		s[fs.UUID] = state
	})
	if err != nil {
		return rec, false, fmt.Errorf("record the replace of device %d of pool %s onto %s: %w", m.ID, fs.UUID, newDevice, err)
	}
	return rec, true, nil
}

// learnTarget records, while the replace of rec runs on the pool mounted at
// mnt, the device UUID the kernel gave its target (DEV_INFO of devid 0,
// which the target's own superblock carries as its dev_item UUID) and the
// start time it gave the replace, and reports whether it did. Called at each
// progress report until it has, so the write waits at most learnWait for the
// state's lock, and a job that is stopping still makes it.
func (rec replaceRecord) learnTarget(ctx context.Context, uuid, mnt string) bool {
	state, _, started, err := replaceStatusOf(mnt)
	if err != nil || state != replaceStateStarted || !rec.ours(started) {
		return false
	}
	target, ok, err := replaceTargetUUID(mnt)
	if err != nil || !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), learnWait)
	defer cancel()
	err = updatePoolStates(ctx, func(s map[string]poolState) {
		st := s[uuid]
		if i := slices.IndexFunc(st.Replaces, rec.mine); i >= 0 {
			st.Replaces[i].Target, st.Replaces[i].ReplaceStarted = target, started.Unix()
		}
		s[uuid] = st
	})
	if err != nil {
		slog.Warn("failed to record the target of a btrfs replace", "uuid", uuid, "devid", rec.ID, "error", err)
		return false
	}
	return true
}

// learnWait bounds learnTarget's wait for the state's lock, which it takes
// from inside the replace's progress poll: the poll's next look at the
// target (cancelIfGone) is held up by at most this, and a later report tries
// again.
const learnWait = time.Second

// replaceTargetUUID returns the device UUID of the target of the replace of
// the pool mounted at mnt (DEV_INFO of devid 0), and whether the kernel has
// a target with one.
func replaceTargetUUID(mnt string) (string, bool, error) {
	info := devInfoArgs{DevID: replaceTargetDevID}
	if err := fsIoctl(mnt, iocDevInfo, unsafe.Pointer(&info)); errors.Is(err, unix.ENODEV) {
		return "", false, nil
	} else if err != nil {
		return "", false, fmt.Errorf("device info of the replace target: %w", err)
	}
	if info.UUID == ([16]byte{}) {
		return "", false, nil
	}
	return formatUUID(info.UUID[:]), true, nil
}

// learningReport wraps report so that it learns rec's target at the first
// report it can (learnTarget).
func (rec replaceRecord) learningReport(ctx context.Context, uuid, mnt string, report func(float64)) func(float64) {
	learned := rec.Target != ""
	return func(pct float64) {
		if !learned {
			learned = rec.learnTarget(ctx, uuid, mnt)
		}
		report(pct)
	}
}

// inFlightReplace returns the newest record of pool uuid still in flight for
// device id that matches, and whether there is one.
func inFlightReplace(uuid string, id int, match func(replaceRecord) bool) (replaceRecord, bool) {
	states, err := loadPoolStates()
	if err != nil {
		slog.Warn("failed to read the btrfs pool state", "path", PoolStatePath, "error", err)
		return replaceRecord{}, false
	}
	recs := states[uuid].Replaces
	for _, rec := range slices.Backward(recs) {
		if r := rec; r.ID == uint64(id) && r.Ended == "" && match(r) {
			return r, true
		}
	}
	return replaceRecord{}, false
}

// endReplace settles the record rec of a replace from the pool details of
// pool uuid once its job is done with it, err being how the job ended (nil:
// the new disk verified in the pool). It reports whether the record stays,
// marked, with its target learned, so that LinuxIO's next mount of the pool
// acts on it.
//
// A replace the kernel still holds as running or suspended is not over, as
// after a remount read-only mid-copy, which suspends it and ends the ioctl
// with success: the record stays in flight. One whose ioctl ended with EROFS
// while the kernel still holds it as started is over all the same
// (ErrReplaceReadOnly): the kernel forced the pool read-only mid-copy, so the
// replace goes no further in this mount, and a mount with the disk back would
// continue it onto the disk past the writes the disk missed (seen in the test
// VM on 7.0: a read-only scrub then found tree blocks the disk never got).
// Otherwise the record goes when
// the new disk is known not to carry the replace's target superblock:
// verified in the pool, never written because the kernel never started the
// replace, or connected and read without it, as a cancel or a failure
// leaves a disk the kernel could still reach. Every other record of that
// disk goes with it, unless the kernel never started this replace. It stays,
// marked with err, when the new disk went away (ErrReplaceTargetGone, the
// cancel taken or refused), when the kernel forced the pool read-only
// mid-copy (ErrReplaceReadOnly), when the kernel finished the replace and the
// check after it failed (ErrReplaceUnverified, which a finish onto a disk
// that went away is), and when the replace ended otherwise and the disk
// could not be read clean. A marked record replaces the other records of the
// disk, whose superblock is this replace's now. A failure to write the state
// is logged: the job returns its own error.
func endReplace(ctx context.Context, uuid string, rec replaceRecord, err error) bool {
	ctx = context.WithoutCancel(ctx) // the job may be stopping
	ended, neverStarted := "", false
	switch {
	case err == nil:
	case errors.Is(err, ErrReplaceTargetGone):
		ended = err.Error()
	default:
		state, started, known := kernelReplace(ctx, uuid)
		switch {
		case known && rec.ours(started) && state == replaceStateStarted && errors.Is(err, ErrReplaceReadOnly):
			ended = err.Error()
		case known && rec.ours(started) && (state == replaceStateStarted || state == replaceStateSuspended):
			return false
		case known && !rec.ours(started):
			neverStarted = true
		case errors.Is(err, ErrReplaceUnverified), !rec.diskClean(uuid):
			ended = err.Error()
		}
	}
	sameDisk := func(r replaceRecord) bool { return r.Disk.matches(rec.Disk) }
	kept, acted := false, false
	writeErr := updatePoolStates(ctx, func(s map[string]poolState) {
		state := s[uuid]
		switch i := slices.IndexFunc(state.Replaces, rec.mine); {
		case ended != "" && i >= 0:
			state.Replaces[i].Ended, kept, acted = ended, true, state.Replaces[i].Target != ""
			state.Replaces = slices.DeleteFunc(state.Replaces, func(r replaceRecord) bool { return !rec.mine(r) && sameDisk(r) })
		case ended != "":
			// Cleared meanwhile, as by a verified replace onto the disk.
		case neverStarted:
			state.Replaces = slices.DeleteFunc(state.Replaces, rec.mine)
		default:
			state.Replaces = slices.DeleteFunc(state.Replaces, func(r replaceRecord) bool { return rec.mine(r) || sameDisk(r) })
		}
		s[uuid] = state
	})
	if writeErr != nil {
		slog.Warn("failed to record the end of a btrfs replace", "uuid", uuid, "devid", rec.ID, "device", rec.Device, "error", writeErr)
		return false
	}
	if kept {
		slog.Debug("kept the record of an unfinished btrfs replace for the pool's next mount", "uuid", uuid, "devid", rec.ID, "device", rec.Device, "targetKnown", acted)
	}
	return acted
}

// kernelReplace returns the state and start time of the last replace of
// pool uuid as the kernel reports it, and whether it could be read.
func kernelReplace(ctx context.Context, uuid string) (state uint64, started time.Time, known bool) {
	mnt, err := mountpointFor(ctx, uuid)
	if err != nil {
		return 0, time.Time{}, false
	}
	state, _, started, err = replaceStatusOf(mnt)
	return state, started, err == nil
}

// diskClean reports whether rec's disk is connected, the one disk with its
// identity, and carries no superblock of pool uuid's replace target that may
// be rec's: none at all, as the kernel's cancel and LinuxIO's erase leave it
// (both zero the magic), a member's after a finish, or the target of another
// replace (another device UUID than rec's known target).
func (rec replaceRecord) diskClean(uuid string) bool {
	disks, err := wholeDisks()
	if err != nil {
		return false
	}
	device, n := findDisk(rec.Disk, disks)
	if n != 1 {
		return false
	}
	sb, err := readSuperblock(device)
	if err != nil {
		return errors.Is(err, errNotBtrfs)
	}
	return sb.UUID != uuid || sb.DevID != replaceTargetDevID || rec.Target != "" && sb.DevUUID != rec.Target
}
