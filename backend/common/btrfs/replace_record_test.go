package btrfs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The record of a replace from the pool details: written before the replace
// starts, settled by how the replace ended, and acted on by LinuxIO's mount
// only once the replace ended with its new disk possibly carrying the
// replace target's superblock, and only while the pool still holds the copy
// the target was made from.

// sdDisk and seDisk are the identities of the new disks sdd (serial SD) and
// sde (serial SE) the replaces of these tests go onto.
var (
	sdDisk = BtrfsSpareDisk{Serial: "SD", SizeBytes: rebuildDiskBytes}
	seDisk = BtrfsSpareDisk{Serial: "SE", SizeBytes: rebuildDiskBytes}
)

// replaceOnto is the record of a replace of device 2, read from it, onto
// device, whose disk is disk, recorded at started, whose target the kernel
// gave the device UUID target and the start time started+10, ended for why
// ("" in flight). The kernel's last replace before it started at second 1.
func replaceOnto(device string, disk BtrfsSpareDisk, target string, started int64, why string) replaceRecord {
	return replaceRecord{ID: 2, Disk: disk, Device: device, Started: started, Prior: 1, Target: target, ReplaceStarted: started + 10, Ended: why}
}

// handTarget is the superblock of the pool's replace target at gen that a
// replace by hand wrote, with a device UUID no record has.
func handTarget(gen uint64) Superblock {
	sb := targetSuper(gen)
	sb.DevUUID = devUUID(7)
	return sb
}

// setReplaces puts recs on record for the pool, in place of any.
func (h *rebuildHost) setReplaces(recs ...replaceRecord) {
	h.t.Helper()
	if err := updatePoolStates(context.Background(), func(s map[string]poolState) {
		st := s[dataUUID]
		st.Replaces = recs
		s[dataUUID] = st
	}); err != nil {
		h.t.Fatal(err)
	}
}

// scanSeesErases has the scan stop reading a device's superblock once
// LinuxIO's erase has the kernel forget it, as the real scan does once the
// magic is zeroed.
func (h *rebuildHost) scanSeesErases() {
	h.whenErased = func(device string) {
		h.mu.Lock()
		delete(h.supers, device)
		h.mu.Unlock()
	}
}

// targetLink links /dev/name under the pool's devices to a file of its own,
// as the kernel links a replace's target while it copies, and returns the
// file, whose removal leaves the link reaching nothing.
func (h *rebuildHost) targetLink(name string) string {
	h.t.Helper()
	disk := filepath.Join(h.t.TempDir(), name)
	h.write(disk, "")
	link := filepath.Join(sysFSBtrfs, dataUUID, "devices", name)
	if err := os.RemoveAll(link); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Symlink(disk, link); err != nil {
		h.t.Fatal(err)
	}
	return disk
}

// waitCanceled is a replace that copies until the kernel's cancel, which
// leaves the target as left does.
func (h *rebuildHost) waitCanceled(left func()) {
	h.k.replaceCancel = func() uint64 {
		left()
		h.replace.Store(replaceStateCanceled)
		return 0
	}
	h.onReplace = func(string) error {
		h.setSuper("/dev/sdd", targetSuper(100))
		h.replace.Store(replaceStateStarted)
		select {
		case <-h.k.cancelled:
			return unix.ECANCELED
		case <-time.After(10 * time.Second):
			return unix.EIO
		}
	}
}

// copiesUntil is a replace that copies until the first progress report,
// then ends in state end, returning err; the report it returns ends it.
func (h *rebuildHost) copiesUntil(end uint64, err error) func(float64) {
	cut := make(chan struct{})
	h.onReplace = func(string) error {
		h.setSuper("/dev/sdd", targetSuper(100))
		h.replace.Store(replaceStateStarted)
		<-cut
		h.replace.Store(end)
		return err
	}
	once := false
	return func(float64) {
		if !once {
			once = true
			close(cut)
		}
	}
}

// A replace from the pool details is recorded before the kernel is asked to
// start it, with the member's devid, whether the copy reads around it, the
// new disk's identity and node and the kernel's last replace before it; the
// check of its finish clears the record.
func TestReplaceIsRecordedBeforeItStarts(t *testing.T) {
	h := newRebuildHost(t)
	h.plug("sdd", "SD", Superblock{})
	prior := int64(h.k.replaceStarted)
	h.onReplace = func(target string) error {
		recs := h.state().Replaces
		if len(recs) != 1 || recs[0].Started == 0 || recs[0] != (replaceRecord{ID: 2, Disk: sdDisk, Device: "/dev/sdd", Started: recs[0].Started, Prior: prior}) {
			t.Errorf("records as the replace starts = %+v, want the replace of devid 2 onto /dev/sdd in flight", recs)
		}
		h.install(2, target)
		h.replace.Store(replaceStateFinished)
		return nil
	}
	if err := Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) {}); err != nil {
		t.Fatal(err)
	}
	if recs := h.state().Replaces; len(recs) != 1 || recs[0].Ended != "" {
		t.Fatalf("records before the check = %+v, want the one in flight", recs)
	}
	if _, err := ReplaceResult(context.Background(), dataUUID, 2, "/dev/sdd"); err != nil {
		t.Fatal(err)
	}
	if recs := h.state().Replaces; len(recs) != 0 {
		t.Fatalf("records after the check = %+v, want none", recs)
	}
}

