package btrfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/scheduledrun"
)

func stubAlerts(t *testing.T) {
	t.Helper()
	old := alerts.Path
	alerts.Path = filepath.Join(t.TempDir(), "alerts.json")
	t.Cleanup(func() { alerts.Path = old })
}

func alertKeys(t *testing.T) map[string]string {
	t.Helper()
	doc, err := alerts.Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, a := range doc.Alerts {
		keys[a.Key] = a.Severity
	}
	return keys
}

func writeProgsStatus(text string) error {
	return os.WriteFile(filepath.Join(progsScrubDir, "scrub.status."+dataUUID), []byte(text), 0o644)
}

func TestErrorOccurrence(t *testing.T) {
	healthy := BtrfsFilesystem{Devices: []BtrfsDevice{{ID: 1, Path: "/dev/sda1"}}}
	if got := errorOccurrence(healthy); got != "" {
		t.Fatalf("healthy occurrence = %q", got)
	}
	failing := BtrfsFilesystem{
		Degraded: true,
		Devices: []BtrfsDevice{
			{ID: 1, Path: "/dev/sda1", Errors: BtrfsDeviceErrors{Read: 2, Corruption: 3}},
			{ID: 2, Missing: true, Errors: BtrfsDeviceErrors{Write: 5, Generation: 1}},
		},
	}
	if got, want := errorOccurrence(failing), "1:r2,c3;2:w5,g1;missing"; got != want {
		t.Fatalf("occurrence = %q, want %q", got, want)
	}
	// A disk that dropped out fails every read, write and flush sent to it,
	// so those counts rise with each health run and are no new occurrence.
	dropped := BtrfsFilesystem{
		Degraded: true,
		Devices: []BtrfsDevice{
			{ID: 1, Path: "/dev/sda1"},
			{ID: 2, Path: "/dev/sdb1", Missing: true, DroppedOut: true, Errors: BtrfsDeviceErrors{Write: 83, Read: 4, Flush: 6, Corruption: 2}},
		},
	}
	if got, want := errorOccurrence(dropped), "2:c2;missing"; got != want {
		t.Fatalf("dropped-out occurrence = %q, want %q", got, want)
	}
	many := BtrfsFilesystem{HealthKnown: true}
	for i := 1; i <= 16; i++ {
		many.Devices = append(many.Devices, BtrfsDevice{ID: i, Errors: BtrfsDeviceErrors{Write: 1000000, Read: 1000000, Corruption: 1000000}})
	}
	if got := errorOccurrence(many); len(got) == 0 || len(got) > maxOccurrenceLen {
		t.Fatalf("occurrence length = %d", len(got))
	}
}

func TestRaiseAlertsRaisesAndResolves(t *testing.T) {
	stubAlerts(t)
	ctx := context.Background()
	end := time.Now()
	sick := BtrfsFilesystem{
		UUID: dataUUID, Label: "data", HealthKnown: true, Degraded: true, LowMetadataSpace: true,
		Devices: []BtrfsDevice{{ID: 1, Errors: BtrfsDeviceErrors{Write: 1}}},
		Scrub:   BtrfsScrubStatus{Status: "finished", UncorrectableErrors: 2, FinishedAt: &end},
	}
	raiseOfflineAlert(ctx, BtrfsOfflinePool{UUID: dataUUID, Label: "data", NumDevices: 2, Devices: []string{"/dev/sda1"}}, "", "")
	if got := alertKeys(t); got["offline-"+dataUUID] != alerts.SeverityError {
		t.Fatalf("offline alert = %v", got)
	}

	RaiseAlerts(ctx, sick)
	want := map[string]string{"health-" + dataUUID: alerts.SeverityError, "scrub-" + dataUUID: alerts.SeverityError, "space-" + dataUUID: alerts.SeverityWarning}
	if got := alertKeys(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("alerts = %v, want %v", got, want)
	}

	// Unknown health keeps the device alert; a running scrub keeps the scrub alert.
	RaiseAlerts(ctx, BtrfsFilesystem{UUID: dataUUID, Scrub: BtrfsScrubStatus{Status: "running"}})
	if got := alertKeys(t); got["health-"+dataUUID] == "" || got["scrub-"+dataUUID] == "" || got["space-"+dataUUID] != "" {
		t.Fatalf("after unknown health: %v", got)
	}

	RaiseAlerts(ctx, BtrfsFilesystem{UUID: dataUUID, HealthKnown: true, Scrub: BtrfsScrubStatus{Status: "finished"}})
	if got := alertKeys(t); len(got) != 0 {
		t.Fatalf("healthy filesystem left alerts: %v", got)
	}
}

