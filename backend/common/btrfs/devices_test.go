package btrfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestValidateProfilesRejectsRaid56(t *testing.T) {
	for _, p := range []string{"raid5", "RAID6"} {
		if err := ValidateProfiles(new(p), nil, 8); err == nil || err.Error() != "raid5 and raid6 are not supported" {
			t.Fatalf("data %s: err = %v", p, err)
		}
		if err := ValidateProfiles(nil, new(p), 8); err == nil || err.Error() != "raid5 and raid6 are not supported" {
			t.Fatalf("metadata %s: err = %v", p, err)
		}
	}
	if err := ValidateProfiles(new("mirror"), nil, 8); err == nil || err.Error() != "unsupported profile mirror" {
		t.Fatalf("unknown profile: err = %v", err)
	}
	if err := ValidateProfiles(nil, nil, 1); err != nil {
		t.Fatalf("nil profiles: err = %v", err)
	}
}

func TestValidateProfilesNeedsDevices(t *testing.T) {
	if err := ValidateProfiles(new("raid10"), nil, 2); err == nil || err.Error() != "profile raid10 needs at least 4 devices" {
		t.Fatalf("err = %v", err)
	}
	if err := ValidateProfiles(new("raid1"), new("raid1c3"), 3); err != nil {
		t.Fatalf("raid1/raid1c3 on 3 devices: err = %v", err)
	}
	for p, want := range map[string]int{"single": 1, "dup": 1, "raid0": 2, "raid1": 2, "raid1c3": 3, "raid1c4": 4, "raid10": 4} {
		if got, err := MinDevices(p); got != want || err != nil {
			t.Errorf("MinDevices(%s) = %d, %v, want %d", p, got, err, want)
		}
	}
	// Fail closed: a profile without a known minimum is an error, never 0,
	// which any device count would pass.
	for _, p := range []string{"raid5", "raid6", "raid7", ""} {
		if got, err := MinDevices(p); err == nil {
			t.Errorf("MinDevices(%q) = %d, want an error", p, got)
		}
	}
	for name, p := range profiles {
		if p.allowed && (p.minDevices == 0 || p.copies == 0) {
			t.Errorf("allowed profile %s has no minimum device count or copies", name)
		}
	}
}

// threeDiskKernel adds a third raid1 member to raid1Kernel.
func threeDiskKernel() *fakeKernel {
	k := raid1Kernel()
	k.maxID = 3
	k.devices[3] = &fakeDevice{path: "/dev/sdc1", total: 100 << 30, used: 51 << 30, physical: 100 << 30}
	return k
}

func TestRemoveDeviceRefusesBelowMinimum(t *testing.T) {
	k := raid1Kernel() // 2 devices, raid1
	stubKernel(t, k)
	err := RemoveDevice(context.Background(), dataUUID, 1, func(float64) {})
	if err == nil || !strings.Contains(err.Error(), "raid1") {
		t.Fatalf("err = %v, want refusal naming raid1", err)
	}
	if err := RemoveDevice(context.Background(), dataUUID, 9, func(float64) {}); err == nil || !strings.Contains(err.Error(), "device 9 not found") {
		t.Fatalf("missing id: err = %v", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("mutating calls after refusal: %v", calls)
	}
}

// A missing device does not count towards the raid1 minimum: removing one of
// the two present devices of a degraded three-device raid1 is refused.
func TestRemoveDeviceIgnoresMissingDevices(t *testing.T) {
	k := threeDiskKernel()
	k.devices[3].path = ""
	stubKernel(t, k)
	if err := RemoveDevice(context.Background(), dataUUID, 1, func(float64) {}); err == nil || !strings.Contains(err.Error(), "raid1") {
		t.Fatalf("err = %v, want refusal naming raid1", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("mutating calls after refusal: %v", calls)
	}
}

func TestRemoveDeviceRefusesUnknownProfiles(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*fakeKernel)
		want string
	}{
		{"space info failed", func(k *fakeKernel) { k.fail = map[uintptr]error{iocSpaceInfo: unix.EIO} }, "cannot determine current profiles of " + dataUUID},
		{"raid5", func(k *fakeKernel) { k.spaces[0].Flags = bgData | bgRaid5 }, "cannot determine minimum devices for profile raid5"},
	} {
		k := threeDiskKernel()
		c.edit(k)
		stubKernel(t, k)
		if err := RemoveDevice(context.Background(), dataUUID, 2, func(float64) {}); err == nil || err.Error() != c.want {
			t.Fatalf("%s: err = %v, want %q", c.name, err, c.want)
		}
		if calls := k.Calls(); len(calls) != 0 {
			t.Fatalf("%s: mutating calls after refusal: %v", c.name, calls)
		}
	}
}

func TestRemoveDeviceRuns(t *testing.T) {
	k := threeDiskKernel()
	stubKernel(t, k)
	if err := RemoveDevice(context.Background(), dataUUID, 2, func(float64) {}); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	if want := []string{"RM_DEV 2 flags=8"}; !reflect.DeepEqual(k.Calls(), want) {
		t.Fatalf("calls = %v, want %v", k.Calls(), want)
	}
}

// The kernel reports no progress for a removal, so the share of the device's
// allocation already moved off it is the percentage.
func TestRemoveDeviceReportsProgress(t *testing.T) {
	k := threeDiskKernel()
	k.devices[3].used = 40 << 30
	var mu sync.Mutex
	var reported []float64
	report := func(pct float64) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, pct)
	}
	k.remove = func(uint64) error {
		for _, step := range []struct {
			used uint64
			pct  float64
		}{{30 << 30, 25}, {10 << 30, 75}} {
			k.mu.Lock()
			k.devices[3].used = step.used
			k.mu.Unlock()
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
				mu.Lock()
				seen := slices.Contains(reported, step.pct)
				mu.Unlock()
				if seen {
					break
				}
				if time.Now().After(deadline) {
					return errors.New("no progress report for the moved data")
				}
			}
		}
		return nil
	}
	stubKernel(t, k)
	if err := RemoveDevice(context.Background(), dataUUID, 3, report); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	if !slices.IsSorted(reported) || reported[len(reported)-1] != 75 {
		t.Fatalf("reported = %v, want a rise to 75", slices.Compact(reported))
	}
}

// A device that holds nothing has no share to report.
func TestRemoveDeviceReportsNothingForAnEmptyDevice(t *testing.T) {
	k := threeDiskKernel()
	k.devices[3].used = 0
	k.remove = func(uint64) error {
		time.Sleep(20 * time.Millisecond) // several ticks
		return nil
	}
	stubKernel(t, k)
	if err := RemoveDevice(context.Background(), dataUUID, 3, func(pct float64) { t.Errorf("reported %v", pct) }); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
}

// A paused balance holds the pool, so the kernel refuses the removal with a
// positive code, which must not read as success.
func TestRemoveDeviceReportsKernelRefusal(t *testing.T) {
	k := threeDiskKernel()
	k.fail = map[uintptr]error{iocRmDevV2: kernelCode(8)}
	stubKernel(t, k)
	err := RemoveDevice(context.Background(), dataUUID, 2, func(float64) {})
	var code kernelCode
	if !errors.As(err, &code) || code != 8 {
		t.Fatalf("err = %v, want one wrapping kernelCode(8)", err)
	}
}