// Once the replace runs, the record learns the device UUID the kernel gave
// its target and the start time it gave the replace; and a replace of a
// member that is missing is recorded as copied from the other disks.
func TestReplaceLearnsItsTarget(t *testing.T) {
	h := newRebuildHost(t)
	h.plug("sdd", "SD", Superblock{})
	h.kernelMissing("/dev/sdb")
	h.k.devices[0] = &fakeDevice{path: "/dev/sdd", uuid: devUUID(9)}
	learned := make(chan struct{})
	h.onReplace = func(target string) error {
		h.replace.Store(replaceStateStarted)
		for range 1000 {
			if recs := h.state().Replaces; len(recs) == 1 && recs[0].Target != "" {
				close(learned)
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		h.replace.Store(replaceStateFinished)
		return nil
	}
	if err := Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) {}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-learned:
	default:
		t.Fatal("the record did not learn its target while the replace ran")
	}
	if recs := h.state().Replaces; len(recs) != 1 || recs[0].Target != devUUID(9) || recs[0].ReplaceStarted != int64(h.k.replaceStarted) || !recs[0].Avoided {
		t.Fatalf("records = %+v, want target %s started at %d, read around the missing member", recs, devUUID(9), h.k.replaceStarted)
	}
}

// A new disk udev reports no WWN or serial for, or whose identity another
// connected disk shares, gets no record: LinuxIO's mount could not tell it by
// its identity.
func TestReplaceOntoADiskWithoutIdentityIsNotRecorded(t *testing.T) {
	for name, plug := range map[string]func(h *rebuildHost){
		"no serial":     func(h *rebuildHost) { h.plug("sdd", "", Superblock{}) },
		"a shared one":  func(h *rebuildHost) { h.plug("sdd", "SD", Superblock{}); h.plug("sdf", "SD", Superblock{}) },
		"not connected": func(*rebuildHost) {},
	} {
		h := newRebuildHost(t)
		plug(h)
		h.onReplace = func(target string) error {
			if recs := h.state().Replaces; len(recs) != 0 {
				t.Errorf("%s: records = %+v, want none", name, recs)
			}
			h.install(2, target)
			h.replace.Store(replaceStateFinished)
			return nil
		}
		if err := Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) {}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// Each ending of the replace settles its record by what the new disk may
// carry: cleared when the disk is known clean or in use, kept in flight while
// the kernel still holds the replace, kept and marked when the replace is
// over and the disk may carry its target's superblock. Only a disk that
// went away has the failure say what LinuxIO's next mount does with it.
func TestReplaceRecordFollowsHowTheReplaceEnded(t *testing.T) { //nolint:gocognit // a table of endings, each checked the same way
	earlier := replaceOnto("/dev/sdd", sdDisk, devUUID(8), time.Now().Unix()-600, "x")
	for _, c := range []struct {
		name  string
		setup func(h *rebuildHost, stop context.CancelFunc) func(float64)
		ended string // in the new record's Ended; "" leaves none of its own, "in flight" keeps it so
		err   string // in the replace's failure; "" succeeds
		kept  []replaceRecord
	}{
		{"verified", func(*rebuildHost, context.CancelFunc) func(float64) { return func(float64) {} }, "", "", nil},
		{"never started, its disk carrying an earlier target", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			// The disk is not clean, yet nothing of this replace is on it.
			h.setSuper("/dev/sdd", targetSuper(90))
			h.setReplaces(earlier)
			h.k.replaceStart = func(*devReplaceArgs) error { return kernelCode(8) }
			return func(float64) {}
		}, "", "operation in progress", []replaceRecord{earlier}},
		{"canceled with its disk there", func(h *rebuildHost, stop context.CancelFunc) func(float64) {
			// The kernel destroys the target it still reaches, which blanks it.
			h.waitCanceled(func() { h.eraseMagic("/dev/sdd") })
			return func(float64) { stop() }
		}, "", "replace of device 2 canceled", nil},
		{"remounted read-only mid-copy", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			// The kernel suspends the replace, and the ioctl succeeds.
			return h.copiesUntil(replaceStateSuspended, nil)
		}, "in flight", "suspended", nil},
		{"the pool forced read-only mid-copy", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			// 7.0, the new disk gone while another member is missing: a
			// commit aborts, the ioctl ends with EROFS, and the kernel still
			// holds the replace as started.
			h.k.devices[0] = &fakeDevice{path: "/dev/sdd", uuid: devUUID(9)}
			return h.copiesUntil(replaceStateStarted, unix.EROFS)
		}, ErrReplaceReadOnly.Error(), "LinuxIO keeps a record of that disk: when it next mounts the pool with the disk connected, it first erases the superblock the replace left on it, if the pool still holds the copy the replace was made from; the pool stays read-only until it is mounted again: unmount it, mount it from the Disks page (Storage → Advanced), then replace device 2", nil},
		{"the pool forced read-only before its target was learned", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			return h.copiesUntil(replaceStateStarted, unix.EROFS)
		}, ErrReplaceReadOnly.Error(), "the pool stays read-only until it is mounted again, and mounted with the disk the replace went onto (it was /dev/sdd) the kernel would continue the replace onto it past the writes it missed: unmount the pool, disconnect that disk, mount the pool from the Disks page (Storage → Advanced), or by hand with -o degraded if the kernel refuses that mount for the replace's missing disk, cancel the replace the kernel then holds suspended", nil},
		{"failed, its disk not read clean", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			return h.copiesUntil(replaceStateCanceled, unix.EIO)
		}, "input/output error", "input/output error", nil},
		{"its disk gone", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			disk := h.targetLink("sdd")
			h.k.devices[0] = &fakeDevice{path: "/dev/sdd", uuid: devUUID(9)}
			h.waitCanceled(func() {})
			return func(float64) { _ = os.Remove(disk) }
		}, ErrReplaceTargetGone.Error(), "LinuxIO keeps a record of that disk: when it next mounts the pool with the disk connected, it first erases the superblock the replace left on it, if the pool still holds the copy the replace was made from", nil},
		{"its disk gone before its target was learned", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			disk := h.targetLink("sdd")
			h.waitCanceled(func() {})
			return func(float64) { _ = os.Remove(disk) }
		}, ErrReplaceTargetGone.Error(), ErrReplaceTargetGone.Error(), nil},
		{"finished, the check failed", func(h *rebuildHost, _ context.CancelFunc) func(float64) {
			h.k.readOnly = true
			return func(float64) {}
		}, ErrReplaceUnverified.Error(), ErrReplaceUnverified.Error(), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRebuildHost(t)
			h.plug("sdd", "SD", Superblock{})
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			err := Replace(ctx, dataUUID, 2, "/dev/sdd", c.setup(h, stop))
			if err == nil {
				_, err = ReplaceResult(context.Background(), dataUUID, 2, "/dev/sdd")
			}
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("replace = %v, want %q", err, c.err)
			}
			recs := slices.DeleteFunc(h.state().Replaces, func(r replaceRecord) bool { return slices.Contains(c.kept, r) })
			if learned := slices.ContainsFunc(recs, func(r replaceRecord) bool { return r.Ended != "" && r.Target != "" }); err != nil && learned != strings.Contains(err.Error(), "LinuxIO keeps a record") {
				t.Fatalf("replace = %v, want the next mount said only for a marked record that learned its target", err)
			}
			switch c.ended {
			case "":
				if len(recs) != 0 {
					t.Fatalf("records = %+v, want only %+v", h.state().Replaces, c.kept)
				}
			case "in flight":
				if len(recs) != 1 || recs[0].Ended != "" {
					t.Fatalf("records = %+v, want the one in flight", recs)
				}
			default:
				if len(recs) != 1 || !strings.Contains(recs[0].Ended, c.ended) || recs[0].Disk != sdDisk {
					t.Fatalf("records = %+v, want ended %q", recs, c.ended)
				}
			}
			for _, r := range c.kept {
				if left := h.state().Replaces; !slices.Contains(left, r) {
					t.Fatalf("records = %+v, want %+v kept", left, r)
				}
			}
		})
	}
}