func TestCheckHealthFlagsOfflinePoolsAndDropsStaleAlerts(t *testing.T) {
	stubAlerts(t)
	stubKernel(t, raid1Kernel())
	dir := t.TempDir()
	for name, size := range map[string]string{"sdc": "1000", "sdd": "1000", "ram0": "10", "sde": "0"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "size"), []byte(size+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	oldDir, oldRead := sysBlockDir, readSuperblock
	sysBlockDir = dir
	readSuperblock = func(device string) (Superblock, error) {
		if device == "/dev/sdc" {
			return Superblock{UUID: "cold-uuid", Label: "cold", DevID: 1, NumDevices: 2}, nil
		}
		return Superblock{}, errNotBtrfs
	}
	t.Cleanup(func() { sysBlockDir, readSuperblock = oldDir, oldRead })
	ctx := context.Background()
	if err := alerts.Raise(ctx, alerts.Observation{Source: AlertSource, Key: "health-gone-uuid", Severity: alerts.SeverityError, Title: "stale"}); err != nil {
		t.Fatal(err)
	}
	if err := alerts.Raise(ctx, alerts.Observation{Source: AlertSource, Key: "snapshot-gone-uuid", Severity: alerts.SeverityError, Title: "not ours to drop"}); err != nil {
		t.Fatal(err)
	}

	if actions, err := CheckHealth(ctx); err != nil || len(actions.Resync) != 0 {
		t.Fatalf("CheckHealth = %v, %v", actions.Resync, err)
	}
	got := alertKeys(t)
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"offline-cold-uuid", "snapshot-gone-uuid"}; !reflect.DeepEqual(keys, want) || got["offline-cold-uuid"] != alerts.SeverityError {
		t.Fatalf("alerts = %v, want %v", got, want)
	}
}

