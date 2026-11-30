package btrfs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/scheduledrun"
)

// TestBtrfsAutoRebuildIntegration runs the automatic rebuild's own code path
// (CheckHealth deciding, Rebuild acting, Resync making the pool whole) on the
// test VM's kernel, with the proof's rig: virtio data disks pulled off the
// PCI bus and plugged back, or with LINUXIO_REBUILD_DISKS SCSI disks deleted
// from their SCSI host and scanned back. The disks carry serials, and the
// SCSI disks a WWN (packaging/vm), the identity the rebuild checks. It
// rebuilds a raid1 pool onto its returned disk in the state an older kernel
// keeps a dropped member in and in the state a degraded mount leaves;
// refuses a clone of the member on another disk, by its identity, and two
// disks that both claim the member; replaces the member onto the pool's hot
// spare; and, when the returned disk dies again during the rebuild, keeps
// the record, fails loudly, and lets LinuxIO's own mount erase the disk the
// kernel would otherwise "resume" past every extent, after which a person's
// replace makes the pool whole; the same when the replace is followed by a
// later run rather than watched by the run that started it. On 7.0 with the
// SCSI disks the kernel forces the pool read-only at the disk's delete,
// before the cancel; the record, the way out and LinuxIO's mount are checked
// the same. The first of those legs plugs the returned disk with udev's
// event queue held over an entry an earlier disk left, and the health run
// waits for udev rather than refusing the disk.
func TestBtrfsAutoRebuildIntegration(t *testing.T) {
	if os.Getenv("LINUXIO_RUN_BTRFS_INTEGRATION") != "1" {
		t.Skip("set LINUXIO_RUN_BTRFS_INTEGRATION=1 and run as root")
	}
	if os.Geteuid() != 0 {
		t.Fatal("the btrfs integration test needs root")
	}
	r := newRebuildRig(t, true)
	a := &autoRig{rebuildRig: r}
	oldSpares := SparePath
	SparePath = filepath.Join(r.dir, "spares.json")
	t.Cleanup(func() { SparePath = oldSpares })
	a.requireSerials()
	a.notMissing()
	a.sourcePulled()
	a.missingState()
	a.refusesWhatIsNotTheMember()
	a.ontoTheSpare()
	a.targetDiesMidRebuild(watchedByItsRun)
	a.targetDiesMidRebuild(followedAsItGoes)
	a.targetDiesMidRebuild(goneWhenFollowed)
}

// rebuildWatch is who sees the disk of a rebuild go mid-copy.
type rebuildWatch int

const (
	// watchedByItsRun: the run that started the replace.
	watchedByItsRun rebuildWatch = iota
	// followedAsItGoes: a later run that follows the replace, the disk
	// going while it does (followRebuild).
	followedAsItGoes
	// goneWhenFollowed: a later run that starts following the replace
	// once the disk is gone already.
	goneWhenFollowed
)

func (w rebuildWatch) String() string {
	return [...]string{"dies again", "dies again while followed", "dies again before the follow"}[w]
}

// autoRig is the proof's rig driving the automatic rebuild.
type autoRig struct {
	*rebuildRig
}

// requireSerials skips the test on disks without the WWN or serial the
// rebuild recognises them by: a VM defined before the rig gave the virtio
// disks a serial, until its next make vm-reset. It logs what udev read.
func (a *autoRig) requireSerials() {
	disks, err := wholeDisks()
	a.must("whole disks", err)
	for _, d := range a.disks {
		disk, ok := diskOf(d.dev, disks)
		a.t.Logf("%s: WWN %q, serial %q", d.dev, disk.WWN, disk.Serial)
		if !ok || !disk.named() {
			a.unusable("%s has no WWN or serial (%+v): run make vm-reset, which gives the rig's data disks a serial", d.dev, disk)
		}
	}
}

// fresh zeroes the three disks and forgets what LinuxIO recorded, for a new
// pool.
func (a *autoRig) fresh() {
	a.t.Helper()
	if a.mounted() {
		a.unmount()
	}
	for name, d := range a.disks {
		if d.dev == "" {
			a.must("plug "+name+" back", d.rescan())
		}
		a.must("wipe "+d.dev, zeroSignatures(d.dev))
	}
	for _, path := range []string{PoolStatePath, SparePath, alerts.Path} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			a.t.Fatal(err)
		}
	}
	settle()
}