// A replace the kernel refuses to start on a pool read-only already never
// wrote its disk: its record goes, and its failure says nothing of a replace
// the kernel forced read-only, nor of a way out, also when the kernel still
// holds an earlier replace as started, as after a commit that aborted.
func TestReplaceRefusedOnAReadOnlyPool(t *testing.T) {
	for _, earlier := range []uint64{replaceStateFinished, replaceStateStarted} {
		h := newRebuildHost(t)
		h.plug("sdd", "SD", Superblock{})
		h.replace.Store(earlier)
		h.k.replaceStart = func(*devReplaceArgs) error { return unix.EROFS }
		err := Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) {})
		if !errors.Is(err, unix.EROFS) || errors.Is(err, ErrReplaceReadOnly) || strings.Contains(err.Error(), "stays read-only") {
			t.Fatalf("earlier replace %s: replace = %v, want the refusal alone", replaceStateName(earlier), err)
		}
		if recs := h.state().Replaces; len(recs) != 0 {
			t.Fatalf("earlier replace %s: records = %+v, want none", replaceStateName(earlier), recs)
		}
	}
}

// A replace that ends marked takes the place of every other record of its
// disk, whose superblock is this replace's now.
func TestAMarkedRecordReplacesTheOthersOfItsDisk(t *testing.T) {
	h := newRebuildHost(t)
	h.plug("sdd", "SD", Superblock{})
	other := replaceOnto("/dev/sde", seDisk, devUUID(6), time.Now().Unix()-900, "y")
	h.setReplaces(replaceOnto("/dev/sdd", sdDisk, devUUID(8), time.Now().Unix()-600, "x"), other)
	disk := h.targetLink("sdd")
	h.waitCanceled(func() {})
	err := Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) { _ = os.Remove(disk) })
	if !errors.Is(err, ErrReplaceTargetGone) {
		t.Fatalf("replace = %v, want the new disk gone", err)
	}
	recs := h.state().Replaces
	if len(recs) != 2 || recs[0] != other || recs[1].Disk != sdDisk || recs[1].Prior == 1 || recs[1].Ended == "" {
		t.Fatalf("records = %+v, want the other disk's and the new one, marked", recs)
	}
}

