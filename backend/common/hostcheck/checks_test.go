package hostcheck

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/btrfs"
	"github.com/mordilloSan/LinuxIO/backend/common/systemd"
)

const swapsHeader = "Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n"

func swaps(lines ...string) map[string]string {
	content := swapsHeader
	for _, line := range lines {
		content += line + "\n"
	}
	return map[string]string{"proc/swaps": content}
}

// again runs check on root after its interval has passed.
func again(t *testing.T, advance func(time.Duration), root string, check Check) map[string]alerts.Alert {
	t.Helper()
	advance(check.Interval)
	runOne(t, root, check)
	return raisedAlerts(t)
}

// Swap is raised at 80% used and cleared only below 70%.
func TestSwapRaisesAt80AndClearsBelow70(t *testing.T) {
	advance := useTempStores(t)
	file := func(usedKiB int) string {
		return fixture(t, swaps(fmt.Sprintf("/swap.img file 1000000 %d -2", usedKiB)))
	}
	if got := again(t, advance, file(790000), Swap); len(got) != 0 {
		t.Fatalf("raised at 79%%: %+v", got)
	}
	got := again(t, advance, file(800000), Swap)
	if a := got["swap"]; a.Title != "Overflow nearly full" || a.Severity != alerts.SeverityWarning || a.Link != "/" {
		t.Fatalf("at 80%%: %+v", got)
	}
	if got := again(t, advance, file(700000), Swap); len(got) != 1 || got["swap"].OccurrenceCount != 1 {
		t.Fatalf("at 70%%, between the limits: %+v", got)
	}
	if got := again(t, advance, file(699000), Swap); len(got) != 0 {
		t.Fatalf("below 70%%: %+v", got)
	}
}

// A full zram device with other swap behind it is its own alert; alone it is
// the host's swap, and a host with no swap raises nothing.
func TestSwapZramDevices(t *testing.T) {
	advance := useTempStores(t)
	mixed := fixture(t, swaps("/dev/zram0 partition 1000000 900000 100", "/swap.img file 9000000 0 -2"))
	got := again(t, advance, mixed, Swap)
	if a := got["swap.zram0"]; len(got) != 1 || a.Title != "Overflow nearly full: zram0" {
		t.Fatalf("zram full with a swap file behind it: %+v", got)
	}
	alone := fixture(t, swaps("/dev/zram0 partition 1000000 900000 100"))
	if got := again(t, advance, alone, Swap); len(got) != 1 || got["swap"].Title == "" {
		t.Fatalf("zram alone: %+v", got)
	}
	if got := again(t, advance, fixture(t, swaps()), Swap); len(got) != 0 {
		t.Fatalf("no swap: %+v", got)
	}
}

func TestSwapUnreadableChangesNothing(t *testing.T) {
	advance := useTempStores(t)
	again(t, advance, fixture(t, swaps("/swap.img file 1000000 900000 -2")), Swap)
	advance(Swap.Interval)
	if err := Run(t.Context(), fixture(t, nil), []Check{Swap}); err == nil {
		t.Fatal("a missing /proc/swaps did not fail the run")
	}
	if len(raisedAlerts(t)) != 1 {
		t.Fatal("an unreadable /proc/swaps resolved the alert")
	}
}

const (
	mountRoot    = "29 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw\n"
	mountHome    = "30 29 8:3 / /home rw,relatime shared:2 - xfs /dev/sda3 rw\n"
	mountHomeAlt = "31 29 8:3 /sub /srv/sub rw,relatime shared:2 - xfs /dev/sda3 rw\n"
	mountSkipped = "32 29 0:25 / /run rw,nosuid - tmpfs tmpfs rw\n" +
		"33 29 0:30 / /mnt/pool rw - btrfs /dev/sdb rw\n" +
		"34 29 7:0 / /snap/core/1 ro,nodev - squashfs /dev/loop0 ro\n" +
		"35 29 8:17 / /mnt/ro rw - ext4 /dev/sdb1 ro\n" +
		"36 29 0:40 / /mnt/nfs rw - nfs4 server:/export rw\n"
)