// health runs the health check and logs what it decided.
func (a *autoRig) health(label string) HealthActions {
	a.t.Helper()
	actions, err := CheckHealth(a.ctx)
	a.must("health run "+label, err)
	st := a.poolState()
	a.t.Logf("health run %s: %+v; record %+v, sighting %+v, refusal %q", label, actions, st.Rebuild, st.Returned, st.RebuildRefusal)
	return actions
}

// rebuildStarts runs two health runs, the first of which must not start the
// rebuild and the second must.
func (a *autoRig) rebuildStarts(label string) {
	a.t.Helper()
	if slices.Contains(a.health(label+", first sighting").Rebuild, a.uuid) {
		a.t.Fatalf("%s: the rebuild started at the first sighting", label)
	}
	if !slices.Contains(a.health(label+", second sighting").Rebuild, a.uuid) {
		a.t.Fatalf("%s: the rebuild did not start at the second sighting", label)
	}
}

// rebuild runs the rebuild unit's work and checks it ended verified.
func (a *autoRig) rebuild(label string) {
	a.t.Helper()
	start := time.Now()
	err := Rebuild(a.ctx, a.uuid, func(float64) {})
	a.t.Logf("%s: Rebuild took %v: %v", label, time.Since(start).Round(time.Millisecond), err)
	a.kernelLog(label + ": rebuild")
	a.must(label+": rebuild", err)
	if st := a.poolState(); st.Rebuild != nil || len(st.Rebuilt) == 0 {
		a.t.Fatalf("%s: state after the rebuild = %+v, want no record and the disk noted rebuilt onto", label, st)
	}
	if obs, ok := a.alert("rebuilt-" + a.uuid); !ok || obs.Severity != alerts.SeverityInfo {
		a.t.Fatalf("%s: rebuilt alert = %+v, %v", label, obs, ok)
	}
}

// resyncWhole has the next health run start the resync, runs it, and checks
// the pool whole, then again after an unmount and a mount.
func (a *autoRig) resyncWhole(label string, ids []int, want map[string]string) {
	a.t.Helper()
	if !slices.Contains(a.health(label+", after the rebuild").Resync, a.uuid) {
		a.t.Fatalf("%s: the health run did not start the resync", label)
	}
	a.must(label+": resync", Resync(a.ctx, a.uuid, nil))
	if st := a.poolState(); st.Degraded {
		a.t.Fatalf("%s: the resync left the episode open: %+v", label, st)
	}
	a.checkWhole(label+": after the rebuild and the resync", ids, want)
	a.unmount()
	for _, d := range a.disks {
		if d.dev != "" {
			if id, err := readIdentity(d.dev); err == nil && id.FSID == a.uuid {
				a.must("register "+d.dev, RegisterDevice(d.dev))
			}
		}
	}
	a.must("mount whole", MountPool(a.ctx, a.disks["vdc"].dev, a.mnt, []string{"noatime"}, false))
	a.checkWhole(label+": after an unmount and mount", ids, want)
}

func (a *autoRig) alert(key string) (alerts.Alert, bool) {
	doc, err := alerts.Load()
	a.must("alerts", err)
	for _, al := range doc.Alerts {
		if al.Key == key {
			return al, true
		}
	}
	return alerts.Alert{}, false
}

// identityOf is the identity udev reads now for dev.
func (a *autoRig) identityOf(dev string) BtrfsSpareDisk {
	a.t.Helper()
	disks, err := wholeDisks()
	a.must("whole disks", err)
	disk, _ := diskOf(dev, disks)
	return disk
}

// notMissing: the disk drops off the bus under the mounted pool, which keeps
// its dead block device (7.0 without btrfs_remove_bdev), and comes back
// under a new name. Two health runs see it, the rebuild erases it, replaces
// devid 2 onto it reading the other mirror and verifies, and the resync
// that follows declares the pool whole.
func (a *autoRig) notMissing() {
	vdc, vdd := a.disks["vdc"], a.disks["vdd"]
	a.fresh()
	a.createPool("raid1", vdc, vdd)
	a.write("before", 4, 32<<20)
	a.writeNocow("nocow.bin", 64<<20)
	serial := a.identityOf(vdd.dev).Serial
	a.health("whole")
	if ids := a.poolState().Identities; len(ids) != 2 || ids[1].Disk.Serial != serial {
		a.t.Fatalf("identities = %+v, want devid 2 recorded as %s", ids, serial)
	}
	_, returned := a.dropout(vdd, 2, "auto: not missing")
	a.rebuildStarts("not missing")
	a.rebuild("not missing")
	a.t.Logf("not missing: the rebuilt disk is %s", returned)
	a.resyncWhole("not missing", []int{1, 2}, raid1)
}