// The check of a finish that verifies the new disk drops its own record and
// every other record of that disk (endReplace), and so does the record of
// the disk in the pool (noteReplaced), whoever verified it.
func TestAVerifiedDiskDropsItsRecords(t *testing.T) {
	h := newRebuildHost(t)
	now := time.Now().Unix()
	mine := replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, "")
	stale := replaceOnto("/dev/sdd", sdDisk, devUUID(8), now-600, "x")
	other := replaceOnto("/dev/sde", seDisk, devUUID(6), now-900, "y")
	h.setReplaces(stale, other, mine)
	if endReplace(context.Background(), dataUUID, mine, nil) {
		t.Fatal("a verified replace kept its record")
	}
	if recs := h.state().Replaces; !slices.Equal(recs, []replaceRecord{other}) {
		t.Fatalf("records after endReplace = %+v, want only the other disk's", recs)
	}
	st := poolState{Replaces: []replaceRecord{stale, other, mine}}
	st.noteReplaced(memberIdentity{ID: 2, UUID: devUUID(2), Disk: sdDisk})
	if !slices.Equal(st.Replaces, []replaceRecord{other}) {
		t.Fatalf("records after noteReplaced = %+v, want only the other disk's", st.Replaces)
	}
}

// The job of a replace from the pool details, followed after a power loss,
// settles the record its first run wrote as that run would; while the
// replace may still go on, the record stays in flight.
func TestResumeReplaceSettlesTheRecord(t *testing.T) { //nolint:gocognit // a table of follows, each checked the same way
	now := time.Now().Unix()
	for _, c := range []struct {
		name   string
		state  uint64
		target Superblock // what the new disk carries when the follow starts
		report func(h *rebuildHost, disk string, stop context.CancelFunc)
		ended  string // in the record's Ended; "in flight" keeps it so; "" leaves none
	}{
		{"followed to a verified finish", replaceStateStarted, targetSuper(100), func(h *rebuildHost, _ string, _ context.CancelFunc) {
			h.install(2, "/dev/sdd")
			delete(h.k.devices, 0)
			h.replace.Store(replaceStateFinished)
		}, ""},
		{"its disk gone while followed", replaceStateStarted, targetSuper(100), func(_ *rebuildHost, disk string, _ context.CancelFunc) {
			_ = os.Remove(disk)
		}, ErrReplaceTargetGone.Error()},
		{"followed until the job stops", replaceStateStarted, targetSuper(100), func(_ *rebuildHost, _ string, stop context.CancelFunc) {
			stop()
		}, "in flight"},
		{"suspended for its disk", replaceStateSuspended, Superblock{}, nil, "in flight"},
		{"lost, its disk blank", replaceStateCanceled, Superblock{}, nil, ""},
		{"lost, its target on the disk", replaceStateCanceled, targetSuper(100), nil, errReplaceLost.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRebuildHost(t)
			h.plug("sdd", "SD", c.target)
			h.setReplaces(replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, ""))
			h.k.replaceStarted = uint64(now - 50)
			h.k.trees.items = []treeItem{replaceItem(2)}
			h.k.devices[0] = &fakeDevice{path: "/dev/sdd", uuid: devUUID(9)}
			disk := h.targetLink("sdd")
			h.replace.Store(c.state)
			h.k.replaceCancel = func() uint64 {
				h.replace.Store(replaceStateCanceled)
				return 0
			}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			first := true
			err := ResumeReplace(ctx, dataUUID, 2, time.Unix(now-120, 0), func(float64) {
				if first && c.report != nil {
					first = false
					c.report(h, disk, stop)
				}
			})
			t.Logf("ResumeReplace = %v", err)
			recs := h.state().Replaces
			switch c.ended {
			case "":
				if len(recs) != 0 {
					t.Fatalf("records = %+v, want none", recs)
				}
			case "in flight":
				if len(recs) != 1 || recs[0].Ended != "" {
					t.Fatalf("records = %+v, want the one in flight", recs)
				}
			default:
				if len(recs) != 1 || !strings.Contains(recs[0].Ended, c.ended) {
					t.Fatalf("records = %+v, want it marked %q", recs, c.ended)
				}
			}
			if gone := c.ended == ErrReplaceTargetGone.Error(); gone != (err != nil && strings.Contains(err.Error(), "LinuxIO keeps a record")) {
				t.Fatalf("ResumeReplace = %v; want the next mount said only for a gone disk", err)
			}
		})
	}
}

// A follow whose new disk goes away on a pool the kernel forced read-only
// sends the cancel once, which the pool refuses, and ends at once: the record
// stays marked, and the failure says what LinuxIO's next mount does with the
// disk and how the pool gets writable again.
func TestResumeReplaceOnAPoolForcedReadOnly(t *testing.T) {
	now := time.Now().Unix()
	h := newRebuildHost(t)
	h.plug("sdd", "SD", targetSuper(100))
	h.setReplaces(replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, ""))
	h.k.replaceStarted = uint64(now - 50)
	h.k.trees.items = []treeItem{replaceItem(2)}
	h.k.devices[0] = &fakeDevice{path: "/dev/sdd", uuid: devUUID(9)}
	disk := h.targetLink("sdd")
	h.replace.Store(replaceStateStarted)
	h.k.readOnly = true
	refusal := -int64(unix.EROFS)
	h.k.replaceCancel = func() uint64 { return uint64(refusal) }
	err := ResumeReplace(context.Background(), dataUUID, 2, time.Unix(now-120, 0), func(float64) { _ = os.Remove(disk) })
	if !errors.Is(err, ErrReplaceTargetGone) || !errors.Is(err, unix.EROFS) ||
		!strings.Contains(err.Error(), "LinuxIO keeps a record of that disk") ||
		!strings.Contains(err.Error(), "the pool stays read-only until it is mounted again: unmount it, mount it from the Disks page (Storage → Advanced), then replace device 2") {
		t.Fatalf("ResumeReplace = %v, want the disk gone, the cancel refused, the next mount and the way out said", err)
	}
	if recs := h.state().Replaces; len(recs) != 1 || recs[0].Ended == "" {
		t.Fatalf("records = %+v, want the one marked", recs)
	}
}