// useUsage answers readUsage from a table by mount point and records what
// was asked.
func useUsage(t *testing.T, table map[string]usage) (asked *[]string) {
	t.Helper()
	old, oldPools := readUsage, listPoolMounts
	t.Cleanup(func() { readUsage, listPoolMounts = old, oldPools })
	listPoolMounts = func(context.Context) ([]btrfs.Mount, error) { return nil, nil }
	asked = &[]string{}
	readUsage = func(m mount) (usage, bool, error) {
		*asked = append(*asked, m.mountPoint)
		use, ok := table[m.mountPoint]
		return use, ok, nil
	}
	return asked
}

// Only writable filesystems on a block device are read, each once.
func TestFilesystemReadsBlockDeviceFilesystemsOnly(t *testing.T) {
	advance := useTempStores(t)
	asked := useUsage(t, map[string]usage{"/": {space: 10}, "/home": {space: 10}})
	root := fixture(t, map[string]string{"proc/self/mountinfo": mountRoot + mountHome + mountHomeAlt + mountSkipped})
	if got := again(t, advance, root, Filesystem); len(got) != 0 {
		t.Fatalf("raised: %+v", got)
	}
	if fmt.Sprint(*asked) != "[/ /home]" {
		t.Fatalf("read %v, want / and /home", *asked)
	}
}

// A btrfs pool is one alert under its UUID however often it is mounted,
// named by where it is mounted and linked to its page.
func TestFilesystemPools(t *testing.T) {
	advance := useTempStores(t)
	const tank, backup = "0b7c9a1e-5d2f-4c3b-9a8e-1f2e3d4c5b6a", "11111111-2222-4333-8444-555555555555"
	asked := useUsage(t, map[string]usage{"/srv/tank": {space: 91}, "/run/linuxio/btrfs/" + backup: {space: 96}, "/": {space: 10}})
	listPoolMounts = func(context.Context) ([]btrfs.Mount, error) {
		return []btrfs.Mount{
			{Mountpoint: btrfs.TopLevelDir + "/" + tank, Device: "/dev/sdb", UUID: tank, Options: []string{"rw"}},
			{Mountpoint: "/srv/tank", Device: "/dev/sdb", UUID: tank, Options: []string{"rw", "subvol=/@"}},
			{Mountpoint: "/srv/tank/www", Device: "/dev/sdb", UUID: tank, Options: []string{"rw"}},
			{Mountpoint: "/mnt/readonly", Device: "/dev/sdd", UUID: "99999999-2222-4333-8444-555555555555", Options: []string{"ro"}},
			{Mountpoint: "/mnt/unknown", Device: "/dev/sde", Options: []string{"rw"}},
			{Mountpoint: btrfs.TopLevelDir + "/" + backup, Device: "/dev/sdc", UUID: backup, Options: []string{"rw"}},
		}, nil
	}
	root := fixture(t, map[string]string{"proc/self/mountinfo": mountRoot})
	got := again(t, advance, root, Filesystem)
	if want := []string{"/", "/srv/tank", "/run/linuxio/btrfs/" + backup}; !slices.Equal(*asked, want) {
		t.Fatalf("read %v, want %v", *asked, want)
	}
	if a := got["filesystem."+tank]; len(got) != 2 || a.Title != "/srv/tank is 90% full" || a.Severity != alerts.SeverityWarning ||
		a.Link != "/storage?pool="+tank || a.Message != "The filesystem on /dev/sdb has less than 10% of its space left." {
		t.Fatalf("raised: %+v", got)
	}
	if a := got["filesystem."+backup]; a.Severity != alerts.SeverityError {
		t.Fatalf("a pool with only LinuxIO's own mount: %+v", got)
	}
	listPoolMounts = func(context.Context) ([]btrfs.Mount, error) { return nil, errors.New("no mount table") }
	advance(Filesystem.Interval)
	if err := Run(t.Context(), root, []Check{Filesystem}); err == nil || len(raisedAlerts(t)) != 2 {
		t.Fatalf("pools that could not be listed: err = %v, raised %+v; want a failed check and the alerts kept", err, raisedAlerts(t))
	}
}