// sourcePulled: the disk the mount names as its source drops out. Since 7.1
// the kernel shows that source as "<missing disk>" (btrfs_show_devname), and
// LinuxIO still finds the pool's mount, by asking the mount, and a member to
// mount its top level by; then it rebuilds devid 1 onto the disk once back.
func (a *autoRig) sourcePulled() {
	vdc, vdd := a.disks["vdc"], a.disks["vdd"]
	a.fresh()
	a.createPool("raid1", vdc, vdd)
	a.write("before", 4, 32<<20)
	a.writeNocow("nocow.bin", 64<<20)
	a.health("whole")
	source := vdc.dev
	_, returned := a.dropout(vdc, 1, "source pulled")
	mounts, err := ListMounts(a.ctx)
	a.must("mounts", err)
	i := slices.IndexFunc(mounts, func(m Mount) bool { return m.Mountpoint == a.mnt })
	if i < 0 || mounts[i].UUID != a.uuid {
		a.t.Fatalf("mounts after %s, the mount's source, was pulled = %+v, want pool %s at %s", source, mounts, a.uuid, a.mnt)
	}
	a.t.Logf("source pulled: %s came back as %s; the mount shows its source as %q", source, returned, mounts[i].Device)
	if mounts[i].Device == missingDiskName {
		device, err := deviceOf(mounts, a.uuid)
		a.must("a member to mount the pool by", err)
		if device != vdd.dev {
			a.t.Fatalf("member to mount the pool by = %s, want %s", device, vdd.dev)
		}
	}
	a.rebuildStarts("source pulled")
	a.rebuild("source pulled")
	a.resyncWhole("source pulled", []int{1, 2}, raid1)
}

// missingState: a degraded mount without the disk, which every kernel calls
// missing; the disk returns and udev's scan names the member by its path.
// The rebuild's forget of the erased disk is refused (EBUSY) and accepted,
// and the resync converts the chunks the degraded mount wrote single.
func (a *autoRig) missingState() {
	vdc, vdd := a.disks["vdc"], a.disks["vdd"]
	a.fresh()
	a.createPool("raid1", vdc, vdd)
	a.write("before", 4, 32<<20)
	a.writeNocow("nocow.bin", 64<<20)
	a.health("whole")
	a.unmount()
	was := vdd.dev
	a.must("forget "+was, controlIoctl(iocForgetDev, was))
	vdd.pull()
	a.must("degraded mount", MountPool(a.ctx, vdc.dev, a.mnt, []string{"noatime"}, true))
	a.write("degraded", 4, 32<<20)
	a.rewriteNocow("nocow.bin", 32<<20, 16<<20)
	a.health("degraded")
	returned := vdd.plug()
	a.t.Logf("missing: %s came back as %s", was, returned)
	a.observe("missing: after the return and udev's scan")
	a.rebuildStarts("missing")
	a.rebuild("missing")
	a.resyncWhole("missing", []int{1, 2}, raid1)
}

// refusesWhatIsNotTheMember: with the member's disk off the bus, a copy of
// its superblocks on another disk (vde, another serial) is refused by its
// identity and left as it is; with the disk back too, two disks claim the
// member and neither is taken; once the copy is gone, the disk is.
func (a *autoRig) refusesWhatIsNotTheMember() {
	vdc, vdd, vde := a.disks["vdc"], a.disks["vdd"], a.disks["vde"]
	a.fresh()
	a.createPool("raid1", vdc, vdd)
	a.write("before", 4, 32<<20)
	a.health("whole")
	copies := a.superblocksOf(vdd.dev)
	vdd.pull()
	a.write("out", 2, 32<<20)
	a.writeSuperblocks(vde.dev, copies)
	settle()
	for i := range 3 {
		if slices.Contains(a.health("clone "+strconv.Itoa(i+1)).Rebuild, a.uuid) {
			a.t.Fatal("the rebuild started onto a clone")
		}
	}
	if obs, ok := a.alert("rebuild-" + a.uuid); !ok || obs.Severity != alerts.SeverityError || !strings.Contains(obs.Message, vde.dev+" is not the disk that was device 2") {
		a.t.Fatalf("rebuild alert = %+v, %v; want the clone refused by its identity", obs, ok)
	}
	if err := Rebuild(a.ctx, a.uuid, func(float64) {}); !scheduledrun.AllReported(err) {
		a.t.Fatalf("Rebuild onto the clone = %v, want a reported refusal", err)
	}
	if id, err := readIdentity(vde.dev); err != nil || id.FSID != a.uuid || id.DevID != 2 {
		a.t.Fatalf("the clone on %s was touched: %+v, %v", vde.dev, id, err)
	}
	returned := vdd.plug()
	if slices.Contains(a.health("clone and disk").Rebuild, a.uuid) {
		a.t.Fatal("the rebuild started with two disks claiming the member")
	}
	if obs, _ := a.alert("rebuild-" + a.uuid); !strings.Contains(obs.Message, "all carry the superblock of device 2") {
		a.t.Fatalf("rebuild alert = %+v, want two disks claiming the member", obs)
	}
	a.must("wipe the clone", zeroSignatures(vde.dev))
	settle()
	a.rebuildStarts("the disk alone")
	a.rebuild("the disk alone")
	a.t.Logf("refusals: rebuilt onto %s", returned)
	a.resyncWhole("refusals", []int{1, 2}, raid1)
}