// LinuxIO's mount erases the returned target of a replace from the pool
// details that ended unfinished, by its record's target UUID and the disk's
// identity, while the pool still holds the copy the target was made from;
// mounts the pool degraded, complete or not, since the kernel mounts a pool
// whose replace item still says started without its target only so; cancels
// the replace the kernel suspended when it is the record's; and drops the
// record once its disk reads clean. It erases nothing for a record in
// flight, nor a target of another replace on the record's disk, nor a disk
// carrying the member's devid, and refuses where it cannot tell or where the
// target may hold the last copy of its member.
func TestMountErasesTheReturnedTargetOfAReplaceOnRecord(t *testing.T) { //nolint:gocognit,maintidx // a table of mounts, each checked the same way
	now := time.Now().Unix()
	marked := replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, "x")
	avoided := marked
	avoided.Avoided = true
	inFlight := replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, "")
	unlearned := replaceOnto("/dev/sdd", sdDisk, "", now-60, "x")
	unlearned.ReplaceStarted = 0
	scratched := replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, ErrReplaceUnverified.Error())
	earlier := replaceOnto("/dev/sdd", sdDisk, devUUID(8), now-90, "y")
	elsewhere := replaceOnto("/dev/sde", seDisk, devUUID(6), now-90, "y")
	three := BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, devids: []uint64{1, 2, 0}, generations: []uint64{100, 100, 99}}
	two := BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdd"}, devids: []uint64{1, 0}, generations: []uint64{100, 99}}
	lastCopy := "may hold the last copy of device 2"
	for _, c := range []struct {
		name     string
		setup    func(h *rebuildHost) BtrfsOfflinePool
		records  []replaceRecord
		want     string // in the refusal; "" mounts
		mounted  string
		erased   []string
		kept     []string // byte for byte
		canceled bool     // the suspended replace
		left     []replaceRecord
	}{
		{"its disk back, the source present, through Mount", func(*rebuildHost) BtrfsOfflinePool { return three },
			[]replaceRecord{marked}, "", "/dev/sda degraded", []string{"/dev/sdd"}, []string{"/dev/sda", "/dev/sdb"}, true, nil},
		{"marked, its target never learned", func(*rebuildHost) BtrfsOfflinePool { return three },
			[]replaceRecord{unlearned}, "", "/dev/sda ", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{unlearned}},
		{"in flight, its disk back", func(*rebuildHost) BtrfsOfflinePool { return three },
			[]replaceRecord{inFlight}, "", "/dev/sda ", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{inFlight}},
		{"its disk not connected", func(h *rebuildHost) BtrfsOfflinePool {
			h.pull("sdd")
			return BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdb"}, devids: []uint64{1, 2}, generations: []uint64{100, 100}}
		}, []replaceRecord{marked}, "", "/dev/sda degraded", nil, []string{"/dev/sda", "/dev/sdb"}, true, []replaceRecord{marked}},
		{"its disk the member", func(h *rebuildHost) BtrfsOfflinePool {
			h.pull("sdb")
			h.setSuper("/dev/sdd", memberSuper(2, 100))
			return BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdd"}, devids: []uint64{1, 2}, generations: []uint64{100, 100}}
		}, []replaceRecord{marked}, "", "/dev/sda degraded", nil, []string{"/dev/sda", "/dev/sdd"}, true, nil},
		{"two marked, one disk back", func(*rebuildHost) BtrfsOfflinePool { return three },
			[]replaceRecord{elsewhere, marked}, "", "/dev/sda degraded", []string{"/dev/sdd"}, []string{"/dev/sda", "/dev/sdb"}, true, []replaceRecord{elsewhere}},
		{"a later replace onto its disk in flight", func(*rebuildHost) BtrfsOfflinePool { return three },
			// The earlier record's own target is gone from the disk: it goes.
			[]replaceRecord{earlier, inFlight}, "", "/dev/sda ", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{inFlight}},
		{"a replace by hand onto its disk", func(h *rebuildHost) BtrfsOfflinePool {
			h.setSuper("/dev/sdd", handTarget(99))
			h.k.replaceStarted = uint64(now + 100)
			return three
		}, []replaceRecord{marked}, "", "/dev/sda ", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, nil},
		{"a target udev reports no identity for", func(h *rebuildHost) BtrfsOfflinePool {
			h.setUdev("sdd", "")
			return three
		}, []replaceRecord{marked}, "udev reports no identity for /dev/sdd, a replace target of the pool, so LinuxIO cannot tell whether it is the disk of the unfinished replace of device 2 onto /dev/sdd, which it erases first: mounted with it, the kernel would continue that replace past what it never copied. Disconnect /dev/sdd",
			"", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{marked}},
		{"another replace's target udev reports no identity for", func(h *rebuildHost) BtrfsOfflinePool {
			h.setSuper("/dev/sdd", handTarget(99))
			h.setUdev("sdd", "")
			h.k.replaceStarted = uint64(now + 100)
			return three
		}, []replaceRecord{marked}, "", "/dev/sda ", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{marked}},
		{"two disks with its identity", func(h *rebuildHost) BtrfsOfflinePool {
			h.plug("sdf", "SD", Superblock{})
			return three
		}, []replaceRecord{marked}, "2 connected disks have the WWN, serial number and size of a disk of the unfinished replace of device 2 onto /dev/sdd", "", nil, []string{"/dev/sdd"}, false, []replaceRecord{marked}},
		{"two disks with its identity, neither its target", func(h *rebuildHost) BtrfsOfflinePool {
			h.plug("sdf", "SD", Superblock{})
			h.setSuper("/dev/sdd", handTarget(99))
			h.k.replaceStarted = uint64(now + 100)
			return three
		}, []replaceRecord{marked}, "", "/dev/sda ", nil, []string{"/dev/sdd"}, false, []replaceRecord{marked}},
		{"the source present at the start, gone at the mount", func(h *rebuildHost) BtrfsOfflinePool {
			h.pull("sdb")
			return two
		}, []replaceRecord{marked}, lastCopy + ": device 2, which the replace copied from, is not present. Disconnect /dev/sdd", "", nil, []string{"/dev/sda", "/dev/sdd"}, false, []replaceRecord{marked}},
		{"the source scratched by a finish onto the gone target", func(h *rebuildHost) BtrfsOfflinePool {
			h.eraseMagic("/dev/sdb")
			return two
		}, []replaceRecord{scratched}, lastCopy, "", nil, []string{"/dev/sda", "/dev/sdd"}, false, []replaceRecord{scratched}},
		{"the member missing at the start, its mirror present", func(h *rebuildHost) BtrfsOfflinePool {
			h.pull("sdb")
			return two
		}, []replaceRecord{avoided}, "", "/dev/sda degraded", []string{"/dev/sdd"}, []string{"/dev/sda"}, true, nil},
		{"the member missing at the start, a second member gone too", func(h *rebuildHost) BtrfsOfflinePool {
			h.pull("sdb")
			return BtrfsOfflinePool{UUID: dataUUID, NumDevices: 3, Devices: []string{"/dev/sda", "/dev/sdd"}, devids: []uint64{1, 0}, generations: []uint64{100, 99}}
		}, []replaceRecord{avoided}, lastCopy + ": the pool's other disks are not all present, or one is older than it. Reconnect the pool's other disks", "", nil, []string{"/dev/sda", "/dev/sdd"}, false, []replaceRecord{avoided}},
		{"another member older than the target", func(h *rebuildHost) BtrfsOfflinePool {
			h.setSuper("/dev/sda", memberSuper(1, 90))
			return BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, devids: []uint64{1, 2, 0}, generations: []uint64{90, 100, 99}}
		}, []replaceRecord{avoided}, lastCopy + ": the pool's other disks are not all present, or one is older than it", "", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{avoided}},
		{"the source older than the target", func(h *rebuildHost) BtrfsOfflinePool {
			h.setSuper("/dev/sdb", memberSuper(2, 90))
			return BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, devids: []uint64{1, 2, 0}, generations: []uint64{100, 90, 99}}
		}, []replaceRecord{marked}, lastCopy + ": device 2, which the replace copied from, is older than it", "", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{marked}},
		{"the target alone", func(h *rebuildHost) BtrfsOfflinePool {
			h.pull("sda")
			h.pull("sdb")
			return BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sdd"}, devids: []uint64{0}, generations: []uint64{99}}
		}, []replaceRecord{avoided}, lastCopy + ": the pool's other disks are not all present, or one is older than it. Reconnect the pool's other disks", "", nil, []string{"/dev/sdd"}, false, []replaceRecord{avoided}},
		{"its target on a disk of another identity", func(h *rebuildHost) BtrfsOfflinePool {
			h.setUdev("sdd", "E:ID_SERIAL=SX\n")
			return three
		}, []replaceRecord{marked}, "/dev/sdd carries the replace target of the unfinished replace of device 2 onto /dev/sdd, but not that disk's WWN, serial number and size, so LinuxIO does not erase it: mounted with it, the kernel would continue that replace past what it never copied. Disconnect /dev/sdd", "", nil, []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, false, []replaceRecord{marked}},
		{"its target never learned, its disk not connected", func(h *rebuildHost) BtrfsOfflinePool {
			h.pull("sdd")
			return BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdb"}, devids: []uint64{1, 2}, generations: []uint64{100, 100}}
		}, []replaceRecord{unlearned}, "", "/dev/sda degraded", nil, []string{"/dev/sda", "/dev/sdb"}, false, []replaceRecord{unlearned}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRebuildHost(t)
			h.scanSeesErases()
			h.setSuper("/dev/sda", memberSuper(1, 100))
			h.setSuper("/dev/sdb", memberSuper(2, 100))
			h.plug("sdd", "SD", targetSuper(99))
			h.k.replaceStarted = uint64(now - 50)
			pool := c.setup(h)
			h.setReplaces(c.records...)
			h.replace.Store(replaceStateSuspended)
			h.k.replaceCancel = func() uint64 {
				h.replace.Store(replaceStateCanceled)
				return 0
			}
			before := map[string][]byte{}
			for _, d := range c.kept {
				before[d] = h.content(d)
			}
			// Mount, not Mount degraded, where the pool is complete.
			mounted, err := h.mountOfflineAs(pool, missingDisks(pool) > 0)
			for _, d := range c.kept {
				if !bytes.Equal(h.content(d), before[d]) {
					t.Errorf("%s was written", d)
				}
			}
			for _, d := range c.erased {
				if !h.erased(d) {
					t.Errorf("%s was not erased", d)
				}
			}
			switch {
			case c.want == "" && (err != nil || !slices.Equal(mounted, []string{c.mounted})):
				t.Fatalf("mount = %v, mounts %v; want %q", err, mounted, c.mounted)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || len(mounted) != 0):
				t.Fatalf("mount = %v, mounts %v; want it refused saying %q", err, mounted, c.want)
			}
			if canceled := h.replace.Load() == replaceStateCanceled; canceled != c.canceled {
				t.Fatalf("replace %s after the mount, want canceled %v", replaceStateName(h.replace.Load()), c.canceled)
			}
			if recs := h.state().Replaces; !slices.Equal(recs, c.left) {
				t.Fatalf("records after the mount = %+v, want %+v", recs, c.left)
			}
		})
	}
}