// Space walks the three levels up, and comes down one point under each.
func TestFilesystemLevels(t *testing.T) {
	advance := useTempStores(t)
	root := fixture(t, map[string]string{"proc/self/mountinfo": mountRoot + mountHome})
	table := map[string]usage{"/": {space: 10}, "/home": {space: 10}}
	useUsage(t, table)
	for _, step := range []struct {
		space    float64
		severity string
		title    string
	}{
		{84, "", ""},
		{85, alerts.SeverityInfo, "/home is 85% full"},
		{90, alerts.SeverityWarning, "/home is 90% full"},
		{96, alerts.SeverityError, "/home is 95% full"},
		{94.5, alerts.SeverityError, "/home is 95% full"},
		{93, alerts.SeverityWarning, "/home is 90% full"},
		{84.5, alerts.SeverityInfo, "/home is 85% full"},
		{83, "", ""},
	} {
		table["/home"] = usage{space: step.space}
		got := again(t, advance, root, Filesystem)
		a, raised := got[alertKey(alerts.CheckFilesystem, "/home")]
		if raised != (step.severity != "") || a.Severity != step.severity || a.Title != step.title {
			t.Fatalf("at %v%%: %+v", step.space, got)
		}
		if raised && a.Link != "/storage?fs=%2Fhome" {
			t.Fatalf("link = %q", a.Link)
		}
	}
}

// Inodes are an alert of their own, and a filesystem that is unmounted
// clears both.
func TestFilesystemInodesAndUnmount(t *testing.T) {
	advance := useTempStores(t)
	root := fixture(t, map[string]string{"proc/self/mountinfo": mountRoot + mountHome})
	table := map[string]usage{"/": {space: 96, inodes: 10}, "/home": {space: 10, inodes: 91}}
	useUsage(t, table)
	got := again(t, advance, root, Filesystem)
	if len(got) != 2 || got[alertKey(alerts.CheckFilesystem, "/")].Severity != alerts.SeverityError || got[alertKey(alerts.CheckFilesystem, "inodes:/home")].Title != "/home has used 90% of its inodes" {
		t.Fatalf("raised: %+v", got)
	}
	gone := fixture(t, map[string]string{"proc/self/mountinfo": mountRoot})
	if got := again(t, advance, gone, Filesystem); len(got) != 1 || got[alertKey(alerts.CheckFilesystem, "/")].Title == "" {
		t.Fatalf("after /home was unmounted: %+v", got)
	}
	// A mount point that holds another filesystem by now is not this one.
	delete(table, "/")
	if got := again(t, advance, gone, Filesystem); len(got) != 0 {
		t.Fatalf("after / no longer answered as itself: %+v", got)
	}
}

// A filesystem that could not be read keeps its alerts as they are.
func TestFilesystemUnreadableChangesNothing(t *testing.T) {
	advance := useTempStores(t)
	root := fixture(t, map[string]string{"proc/self/mountinfo": mountRoot + mountHome})
	useUsage(t, map[string]usage{"/": {space: 10}, "/home": {space: 96, inodes: 96}})
	again(t, advance, root, Filesystem)
	readUsage = func(m mount) (usage, bool, error) {
		if m.mountPoint == "/home" {
			return usage{}, false, errors.New("input/output error")
		}
		return usage{space: 10}, true, nil
	}
	got := again(t, advance, root, Filesystem)
	if len(got) != 2 || got[alertKey(alerts.CheckFilesystem, "/home")].OccurrenceCount != 1 || got[alertKey(alerts.CheckFilesystem, "inodes:/home")].OccurrenceCount != 1 {
		t.Fatalf("after a failed read: %+v", got)
	}
}