// superblocksOf reads dev's superblock copies at 64 KiB and 64 MiB.
func (a *autoRig) superblocksOf(dev string) map[int64][]byte {
	a.t.Helper()
	f, err := os.Open(dev)
	a.must("open "+dev, err)
	defer f.Close()
	copies := map[int64][]byte{}
	for _, off := range []int64{superOffset, 64 << 20} {
		b := make([]byte, superSize)
		_, err := f.ReadAt(b, off)
		a.must("read "+dev, err)
		copies[off] = b
	}
	return copies
}

// writeSuperblocks writes copies onto dev at their offsets.
func (a *autoRig) writeSuperblocks(dev string, copies map[int64][]byte) {
	a.t.Helper()
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	a.must("open "+dev, err)
	defer f.Close()
	for off, b := range copies {
		_, err := f.WriteAt(b, off)
		a.must("write "+dev, err)
	}
	a.must("sync "+dev, f.Sync())
}

// ontoTheSpare: the member's disk stays off the bus, and the pool's hot
// spare replaces it at the next health run (delay 0), after which the
// spare is a member and no longer the spare.
func (a *autoRig) ontoTheSpare() {
	vdc, vdd, vde := a.disks["vdc"], a.disks["vdd"], a.disks["vde"]
	a.fresh()
	a.createPool("raid1", vdc, vdd)
	a.write("before", 4, 32<<20)
	a.writeNocow("nocow.bin", 64<<20)
	a.health("whole")
	fs := a.filesystem()
	a.must("set the hot spare", SetSpare(a.ctx, fs, vde.dev, 0))
	vdd.pull()
	a.write("out", 4, 32<<20)
	a.rewriteNocow("nocow.bin", 16<<20, 16<<20)
	if !slices.Contains(a.health("spare").Rebuild, a.uuid) {
		a.t.Fatal("the spare was not used")
	}
	a.rebuild("spare")
	if spares, err := loadSpares(); err != nil || len(spares) != 0 {
		a.t.Fatalf("spares = %+v, %v; want the designation dropped", spares, err)
	}
	if d := a.filesystem().Devices; d[1].Path != vde.dev {
		a.t.Fatalf("devices = %+v, want devid 2 on %s", d, vde.dev)
	}
	a.resyncWhole("spare", []int{1, 2}, raid1)
}

// targetDiesMidRebuild: the returned disk drops out again while the rebuild
// copies onto it. Left alone the kernel copies on and installs the dead
// target: 7.0 then forces the pool read-only, and 7.1 and later finish the
// replace "to <missing disk>" and corrupt their own memory from then on (the
// proof shows both). So the rebuild cancels the replace as soon as it sees
// the disk gone: the kernel destroys the target, the pool stays writable
// with the member missing, and the rebuild keeps its record as failed and
// raises an error. LinuxIO's mount, degraded, then erases the disk, back
// with the replace target's superblock, which the kernel would otherwise
// refuse the mount over. No rebuild is tried onto that disk again; a
// person's replace makes the pool whole, and clears the record. A later run
// that follows the replace rather than the run that started it
// (rebuildCanceledForItsDisk) ends everything the same way, whether the
// disk goes while it follows or is gone when it starts.
func (a *autoRig) targetDiesMidRebuild(watch rebuildWatch) {
	vdd := a.disks["vdd"]
	returned, miscounted := a.rebuildCanceledForItsDisk(watch)

	a.unmount()
	if miscounted {
		// In place of the restart: the kernel forgets every unmounted btrfs
		// device, and with them its count of this pool's writable disks,
		// which would refuse the mount below (EACCES).
		a.must("forget every unmounted btrfs device", controlIoctl(iocForgetDev, ""))
	}
	again := vdd.plug()
	id, err := readIdentity(again)
	a.t.Logf("%s: %s is back as %s: %+v, %v", watch, returned, again, id, err)
	a.mountErasesTheTarget(again)

	// A person replaces the device onto the erased disk.
	err = Replace(a.ctx, a.uuid, 2, again, func(float64) {})
	a.kernelLog(watch.String() + ": a person's replace")
	a.must("a person's replace", err)
	_, err = ReplaceResult(a.ctx, a.uuid, 2, again)
	a.must("a person's replace, checked", err)
	if st := a.poolState(); st.Rebuild != nil {
		a.t.Fatalf("record after a person's replace = %+v, want it cleared", st.Rebuild)
	}
	a.resyncWhole(watch.String(), []int{1, 2}, raid1)
}

