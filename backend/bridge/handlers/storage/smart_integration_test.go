package storage

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
)

// TestSmartSelfTestIntegration runs the self-test job on a real drive: the
// test VMs' disks have no SMART, so nothing there runs a self-test to its
// end. It needs root, smartmontools and a drive named in
// LINUXIO_SMART_DEVICE (make test-smart-integration SMART_DEVICE=sda). A
// self-test only reads the drive; the short one takes about two minutes on
// most drives, and the extended one this starts is aborted at once.
func TestSmartSelfTestIntegration(t *testing.T) {
	device := strings.TrimPrefix(os.Getenv("LINUXIO_SMART_DEVICE"), "/dev/")
	if device == "" {
		t.Skip("set LINUXIO_SMART_DEVICE to a drive with SMART, such as sda or nvme0n1, and run as root")
	}
	t.Run("a short test runs to its end and is in the drive's log", func(t *testing.T) { smartShortRunsToItsEnd(t, device) })
	t.Run("a canceled test is aborted in the drive", func(t *testing.T) { smartCancelAbortsTheTest(t, device) })
}

// smartJobEnd is how a self-test job ended.
type smartJobEnd struct {
	result SmartTestResult
	err    error
}

// idleSmartDrive is the drive as the job reads it, with no test running. A
// test the drive runs already is given five minutes to end, which a short
// one needs less of: an earlier run of this test that was stopped by hand
// leaves one, as does smartd or a LinuxIO on the same host.
func idleSmartDrive(t *testing.T, device string) smartDrive {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	for waited := false; ; waited = true {
		drive, err := readSmartDrive(t.Context(), device)
		if err != nil {
			t.Fatalf("read /dev/%s: %v", device, err)
		}
		if drive.status.State != "in_progress" && drive.runningKind() == "" {
			return drive
		}
		if time.Now().After(deadline) {
			t.Fatalf("/dev/%s still runs a self-test this test did not start (%+v): let it end, or abort it with smartctl -X /dev/%s", device, drive.status, device)
		}
		if !waited {
			t.Logf("/dev/%s runs a self-test already (%+v); waiting up to five minutes for it to end", device, drive.status)
		}
		time.Sleep(5 * time.Second)
	}
}

// startSmartJob starts the job for a test of kind and returns its task, a
// channel closed once smartctl has started the test in the drive, and the
// job's end.
func startSmartJob(t *testing.T, device, kind string) (*bridgeipc.Task, <-chan struct{}, <-chan smartJobEnd) {
	t.Helper()
	started := make(chan struct{})
	start := startSmartTest
	t.Cleanup(func() { startSmartTest = start })
	startSmartTest = func(ctx context.Context, device, testType string) error {
		err := start(ctx, device, testType)
		if err == nil {
			close(started)
		}
		return err
	}
	end := make(chan smartJobEnd, 1)
	task, _ := inSmartTask(t, func(ctx context.Context, task *bridgeipc.Task) (any, error) {
		result, err := runSmartTestTask(ctx, task, apischema.DeviceTestTypeRequest{Device: device, TestType: kind})
		end <- smartJobEnd{result, err}
		return result, err
	})
	return task, started, end
}

// stopSmartJob cancels the job and waits for it to end, so its abort of the
// drive's test has run before the test binary exits.
func stopSmartJob(task *bridgeipc.Task, end <-chan smartJobEnd) {
	task.Cancel()
	select {
	case <-end:
	case <-time.After(smartAbortTimeout + 15*time.Second):
	}
}

func smartShortRunsToItsEnd(t *testing.T, device string) {
	before := idleSmartDrive(t, device)
	task, _, end := startSmartJob(t, device, "short")
	var got smartJobEnd
	select {
	case got = <-end:
	case <-time.After(20 * time.Minute):
		stopSmartJob(task, end)
		t.Fatalf("the short self-test of /dev/%s did not end in 20 minutes", device)
	}
	if got.err != nil || !got.result.Success || got.result.Status != "completed" {
		t.Fatalf("self-test = %+v, %v; want a completed test", got.result, got.err)
	}
	after := idleSmartDrive(t, device)
	fresh, ok := newSelfTests(before.log, after.log)
	if !ok || len(fresh) != 1 || fresh[0].Kind != "short" || fresh[0].Result != "completed" {
		t.Fatalf("new in the drive's log: %+v (continues the old log: %v); want one completed short test", fresh, ok)
	}
}

func smartCancelAbortsTheTest(t *testing.T, device string) {
	before := idleSmartDrive(t, device)
	task, started, end := startSmartJob(t, device, "long")
	select {
	case <-started:
	case got := <-end:
		t.Fatalf("the extended self-test did not start: %+v, %v", got.result, got.err)
	case <-time.After(2 * time.Minute):
		stopSmartJob(task, end)
		t.Fatal("smartctl did not start the extended self-test in 2 minutes")
	}
	// The cancel aborts only a test the drive reports as running, so it comes
	// once the drive does.
	reported := time.Now().Add(time.Minute)
	for {
		drive, err := readSmartDrive(t.Context(), device)
		if err == nil && drive.status.State == "in_progress" {
			break
		}
		if time.Now().After(reported) {
			stopSmartJob(task, end)
			t.Fatalf("a minute after smartctl started it /dev/%s does not report the extended self-test as running (%+v, %v); smartctl -X /dev/%s aborts it", device, drive.status, err, device)
		}
		time.Sleep(2 * time.Second)
	}
	task.Cancel()
	select {
	case got := <-end:
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("canceled self-test = %+v, %v; want canceled", got.result, got.err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatalf("the canceled job did not end; abort the test with smartctl -X /dev/%s", device)
	}
	// The drive stops within seconds and logs the test as aborted.
	deadline := time.Now().Add(time.Minute)
	for !smartTestAborted(t, device, before) {
		if time.Now().After(deadline) {
			t.Fatalf("a minute after the cancel /dev/%s still runs a test or logs none as aborted (smartctl -a /dev/%s shows it, smartctl -X aborts it)", device, device)
		}
		time.Sleep(2 * time.Second)
	}
}

// smartTestAborted reports whether the drive runs no test and the newest
// entry its log gained since before is an aborted one.
func smartTestAborted(t *testing.T, device string, before smartDrive) bool {
	t.Helper()
	drive, err := readSmartDrive(t.Context(), device)
	if err != nil {
		t.Fatalf("read /dev/%s after the cancel: %v", device, err)
	}
	fresh, _ := newSelfTests(before.log, drive.log)
	return drive.status.State != "in_progress" && drive.runningKind() == "" && len(fresh) > 0 && fresh[0].Result == "aborted"
}