// statUsage reads a real folder, and refuses one that is not the filesystem
// the mount table named.
func TestStatUsage(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := statUsage(mount{device: "0:0", mountPoint: dir}); ok || err != nil {
		t.Fatalf("a folder of another filesystem: ok = %v, err = %v", ok, err)
	}
	if _, ok, err := statUsage(mount{device: "8:1", mountPoint: dir + "/gone"}); ok || err != nil {
		t.Fatalf("a mount point that is gone: ok = %v, err = %v", ok, err)
	}
	// A pool is known by its UUID: this folder is on no btrfs, or on another.
	if _, ok, err := statUsage(mount{mountPoint: dir, key: "00000000-0000-0000-0000-000000000000"}); ok || err != nil {
		t.Fatalf("a folder that is not on the pool: ok = %v, err = %v", ok, err)
	}
}

func TestMD(t *testing.T) {
	advance := useTempStores(t)
	root := fixture(t, map[string]string{
		"sys/block/md0/md/degraded":   "0\n",
		"sys/block/md1/md/degraded":   "1\n",
		"sys/block/md127/md/degraded": "2\n",
		"sys/block/sda/size":          "100\n",
	})
	got := again(t, advance, root, MD)
	if len(got) != 2 {
		t.Fatalf("raised: %+v", got)
	}
	if a := got["md.md1"]; a.Title != "RAID array md1 is running without one of its disks" || a.Severity != alerts.SeverityError || a.Link != "/storage?raid=md1" {
		t.Errorf("md1: %+v", a)
	}
	if a := got["md.md127"]; a.Title != "RAID array md127 is running without 2 of its disks" {
		t.Errorf("md127: %+v", a)
	}
	// Rebuilding onto a disk, as a new RAID 5 also does: a warning, not "replace the disk".
	root = fixture(t, map[string]string{
		"sys/block/md1/md/degraded": "1\n", "sys/block/md1/md/sync_action": "recover\n",
		"sys/block/md127/md/degraded": "2\n", "sys/block/md127/md/sync_action": "idle\n",
	})
	got = again(t, advance, root, MD)
	if a := got["md.md1"]; a.Title != "RAID array md1 is rebuilding" || a.Severity != alerts.SeverityWarning || a.OccurrenceCount != 2 {
		t.Errorf("md1 while it rebuilds: %+v", a)
	}
	if a := got["md.md127"]; a.Severity != alerts.SeverityError || a.OccurrenceCount != 1 {
		t.Errorf("md127 beside it: %+v", a)
	}
	// Whole again, and one that is assembled but not running, which has no
	// count: that is no recovery.
	root = fixture(t, map[string]string{"sys/block/md1/md/degraded": "0\n", "sys/block/md127/md/array_state": "inactive\n"})
	if got := again(t, advance, root, MD); len(got) != 1 || got["md.md127"].OccurrenceCount != 1 {
		t.Fatalf("after md1 was rebuilt: %+v", got)
	}
	// One whose count does not parse stays too, and one that is gone clears.
	root = fixture(t, map[string]string{"sys/block/md127/md/degraded": "?\n"})
	if got := again(t, advance, root, MD); len(got) != 1 {
		t.Fatalf("with a count that does not parse: %+v", got)
	}
	// Taken over as RAID 0, which has no count and no redundancy to lose.
	root = fixture(t, map[string]string{"sys/block/md127/md/array_state": "clean\n"})
	if got := again(t, advance, root, MD); len(got) != 0 {
		t.Fatalf("after the array became one without redundancy: %+v", got)
	}
}

func useUnits(t *testing.T, units []systemd.UnitStatus, err error) {
	t.Helper()
	old := listUnits
	t.Cleanup(func() { listUnits = old })
	listUnits = func(_ context.Context, prefix string) ([]systemd.UnitStatus, error) {
		if prefix != "" {
			t.Errorf("asked for units with prefix %q, want every unit", prefix)
		}
		return units, err
	}
}