// rebuildCanceledForItsDisk starts a rebuild of member 2 onto its returned
// disk and pulls that disk mid-copy: the rebuild cancels its replace, or on
// 7.0 with SCSI disks finds the pool forced read-only first, and fails with
// its record kept (failedForItsDisk). It returns the disk's path as it was
// and whether the failure asks for a restart, as it does where the kernel
// marked the target missing and now miscounts the pool's disks. The leg the
// run that started the replace watches first plugs the returned disk with
// udev's queue held (waitsForUdev).
//
// When a later run follows the replace, the run that started it stops
// watching it at its first progress, as a run that died leaves the kernel
// copying, and the second run follows the replace in the boot it started in
// (followRebuild), from before the pull or from just after it: that one
// sees the disk gone, and cancels and fails as the first would have.
func (a *autoRig) rebuildCanceledForItsDisk(watch rebuildWatch) (returned string, miscounted bool) {
	vdc, vdd := a.disks["vdc"], a.disks["vdd"]
	label := watch.String()
	a.fresh()
	a.createPool("raid1", vdc, vdd)
	a.write("before", 4, 32<<20)
	a.writeNocow("nocow.bin", 64<<20)
	a.health("whole")
	vdd.holdUdev = watch == watchedByItsRun
	_, returned = a.dropout(vdd, 2, label)
	if watch == watchedByItsRun {
		a.waitsForUdev(vdd, label)
	}
	a.rebuildStarts(label)
	speed := filepath.Join(sysFSBtrfs, a.uuid, "devinfo", "2", "scrub_speed_max")
	a.must("throttle the replace", sysWrite(speed, strconv.Itoa(16<<20)))
	done := make(chan error, 1)
	letGo := func() {}
	pull := func() {
		a.waitCopied(2, 96<<20, done)
		a.t.Logf("%s: pulling %s mid-rebuild", label, returned)
		vdd.pull()
	}
	switch watch {
	case watchedByItsRun:
		go func() { done <- Rebuild(a.ctx, a.uuid, func(float64) {}) }()
		pull()
	case followedAsItGoes:
		letGo = a.stopWatchingReplace(label)
		a.followReplace(label, done)
		pull()
	case goneWhenFollowed:
		letGo = a.stopWatchingReplace(label)
		pull()
		a.followReplace(label, done)
	}
	// Still paced, so the copy has not ended when the rebuild looks again.
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Minute):
		a.t.Fatal("the rebuild did not end after its target was pulled")
	}
	letGo()
	_ = sysWrite(speed, "0")
	a.kernelLog(label + ": target pulled")
	a.t.Logf("%s: Rebuild = %v", label, err)
	if !scheduledrun.AllReported(err) {
		a.t.Fatalf("Rebuild with its target pulled = %v, want a reported failure", err)
	}
	return returned, a.failedForItsDisk(watch, returned)
}