// With a failed rebuild on record, whose untrusted disk sdb is in member 2's
// slot, and a replace from the pool details of that member onto sdd that
// ended unfinished, LinuxIO's mount erases sdb for the rebuild's record, every
// other member present and current. The replace's target goes too only when
// member 2 was missing when the replace started: read around while present,
// the kernel still read it for a chunk whose only copy was there, so with sdb
// erased sdd may hold the last copy, and the mount is refused, nothing erased.
func TestMountActsOnTheRebuildAndAReplaceTogether(t *testing.T) { //nolint:gocognit // the same mount told with the member present and missing at the start
	now := time.Now().Unix()
	for _, missingAtStart := range []bool{false, true} {
		h := newRebuildHost(t)
		h.scanSeesErases()
		h.setSuper("/dev/sda", memberSuper(1, 100))
		h.setSuper("/dev/sdb", memberSuper(2, 100))
		h.plug("sdd", "SD", targetSuper(99))
		h.setRecord(rebuildRecord{ID: 2, UUID: devUUID(2), Disk: sbDisk, Device: "/dev/sdb", Started: now - 600, Boot: "boot-0", Failed: "x", Prior: 1})
		rec := replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, "x")
		rec.Avoided = missingAtStart
		h.setReplaces(rec)
		h.k.replaceStarted = uint64(now - 50)
		h.replace.Store(replaceStateSuspended)
		h.k.replaceCancel = func() uint64 {
			h.replace.Store(replaceStateCanceled)
			return 0
		}
		pool := BtrfsOfflinePool{UUID: dataUUID, NumDevices: 2, Devices: []string{"/dev/sda", "/dev/sdb", "/dev/sdd"}, devids: []uint64{1, 2, 0}, generations: []uint64{100, 100, 99}}
		mounted, err := h.mountOffline(pool)
		if !missingAtStart {
			if err == nil || !strings.Contains(err.Error(), "may hold the last copy of device 2: device 2, which the replace copied from, is not present") || len(mounted) != 0 {
				t.Fatalf("read around a present member: mount = %v, mounts %v; want it refused", err, mounted)
			}
			if h.erased("/dev/sdb") || h.erased("/dev/sdd") {
				t.Fatalf("read around a present member: erased sdb %v sdd %v, want nothing", h.erased("/dev/sdb"), h.erased("/dev/sdd"))
			}
			continue
		}
		if err != nil || !slices.Equal(mounted, []string{"/dev/sda degraded"}) {
			t.Fatalf("mount = %v, mounts %v; want the other member mounted degraded", err, mounted)
		}
		if !h.erased("/dev/sdb") || !h.erased("/dev/sdd") || h.erased("/dev/sda") {
			t.Fatalf("erased sda %v sdb %v sdd %v, want the untrusted member and the returned target", h.erased("/dev/sda"), h.erased("/dev/sdb"), h.erased("/dev/sdd"))
		}
		if h.replace.Load() != replaceStateCanceled {
			t.Fatalf("replace %s after the mount, want it canceled", replaceStateName(h.replace.Load()))
		}
		if s := h.state(); s.Rebuild == nil || s.Rebuild.Failed == "" || len(s.Replaces) != 0 {
			t.Fatalf("state = %+v, want the rebuild still failed and the replace's record gone", s)
		}
	}
}