// A removed pool never runs its resync unit again, so the health check clears
// the unit's run alert as it clears the pool's own. A live pool's run alert
// and the other run and job alerts stay.
func TestCheckHealthDropsTheResyncRunAlertOfAGonePool(t *testing.T) {
	stubKernel(t, raid1Kernel())
	stubDisks(t, nil)
	ctx := context.Background()
	const gone = "0a1b2c3d-1111-2222-3333-444455556666"
	const jobID = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	kept := []string{
		"run-btrfs-resync-" + dataUUID,
		"run-docker-update",
		"run-btrfs-snapshot",
		jobID,
		"finished-" + jobID,
	}
	for _, key := range append([]string{"run-btrfs-resync-" + gone}, kept...) {
		if err := alerts.Raise(ctx, alerts.Observation{Source: scheduledrun.AlertSource, Key: key, Severity: alerts.SeverityError, Title: "run failed"}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := CheckHealth(ctx); err != nil {
		t.Fatal(err)
	}
	doc, err := alerts.Load()
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, a := range doc.Alerts {
		if a.Source == scheduledrun.AlertSource {
			keys = append(keys, a.Key)
		}
	}
	slices.Sort(keys)
	slices.Sort(kept)
	if !reflect.DeepEqual(keys, kept) {
		t.Fatalf("jobs alerts = %v, want %v", keys, kept)
	}
}

func TestCheckHealthStartsResyncOnceEveryDiskIsBack(t *testing.T) {
	k := raid1Kernel()
	k.generation = 42
	stubKernel(t, k)
	stubDisks(t, nil)
	ctx := context.Background()
	if err := updatePoolStates(ctx, func(s map[string]poolState) { s[dataUUID] = poolState{Generation: 40, Degraded: true} }); err != nil {
		t.Fatal(err)
	}

	actions, err := CheckHealth(ctx)
	if err != nil || !reflect.DeepEqual(actions.Resync, []string{dataUUID}) {
		t.Fatalf("CheckHealth = %v, %v; want a resync of %s", actions.Resync, err, dataUUID)
	}
	if got := alertKeys(t); got["resync-"+dataUUID] != alerts.SeverityWarning {
		t.Fatalf("alerts = %v, want the resync warning", got)
	}
	states, err := loadPoolStates()
	if err != nil || !reflect.DeepEqual(states[dataUUID], poolState{Generation: 42, Degraded: true}) {
		t.Fatalf("state = %+v, %v; want the generation recorded", states, err)
	}

	// After maxResyncAttempts failures a person has to look.
	if err = updatePoolStates(ctx, func(s map[string]poolState) {
		s[dataUUID] = poolState{Generation: 42, Degraded: true, ResyncFailures: maxResyncAttempts, ResyncError: "balance: no space left on device"}
	}); err != nil {
		t.Fatal(err)
	}
	if actions, err = CheckHealth(ctx); err != nil || len(actions.Resync) != 0 {
		t.Fatalf("CheckHealth after failed resyncs = %v, %v", actions.Resync, err)
	}
	if got := alertKeys(t); got["resync-"+dataUUID] != alerts.SeverityError {
		t.Fatalf("alerts = %v, want the resync error", got)
	}

	// While a disk is still missing there is nothing to resync yet.
	k.devices[2].path = ""
	if actions, err = CheckHealth(ctx); err != nil || len(actions.Resync) != 0 {
		t.Fatalf("degraded CheckHealth = %v, %v", actions.Resync, err)
	}
	if got := alertKeys(t); got["resync-"+dataUUID] != "" {
		t.Fatalf("alerts = %v, want no resync warning while degraded", got)
	}
}

// healthRun runs CheckHealth and fails unless it starts a resync of exactly
// the pools in want.
func healthRun(t *testing.T, what string, want ...string) {
	t.Helper()
	actions, err := CheckHealth(context.Background())
	if err != nil || !slices.Equal(actions.Resync, want) {
		t.Fatalf("CheckHealth %s = %v, %v; want resyncs of %v", what, actions.Resync, err, want)
	}
}

// A disk that drops out of the mounted pool opens the episode at the next
// health run while the pool runs on, recorded with the counters it had while
// the pool was whole. The resync waits while the kernel holds the dead block
// device, also once the disk is back under its name, and an attempt then
// counts no failure; once the pool is mounted again with the disk, it starts.
func TestCheckHealthOpensAnEpisodeForADiskThatDroppedOut(t *testing.T) {
	k := raid1Kernel()
	k.generation = 42
	k.devices[1].uuid, k.devices[2].uuid = devUUID(1), devUUID(2)
	stubKernel(t, k)
	stubDisks(t, nil)
	healthRun(t, "of the whole pool")

	k.setErrors(2, 40, 3)
	goneLink(t, "sdb1")
	healthRun(t, "after the dropout")
	states, err := loadPoolStates()
	s := states[dataUUID]
	if err != nil || !s.Degraded || s.Since == 0 || !slices.Equal(s.Present, []uint64{1}) || !slices.Equal(withoutAt(s.Missing), []missingDisk{{ID: 2, UUID: devUUID(2), Whole: true}}) {
		t.Fatalf("state after the dropout = %+v, %v; want an episode without devid 2, with its counters of the pool whole", s, err)
	}
	doc, err := alerts.Load()
	if err != nil || !slices.ContainsFunc(doc.Alerts, func(a alerts.Alert) bool {
		return a.Key == "health-"+dataUUID && strings.Contains(a.Message, "/dev/sdb1 dropped out")
	}) {
		t.Fatalf("alerts = %+v, %v; want the health alert to say the disk dropped out", doc.Alerts, err)
	}

	// The same disk is back under its name while the pool is still mounted:
	// the kernel's link reaches it, but the pool does not hold it.
	link := filepath.Join(sysFSBtrfs, dataUUID, "devices", "sdb1")
	if err = os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	held := deviceNotBusy
	notBusy("/dev/sdb1", nil)
	healthRun(t, "with the disk back but not taken")
	if err = Resync(context.Background(), dataUUID, nil); !errors.Is(err, errDiskMissing) {
		t.Fatalf("Resync while the pool holds the dead block device = %v, want %v", err, errDiskMissing)
	}
	if states, err = loadPoolStates(); err != nil || states[dataUUID].ResyncFailures != 0 || !states[dataUUID].Degraded {
		t.Fatalf("state after the held resync = %+v, %v; want no failure counted", states[dataUUID], err)
	}
	if got := alertKeys(t); got["resync-"+dataUUID] != "" {
		t.Fatalf("alerts = %v, want no resync warning while the disk is out", got)
	}

	// Mounted again, the pool holds the disk.
	deviceNotBusy = held
	healthRun(t, "once the pool holds the disk again", dataUUID)
}

func TestOfflineAlertSaysWhyThePoolWasNotMountedDegraded(t *testing.T) {
	stubAlerts(t)
	pool := BtrfsOfflinePool{UUID: dataUUID, Label: "data", NumDevices: 2, Devices: []string{"/dev/sda1"}}
	raiseOfflineAlert(context.Background(), pool, "/dev/sda1 missed writes the other present disks have", "")
	doc, err := alerts.Load()
	if err != nil || len(doc.Alerts) != 1 || !strings.Contains(doc.Alerts[0].Message, "did not mount the pool degraded because /dev/sda1 missed writes") {
		t.Fatalf("alerts = %+v, %v", doc.Alerts, err)
	}
}

// A pool that shows only on parts of other devices, as on the legs of an md
// array that is not running, lacks no disk an administrator could reconnect
// and has none to mount degraded: its alert says where it shows.
func TestOfflineAlertSaysWhereAPoolWithoutDisksShows(t *testing.T) {
	stubAlerts(t)
	pool := BtrfsOfflinePool{UUID: dataUUID, Label: "data", NumDevices: 1, legs: []poolLeg{
		{device: "/dev/sdb", devid: 1, why: "carries an md signature"},
		{device: "/dev/sdc", devid: 1, why: "carries an md signature"},
	}}
	for _, c := range []struct{ blocked, severity string }{
		{"", alerts.SeverityWarning},
		{"disk 1 of the pool shows only on /dev/sdb, which carries an md signature", alerts.SeverityError},
	} {
		raiseOfflineAlert(context.Background(), pool, c.blocked, "")
		doc, err := alerts.Load()
		if err != nil || len(doc.Alerts) != 1 {
			t.Fatalf("alerts = %+v, %v", doc.Alerts, err)
		}
		a := doc.Alerts[0]
		if a.Severity != c.severity || a.Title != "Pool data is not mounted" ||
			!strings.Contains(a.Message, "shows only on /dev/sdb, which carries an md signature") ||
			strings.Contains(a.Message, "degraded") || strings.Contains(a.Message, "Reconnect") {
			t.Fatalf("blocked %q: alert = %s %q: %q", c.blocked, a.Severity, a.Title, a.Message)
		}
	}
}

func TestHealthAlertSaysAPoolRunsWithoutADisk(t *testing.T) {
	fs := BtrfsFilesystem{UUID: dataUUID, Degraded: true, Devices: []BtrfsDevice{{ID: 1, Path: "/dev/sda"}, {ID: 2, Missing: true}}}
	obs := healthObservation(fs, "data", "missing")
	if obs.Title != "Pool data is running without 1 of 2 disks" || !strings.Contains(obs.Message, "Replace the missing disk") {
		t.Fatalf("degraded alert = %q: %q", obs.Title, obs.Message)
	}
	// The same disk plugged back in while mounted is listed with its path.
	fs.Devices[1].Path = "/dev/sdb"
	if obs = healthObservation(fs, "data", "missing"); !strings.Contains(obs.Message, "connected again") {
		t.Fatalf("returned-disk alert = %q", obs.Message)
	}
	// A disk that dropped out of the mounted pool keeps its path, but the
	// pool takes it back only at the next mount, whether it is back or not.
	fs.Devices[1].DroppedOut = true
	obs = healthObservation(fs, "data", "2:w12,f1;missing")
	if obs.Title != "Pool data is running without 1 of 2 disks" || strings.Contains(obs.Message, "connected again") ||
		!strings.Contains(obs.Message, "/dev/sdb dropped out while the pool was mounted") ||
		!strings.Contains(obs.Message, "takes the disk back only when it is mounted again") ||
		!strings.Contains(obs.Message, "LinuxIO then resyncs the pool") {
		t.Fatalf("dropped-out alert = %q: %q", obs.Title, obs.Message)
	}
	errors := BtrfsFilesystem{UUID: dataUUID, Devices: []BtrfsDevice{{ID: 1, Path: "/dev/sda", Errors: BtrfsDeviceErrors{Write: 3}}}}
	if obs = healthObservation(errors, "data", "1:w3"); obs.Title != "Btrfs filesystem data needs attention" {
		t.Fatalf("error alert = %q", obs.Title)
	}
}

// Once the automatic rebuild of a member failed, LinuxIO does not rebuild onto
// that disk again by itself: the alert of the pool running without it no
// longer says reconnecting the disk rebuilds the pool, whatever state the
// member is in, and is a new occurrence, so the advice reaches the alert.
func TestHealthAlertAfterAFailedRebuild(t *testing.T) {
	for _, d := range []BtrfsDevice{{ID: 2, Missing: true}, {ID: 2, Missing: true, Path: "/dev/sdb"}, {ID: 2, Path: "/dev/sdb", DroppedOut: true}} {
		fs := BtrfsFilesystem{UUID: dataUUID, Degraded: true, AutoRebuild: true, Devices: []BtrfsDevice{{ID: 1, Path: "/dev/sda"}, d}}
		before := errorOccurrence(fs)
		if obs := healthObservation(fs, "data", before); !strings.Contains(obs.Message, "LinuxIO") || !strings.Contains(obs.Message, "rebuilds the pool onto it") {
			t.Fatalf("%+v: alert before the failure = %q", d, obs.Message)
		}
		fs.Rebuild = &BtrfsRebuild{State: RebuildFailed, DeviceID: 2, Device: "/dev/sdd", Reason: "the replace of device 2 onto /dev/sdd failed"}
		occurrence := errorOccurrence(fs)
		obs := healthObservation(fs, "data", occurrence)
		if occurrence == before || strings.Contains(obs.Message, "rebuilds the pool onto it") || strings.Contains(obs.Message, "Reconnect") ||
			!strings.Contains(obs.Message, "The automatic rebuild of device 2 failed, and LinuxIO does not rebuild onto that disk again by itself") {
			t.Fatalf("%+v: alert after the failure = %q (occurrence %q, before %q)", d, obs.Message, occurrence, before)
		}
	}
}

// A replace target is no member: a pool lacking a member while its replace
// target is present misses 1 disk, not 0, in both the boot check's alert and
// the health run's.
func TestOfflineAlertCountsAReplaceTargetAsNoMember(t *testing.T) {
	stubKernel(t, raid1Kernel())
	stubDisks(t, map[string]Superblock{
		"sdc": {UUID: "cold-uuid", Label: "cold", DevID: 1, NumDevices: 2},
		"sdd": {UUID: "cold-uuid", Label: "cold", DevID: replaceTargetDevID, NumDevices: 2},
	})
	ctx := context.Background()
	wantMissingOne := func(how string) {
		t.Helper()
		doc, err := alerts.Load()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range doc.Alerts {
			if a.Key == "offline-cold-uuid" {
				if a.Title != "Pool cold is missing 1 of 2 disks" || a.Severity != alerts.SeverityError || a.OccurrenceID != "1" {
					t.Fatalf("%s: offline alert = %q (%s, occurrence %q)", how, a.Title, a.Severity, a.OccurrenceID)
				}
				return
			}
		}
		t.Fatalf("%s: no offline alert in %+v", how, doc.Alerts)
	}

	stubAlerts(t)
	raiseOfflineAlert(ctx, BtrfsOfflinePool{UUID: "cold-uuid", Label: "cold", NumDevices: 2, Devices: []string{"/dev/sdc", "/dev/sdd"}, devids: []uint64{1, replaceTargetDevID}}, "", "")
	wantMissingOne("raiseOfflineAlert")

	stubAlerts(t)
	if _, err := CheckHealth(ctx); err != nil {
		t.Fatal(err)
	}
	wantMissingOne("CheckHealth")
}

// A refusal raises a new occurrence: the unblocked alert raised earlier for
// the same missing count must not hide the reason.
func TestCheckHealthShowsARefusalAfterTheUnblockedAlert(t *testing.T) {
	stubStatePaths(t, t.TempDir())
	stubKernel(t, raid1Kernel())
	stubDisks(t, map[string]Superblock{
		"sdc": {UUID: "cold-uuid", Label: "cold", DevID: 1, NumDevices: 1, Generation: 5},
		"sdd": {UUID: "cold-uuid", Label: "cold", DevID: replaceTargetDevID, NumDevices: 1, Generation: 3},
	})
	ctx := context.Background()
	raiseOfflineAlert(ctx, BtrfsOfflinePool{UUID: "cold-uuid", Label: "cold", NumDevices: 1, Devices: []string{"/dev/sdc", "/dev/sdd"}, devids: []uint64{1, replaceTargetDevID}}, "", "")
	writeFstab(t, "UUID=cold-uuid /srv/cold btrfs defaults 0 0\n")
	if _, err := CheckHealth(ctx); err != nil {
		t.Fatal(err)
	}
	doc, err := alerts.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range doc.Alerts {
		if a.Key == "offline-cold-uuid" {
			if a.Severity != alerts.SeverityError || !strings.Contains(a.Message, "the replace target /dev/sdd missed writes") {
				t.Fatalf("offline alert = %s: %q", a.Severity, a.Message)
			}
			return
		}
	}
	t.Fatalf("no offline alert in %+v", doc.Alerts)
}

// A standing condition is one occurrence however many health checks see it,
// so it is delivered once, and again only after it cleared and came back.
func TestStandingWarningsAreOneOccurrence(t *testing.T) {
	stubAlerts(t)
	ctx := context.Background()
	occurrences := func(key string) int {
		t.Helper()
		doc, err := alerts.Load()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range doc.Alerts {
			if a.Source == AlertSource && a.Key == key {
				return a.OccurrenceCount
			}
		}
		return 0
	}

	low := BtrfsFilesystem{UUID: dataUUID, Label: "data", HealthKnown: true, LowMetadataSpace: true, Scrub: BtrfsScrubStatus{Status: "none"}}
	for range 3 {
		RaiseAlerts(ctx, low)
	}
	if got := occurrences("space-" + dataUUID); got != 1 {
		t.Fatalf("low space seen by three checks = %d occurrences, want 1", got)
	}
	low.LowMetadataSpace = false
	RaiseAlerts(ctx, low)
	low.LowMetadataSpace = true
	RaiseAlerts(ctx, low)
	if got := occurrences("space-" + dataUUID); got != 1 {
		t.Fatalf("low space that cleared and came back = %d occurrences of a new record, want 1", got)
	}

	whole := BtrfsFilesystem{UUID: dataUUID, Label: "data", HealthKnown: true, Scrub: BtrfsScrubStatus{Status: "none"}}
	for range 3 {
		raiseResyncAlert(ctx, whole, poolState{Degraded: true})
	}
	if got := occurrences("resync-" + dataUUID); got != 1 {
		t.Fatalf("resync warning seen by three checks = %d occurrences, want 1", got)
	}
	// Giving up is a new occurrence: it is delivered.
	raiseResyncAlert(ctx, whole, poolState{Degraded: true, ResyncFailures: maxResyncAttempts, ResyncError: "boom"})
	if got := occurrences("resync-" + dataUUID); got != 2 {
		t.Fatalf("resync that gave up = %d occurrences, want 2", got)
	}
}