func TestUnits(t *testing.T) {
	advance := useTempStores(t)
	saveChecks(t, map[string]alerts.CheckSetting{alerts.CheckUnits: {Ignore: []string{"ignored.service"}}})
	useUnits(t, []systemd.UnitStatus{
		{Name: "nginx.service", Description: "A high performance web server", ActiveState: "failed"},
		{Name: "ssh.service", ActiveState: "active"},
		{Name: "ignored.service", ActiveState: "failed"},
		{Name: "srv-data.mount", Description: "srv-data.mount", ActiveState: "failed"},
		{Name: "linuxio-monitoring.service", ActiveState: "failed"},
		// Their failed runs are reported by the run-record hook.
		{Name: "linuxio-docker-update.service", ActiveState: "failed"},
		{Name: "linuxio-schedule-0b7c9a1e-5d2f-4c3b-9a8e-1f2e3d4c5b6a.service", ActiveState: "failed"},
		{Name: "apt-daily-upgrade.service", ActiveState: "failed"},
	}, nil)
	got := again(t, advance, "/", Units)
	if len(got) != 3 {
		t.Fatalf("raised: %+v", got)
	}
	if a := got["units.nginx.service"]; a.Title != "nginx.service failed" || a.Severity != alerts.SeverityWarning ||
		a.Link != "/services?service=nginx.service" || a.Message != "A high performance web server. The unit is in the failed state. Its log says why." {
		t.Errorf("nginx: %+v", a)
	}
	if a := got["units.srv-data.mount"]; a.Link != "/services" || a.Message != "The unit is in the failed state. Its log says why." {
		t.Errorf("mount: %+v", a)
	}
	if a := got["units.linuxio-monitoring.service"]; a.Severity != alerts.SeverityError {
		t.Errorf("LinuxIO's own unit: %+v", a)
	}

	useUnits(t, []systemd.UnitStatus{{Name: "nginx.service", ActiveState: "active"}}, nil)
	if got := again(t, advance, "/", Units); len(got) != 0 {
		t.Fatalf("after the units recovered or went away: %+v", got)
	}
}

// The failed instances of one template are one alert, delivered when the
// first fails and once more when there are several, however many follow: a
// socket that starts a unit per connection must not hand whoever connects an
// alert each.
func TestUnitsOfOneTemplateShareAnAlert(t *testing.T) {
	advance := useTempStores(t)
	instance := func(n int) systemd.UnitStatus {
		return systemd.UnitStatus{Name: fmt.Sprintf("linuxio-auth@%d-1234-1000.service", n), ActiveState: "failed"}
	}
	key := alertKey(alerts.CheckUnits, "linuxio-auth@.service")
	useUnits(t, []systemd.UnitStatus{instance(1), {Name: "sshd@7-10.0.0.9:22-10.0.0.2:5000.service", ActiveState: "active"}}, nil)
	got := again(t, advance, "/", Units)
	if a := got[key]; len(got) != 1 || a.Title != "linuxio-auth@1-1234-1000.service failed" || a.Severity != alerts.SeverityError ||
		a.Link != "/services?service=linuxio-auth%401-1234-1000.service" {
		t.Fatalf("one instance: %+v", got)
	}
	units := []systemd.UnitStatus{instance(1)}
	for n := 2; n <= 300; n++ {
		units = append(units, instance(n))
		if n != 2 && n != 300 {
			continue
		}
		useUnits(t, units, nil)
		got = again(t, advance, "/", Units)
		if a := got[key]; len(got) != 1 || a.Title != "Several linuxio-auth@.service units failed" || a.OccurrenceCount != 2 || a.Link != "/services" {
			t.Fatalf("%d instances: %+v", n, got)
		}
	}
	// Another instance alone is another failure, and the template can be ignored.
	useUnits(t, []systemd.UnitStatus{instance(9)}, nil)
	if got = again(t, advance, "/", Units); got[key].OccurrenceCount != 3 || got[key].Title != "linuxio-auth@9-1234-1000.service failed" {
		t.Fatalf("another instance: %+v", got)
	}
	saveChecks(t, map[string]alerts.CheckSetting{alerts.CheckUnits: {Ignore: []string{"linuxio-auth@.service"}}})
	if got = again(t, advance, "/", Units); len(got) != 0 {
		t.Fatalf("with the template ignored: %+v", got)
	}
}