// failedForItsDisk checks what the rebuild onto returned, whose disk was
// pulled mid-copy, left: canceled, or, on a kernel that does not mark the
// disk missing, the pool forced read-only before the cancel; its record kept
// as failed, saying the way out when the pool is read-only, which refuses a
// cancel; the rebuild's error alert, no resync, and the health alert's advice
// for a failed rebuild. It returns whether the failure asks for a restart,
// as it does where the kernel marked the target missing and now miscounts
// the pool's disks.
func (a *autoRig) failedForItsDisk(watch rebuildWatch, returned string) bool {
	label := watch.String()
	st := a.poolState()
	readOnly, roErr := poolReadOnly(a.mnt)
	a.must("statfs", roErr)
	state, _, _, statusErr := replaceStatusOf(a.mnt)
	a.must("replace status", statusErr)
	if forced := readOnly && state == replaceStateStarted; forced {
		// 7.0 with the SCSI disks: the disk's delete fails a commit on it and
		// on the member that dropped out, and the kernel forces the pool
		// read-only before the rebuild sees the disk go. The kernel still
		// holds the replace, and its target, which it does not mark missing.
		if replaceTargetMarkedMissing(a.uuid) {
			a.t.Fatalf("%s: the pool forced read-only with the target marked missing, which only 7.1 and later do, and they keep the pool writable", label)
		}
		a.forcedReadOnly(watch, st.Rebuild, returned)
	} else {
		// The cancel removed the kernel's entry for the target, whose mark of
		// it missing would otherwise cancel every later replace at its first
		// poll (cancelIfGone).
		if _, statErr := os.Stat(filepath.Join(sysFSBtrfs, a.uuid, "devinfo", "0")); !errors.Is(statErr, os.ErrNotExist) {
			a.t.Fatalf("%s: the kernel's devinfo/0 after the cancel: %v, want it gone", label, statErr)
		}
		a.canceledForItsDisk(watch, st.Rebuild, returned)
	}
	// Canceled before the kernel could install the dead target. 7.0 still
	// forces the pool read-only: the dead target fails the cancel's commit.
	// A kernel that marked the target missing (7.1) keeps the pool writable
	// and miscounts its disks until it forgets the pool, so the failure
	// asks for a restart.
	miscounted := strings.Contains(st.Rebuild.Failed, "restart the server")
	a.t.Logf("%s: after the failure the pool is read-only %v, replace state %d, a restart asked %v", label, readOnly, state, miscounted)
	if state != replaceStateCanceled && (!readOnly || state != replaceStateStarted) || miscounted && readOnly {
		a.t.Fatalf("after the target was pulled: pool read-only %v, replace state %d; want the replace canceled, or the pool forced read-only, and a writable pool where the kernel marked the target missing", readOnly, state)
	}
	if way := "the pool stays read-only until it is mounted again: unmount it, mount it from the Disks page (Storage → Advanced), then replace device 2"; strings.Contains(st.Rebuild.Failed, way) != readOnly {
		a.t.Fatalf("%s: record = %+v; want the way out said exactly when the pool is read-only (%v)", label, st.Rebuild, readOnly)
	}
	if readOnly {
		// The kernel refuses a cancel on a read-only pool with -EROFS in the
		// ioctl's result, the ioctl itself succeeding (cancelReplace).
		_, cancelErr := cancelReplace(a.mnt)
		a.t.Logf("%s: a cancel on the read-only pool: %v", label, cancelErr)
		if !errors.Is(cancelErr, unix.EROFS) {
			a.t.Fatalf("%s: a cancel on the read-only pool = %v, want EROFS", label, cancelErr)
		}
	}
	if obs, ok := a.alert("rebuild-" + a.uuid); !ok || obs.Severity != alerts.SeverityError {
		a.t.Fatalf("rebuild alert = %+v, %v; want an error", obs, ok)
	}
	if slices.Contains(a.health("after the failure").Resync, a.uuid) {
		a.t.Fatal("the health run started a resync after the failed rebuild")
	}
	if obs, ok := a.alert("health-" + a.uuid); !ok || strings.Contains(obs.Message, "rebuilds the pool onto it") || !strings.Contains(obs.Message, "automatic rebuild of device 2 failed") {
		a.t.Fatalf("health alert = %+v, %v; want the failed rebuild's advice", obs, ok)
	}
	return miscounted
}

