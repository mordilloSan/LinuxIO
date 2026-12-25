package btrfs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestBtrfsReplaceReadOnlyIntegration stages, on scsi_debug disks, what a
// kernel that does not mark a disk gone missing (7.0 as Ubuntu builds it,
// without CONFIG_BTRFS_EXPERIMENTAL's btrfs_remove_bdev) does when the new
// disk of a replace drops off its SCSI host while the member it replaces is
// dropped out too: the member's dead block device fails every commit's
// superblock write, the commit that the delete's own sync makes
// (del_gendisk, before the disk's sysfs node goes) fails on the new disk as
// well, and write_all_supers, which tolerates one failure in a pool of two,
// forces the pool read-only. The replace ends with EROFS before LinuxIO's
// watch can cancel it. LinuxIO keeps the replace's record, marked, and says
// the way out; its next mount, with the disk back carrying the replace
// target's superblock, erases that disk first, mounts the pool degraded and
// cancels the replace the kernel suspends, every file intact; a replace onto
// the erased disk then makes the pool whole, and it scrubs clean. On a
// kernel that marks the dropped member missing the pool stays writable and
// the test skips: the VM's SCSI legs cover that (docs/btrfs.md, Missing
// disks). Run it with `make test-btrfs-integration`.
func TestBtrfsReplaceReadOnlyIntegration(t *testing.T) {
	if os.Getenv("LINUXIO_RUN_BTRFS_INTEGRATION") != "1" {
		t.Skip("set LINUXIO_RUN_BTRFS_INTEGRATION=1 and run as root")
	}
	if os.Geteuid() != 0 {
		t.Fatal("the btrfs integration test needs root")
	}
	t.Setenv("TMPDIR", "/var/tmp")
	dir := t.TempDir()
	stubStatePaths(t, dir)
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil {
		t.Fatal(err)
	}
	t.Logf("kernel %s", unix.ByteSliceToString(uts.Release[:]))

	p := &dropoutPool{itPool: &itPool{t: t, ctx: t.Context(), mnt: filepath.Join(dir, "mnt")}, files: map[string][32]byte{}}
	p.a = newLoopDisk(t, filepath.Join(dir, "a.img"), 1<<30)
	disks := newSCSIDisks(t, 2, 512)
	p.s = disks[0]
	target := disks[1]
	p.cleanUpDisks(disks)
	uuid, err := CreatePool(p.ctx, "linuxio-replace-ro", "raid1", "raid1", []string{p.a.dev, p.s.dev}, true, nil, nil)
	p.must("create pool", err)
	p.uuid = uuid
	p.must("mount", MountPool(p.ctx, p.a.dev, p.mnt, []string{"noatime"}, false))
	p.write("before", 4)
	p.health("of the whole pool")

	// Member 2 drops out: 7.0 keeps its dead block device, writable.
	p.s.unplug()
	devinfo := func(id int, attr string) string {
		b, readErr := os.ReadFile(filepath.Join(sysFSBtrfs, p.uuid, "devinfo", strconv.Itoa(id), attr))
		if readErr != nil {
			return readErr.Error()
		}
		return strings.TrimSpace(string(b))
	}
	if devinfo(2, "missing") == "1" {
		t.Skip("this kernel marks a disk that went away missing, and the pool stays writable when the new disk of a replace goes too; the VM's SCSI legs cover it")
	}
	p.write("dropout", 4)

	rec := p.replaceUntilReadOnly(target)

	// LinuxIO's next mount, with the disk back carrying the target's
	// superblock, erases it first.
	p.must("unmount", unix.Unmount(p.mnt, 0))
	p.mountErasesTarget(target, rec)

	// A person's replace onto the erased disk makes the pool whole.
	p.must("a person's replace", Replace(p.ctx, p.uuid, 2, target.dev, func(float64) {}))
	_, err = ReplaceResult(p.ctx, p.uuid, 2, target.dev)
	p.must("a person's replace, checked", err)
	status, err := ScrubFrom(p.ctx, p.uuid, "", func(BtrfsScrubStatus) {})
	if err != nil || status.ErrorCount != 0 {
		t.Fatalf("scrub of the pool made whole = %+v, %v; want no errors", status, err)
	}
	p.verify("after a person's replace")
}