// A cancel sent before the removal claimed the pool is lost with ENOTCONN, so
// a later tick must send it again until it lands.
func TestRemoveDeviceCancelsWithContext(t *testing.T) {
	k := threeDiskKernel()
	k.remove = func(uint64) error {
		select {
		case <-k.cancelled:
			return unix.ECANCELED
		case <-time.After(10 * time.Second):
			return errors.New("no resent cancel landed")
		}
	}
	stubKernel(t, k)
	ctx, cancel := context.WithCancel(context.Background())
	fake, lost := fsIoctl, make(chan struct{})
	var once sync.Once
	fsIoctl = func(mnt string, req uintptr, arg unsafe.Pointer) error {
		if req == iocRmDevV2 && (*volArgsV2)(arg).Flags != 0 {
			cancel()
			select { // the removal claims the pool only after a cancel was lost
			case <-lost:
			case <-time.After(10 * time.Second):
				return errors.New("no cancel was sent")
			}
		}
		err := fake(mnt, req, arg)
		if req == iocRmDevV2 && errors.Is(err, unix.ENOTCONN) {
			once.Do(func() { close(lost) })
		}
		return err
	}
	if err := RemoveDevice(ctx, dataUUID, 3, func(float64) {}); err == nil || err.Error() != "removal of device 3 canceled" {
		t.Fatalf("err = %v", err)
	}
	// Ticks may lose more cancels before the removal claims the pool.
	if calls, want := slices.Compact(k.Calls()), []string{"RM_DEV cancel", "RM_DEV 3 flags=8", "RM_DEV cancel"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestResumeRemoveSkipsAGoneDevice(t *testing.T) {
	k := raid1Kernel()
	stubKernel(t, k)
	if err := ResumeRemove(context.Background(), dataUUID, 3, func(float64) {}); err != nil || len(k.Calls()) != 0 {
		t.Fatalf("gone device: err = %v, calls = %v", err, k.Calls())
	}

	k = threeDiskKernel()
	stubKernel(t, k)
	if err := ResumeRemove(context.Background(), dataUUID, 3, func(float64) {}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"RM_DEV 3 flags=8"}; !reflect.DeepEqual(k.Calls(), want) {
		t.Fatalf("calls = %v, want %v", k.Calls(), want)
	}

	k = threeDiskKernel()
	k.devices[2].path = ""
	stubKernel(t, k)
	if err := ResumeRemove(context.Background(), dataUUID, 3, func(float64) {}); err == nil || err.Error() != "pool "+dataUUID+" is degraded; removal not resumed" {
		t.Fatalf("degraded pool: err = %v", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("degraded pool: calls = %v", calls)
	}

	// An unread device list says nothing about device 3: fail closed.
	for _, req := range []uintptr{iocFSInfo, iocDevInfo} {
		k = threeDiskKernel()
		k.fail = map[uintptr]error{req: unix.EIO}
		stubKernel(t, k)
		if err := ResumeRemove(context.Background(), dataUUID, 3, func(float64) {}); err == nil || err.Error() != "could not read the devices of pool "+dataUUID {
			t.Fatalf("failed read %#x: err = %v", req, err)
		}
		if calls := k.Calls(); len(calls) != 0 {
			t.Fatalf("failed read %#x: calls = %v", req, calls)
		}
	}
}

func TestAddDeviceWipesOnlyWithForce(t *testing.T) {
	k := raid1Kernel()
	stubKernel(t, k)
	var wiped []string
	old := wipeDeviceEdges
	wipeDeviceEdges = func(device string) error {
		wiped = append(wiped, device)
		return nil
	}
	t.Cleanup(func() { wipeDeviceEdges = old })

	if err := AddDevice(context.Background(), dataUUID, "/dev/sdd", false); err != nil {
		t.Fatal(err)
	}
	if err := AddDevice(context.Background(), dataUUID, "/dev/sde", true); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ADD_DEV /dev/sdd", "ADD_DEV /dev/sde"}; !reflect.DeepEqual(k.Calls(), want) || !reflect.DeepEqual(wiped, []string{"/dev/sde"}) {
		t.Fatalf("calls = %v, wiped = %v", k.Calls(), wiped)
	}
	if err := AddDevice(context.Background(), rootUUID, "/dev/sdd", false); err == nil || err.Error() != "btrfs filesystem "+rootUUID+" not found" {
		t.Fatalf("add to unknown fs: err = %v", err)
	}

	// A device claimed since the check is refused by the exclusive open
	// before the wipe, and never reaches the add.
	wipeDeviceEdges = func(device string) error { return fmt.Errorf("%s is in use: %w", device, unix.EBUSY) }
	if err := AddDevice(context.Background(), dataUUID, "/dev/sdf", true); !errors.Is(err, unix.EBUSY) {
		t.Fatalf("busy device: err = %v, want EBUSY", err)
	}
	if calls := k.Calls(); len(calls) != 2 {
		t.Fatalf("busy device reached the kernel: calls = %v", calls)
	}
}

func TestReplaceReportsProgressAndChecksResult(t *testing.T) {
	k := raid1Kernel()
	k.replaceStatus = func() (uint64, uint64) { return replaceStateStarted, 500 }
	seen := make(chan struct{})
	k.replaceStart = func(a *devReplaceArgs) error {
		<-seen // finish only after progress was reported
		return nil
	}
	stubKernel(t, k)

	var mu sync.Mutex
	var once sync.Once
	var reported []float64
	err := Replace(context.Background(), dataUUID, 1, "/dev/sdd", func(p float64) {
		mu.Lock()
		reported = append(reported, p)
		mu.Unlock()
		once.Do(func() { close(seen) })
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_START 1 /dev/sdd"}) {
		t.Fatalf("calls = %v", calls)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) == 0 || reported[0] != 50 {
		t.Fatalf("reported = %v", reported)
	}

	// The kernel copies Result back only on success: a running scrub comes
	// back there, a running replace and a busy pool as the return code.
	for _, c := range []struct {
		start func(*devReplaceArgs) error
		want  string
	}{
		{func(a *devReplaceArgs) error { a.Result = 3; return nil }, "replace device 1: a scrub is running"},
		{func(*devReplaceArgs) error { return kernelCode(2) }, "replace device 1: a replace is already running"},
		{func(*devReplaceArgs) error { return kernelCode(8) }, "replace device 1: add/delete/balance/replace/resize operation in progress"},
	} {
		k.replaceStart = c.start
		if err := Replace(context.Background(), dataUUID, 1, "/dev/sdd", func(float64) {}); err == nil || err.Error() != c.want {
			t.Fatalf("refused start: err = %v, want %s", err, c.want)
		}
	}
	if err := Replace(context.Background(), dataUUID, 7, "/dev/sdd", func(float64) {}); err == nil || !strings.Contains(err.Error(), "device 7 not found") {
		t.Fatalf("unknown device: err = %v", err)
	}
}

func TestReplaceCancelsWithContext(t *testing.T) {
	k := raid1Kernel()
	started := make(chan struct{})
	k.replaceStart = func(*devReplaceArgs) error {
		close(started)
		<-k.cancelled
		return unix.ECANCELED
	}
	stubKernel(t, k)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	err := Replace(ctx, dataUUID, 1, "/dev/sdd", func(float64) {})
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("err = %v", err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_START 1 /dev/sdd", "REPLACE_CANCEL"}) {
		t.Fatalf("calls = %v", calls)
	}
}

// The new disk goes away while the kernel copies onto it: the replace is
// canceled, before the kernel can finish it onto a disk that is gone, and
// fails saying so. A link that reaches its device cancels nothing.
func TestReplaceCancelsWhenItsTargetDropsOut(t *testing.T) {
	k := raid1Kernel()
	started := make(chan struct{})
	k.replaceStart = func(*devReplaceArgs) error {
		close(started)
		<-k.cancelled
		return unix.ECANCELED
	}
	k.replaceStatus = func() (uint64, uint64) { return replaceStateStarted, 100 }
	stubKernel(t, k)
	// The kernel links the target under the pool's devices while it copies.
	disk := filepath.Join(t.TempDir(), "sdd")
	if err := os.WriteFile(disk, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdd")); err != nil {
		t.Fatal(err)
	}
	reports := make(chan struct{}, 1)
	go func() {
		<-started
		<-reports // a poll that found the disk there
		if err := os.Remove(disk); err != nil {
			t.Error(err)
		}
	}()
	err := Replace(context.Background(), dataUUID, 1, "/dev/sdd", func(float64) {
		select {
		case reports <- struct{}{}:
		default:
		}
	})
	if !errors.Is(err, ErrReplaceTargetGone) || !strings.Contains(err.Error(), "/dev/sdd") || strings.Contains(err.Error(), "restart") {
		t.Fatalf("err = %v, want the new disk gone and no restart asked", err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_START 1 /dev/sdd", "REPLACE_CANCEL"}) {
		t.Fatalf("calls = %v", calls)
	}
}

// A cancel the kernel fails is not one it took: it is sent again at the
// next poll, since a replace left running would finish onto the gone disk.
func TestReplaceSendsItsCancelAgainWhenTheFirstFails(t *testing.T) {
	k := raid1Kernel()
	k.replaceStart = func(*devReplaceArgs) error {
		<-k.cancelled
		return unix.ECANCELED
	}
	k.replaceStatus = func() (uint64, uint64) { return replaceStateStarted, 100 }
	stubKernel(t, k)
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdd")); err != nil {
		t.Fatal(err)
	}
	// The link dangles only once the replace runs: a poll saw the disk.
	kernel, failed := fsIoctl, false
	fsIoctl = func(mnt string, req uintptr, arg unsafe.Pointer) error {
		if req == iocDevReplace && (*devReplaceArgs)(arg).Cmd == replaceCmdCancel && !failed {
			failed = true
			return unix.EIO
		}
		return kernel(mnt, req, arg)
	}
	t.Cleanup(func() { fsIoctl = kernel })
	err := replaceWatched(t, k)
	if !errors.Is(err, ErrReplaceTargetGone) || !failed {
		t.Fatalf("err = %v after a failed cancel (%v), want the replace canceled for its gone disk", err, failed)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_START 1 /dev/sdd", "REPLACE_CANCEL"}) {
		t.Fatalf("calls = %v", calls)
	}
}

// replaceWatched replaces device 1 onto /dev/sdd, whose link under the
// pool's devices the caller made, with the link read as reaching its disk
// when the replace starts.
func replaceWatched(t *testing.T, _ *fakeKernel) error {
	t.Helper()
	link := filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdd")
	gone, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gone, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	first := true
	return Replace(context.Background(), dataUUID, 1, "/dev/sdd", func(float64) {
		if first {
			first = false
			if err := os.Remove(gone); err != nil {
				t.Error(err)
			}
		}
	})
}

// A link of the target's name that reaches nothing before the replace
// starts, as a member that dropped out leaves, is not the target going
// away: the replace runs to its end.
func TestReplaceIsNotCanceledByALinkThatDangledBefore(t *testing.T) {
	k := raid1Kernel()
	polls := make(chan struct{}, 8)
	k.replaceStart = func(*devReplaceArgs) error {
		<-polls
		<-polls
		return nil
	}
	k.replaceStatus = func() (uint64, uint64) {
		select {
		case polls <- struct{}{}:
		default:
		}
		return replaceStateStarted, 100
	}
	stubKernel(t, k)
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdd")); err != nil {
		t.Fatal(err)
	}
	if err := Replace(context.Background(), dataUUID, 1, "/dev/sdd", func(float64) {}); err != nil {
		t.Fatalf("Replace = %v", err)
	}
	if calls := k.Calls(); slices.Contains(calls, "REPLACE_CANCEL") {
		t.Fatalf("calls = %v, want no cancel", calls)
	}
}

// A kernel that marks the gone target missing miscounts the pool's writable
// disks from then on, so the failure asks for a restart.
func TestReplaceAsksForARestartWhenTheKernelMarkedItsTargetMissing(t *testing.T) {
	k := raid1Kernel()
	k.replaceStart = func(*devReplaceArgs) error {
		<-k.cancelled
		return unix.ECANCELED
	}
	k.replaceStatus = func() (uint64, uint64) { return replaceStateStarted, 100 }
	stubKernel(t, k)
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdd")); err != nil {
		t.Fatal(err)
	}
	info := filepath.Join(sysFSBtrfs, dataUUID, "devinfo", "0")
	if err := os.MkdirAll(info, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info, "missing"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := replaceWatched(t, k)
	if !errors.Is(err, ErrReplaceTargetGone) || !strings.Contains(err.Error(), "restart the server") {
		t.Fatalf("err = %v, want the new disk gone and a restart asked", err)
	}
}

// TestReplaceResendsALostCancel covers a cancel sent before the replace
// claimed the pool: the kernel answers it without an error and with the
// result "not started", so it is sent again until one is taken.
func TestReplaceResendsALostCancel(t *testing.T) {
	k := raid1Kernel()
	ctx, cancel := context.WithCancel(context.Background())
	lost, claimed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	k.replaceStart = func(*devReplaceArgs) error {
		cancel()
		select { // the replace claims the pool only after a cancel was lost
		case <-lost:
		case <-time.After(10 * time.Second):
			return errors.New("no cancel was sent")
		}
		close(claimed)
		select {
		case <-k.cancelled:
			return unix.ECANCELED
		case <-time.After(10 * time.Second):
			return errors.New("no resent cancel landed")
		}
	}
	k.replaceCancel = func() uint64 {
		select {
		case <-claimed:
			return 0
		default:
			once.Do(func() { close(lost) })
			return replaceResultNotStarted
		}
	}
	stubKernel(t, k)
	if err := Replace(ctx, dataUUID, 1, "/dev/sdd", func(float64) {}); err == nil || err.Error() != "replace of device 1 canceled" {
		t.Fatalf("err = %v", err)
	}
	// Ticks may lose more cancels before the replace claims the pool.
	if calls, want := slices.Compact(k.Calls()), []string{"REPLACE_START 1 /dev/sdd", "REPLACE_CANCEL"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestBalanceArgs(t *testing.T) {
	cases := []struct {
		name string
		opts BalanceOptions
		want func(*testing.T, balanceArgs)
	}{
		{"convert both", BalanceOptions{DataProfile: new("raid1"), MetadataProfile: new("raid1c3")}, func(t *testing.T, a balanceArgs) {
			if a.Flags != balanceData|balanceMetadata|balanceSystem || a.Data.Flags != balanceArgsConvert || a.Data.Target != bgRaid1 ||
				a.Meta.Target != bgRaid1c3 || a.Sys != a.Meta {
				t.Errorf("args = %+v", a)
			}
		}},
		{"single uses the extended bit", BalanceOptions{DataProfile: new("single")}, func(t *testing.T, a balanceArgs) {
			if a.Flags != balanceData || a.Data.Target != bgSingle || a.Meta.Flags != 0 {
				t.Errorf("args = %+v", a)
			}
		}},
		{"usage filter", BalanceOptions{DataUsageMax: new(50)}, func(t *testing.T, a balanceArgs) {
			if a.Flags != balanceData || a.Data.Flags != balanceArgsUsage || a.Data.Usage != 50 {
				t.Errorf("args = %+v", a)
			}
		}},
		{"full", BalanceOptions{}, func(t *testing.T, a balanceArgs) {
			if a.Flags != balanceData|balanceMetadata|balanceSystem || a.Data.Flags != 0 || a.Meta.Flags != 0 {
				t.Errorf("args = %+v", a)
			}
		}},
	}
	for _, c := range cases {
		k := threeDiskKernel()
		var got balanceArgs
		k.balance = func(a *balanceArgs) error {
			got = *a
			return nil
		}
		stubKernel(t, k)
		if err := Balance(context.Background(), dataUUID, c.opts, func(float64) {}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		c.want(t, got)
	}
}

func TestBalanceRefusesBeforeRunning(t *testing.T) {
	k := raid1Kernel()
	stubKernel(t, k)
	if err := Balance(context.Background(), dataUUID, BalanceOptions{DataProfile: new("raid10")}, func(float64) {}); err == nil || err.Error() != "profile raid10 needs at least 4 devices" {
		t.Fatalf("err = %v", err)
	}
	if err := Balance(context.Background(), dataUUID, BalanceOptions{DataUsageMax: new(120)}, func(float64) {}); err == nil || !strings.Contains(err.Error(), "percentage") {
		t.Fatalf("err = %v", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("calls after refusal: %v", calls)
	}
}

// A balance without a convert would write what it moves as single on the
// disks present, so a pool missing a disk is balanced only by a convert.
func TestBalanceOfADegradedPoolOnlyConverts(t *testing.T) {
	k := raid1Kernel()
	k.devices[2].path = ""
	stubKernel(t, k)
	for _, opts := range []BalanceOptions{{}, {DataUsageMax: new(50)}} {
		if err := Balance(context.Background(), dataUUID, opts, func(float64) {}); !errors.Is(err, errDiskMissing) {
			t.Fatalf("balance %+v: err = %v", opts, err)
		}
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("calls after refusal: %v", calls)
	}
	if err := Balance(context.Background(), dataUUID, BalanceOptions{DataProfile: new("single"), MetadataProfile: new("dup")}, func(float64) {}); err != nil {
		t.Fatalf("convert: %v", err)
	}
}

func TestBalanceCancelsWithContextAndReportsProgress(t *testing.T) {
	k := raid1Kernel()
	k.balanceProgress = func() (balanceArgs, error) {
		return balanceArgs{State: balanceStateRunning, Stat: balanceProgress{Expected: 200, Completed: 50}}, nil
	}
	k.balance = func(*balanceArgs) error {
		<-k.cancelled
		return unix.ECANCELED
	}
	stubKernel(t, k)
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var reported []float64
	err := Balance(ctx, dataUUID, BalanceOptions{}, func(p float64) {
		mu.Lock()
		reported = append(reported, p)
		mu.Unlock()
		cancel() // once progress has been seen, cancel
	})
	if err == nil || err.Error() != "balance canceled" {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) == 0 || reported[0] != 25 {
		t.Fatalf("reported = %v", reported)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"BALANCE flags=7", "BALANCE_CTL 2"}) {
		t.Fatalf("calls = %v", calls)
	}
}

func TestBalanceProgressAndCancel(t *testing.T) {
	k := raid1Kernel()
	stubKernel(t, k)
	if _, _, err := balanceProgressOf("/data"); !errors.Is(err, unix.ENOTCONN) {
		t.Fatalf("no balance: err = %v", err)
	}
	k.balanceProgress = func() (balanceArgs, error) {
		return balanceArgs{State: balanceStateRunning | balanceStatePauseReq, Stat: balanceProgress{Expected: 4, Completed: 1}}, nil
	}
	if state, pct, err := balanceProgressOf("/data"); err != nil || state != balanceStateRunning|balanceStatePauseReq || pct != 25 {
		t.Fatalf("pausing: state=%d pct=%v err=%v", state, pct, err)
	}
	k.fail = map[uintptr]error{iocBalanceCtl: unix.ENOTCONN}
	if err := BalanceCancel(context.Background(), dataUUID); err == nil || err.Error() != "no balance is running" {
		t.Fatalf("cancel: err = %v", err)
	}
}

// The host pauses the balance at shutdown and then cancels the job's
// context. A cancel then would delete the balance, paused or being paused,
// so none is sent.
func TestBalancePauseIsNotCanceledByTheJobContext(t *testing.T) {
	for _, c := range []struct {
		name  string
		state uint64 // BALANCE_PROGRESS once the pause was asked for
	}{
		{"paused", 0},
		{"pausing", balanceStateRunning | balanceStatePauseReq},
	} {
		k := raid1Kernel()
		looked := make(chan struct{}, 1)
		k.balanceProgress = func() (balanceArgs, error) {
			select {
			case <-k.cancelled:
				looked <- struct{}{}
				return balanceArgs{State: c.state}, nil
			default:
				return balanceArgs{State: balanceStateRunning}, nil
			}
		}
		started := make(chan struct{})
		k.balance = func(a *balanceArgs) error {
			close(started)
			<-k.cancelled // the pause
			// The canceled context looks before the paused ioctl returns.
			select {
			case <-looked:
			case <-time.After(10 * time.Second):
				return errors.New("the canceled context did not read the balance state")
			}
			a.State = balanceStatePauseReq
			return unix.ECANCELED
		}
		stubKernel(t, k)
		progressInterval = time.Hour // only the context's cancel reads progress
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() { ended <- Balance(ctx, dataUUID, BalanceOptions{}, func(float64) {}) }()
		<-started
		if paused, err := PauseBalance(context.Background(), dataUUID); err != nil || !paused {
			t.Fatalf("%s: pause: paused=%v err=%v", c.name, paused, err)
		}
		cancel()
		if err := <-ended; !errors.Is(err, errBalancePaused) {
			t.Fatalf("%s: err = %v, want %v", c.name, err, errBalancePaused)
		}
		if calls, want := k.Calls(), []string{"BALANCE flags=7", "BALANCE_CTL 1"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("%s: calls = %v, want %v", c.name, calls, want)
		}
	}
}

// Suspend checkpoints a pause only when there was a balance to pause.
func TestPauseBalanceReportsWhetherItPaused(t *testing.T) {
	for _, c := range []struct {
		name       string
		ctl        error
		wantPaused bool
		wantErr    bool
	}{
		{"running", nil, true, false},
		{"none", unix.ENOTCONN, false, false},
		{"failed", unix.EPERM, false, true},
	} {
		k := raid1Kernel()
		if c.ctl != nil {
			k.fail = map[uintptr]error{iocBalanceCtl: c.ctl}
		}
		stubKernel(t, k)
		paused, err := PauseBalance(context.Background(), dataUUID)
		if paused != c.wantPaused || (err != nil) != c.wantErr {
			t.Fatalf("%s: paused=%v err=%v", c.name, paused, err)
		}
	}
}

// A balance that ends between the state read and the cancel is no failure
// to cancel, so only a real failure is logged.
func TestCancelRunningBalanceWarnsOnlyOnARealFailure(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	for _, c := range []struct {
		ctl  error
		warn bool
	}{{unix.ENOTCONN, false}, {unix.EIO, true}} {
		logs.Reset()
		k := raid1Kernel()
		k.balanceProgress = func() (balanceArgs, error) { return balanceArgs{State: balanceStateRunning}, nil }
		k.fail = map[uintptr]error{iocBalanceCtl: c.ctl}
		stubKernel(t, k)
		cancelRunningBalance("/data")
		if warned := strings.Contains(logs.String(), "btrfs balance not canceled"); warned != c.warn {
			t.Fatalf("cancel failing with %v: warned=%v, logs %q", c.ctl, warned, logs.String())
		}
	}
}

// The cancel route cancels the balance in the kernel while the job's context
// is live: the job ends canceled, not failed.
func TestBalanceCanceledElsewhereEndsCanceled(t *testing.T) {
	k := raid1Kernel()
	k.balance = func(a *balanceArgs) error {
		a.State = balanceStateCancelReq
		return unix.ECANCELED
	}
	stubKernel(t, k)
	if err := Balance(context.Background(), dataUUID, BalanceOptions{}, func(float64) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want one wrapping context.Canceled", err)
	}
}

func TestResumeBalanceResumesAPausedBalance(t *testing.T) {
	k := raid1Kernel()
	k.balanceProgress = func() (balanceArgs, error) { return balanceArgs{}, nil } // paused
	var got balanceArgs
	k.balance = func(a *balanceArgs) error {
		got = *a
		return nil
	}
	stubKernel(t, k)
	if err := ResumeBalance(context.Background(), dataUUID, BalanceOptions{DataProfile: new("single")}, true, func(float64) {}); err != nil {
		t.Fatal(err)
	}
	if got != (balanceArgs{Flags: balanceResume}) {
		t.Fatalf("args = %+v, want only the resume flag", got)
	}
	if calls, want := k.Calls(), []string{"BALANCE flags=16"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}

	// The kernel resumed it first (EINPROGRESS): follow it to its end.
	k = raid1Kernel()
	reads := 0
	k.balanceProgress = func() (balanceArgs, error) {
		if reads++; reads > 1 {
			return balanceArgs{}, unix.ENOTCONN
		}
		return balanceArgs{}, nil
	}
	k.balance = func(*balanceArgs) error { return unix.EINPROGRESS }
	stubKernel(t, k)
	if err := ResumeBalance(context.Background(), dataUUID, BalanceOptions{}, true, func(float64) {}); err != nil {
		t.Fatalf("resumed by the kernel: %v", err)
	}
}

func TestResumeBalanceObservesAKernelRun(t *testing.T) {
	for _, c := range []struct {
		name string
		end  error // what BALANCE_PROGRESS gives after three running reads
		want error
	}{
		{"finished", unix.ENOTCONN, nil},
		{"paused", nil, errBalancePaused},
	} {
		k := raid1Kernel()
		reads := 0
		// Running for the pool's inventory, ResumeBalance's look and one
		// tick of observeBalance.
		k.balanceProgress = func() (balanceArgs, error) {
			if reads++; reads > 3 {
				return balanceArgs{}, c.end
			}
			return balanceArgs{State: balanceStateRunning, Stat: balanceProgress{Expected: 4, Completed: 1}}, nil
		}
		stubKernel(t, k)
		var reported []float64
		err := ResumeBalance(context.Background(), dataUUID, BalanceOptions{}, true, func(p float64) { reported = append(reported, p) })
		if !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Fatalf("%s: err = %v, want %v", c.name, err, c.want)
		}
		if calls := k.Calls(); len(calls) != 0 {
			t.Fatalf("%s: calls = %v, want none", c.name, calls)
		}
		if !reflect.DeepEqual(reported, []float64{25}) {
			t.Fatalf("%s: reported = %v", c.name, reported)
		}
	}
}

func TestResumeBalanceRerunsOnlyWhenNotPaused(t *testing.T) {
	k := raid1Kernel() // no balance: BALANCE_PROGRESS gives ENOTCONN
	var got balanceArgs
	k.balance = func(a *balanceArgs) error {
		got = *a
		return nil
	}
	stubKernel(t, k)
	opts := BalanceOptions{DataProfile: new("single")}
	if err := ResumeBalance(context.Background(), dataUUID, opts, false, func(float64) {}); err != nil {
		t.Fatal(err)
	}
	if got.Flags != balanceData || got.Data.Flags != balanceArgsConvert|balanceArgsSoft || got.Data.Target != bgSingle {
		t.Fatalf("args = %+v, want a soft convert of data", got)
	}
	if calls := k.Calls(); len(calls) != 1 {
		t.Fatalf("calls = %v, want one balance", calls)
	}

	// This job paused it, so a balance gone has ended: the kernel resumed it
	// at mount and finished it before the host started.
	k = raid1Kernel()
	stubKernel(t, k)
	if err := ResumeBalance(context.Background(), dataUUID, opts, true, func(float64) {}); err != nil {
		t.Fatalf("paused then gone: err = %v, want nil", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("paused then gone: calls = %v, want none", calls)
	}
}

func TestResumeBalanceRefusesADegradedPool(t *testing.T) {
	k := threeDiskKernel()
	k.devices[2].path = ""
	k.balanceProgress = func() (balanceArgs, error) { return balanceArgs{}, nil } // paused
	stubKernel(t, k)
	if err := ResumeBalance(context.Background(), dataUUID, BalanceOptions{}, true, func(float64) {}); !errors.Is(err, errDiskMissing) || err.Error() != "pool "+dataUUID+" is degraded; balance not resumed: a disk is missing" {
		t.Fatalf("err = %v", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
}

func TestBalanceResultRequiresConvertedProfiles(t *testing.T) {
	k := raid1Kernel() // data raid1, metadata raid1
	stubKernel(t, k)
	if _, err := BalanceResult(context.Background(), dataUUID, new("raid1"), nil); err != nil {
		t.Fatalf("converted: %v", err)
	}
	if _, err := BalanceResult(context.Background(), dataUUID, new("single"), nil); err == nil || !strings.Contains(err.Error(), "without converting data to single") {
		t.Fatalf("stale: err = %v", err)
	}
	if _, err := BalanceResult(context.Background(), dataUUID, nil, new("dup")); err == nil || !strings.Contains(err.Error(), "metadata to dup") {
		t.Fatalf("metadata: err = %v", err)
	}
}

func TestReplaceResultRequiresNewDevice(t *testing.T) {
	k := raid1Kernel()
	replaceStates(k, replaceStateFinished)
	stubKernel(t, k)
	if _, err := ReplaceResult(context.Background(), dataUUID, 2, "/dev/sdb1"); err != nil {
		t.Fatalf("installed: %v", err)
	}
	if _, err := ReplaceResult(context.Background(), dataUUID, 2, "/dev/sdd"); err == nil || !strings.Contains(err.Error(), "without installing /dev/sdd") {
		t.Fatalf("not installed: err = %v", err)
	}
}

// The kernel's word that a replace finished is not enough: in the test VM
// a target that died during the copy was installed dead, the commit that
// ended the replace aborted and forced the pool read-only, and the ioctl
// still returned success with DEV_INFO naming the dead target. ReplaceResult
// and ResumeReplace check the pool is writable and holds the new disk, and
// the kernel says the replace finished.
func TestReplaceResultRefusesAReplaceItCannotVerify(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(k *fakeKernel)
		want  string
	}{
		{"read-only", func(k *fakeKernel) { k.readOnly = true }, "the pool went read-only"},
		// Nothing holds the device behind the kernel's link: dropped out.
		{"not held", func(*fakeKernel) { notBusy("/dev/sdb1", nil) }, "the new disk /dev/sdb1 is not working in the pool"},
		{"gone", func(*fakeKernel) { notBusy("/dev/sdb1", os.ErrNotExist) }, "the pool does not hold the new disk /dev/sdb1"},
		{"still running", func(k *fakeKernel) { replaceStates(k, replaceStateStarted) }, "the kernel reports it running, not finished"},
		{"canceled", func(k *fakeKernel) { replaceStates(k, replaceStateCanceled) }, "the kernel reports it canceled, not finished"},
	} {
		k := raid1Kernel()
		replaceStates(k, replaceStateFinished)
		stubKernel(t, k)
		c.setup(k)
		_, err := ReplaceResult(context.Background(), dataUUID, 2, "/dev/sdb1")
		if !errors.Is(err, ErrReplaceUnverified) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: ReplaceResult = %v, want %q", c.name, err, c.want)
		}
	}
	// A dead target the kernel's link no longer reaches reads dropped out.
	k := raid1Kernel()
	replaceStates(k, replaceStateFinished)
	stubKernel(t, k)
	goneLink(t, "sdb1")
	if _, err := ReplaceResult(context.Background(), dataUUID, 2, "/dev/sdb1"); !errors.Is(err, ErrReplaceUnverified) || !strings.Contains(err.Error(), "is not working in the pool") {
		t.Errorf("dropped out: ReplaceResult = %v", err)
	}
	// ResumeReplace checks a finish the same way.
	k = raid1Kernel()
	k.readOnly = true
	replaceStates(k, replaceStateFinished)
	k.replaceStarted = 1_800_000_000
	stubKernel(t, k)
	if err := ResumeReplace(context.Background(), dataUUID, 2, time.Unix(1_800_000_000, 0), func(float64) {}); !errors.Is(err, ErrReplaceUnverified) {
		t.Errorf("ResumeReplace on a read-only pool = %v, want %v", err, ErrReplaceUnverified)
	}
}

// A source that is missing, one dropped out included, is read only when no
// other copy exists (AVOID), as btrfs replace start -r asks; a present one
// is read first, as btrfs replace start does by default.
func TestReplaceAvoidsAMissingSource(t *testing.T) {
	for _, c := range []struct {
		name string
		gone func(t *testing.T, k *fakeKernel)
		want uint64
	}{
		{"present", func(*testing.T, *fakeKernel) {}, 0},
		{"missing", func(_ *testing.T, k *fakeKernel) { k.devices[2].path = "" }, replaceReadAvoid},
		{"dropped out", func(t *testing.T, _ *fakeKernel) { goneLink(t, "sdb1") }, replaceReadAvoid},
		// The disk in the slot is one an automatic rebuild left unverified: it
		// may hold stale copies no checksum finds, which must not be copied on.
		{"present, with a rebuild of it on record", func(t *testing.T, _ *fakeKernel) {
			err := updatePoolStates(t.Context(), func(s map[string]poolState) {
				s[dataUUID] = poolState{Rebuild: &rebuildRecord{ID: 2, Failed: "the kernel finished it unwatched"}}
			})
			if err != nil {
				t.Fatal(err)
			}
		}, replaceReadAvoid},
		{"present, with a rebuild of another device on record", func(t *testing.T, _ *fakeKernel) {
			err := updatePoolStates(t.Context(), func(s map[string]poolState) {
				s[dataUUID] = poolState{Rebuild: &rebuildRecord{ID: 1, Failed: "failed"}}
			})
			if err != nil {
				t.Fatal(err)
			}
		}, 0},
	} {
		k := raid1Kernel()
		var mode uint64
		k.replaceStart = func(a *devReplaceArgs) error {
			mode = getU64(a.Params[:], replaceContReading)
			return nil
		}
		stubKernel(t, k)
		c.gone(t, k)
		if err := Replace(context.Background(), dataUUID, 2, "/dev/sdd", func(float64) {}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if mode != c.want {
			t.Errorf("%s: mode = %d, want %d", c.name, mode, c.want)
		}
	}
}

// replaceStates makes the fake kernel's STATUS give states in turn, the last
// one from then on, at 25% each.
func replaceStates(k *fakeKernel, states ...uint64) {
	var mu sync.Mutex
	k.replaceStatus = func() (uint64, uint64) {
		mu.Lock()
		defer mu.Unlock()
		state := states[0]
		if len(states) > 1 {
			states = states[1:]
		}
		return state, 250
	}
}

func TestResumeReplaceFollowsAKernelRun(t *testing.T) {
	for _, c := range []struct {
		name    string
		missing bool // device 1 is gone once the replace finished
		wantErr string
	}{
		{"installed", false, ""},
		{"missing", true, "replace of device 1 of pool " + dataUUID + ": the device is missing from the pool; if its new disk went away during the replace, restart the server before doing anything else with the pool, since the kernel then corrupts its own memory until it is restarted: the replace did not leave a working disk"},
	} {
		k := raid1Kernel()
		if c.missing {
			k.devices[1].path = ""
		}
		replaceStates(k, replaceStateStarted, replaceStateStarted, replaceStateFinished)
		k.trees.items = []treeItem{replaceItem(1)}
		stubKernel(t, k)
		var reported []float64
		err := ResumeReplace(context.Background(), dataUUID, 1, time.Time{}, func(p float64) { reported = append(reported, p) })
		if (c.wantErr == "" && err != nil) || (c.wantErr != "" && (err == nil || err.Error() != c.wantErr)) {
			t.Fatalf("%s: err = %v, want %q", c.name, err, c.wantErr)
		}
		if calls := k.Calls(); len(calls) != 0 {
			t.Fatalf("%s: calls = %v, want none: a replace is followed, never started", c.name, calls)
		}
		if !reflect.DeepEqual(reported, []float64{25, 25}) {
			t.Fatalf("%s: reported = %v", c.name, reported)
		}
	}
}

// replaceItem is the dev tree's replace item of a replace copying from src.
func replaceItem(src uint64) treeItem {
	data := make([]byte, 72) // struct btrfs_dev_replace_item
	binary.LittleEndian.PutUint64(data, src)
	return treeItem{tree: devTreeObjectID, typ: devReplaceKey, data: data}
}

// A pool runs one replace at a time, but it need not be this job's: one of
// another device, started by hand before the host came up, is not followed.
func TestResumeReplaceRefusesAnotherDevicesReplace(t *testing.T) {
	k := raid1Kernel()
	replaceStates(k, replaceStateStarted)
	k.trees.items = []treeItem{replaceItem(1)}
	stubKernel(t, k)
	// A replace that is followed never ends here: the deadline fails the test.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := ResumeReplace(ctx, dataUUID, 2, time.Time{}, func(float64) { t.Error("progress reported") })
	if want := "pool " + dataUUID + " is replacing device 1, not device 2"; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}

	// A source that cannot be read is not assumed to be this job's.
	k = raid1Kernel()
	replaceStates(k, replaceStateStarted)
	k.fail = map[uintptr]error{iocTreeSearchV2: unix.EIO}
	stubKernel(t, k)
	err = ResumeReplace(ctx, dataUUID, 2, time.Time{}, func(float64) { t.Error("progress reported") })
	if !errors.Is(err, unix.EIO) {
		t.Fatalf("unread source: err = %v, want EIO", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
}

// A cancel destroys the target of the pool's one replace, which need not be
// this job's: another device's is left running.
func TestCancelReplaceLeavesAnotherDevicesReplace(t *testing.T) {
	k := raid1Kernel()
	replaceStates(k, replaceStateStarted)
	k.trees.items = []treeItem{replaceItem(1)}
	stubKernel(t, k)
	err := CancelReplace(context.Background(), dataUUID, 2)
	if want := "pool " + dataUUID + " is replacing device 1, not device 2"; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
	if err = CancelReplace(context.Background(), dataUUID, 1); err != nil {
		t.Fatal(err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_CANCEL"}) {
		t.Fatalf("calls after its own cancel = %v", calls)
	}
}

// The kernel writes no source once it lost track of it (a degraded mount
// without the source disk), so the replace is followed as before.
func TestResumeReplaceFollowsAnUnnamedSource(t *testing.T) {
	k := raid1Kernel()
	replaceStates(k, replaceStateStarted, replaceStateFinished)
	k.trees.items = []treeItem{replaceItem(^uint64(0))}
	stubKernel(t, k)
	if err := ResumeReplace(context.Background(), dataUUID, 2, time.Time{}, func(float64) {}); err != nil {
		t.Fatal(err)
	}
}

// STATUS keeps the last replace's end, so a FINISHED read at once is this
// job's only when that replace started no earlier than the job.
func TestResumeReplaceRefusesAStaleFinished(t *testing.T) {
	since := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name    string
		state   uint64
		started uint64
		since   time.Time
	}{
		{"an earlier replace finished", replaceStateFinished, 1_799_999_999, since},
		{"no job start to compare", replaceStateFinished, 1_800_000_000, time.Time{}},
		{"canceled", replaceStateCanceled, 1_800_000_000, since},
		{"never started", 0, 0, since},
	} {
		k := raid1Kernel()
		replaceStates(k, c.state)
		k.replaceStarted = c.started
		stubKernel(t, k)
		err := ResumeReplace(context.Background(), dataUUID, 2, c.since, func(float64) {})
		if want := "the replace of device 2 did not survive the interruption; start it again"; err == nil || err.Error() != want {
			t.Fatalf("%s: err = %v, want %s", c.name, err, want)
		}
		if calls := k.Calls(); len(calls) != 0 {
			t.Fatalf("%s: calls = %v, want none", c.name, calls)
		}
	}
}

// After a power loss the kernel may finish the replace at mount before the
// host starts: a FINISHED that started in the job's second or later is it.
func TestResumeReplaceTrustsAFinishedReplaceItStarted(t *testing.T) {
	since := time.Unix(1_800_000_000, 600_000_000) // the kernel keeps whole seconds
	for _, started := range []uint64{1_800_000_000, 1_800_000_042} {
		k := raid1Kernel()
		replaceStates(k, replaceStateFinished)
		k.replaceStarted = started
		stubKernel(t, k)
		if err := ResumeReplace(context.Background(), dataUUID, 2, since, func(float64) {}); err != nil {
			t.Fatalf("started %d: %v", started, err)
		}
		if calls := k.Calls(); len(calls) != 0 {
			t.Fatalf("started %d: calls = %v, want none", started, calls)
		}
	}
	// It still needs the device in the pool.
	k := raid1Kernel()
	k.devices[2].path = ""
	replaceStates(k, replaceStateFinished)
	k.replaceStarted = 1_800_000_000
	stubKernel(t, k)
	if err := ResumeReplace(context.Background(), dataUUID, 2, since, func(float64) {}); !errors.Is(err, ErrReplaceUnverified) || !strings.Contains(err.Error(), "the device is missing") {
		t.Fatalf("missing device: err = %v", err)
	}
}

// The context ending stops the following but leaves the replace to the
// caller, which cancels it only when the user asked.
func TestResumeReplaceDoesNotCancelOnContextEnd(t *testing.T) {
	k := raid1Kernel()
	replaceStates(k, replaceStateStarted)
	stubKernel(t, k)
	ctx, cancel := context.WithCancel(context.Background())
	err := ResumeReplace(ctx, dataUUID, 2, time.Time{}, func(float64) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
	if err = CancelReplace(context.Background(), dataUUID, 2); err != nil {
		t.Fatal(err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_CANCEL"}) {
		t.Fatalf("calls after CancelReplace = %v", calls)
	}
}

// followedKernel is a raid1 pool whose kernel runs a replace of device 2
// onto devid 0 at target that no call of the test started: STATUS says it
// runs until a cancel reaches it, canceled from then on, and finished after
// finishAfter reads with no cancel. The kernel links the target under the
// pool's devices to the file it returns, which the test removes for the disk
// to go.
func followedKernel(t *testing.T, target string, finishAfter int) (*fakeKernel, string) {
	t.Helper()
	k := raid1Kernel()
	k.trees.items = []treeItem{replaceItem(2)}
	var mu sync.Mutex
	state, reads := uint64(replaceStateStarted), 0
	k.replaceStatus = func() (uint64, uint64) {
		mu.Lock()
		defer mu.Unlock()
		if reads++; state == replaceStateStarted && reads > finishAfter {
			state = replaceStateFinished
		}
		return state, 250
	}
	k.replaceCancel = func() uint64 {
		mu.Lock()
		defer mu.Unlock()
		state = replaceStateCanceled
		return 0
	}
	stubKernel(t, k)
	// After stubKernel, which would make it a member's folder in sysfs.
	k.devices[0] = &fakeDevice{path: target}
	disk := filepath.Join(t.TempDir(), "sdd")
	if err := os.WriteFile(disk, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdd")); err != nil {
		t.Fatal(err)
	}
	return k, disk
}

// A replace that is followed rather than started is canceled when its new
// disk goes away, as one Replace started is, and fails saying so; a target
// that stays is followed to the finish and checked as before.
func TestResumeReplaceCancelsWhenItsTargetDropsOut(t *testing.T) {
	k, disk := followedKernel(t, "/dev/sdd", 1000)
	first := true
	err := ResumeReplace(context.Background(), dataUUID, 2, time.Time{}, func(float64) {
		if first {
			first = false
			if err := os.Remove(disk); err != nil {
				t.Error(err)
			}
		}
	})
	if !errors.Is(err, ErrReplaceTargetGone) || err.Error() != "replace of device 2 onto /dev/sdd canceled: "+ErrReplaceTargetGone.Error() {
		t.Fatalf("err = %v, want the new disk gone and no restart asked", err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_CANCEL"}) {
		t.Fatalf("calls = %v, want the followed replace canceled", calls)
	}

	k, _ = followedKernel(t, "/dev/sdd", 3)
	if err := ResumeReplace(context.Background(), dataUUID, 2, time.Time{}, func(float64) {}); err != nil {
		t.Fatalf("a target that stays: %v", err)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("a target that stays: calls = %v, want none", calls)
	}
}

// A target already gone when the follow starts is canceled at once: the
// kernel would finish the replace onto it all the same. 7.1 and later mark
// it missing and name it "<missing disk>"; 7.0 keeps its path, whose link
// reaches nothing and whose node names nothing the pool holds. A link that
// reaches nothing while the target's path is a device something holds is
// one a member left under that name, and the replace runs on.
func TestResumeReplaceCancelsATargetGoneBeforeTheFollow(t *testing.T) {
	for _, c := range []struct {
		name     string
		target   string
		marked   bool  // the kernel marked devid 0 missing
		node     error // what an exclusive open of /dev/sdd fails with
		want     string
		canceled bool
	}{
		{"marked missing (7.1)", missingDiskName, true, unix.EBUSY, "replace of device 2 canceled: " + ErrReplaceTargetGone.Error() + "; restart the server soon", true},
		{"its node gone (7.0)", "/dev/sdd", false, os.ErrNotExist, "replace of device 2 onto /dev/sdd canceled: " + ErrReplaceTargetGone.Error(), true},
		{"its name another disk's", "/dev/sdd", false, nil, "replace of device 2 onto /dev/sdd canceled: " + ErrReplaceTargetGone.Error(), true},
		{"a link a member left", "/dev/sdd", false, unix.EBUSY, "", false},
	} {
		k := goneBeforeTheFollow(t, c.target, c.marked, c.node)
		err := ResumeReplace(context.Background(), dataUUID, 2, time.Time{}, func(float64) {})
		switch {
		case !c.canceled && err != nil:
			t.Fatalf("%s: err = %v, want the replace followed to its finish", c.name, err)
		case c.canceled && (!errors.Is(err, ErrReplaceTargetGone) || !strings.HasPrefix(err.Error(), c.want) || c.marked != strings.Contains(err.Error(), "restart")):
			t.Fatalf("%s: err = %v, want %q, a restart asked only where the kernel marked the target missing", c.name, err, c.want)
		}
		want := []string(nil)
		if c.canceled {
			want = []string{"REPLACE_CANCEL"}
		}
		if calls := k.Calls(); !reflect.DeepEqual(calls, want) {
			t.Fatalf("%s: calls = %v, want %v", c.name, calls, want)
		}
	}
}

// goneBeforeTheFollow is followedKernel with the target's link reaching
// nothing before the follow starts, devid 0 marked missing when marked, and
// an exclusive open of /dev/sdd failing with node (nil: it works).
func goneBeforeTheFollow(t *testing.T, target string, marked bool, node error) *fakeKernel {
	t.Helper()
	k, disk := followedKernel(t, target, 3)
	if err := os.Remove(disk); err != nil {
		t.Fatal(err)
	}
	if marked {
		info := filepath.Join(sysFSBtrfs, dataUUID, "devinfo", "0")
		if err := os.MkdirAll(info, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(info, "missing"), []byte("1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	held := deviceNotBusy
	deviceNotBusy = func(device string) error {
		switch {
		case device != "/dev/sdd":
			return held(device)
		case node == nil:
			return nil
		}
		return fmt.Errorf("open %s: %w", device, node)
	}
	t.Cleanup(func() { deviceNotBusy = held })
	return k
}

// The kernel's mark of the target missing (7.1) cancels a replace Replace
// started too, also when no link of the target is watched.
func TestReplaceCancelsWhenTheKernelMarksItsTargetMissing(t *testing.T) {
	k := raid1Kernel()
	k.replaceStart = func(*devReplaceArgs) error {
		select {
		case <-k.cancelled:
			return unix.ECANCELED
		case <-time.After(10 * time.Second):
			return errors.New("the replace was not canceled")
		}
	}
	k.replaceStatus = func() (uint64, uint64) { return replaceStateStarted, 100 }
	stubKernel(t, k)
	info := filepath.Join(sysFSBtrfs, dataUUID, "devinfo", "0")
	if err := os.MkdirAll(info, 0o755); err != nil {
		t.Fatal(err)
	}
	first := true
	err := Replace(context.Background(), dataUUID, 1, "/dev/sdd", func(float64) {
		if first {
			first = false
			if err := os.WriteFile(filepath.Join(info, "missing"), []byte("1\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
	})
	if !errors.Is(err, ErrReplaceTargetGone) || !strings.Contains(err.Error(), "restart the server") {
		t.Fatalf("err = %v, want the new disk gone and a restart asked", err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_START 1 /dev/sdd", "REPLACE_CANCEL"}) {
		t.Fatalf("calls = %v", calls)
	}
}

// cancelRefusal is what the kernel stores in a cancel's Result when it
// refuses it: btrfs_dev_replace_cancel's negative errno.
func cancelRefusal(errno unix.Errno) uint64 {
	e := int64(errno)
	return uint64(-e)
}

// The kernel answers a cancel it refuses with a negative errno in Result and
// no error from the ioctl: that is the errno, not a cancel taken.
func TestCancelReplaceReturnsTheKernelsRefusal(t *testing.T) {
	for _, c := range []struct {
		result   uint64
		canceled bool
		err      error
	}{
		{0, true, nil},
		{replaceResultNotStarted, false, nil},
		{cancelRefusal(unix.EROFS), false, unix.EROFS},
		{cancelRefusal(unix.EINVAL), false, unix.EINVAL},
	} {
		k := raid1Kernel()
		k.replaceCancel = func() uint64 { return c.result }
		stubKernel(t, k)
		canceled, err := cancelReplace("/data")
		if canceled != c.canceled || !errors.Is(err, c.err) || (c.err == nil) != (err == nil) {
			t.Fatalf("result %#x: canceled %v, err %v; want %v, %v", c.result, canceled, err, c.canceled, c.err)
		}
	}
	k := raid1Kernel()
	k.replaceCancel = func() uint64 { return cancelRefusal(unix.EROFS) }
	stubKernel(t, k)
	if err := CancelReplace(context.Background(), dataUUID, 2); !errors.Is(err, unix.EROFS) {
		t.Fatalf("CancelReplace on a read-only pool = %v, want EROFS", err)
	}
}

// A read-only pool refuses the cancel of a replace whose new disk went away,
// and may never end the replace: the follow ends at once with the failure
// and the kernel's refusal, sending the cancel once.
func TestResumeReplaceEndsWhenAReadOnlyPoolRefusesTheCancel(t *testing.T) {
	k, disk := followedKernel(t, "/dev/sdd", 1<<30)
	k.replaceCancel = func() uint64 { return cancelRefusal(unix.EROFS) }
	if err := os.Remove(disk); err != nil {
		t.Fatal(err)
	}
	held := deviceNotBusy
	deviceNotBusy = func(device string) error { return fmt.Errorf("open %s: %w", device, os.ErrNotExist) }
	t.Cleanup(func() { deviceNotBusy = held })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := ResumeReplace(ctx, dataUUID, 2, time.Time{}, func(float64) {})
	if !errors.Is(err, ErrReplaceTargetGone) || !errors.Is(err, unix.EROFS) || !strings.HasPrefix(err.Error(), "replace of device 2 onto /dev/sdd not canceled: ") {
		t.Fatalf("err = %v, want the new disk gone and the cancel refused", err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_CANCEL"}) {
		t.Fatalf("calls = %v, want one cancel", calls)
	}
}

// A replace Replace started whose cancel a read-only pool refuses is not
// sent the cancel again, and fails saying the disk went and the cancel was
// refused, with how the kernel ended it.
func TestReplaceDoesNotResendACancelAReadOnlyPoolRefused(t *testing.T) {
	k := raid1Kernel()
	ended := make(chan struct{})
	var once sync.Once
	reads := 0
	k.replaceStart = func(*devReplaceArgs) error {
		select {
		case <-ended:
			return unix.EIO
		case <-time.After(10 * time.Second):
			return errors.New("the replace never ended")
		}
	}
	k.replaceStatus = func() (uint64, uint64) {
		if reads++; reads > 20 {
			once.Do(func() { close(ended) })
		}
		return replaceStateStarted, 100
	}
	k.replaceCancel = func() uint64 { return cancelRefusal(unix.EROFS) }
	stubKernel(t, k)
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdd")); err != nil {
		t.Fatal(err)
	}
	err := replaceWatched(t, k)
	if !errors.Is(err, ErrReplaceTargetGone) || !errors.Is(err, unix.EROFS) || !errors.Is(err, unix.EIO) || !strings.Contains(err.Error(), "not canceled") {
		t.Fatalf("err = %v, want the new disk gone, the cancel refused and the kernel's end", err)
	}
	if calls := k.Calls(); !reflect.DeepEqual(calls, []string{"REPLACE_START 1 /dev/sdd", "REPLACE_CANCEL"}) {
		t.Fatalf("calls = %v, want one cancel", calls)
	}
}

func TestResumeReplaceReportsSuspended(t *testing.T) {
	k := raid1Kernel()
	replaceStates(k, replaceStateSuspended)
	stubKernel(t, k)
	err := ResumeReplace(context.Background(), dataUUID, 2, time.Time{}, func(float64) {})
	if want := "the kernel suspended the replace of device 2; remount the pool to continue it"; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
	if calls := k.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
}

func TestGrowDeviceAndSetLabel(t *testing.T) {
	k := raid1Kernel()
	stubKernel(t, k)
	if err := GrowDevice(context.Background(), dataUUID, 2); err != nil {
		t.Fatal(err)
	}
	if err := GrowDevice(context.Background(), dataUUID, 9); err == nil {
		t.Fatal("grow of unknown device succeeded")
	}
	if err := SetLabel(context.Background(), dataUUID, "tank"); err != nil {
		t.Fatal(err)
	}
	if err := SetLabel(context.Background(), dataUUID, "a/b"); err == nil {
		t.Fatal("bad label accepted")
	}
	if want := []string{"RESIZE 2:max", "SET_FSLABEL tank"}; !reflect.DeepEqual(k.Calls(), want) {
		t.Fatalf("calls = %v, want %v", k.Calls(), want)
	}
}