// forcedReadOnly checks the record rec of a rebuild onto returned that
// failed because the kernel forced the pool read-only: kept, failed with
// what happened and the way out, which LinuxIO's next mount is. The run that
// started the replace has its ioctl end with EROFS (ErrReplaceReadOnly); a
// run that follows it sees the disk gone and the cancel refused.
func (a *autoRig) forcedReadOnly(watch rebuildWatch, rec *rebuildRecord, returned string) {
	a.t.Helper()
	if rec == nil {
		a.t.Fatalf("%s: no record, want it kept as failed on the pool forced read-only", watch)
	}
	// The run that started the replace mostly has its ioctl end first; a
	// poll that sees the disk gone before that has the cancel refused. A
	// follow has the cancel refused, and the run it took over from, stopped
	// once let go, writes its ioctl's end over that: either is on record.
	ioctl := fmt.Sprintf("the replace of device 2 onto %s failed: replace of device 2: %s", returned, ErrReplaceReadOnly)
	refused := fmt.Sprintf("the replace of device 2 onto %s failed: replace of device 2 onto %s not canceled: %s (the kernel refused the cancel: read-only file system)", returned, returned, ErrReplaceTargetGone)
	next := "when LinuxIO next mounts the pool with " + returned + " connected, it first erases what the replace left on it"
	ended := strings.HasPrefix(rec.Failed, refused) || strings.HasPrefix(rec.Failed, ioctl)
	if !ended || !strings.Contains(rec.Failed, next) {
		a.t.Fatalf("%s: record = %+v, want it failed as %q or %q, saying %q", watch, rec, ioctl, refused, next)
	}
}

// waitsForUdev: the returned disk was plugged with udev's queue held, so
// udev's entry for its device number is not the disk's own but the one a disk
// gone left there, or none. A health run then waits for udev, with no
// refusal, no sighting and no alert, where it read an entry left by a disk
// gone as a disk with no WWN or serial and refused it. udev leaves such an
// entry when the kernel sends a change event for a disk already removed
// (seen on 7.0 and 7.3.4 at the end of a replace from or onto a pulled
// disk); where none was left, the leg writes one of the shape seen.
func (a *autoRig) waitsForUdev(d *rigDisk, label string) {
	a.t.Helper()
	entry, ownLink, err := udevEntry(d.dev)
	a.must("udev entry of "+d.dev, err)
	if ownLink == "" {
		d.releaseUdev()
		a.t.Logf("%s: %s has no disk sequence number to tell an earlier disk's entry by", label, d.dev)
		return
	}
	data, err := os.ReadFile(entry)
	switch {
	case err == nil && !strings.Contains(string(data), ownLink):
		a.t.Logf("%s: udev's entry for %s, unprocessed, is an earlier disk's: %q", label, d.dev, data)
	case errors.Is(err, os.ErrNotExist):
		a.t.Logf("%s: no earlier disk left an entry for %s; writing one", label, d.dev)
		a.must("write an earlier disk's entry", os.WriteFile(entry, []byte("S:disk/by-diskseq/1\nI:30153469\nE:ID_SCSI=1\nE:ID_BUS=scsi\n"), 0o644))
	default:
		d.releaseUdev()
		a.t.Fatalf("%s: udev's entry for %s while its add is held: %q, %v; want an earlier disk's or none", label, d.dev, data, err)
	}
	started := slices.Contains(a.health(label+", udev's queue held").Rebuild, a.uuid)
	st := a.poolState()
	obs, alerted := a.alert("rebuild-" + a.uuid)
	if started || st.RebuildRefusal != "" || st.Returned != nil || alerted {
		d.releaseUdev()
		a.t.Fatalf("%s: with an earlier disk's entry, started %v, refusal %q, sighting %+v, rebuild alert %+v; want the disk waited for, unseen", label, started, st.RebuildRefusal, st.Returned, obs)
	}
	d.releaseUdev()
}

// canceledForItsDisk checks the record rec of a rebuild onto returned that
// failed because the disk went: kept, and failed as the run that started the
// replace fails it. A follow that starts once the kernel marked the disk
// missing (7.1) has no path for it, and says so.
func (a *autoRig) canceledForItsDisk(watch rebuildWatch, rec *rebuildRecord, returned string) {
	a.t.Helper()
	if rec == nil {
		a.t.Fatalf("%s: no record, want it kept as failed on the disk that went away", watch)
	}
	onto := " onto " + returned
	if watch == goneWhenFollowed && strings.Contains(rec.Failed, "restart the server") {
		onto = ""
	}
	if want := fmt.Sprintf("the replace of device 2 onto %s failed: replace of device 2%s canceled: %s", returned, onto, ErrReplaceTargetGone); !strings.HasPrefix(rec.Failed, want) {
		a.t.Fatalf("%s: record = %+v, want it kept as failed on the disk that went away (%s)", watch, rec, want)
	}
}