// A present member read around for a rebuild on record still has the copy
// read from it, so the record does not say the member was missing; the
// replace still reads around it.
func TestAReplaceReadAroundAPresentMemberIsNotRecordedMissing(t *testing.T) {
	h := newRebuildHost(t)
	h.plug("sdd", "SD", Superblock{})
	h.setRecord(rebuildRecord{ID: 2, UUID: devUUID(2), Disk: sbDisk, Device: "/dev/sdb", Started: 1, Boot: "boot-0", Failed: "x"})
	h.onReplace = func(string) error {
		if recs := h.state().Replaces; len(recs) != 1 || recs[0].Avoided {
			t.Errorf("records = %+v, want one not avoided", recs)
		}
		return kernelCode(8)
	}
	_ = Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) {})
	if !slices.Equal(h.modes, []uint64{replaceReadAvoid}) {
		t.Fatalf("modes = %v, want the source read around", h.modes)
	}
}

// learnTarget writes what it learned on a context of its own, so a job that
// is stopping keeps it.
func TestLearnTargetSurvivesTheJobStopping(t *testing.T) {
	h := newRebuildHost(t)
	rec := replaceOnto("/dev/sdd", sdDisk, "", time.Now().Unix()-60, "")
	rec.ReplaceStarted = 0
	h.setReplaces(rec)
	h.k.replaceStarted = uint64(time.Now().Unix())
	h.k.devices[0] = &fakeDevice{path: "/dev/sdd", uuid: devUUID(9)}
	h.replace.Store(replaceStateStarted)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if !rec.learnTarget(ctx, dataUUID, "/data") {
		t.Fatal("learnTarget on a stopped job's context learned nothing")
	}
	if recs := h.state().Replaces; len(recs) != 1 || recs[0].Target != devUUID(9) {
		t.Fatalf("records = %+v, want the target learned", recs)
	}
}