// replaceUntilReadOnly replaces member 2 onto target, paced so it still
// copies when target goes, deletes target once the record learned the
// replace's target, and checks that the kernel forced the pool read-only
// with the replace held started or canceled, that the record stays, marked,
// and that the failure says the next mount's erase and the way out. It
// returns the record as the replace ran.
func (p *dropoutPool) replaceUntilReadOnly(target *scsiDisk) replaceRecord {
	t := p.t
	speed := filepath.Join(sysFSBtrfs, p.uuid, "devinfo", "2", "scrub_speed_max")
	p.must("pace the replace", sysWrite(speed, strconv.Itoa(8<<20)))
	defer func() { _ = sysWrite(speed, "0") }()
	onto := target.dev
	done := make(chan error, 1)
	go func() { done <- Replace(p.ctx, p.uuid, 2, onto, func(float64) {}) }()
	var rec replaceRecord
	waitFor(t, "the replace to learn its target and copy 24 MiB", 2*time.Minute, func() bool {
		select {
		case early := <-done:
			t.Fatalf("the paced replace ended before its disk went: %v", early)
		default:
		}
		recs := p.state().Replaces
		progress, running, progressErr := deviceScrubProgress(p.mnt, 2)
		if len(recs) != 1 || recs[0].Target == "" || progressErr != nil || !running {
			return false
		}
		rec = recs[0]
		return progress.DataBytesScrubbed+progress.TreeBytesScrubbed >= 24<<20
	})
	target.unplug()
	var replaceErr error
	select {
	case replaceErr = <-done:
	case <-time.After(5 * time.Minute):
		t.Fatal("the replace did not end after its disk went")
	}
	readOnly, err := poolReadOnly(p.mnt)
	p.must("statfs", err)
	state, _, _, err := replaceStatusOf(p.mnt)
	p.must("replace status", err)
	t.Logf("Replace = %v; the pool read-only %v, the replace state %d", replaceErr, readOnly, state)
	forced := errors.Is(replaceErr, ErrReplaceReadOnly) || errors.Is(replaceErr, ErrReplaceTargetGone) && errors.Is(replaceErr, unix.EROFS)
	// 7.0 fails the replace with EROFS and holds it started; on 6.12 (Debian
	// 13) LinuxIO's cancel goes through and the pool is read-only all the same.
	canceled := state == replaceStateCanceled && errors.Is(replaceErr, ErrReplaceTargetGone)
	if !readOnly || !canceled && (!forced || state != replaceStateStarted) {
		t.Fatalf("Replace = %v, the pool read-only %v, the replace state %d; want the pool forced read-only with the replace held started or canceled", replaceErr, readOnly, state)
	}
	for _, said := range []string{"LinuxIO keeps a record of that disk", "the pool stays read-only until it is mounted again: unmount it, mount it from the Disks page (Storage → Advanced), then replace device 2"} {
		if !strings.Contains(replaceErr.Error(), said) {
			t.Fatalf("Replace = %v, want it to say %q", replaceErr, said)
		}
	}
	if recs := p.state().Replaces; len(recs) != 1 || recs[0].Ended == "" || recs[0].Target != rec.Target {
		t.Fatalf("records = %+v, want the replace kept, marked, with its target %s", recs, rec.Target)
	}
	return rec
}

// mountErasesTarget plugs target back, carrying the target superblock of
// the replace on record rec, and mounts the pool as LinuxIO does: the disk
// is erased first, the pool mounts degraded and writable, the replace the
// kernel suspended is canceled, the record goes, and every file reads back.
func (p *dropoutPool) mountErasesTarget(target *scsiDisk, rec replaceRecord) {
	t := p.t
	target.plug()
	id, err := readIdentity(target.dev)
	if err != nil || id.FSID != p.uuid || id.DevID != replaceTargetDevID || id.DevUUID != rec.Target {
		t.Fatalf("the replace's disk is back as %s carrying %+v (%v), want the replace target's superblock of device UUID %s", target.dev, id, err, rec.Target)
	}
	pools, err := FindOfflinePools(p.ctx, []string{p.a.dev, target.dev})
	if err != nil || len(pools) != 1 {
		t.Fatalf("offline pools = %+v, %v", pools, err)
	}
	p.must("LinuxIO's mount", MountOfflinePool(p.ctx, pools[0], p.mnt, []string{"noatime"}, false))
	if id, err = readIdentity(target.dev); err != nil || len(id.Copies) != 0 {
		t.Fatalf("%s after LinuxIO's mount carries %+v, %v; want it erased", target.dev, id, err)
	}
	if state, _, _, statusErr := replaceStatusOf(p.mnt); statusErr != nil || state != replaceStateCanceled {
		t.Fatalf("replace state after LinuxIO's mount = %d, %v; want canceled", state, statusErr)
	}
	if readOnly, roErr := poolReadOnly(p.mnt); roErr != nil || readOnly {
		t.Fatalf("the pool after LinuxIO's mount read-only %v, %v; want it writable", readOnly, roErr)
	}
	if recs := p.state().Replaces; len(recs) != 0 {
		t.Fatalf("records after LinuxIO's mount = %+v, want none", recs)
	}
	p.verify("after LinuxIO's mount")
}

// cleanUpDisks has the test's cleanup, which runs before the disks go since
// it is registered after them, unmount the pool, scan every disk left
// deleted back so the kernel's entry for it can be forgotten by its path,
// and forget the loop disk and those: no path is ever empty, which would
// make the kernel forget every unmounted btrfs device of the host.
func (p *dropoutPool) cleanUpDisks(disks []*scsiDisk) {
	t := p.t
	t.Cleanup(func() {
		_ = unix.Unmount(p.mnt, 0)
		devs := []string{p.a.dev}
		for _, d := range disks {
			if d.dev == "" {
				if err := os.WriteFile(d.scan, []byte("- - -"), 0o200); err != nil {
					t.Errorf("scan a deleted disk back: %v", err)
				} else if err = d.lookup(); err != nil {
					t.Errorf("scan a deleted disk back: %v", err)
				}
			}
			devs = append(devs, d.dev)
		}
		_ = exec.Command("udevadm", "settle").Run()
		for _, dev := range devs {
			if dev != "" {
				_ = controlIoctl(iocForgetDev, dev)
			}
		}
	})
}

// verify reads every file back from the disks, not the page cache.
func (p *dropoutPool) verify(label string) {
	p.t.Helper()
	unix.Sync()
	p.must("drop caches", sysWrite("/proc/sys/vm/drop_caches", "3"))
	for name, want := range p.files {
		if digest(p.t, filepath.Join(p.mnt, name)) != want {
			p.t.Fatalf("%s: %s reads back wrong", label, name)
		}
	}
	p.t.Logf("%s: %d files read back right", label, len(p.files))
}