// followReplace runs the rebuild again while its replace runs, as the next
// run after one that died does, and waits until it follows the replace,
// which it reports on its first progress; done gets its end.
func (a *autoRig) followReplace(label string, done chan<- error) {
	a.t.Helper()
	reported, ended := make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		err := Rebuild(a.ctx, a.uuid, func(float64) { once.Do(func() { close(reported) }) })
		ended <- err
		done <- err
	}()
	select {
	case <-reported:
	case err := <-ended:
		select {
		case <-reported: // it followed, and ended already
		default:
			// A follow on a pool the kernel forced read-only (7.0) sends its
			// cancel, which the pool refuses, and ends at once.
			readOnly, roErr := poolReadOnly(a.mnt)
			if roErr != nil || !readOnly || !strings.Contains(err.Error(), "the kernel refused the cancel: read-only file system") {
				a.t.Fatalf("%s: the second run ended without following the replace: %v", label, err)
			}
			a.t.Logf("%s: the second run ended at once on the read-only pool: %v", label, err)
		}
	case <-time.After(time.Minute):
		a.t.Fatalf("%s: the second run did not follow the replace within a minute", label)
	}
}

// stopWatchingReplace runs the rebuild the health run started, which writes
// its record, erases the disk and starts the replace, and holds it at its
// first progress, from where its own watch of the disk no longer runs: the
// kernel copies on as after a run that died. letGo lets the run go on with
// its context ended, as a stopped one, which leaves a failure on record as
// it is, and waits for it to end; the test's cleanup does so too.
func (a *autoRig) stopWatchingReplace(label string) (letGo func()) {
	ctx, stop := context.WithCancel(a.ctx)
	held, release := make(chan struct{}), make(chan struct{})
	var holdOnce, letGoOnce sync.Once
	ended := make(chan error, 1)
	go func() {
		ended <- Rebuild(ctx, a.uuid, func(float64) {
			holdOnce.Do(func() {
				close(held)
				<-release
			})
		})
	}()
	letGo = func() {
		letGoOnce.Do(func() {
			stop()
			close(release)
			a.t.Logf("%s: the run that started the replace ended: %v", label, <-ended)
		})
	}
	a.t.Cleanup(letGo)
	select {
	case <-held:
	case err := <-ended:
		ended <- err // for letGo
		a.t.Fatalf("%s: the rebuild ended before its replace copied: %v", label, err)
	case <-time.After(time.Minute):
		a.t.Fatalf("%s: the rebuild's replace did not start within a minute", label)
	}
	a.t.Logf("%s: the run that started the replace no longer watches it", label)
	return letGo
}

// mountErasesTheTarget mounts the pool as LinuxIO does with a failed rebuild
// on record: the disk, back as again with the replace target's superblock,
// is erased first, the pool mounts degraded with no replace left running,
// and the rebuild is not tried onto that disk again.
func (a *autoRig) mountErasesTheTarget(again string) {
	pools, err := FindOfflinePools(a.ctx, BlockDevices())
	a.must("offline pools", err)
	i := slices.IndexFunc(pools, func(p BtrfsOfflinePool) bool { return p.UUID == a.uuid })
	if i < 0 {
		a.t.Fatalf("offline pools = %+v, want %s", pools, a.uuid)
	}
	a.t.Logf("dies again: offline pool %+v", pools[i])
	a.must("LinuxIO's mount", MountOfflinePool(a.ctx, pools[i], a.mnt, []string{"noatime"}, true))
	a.kernelLog("dies again: LinuxIO's degraded mount")
	if erased, idErr := readIdentity(again); idErr != nil || len(erased.Copies) != 0 {
		a.t.Fatalf("%s still carries superblocks after LinuxIO's mount: %+v, %v", again, erased, idErr)
	}
	state, pct, _, err := replaceStatusOf(a.mnt)
	a.t.Logf("dies again: replace status after the mount: state %d at %.1f%%, %v", state, pct, err)
	if err != nil || state != replaceStateCanceled {
		a.t.Fatalf("replace state %d after LinuxIO's mount (%v), want it still canceled", state, err)
	}
	if fs := a.filesystem(); !slices.ContainsFunc(fs.Devices, func(d BtrfsDevice) bool { return d.ID == 2 && d.Missing }) {
		a.t.Fatalf("devices after LinuxIO's mount = %+v, want device 2 missing", fs.Devices)
	}
	if st := a.poolState(); st.Rebuild == nil || st.Rebuild.Failed == "" {
		a.t.Fatalf("record after the mount = %+v, want it still failed", st.Rebuild)
	}
	if slices.Contains(a.health("after LinuxIO's mount").Rebuild, a.uuid) {
		a.t.Fatal("the rebuild was tried again onto the disk that failed")
	}
}
