package hostcheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/version"
)

// useTempStores points the alert store, the settings beside it and the check
// state at a temporary folder, and fixes the clock, which the returned
// function moves forward.
func useTempStores(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	dir := t.TempDir()
	oldAlerts, oldState, oldNow := alerts.Path, StatePath, now
	alerts.Path, StatePath = filepath.Join(dir, "alerts.json"), filepath.Join(dir, "checks.json")
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return at }
	t.Cleanup(func() { alerts.Path, StatePath, now = oldAlerts, oldState, oldNow })
	return func(d time.Duration) { at = at.Add(d) }
}

// raisedAlerts are the host alerts in the store, by key.
func raisedAlerts(t *testing.T) map[string]alerts.Alert {
	t.Helper()
	doc, err := alerts.Load()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]alerts.Alert{}
	for _, a := range doc.Alerts {
		if a.Source == Source {
			out[a.Key] = a
		}
	}
	return out
}

// fixture writes files under a new root, by their host path.
func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runOne runs check against root as a run of the worker does.
func runOne(t *testing.T, root string, check Check) {
	t.Helper()
	if err := Run(t.Context(), root, []Check{check}); err != nil {
		t.Fatal(err)
	}
}

func saveChecks(t *testing.T, checks map[string]alerts.CheckSetting) {
	t.Helper()
	if _, err := alerts.UpdateNotifications(t.Context(), func(n *alerts.NotificationSettings) error {
		n.Checks = checks
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLevelOf(t *testing.T) {
	for _, tc := range []struct {
		value float64
		was   int
		want  int
	}{
		{84.9, 0, 0}, {85, 0, 1}, {89.9, 0, 1}, {90, 0, 2}, {95, 0, 3}, {100, 0, 3},
		// Between a level's two limits it stays where it was.
		{84.5, 1, 1}, {83.9, 1, 0}, {89.5, 2, 2}, {88.9, 2, 1}, {94.5, 3, 3}, {93.9, 3, 2},
		// A fall past several levels lands on the one it has not left.
		{89.5, 3, 2}, {84.5, 3, 1}, {50, 3, 0},
		// A level it was never at is reached only at its raise limit.
		{94.5, 2, 2}, {89.5, 1, 1},
	} {
		if got := levelOf(tc.value, tc.was, filesystemLevels); got != tc.want {
			t.Errorf("levelOf(%v, was %d) = %d, want %d", tc.value, tc.was, got, tc.want)
		}
	}
}

func TestAlertKey(t *testing.T) {
	if got := alertKey("swap", ""); got != "swap" {
		t.Errorf("key of a check's one alert = %q", got)
	}
	if got := alertKey("md", "md0"); got != "md.md0" {
		t.Errorf("key = %q, want md.md0", got)
	}
	// Names the store would change, or cut, differ by their hash.
	a, b := alertKey("units", "getty@tty1.service"), alertKey("units", "getty-tty1.service")
	if a == b || !strings.HasPrefix(a, "units.getty-tty1.service-") || b != "units.getty-tty1.service" {
		t.Errorf("keys = %q and %q", a, b)
	}
	long := strings.Repeat("a", 80)
	c, d := alertKey("units", long+"1.service"), alertKey("units", long+"2.service")
	if c == d || len(c) > 64 || alerts.NormalizeKey(c) != c {
		t.Errorf("long keys = %q and %q", c, d)
	}
	for _, key := range []string{"md", "md.md0"} {
		if !ownedBy("md", key) {
			t.Errorf("ownedBy(md, %q) = false", key)
		}
	}
	if ownedBy("md", "mdx") || ownedBy("ssh", "ssh-logins") {
		t.Error("a check owns another check's key")
	}
}

// A check runs when its interval has passed, what it reports is raised, and
// what it no longer reports is resolved; the alerts of other sources and
// other checks are left alone.
func TestRunRaisesAndResolves(t *testing.T) {
	advance := useTempStores(t)
	things := []string{"a", "b"}
	runs := 0
	check := Check{ID: "md", Interval: 30 * time.Minute, Run: func(context.Context, *Env) ([]alerts.Observation, error) {
		runs++
		var out []alerts.Observation
		for _, thing := range things {
			out = append(out, alerts.Observation{Key: thing, Severity: alerts.SeverityWarning, Title: thing})
		}
		return out, nil
	}}
	for _, other := range []alerts.Observation{
		{Source: Source, Key: "units.x.service", Severity: alerts.SeverityWarning, Title: "another check's"},
		{Source: "btrfs", Key: "md.a", Severity: alerts.SeverityWarning, Title: "another source's"},
	} {
		if err := alerts.Raise(t.Context(), other); err != nil {
			t.Fatal(err)
		}
	}
	runOne(t, "/", check)
	got := raisedAlerts(t)
	if len(got) != 3 || got["md.a"].Title != "a" || got["md.b"].Title != "b" {
		t.Fatalf("raised = %+v", got)
	}
	if got["md.a"].OccurrenceID != alerts.SeverityWarning {
		t.Errorf("occurrence = %q, want the severity", got["md.a"].OccurrenceID)
	}

	// Not due yet: nothing runs, nothing changes.
	things = nil
	advance(20 * time.Minute)
	runOne(t, "/", check)
	if runs != 1 || len(raisedAlerts(t)) != 3 {
		t.Fatalf("ran %d times before its interval, raised = %+v", runs, raisedAlerts(t))
	}
	// A timer that fires a little early still counts.
	advance(9 * time.Minute)
	runOne(t, "/", check)
	got = raisedAlerts(t)
	if runs != 2 || len(got) != 1 || got["units.x.service"].Title == "" {
		t.Fatalf("runs = %d, raised = %+v", runs, got)
	}
	doc, err := alerts.Load()
	if err != nil || len(doc.Alerts) != 2 {
		t.Fatalf("store = %+v, %v; want the other source's alert kept", doc.Alerts, err)
	}
}

// The same condition seen again is one occurrence: it is not delivered again.
func TestRunKeepsOneOccurrenceWhileItLasts(t *testing.T) {
	advance := useTempStores(t)
	check := Check{ID: "swap", Interval: 5 * time.Minute, Run: func(context.Context, *Env) ([]alerts.Observation, error) {
		return []alerts.Observation{{Severity: alerts.SeverityWarning, Title: "Overflow nearly full"}}, nil
	}}
	for range 3 {
		runOne(t, "/", check)
		advance(5 * time.Minute)
	}
	if got := raisedAlerts(t)["swap"]; got.OccurrenceCount != 1 {
		t.Fatalf("occurrences = %d, want 1", got.OccurrenceCount)
	}
}

// A check that cannot read its data changes nothing, runs again at the next
// run, and fails the run unless its source is just not there.
func TestRunLeavesAlertsOfAFailedCheck(t *testing.T) {
	advance := useTempStores(t)
	var fail error
	runs := 0
	check := Check{ID: "smart", Interval: 30 * time.Minute, Run: func(context.Context, *Env) ([]alerts.Observation, error) {
		runs++
		if fail != nil {
			return nil, fail
		}
		return []alerts.Observation{{Key: "sda", Severity: alerts.SeverityError, Title: "sda"}}, nil
	}}
	runOne(t, "/", check)
	advance(30 * time.Minute)

	fail = errors.New("denied")
	if err := Run(t.Context(), "/", []Check{check}); err == nil || !strings.Contains(err.Error(), "check smart: denied") {
		t.Fatalf("err = %v, want the failed check named", err)
	}
	if len(raisedAlerts(t)) != 1 {
		t.Fatal("a failed check resolved its alert")
	}
	advance(5 * time.Minute)
	fail = fmt.Errorf("linuxio-monitoring: %w", ErrUnavailable)
	if err := Run(t.Context(), "/", []Check{check}); err != nil {
		t.Fatalf("an unavailable source failed the run: %v", err)
	}
	if runs != 3 || len(raisedAlerts(t)) != 1 {
		t.Fatalf("runs = %d, raised = %+v; want a retry at each run and the alert kept", runs, raisedAlerts(t))
	}
}

// A daily check runs at once after an upgrade, which is what ends the alert
// of a release that can be installed; and one whose alert could not be stored
// is due again at the next run, not a day later.
func TestRunAfterAnUpgradeAndAfterAFailedRaise(t *testing.T) {
	advance := useTempStores(t)
	runs := 0
	title := "LinuxIO 0.62.0 is available"
	check := Check{ID: "release", Interval: 24 * time.Hour, Run: func(context.Context, *Env) ([]alerts.Observation, error) {
		runs++
		return []alerts.Observation{{Severity: alerts.SeverityInfo, Title: title}}, nil
	}}
	runOne(t, "/", check)
	advance(5 * time.Minute)
	runOne(t, "/", check)
	if runs != 1 {
		t.Fatalf("runs = %d, want the second one skipped as not due", runs)
	}
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = old + "-next"
	runOne(t, "/", check)
	advance(5 * time.Minute)
	runOne(t, "/", check)
	if runs != 2 {
		t.Fatalf("runs = %d, want one run by the new build and then none until due", runs)
	}

	title = "" // the store refuses an alert without a title
	advance(24 * time.Hour)
	for range 2 {
		if err := Run(t.Context(), "/", []Check{check}); err == nil {
			t.Fatal("an alert that could not be stored did not fail the run")
		}
		advance(5 * time.Minute)
	}
	if runs != 4 {
		t.Fatalf("runs = %d, want a retry at each run", runs)
	}
}

// A check switched off is not run and its alerts are resolved; switched on
// again it runs at once.
func TestRunSkipsACheckSwitchedOff(t *testing.T) {
	useTempStores(t)
	runs := 0
	check := Check{ID: alerts.CheckMD, Interval: time.Hour, Run: func(context.Context, *Env) ([]alerts.Observation, error) {
		runs++
		return []alerts.Observation{{Key: "md0", Severity: alerts.SeverityError, Title: "md0"}}, nil
	}}
	runOne(t, "/", check)
	saveChecks(t, map[string]alerts.CheckSetting{alerts.CheckMD: {Off: true}})
	runOne(t, "/", check)
	if runs != 1 || len(raisedAlerts(t)) != 0 {
		t.Fatalf("runs = %d, raised = %+v", runs, raisedAlerts(t))
	}
	saveChecks(t, nil)
	runOne(t, "/", check)
	if runs != 2 || len(raisedAlerts(t)) != 1 {
		t.Fatalf("switched on again: runs = %d, raised = %+v", runs, raisedAlerts(t))
	}
}

// What a check sets as its state comes back at its next run.
func TestRunKeepsACheckState(t *testing.T) {
	advance := useTempStores(t)
	var seen []string
	check := Check{ID: "smart", Interval: 5 * time.Minute, Run: func(_ context.Context, env *Env) ([]alerts.Observation, error) {
		seen = append(seen, string(env.State))
		env.State = []byte(`{"sda":7}`)
		return nil, nil
	}}
	runOne(t, "/", check)
	advance(5 * time.Minute)
	runOne(t, "/", check)
	// The file is indented, so the state comes back with other spacing.
	if len(seen) != 2 || seen[0] != "" || strings.Join(strings.Fields(seen[1]), "") != `{"sda":7}` {
		t.Fatalf("states = %q", seen)
	}
	// A state file that does not parse starts again instead of failing.
	if err := os.WriteFile(StatePath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	runOne(t, "/", check)
	if len(seen) != 3 || seen[2] != "" {
		t.Fatalf("states after a broken file = %q", seen)
	}
	info, err := os.Stat(StatePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
}

func TestDue(t *testing.T) {
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		last time.Time
		want bool
	}{
		{time.Time{}, true},
		{at.Add(-5 * time.Minute), true},
		{at.Add(-4*time.Minute - 50*time.Second), true},
		{at.Add(-2 * time.Minute), false},
		{at.Add(time.Hour), true}, // the clock was set back
	} {
		if got := due(tc.last, at, 5*time.Minute); got != tc.want {
			t.Errorf("due(last %v) = %v, want %v", tc.last.Sub(at), got, tc.want)
		}
	}
}