// A unit that is started again keeps its alert until the start ends, so one
// that fails at every run of its timer is one alert and not one a run; and a
// name too long for a link still gets its alert.
func TestUnitsStartingAgainAndLongNames(t *testing.T) {
	advance := useTempStores(t)
	long := "systemd-fsck@" + strings.Repeat("dev-disk-by\\x2did-dm\\x2duuid", 6) + ".service"
	useUnits(t, []systemd.UnitStatus{{Name: "backup.service", ActiveState: "failed"}, {Name: long, ActiveState: "failed"}}, nil)
	got := again(t, advance, "/", Units)
	if a := got[alertKey(alerts.CheckUnits, "systemd-fsck@.service")]; len(got) != 2 || a.Title != long+" failed" || a.Link != "/services" {
		t.Fatalf("raised: %+v", got)
	}
	useUnits(t, []systemd.UnitStatus{{Name: "backup.service", ActiveState: "activating"}, {Name: "other.service", ActiveState: "activating"}}, nil)
	if got = again(t, advance, "/", Units); len(got) != 1 || got["units.backup.service"].OccurrenceCount != 1 {
		t.Fatalf("while it starts again: %+v", got)
	}
	useUnits(t, []systemd.UnitStatus{{Name: "backup.service", ActiveState: "failed"}}, nil)
	if got = again(t, advance, "/", Units); got["units.backup.service"].OccurrenceCount != 1 {
		t.Fatalf("after it failed again: %+v", got)
	}
	useUnits(t, []systemd.UnitStatus{{Name: "backup.service", ActiveState: "inactive"}}, nil)
	if got = again(t, advance, "/", Units); len(got) != 0 {
		t.Fatalf("after a run that ended well: %+v", got)
	}
}

// Among the instances of a template, one that starts again still counts, so
// the alert does not go from "several" to one and back at each of its runs;
// one that starts and never failed does not hold the alert of another; and a
// user's own session units, which that user fails at will, raise nothing.
func TestUnitsInstancesStartingAgain(t *testing.T) {
	advance := useTempStores(t)
	key := alertKey(alerts.CheckUnits, "backup@.service")
	unit := func(instance, state string) systemd.UnitStatus {
		return systemd.UnitStatus{Name: "backup@" + instance + ".service", ActiveState: state}
	}
	useUnits(t, []systemd.UnitStatus{unit("a", "failed"), unit("b", "failed"), {Name: "user@1000.service", ActiveState: "failed"}, {Name: "user-runtime-dir@1000.service", ActiveState: "failed"}}, nil)
	if got := again(t, advance, "/", Units); len(got) != 1 || got[key].Title != "Several backup@.service units failed" {
		t.Fatalf("two failed instances: %+v", got)
	}
	for _, state := range []string{"activating", "failed", "activating"} {
		useUnits(t, []systemd.UnitStatus{unit("a", "failed"), unit("b", state)}, nil)
		if got := again(t, advance, "/", Units); got[key].OccurrenceCount != 1 {
			t.Fatalf("with b %s: %+v", state, got)
		}
	}
	useUnits(t, []systemd.UnitStatus{unit("c", "activating")}, nil)
	if got := again(t, advance, "/", Units); len(got) != 0 {
		t.Fatalf("with only an instance that never failed starting: %+v", got)
	}
}

func TestUnitsUnreadableChangesNothing(t *testing.T) {
	advance := useTempStores(t)
	useUnits(t, []systemd.UnitStatus{{Name: "nginx.service", ActiveState: "failed"}}, nil)
	again(t, advance, "/", Units)
	useUnits(t, nil, errors.New("no reply"))
	advance(Units.Interval)
	if err := Run(t.Context(), "/", []Check{Units}); err == nil {
		t.Fatal("a manager that does not answer did not fail the run")
	}
	if len(raisedAlerts(t)) != 1 {
		t.Fatal("the alert was resolved without an answer")
	}
}