// The boot check meets a complete pool held back by the returned target of
// a replace from the pool details: without a record it refuses the target,
// which missed writes; with the record marked it erases the target, mounts
// the pool degraded, which the kernel needs with the replace suspended and
// its target gone, and cancels that replace.
func TestBootCheckErasesTheReturnedTargetOfAReplaceOnRecord(t *testing.T) {
	now := time.Now().Unix()
	for _, recorded := range []bool{false, true} {
		h := newRebuildHost(t)
		h.scanSeesErases()
		h.pull("sda")
		h.pull("sdb")
		h.plug("sda", "SA", memberSuper(1, 100))
		h.plug("sdb", "SB", memberSuper(2, 100))
		h.plug("sdd", "SD", targetSuper(97))
		if recorded {
			h.setReplaces(replaceOnto("/dev/sdd", sdDisk, devUUID(9), now-60, "x"))
		}
		h.k.replaceStarted = uint64(now - 50)
		h.replace.Store(replaceStateSuspended)
		h.k.replaceCancel = func() uint64 {
			h.replace.Store(replaceStateCanceled)
			return 0
		}
		mounted, err := h.bootCheck()
		if !recorded {
			if err != nil || len(mounted) != 0 || h.erased("/dev/sdd") {
				t.Fatalf("without a record: %v, mounts %v, erased %v; want the pool left unmounted", err, mounted, h.erased("/dev/sdd"))
			}
			if a, ok := h.alert("offline-" + dataUUID); !ok || !strings.Contains(a.Message, "the replace target /dev/sdd missed writes") {
				t.Fatalf("offline alert = %+v, %v", a, ok)
			}
			continue
		}
		if err != nil || !slices.Equal(mounted, []string{"/dev/sda degraded"}) || !h.erased("/dev/sdd") {
			t.Fatalf("with the record: %v, mounts %v, erased %v; want the target erased and the pool mounted degraded", err, mounted, h.erased("/dev/sdd"))
		}
		if h.replace.Load() != replaceStateCanceled {
			t.Fatalf("replace %s after the boot check, want it canceled", replaceStateName(h.replace.Load()))
		}
		if recs := h.state().Replaces; len(recs) != 0 {
			t.Fatalf("records = %+v, want none", recs)
		}
	}
}

// The health run never takes a replace from the pool details on record for
// the automatic rebuild: nothing starts, the page shows no rebuild, no
// rebuild alert is raised, and the record stays as it was.
func TestHealthRunLeavesAReplaceOnRecord(t *testing.T) {
	h := newRebuildHost(t)
	rec := replaceOnto("/dev/sdd", sdDisk, devUUID(9), time.Now().Unix()-60, "x")
	h.setReplaces(rec)
	h.replace.Store(replaceStateCanceled)
	if a := h.health(); rebuilds(a) {
		t.Fatalf("health run = %+v, want no rebuild", a)
	}
	if r := h.filesystem().Rebuild; r != nil {
		t.Fatalf("rebuild on the page = %+v, want none", r)
	}
	if _, ok := h.alert("rebuild-" + dataUUID); ok {
		t.Fatal("a rebuild alert for a replace on record")
	}
	if recs := h.state().Replaces; !slices.Equal(recs, []replaceRecord{rec}) {
		t.Fatalf("records = %+v, want %+v", recs, rec)
	}
}

// A later replace keeps an earlier record whose disk has not come back, and
// the replace that verifies that disk into the pool drops it.
func TestALaterReplaceKeepsAnEarlierRecord(t *testing.T) {
	h := newRebuildHost(t)
	earlier := replaceOnto("/dev/sde", seDisk, devUUID(6), time.Now().Unix()-600, "x")
	h.setReplaces(earlier)
	h.plug("sdd", "SD", Superblock{})
	if err := Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReplaceResult(context.Background(), dataUUID, 2, "/dev/sdd"); err != nil {
		t.Fatal(err)
	}
	if recs := h.state().Replaces; !slices.Equal(recs, []replaceRecord{earlier}) {
		t.Fatalf("records after a replace onto another disk = %+v, want the earlier one kept", recs)
	}
	h.plug("sde", "SE", Superblock{})
	if err := Replace(context.Background(), dataUUID, 2, "/dev/sde", func(float64) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReplaceResult(context.Background(), dataUUID, 2, "/dev/sde"); err != nil {
		t.Fatal(err)
	}
	if recs := h.state().Replaces; len(recs) != 0 {
		t.Fatalf("records after a replace onto its disk = %+v, want none", recs)
	}
}
