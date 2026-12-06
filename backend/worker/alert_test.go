package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/jobs"
)

func useTempAlertStore(t *testing.T) {
	t.Helper()
	old := alerts.Path
	alerts.Path = filepath.Join(t.TempDir(), "alerts.json")
	t.Cleanup(func() { alerts.Path = old })
}

// Transactions of APT's history log. Those of 2026-12-04 00:06 are from a
// run of unattended-upgrades 2.12ubuntu9 on Ubuntu 26.04, with the package
// lists shortened; the one before and the one after are written for the test.
const aptHistory = `
Start-Date: 2026-12-03  00:01:14
Commandline: /usr/bin/unattended-upgrade
Upgrade: libexpat1:amd64 (2.7.1-2, 2.7.1-2ubuntu0.1)
End-Date: 2026-12-03  00:01:15

Start-Date: 2026-12-04  00:06:36
Commandline: /usr/bin/unattended-upgrade
Upgrade: linuxio:amd64 (0.59.0+dev38.ge7889c7d, 0.60.0)
End-Date: 2026-12-04  00:06:37

Start-Date: 2026-12-04  00:06:44
Commandline: /usr/bin/unattended-upgrade
Install: libllvm22:amd64 (1:22.1.2-1ubuntu1, automatic), libz3-4:amd64 (4.13.3-1build1, automatic)
Upgrade: libglx-mesa0:amd64 (26.0.8-1ubuntu0.3, 26.2.4-1ubuntu1~26.04.1), libgbm1:amd64 (26.0.8-1ubuntu0.3, 26.2.4-1ubuntu1~26.04.1)
End-Date: 2026-12-04  00:06:45

Start-Date: 2026-12-04  00:06:48
Commandline: /usr/bin/unattended-upgrade
Upgrade: openssl-provider-legacy:amd64 (3.5.5-1ubuntu3.7, 3.5.5-1ubuntu3.8), libssl3t64:amd64 (3.5.5-1ubuntu3.7, 3.5.5-1ubuntu3.8), openssl:amd64 (3.5.5-1ubuntu3.7, 3.5.5-1ubuntu3.8)
End-Date: 2026-12-04  00:06:48

Start-Date: 2026-12-04  07:00:04
Commandline: apt-get install curl
Requested-By: admin (1000)
Install: curl:amd64 (8.14.1-2ubuntu1)
End-Date: 2026-12-04  07:00:06
`

// unattended-upgrades' log of the same two runs on a host whose language is
// not English. The wording is made up: nothing reads it.
const aptLogTranslated = `2026-12-03 00:01:11,286 INFO A iniciar o script de atualizações automáticas
2026-12-03 00:01:13,347 ERROR Um erro de uma execução anterior
2026-12-04 00:06:12,497 INFO A iniciar o script de atualizações automáticas
2026-12-04 00:06:32,998 INFO Pacotes que vão ser atualizados: linuxio openssl
2026-12-04 00:06:56,077 INFO Todas as atualizações foram instaladas
`

// The local time of a log line, for a run's start.
func aptLogTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.ParseInLocation(aptLogTimeLayout, value, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// stubUnitStart answers the update unit's start for the hook, and no run
// record.
func stubUnitStart(t *testing.T, at time.Time) {
	t.Helper()
	oldUnit, oldRecord := unitStartedAt, recordStartedAt
	unitStartedAt = func(context.Context, string) (time.Time, error) { return at, nil }
	recordStartedAt = func(context.Context, string) time.Time { return time.Time{} }
	t.Cleanup(func() { unitStartedAt, recordStartedAt = oldUnit, oldRecord })
}

// useAptLogs points the hook at a history log and an unattended-upgrades
// log with these contents, and at no reboot-required file.
func useAptLogs(t *testing.T, history, log string) {
	t.Helper()
	dir := t.TempDir()
	oldHistory, oldLog, oldReboot := aptHistoryLogPath, aptUnattendedLogPath, rebootRequiredPath
	aptHistoryLogPath = filepath.Join(dir, "history.log")
	aptUnattendedLogPath = filepath.Join(dir, "unattended-upgrades.log")
	rebootRequiredPath = filepath.Join(dir, "reboot-required")
	t.Cleanup(func() { aptHistoryLogPath, aptUnattendedLogPath, rebootRequiredPath = oldHistory, oldLog, oldReboot })
	for path, content := range map[string]string{aptHistoryLogPath: history, aptUnattendedLogPath: log} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The run's own transactions, upgrades and new dependencies alike, and
// neither an earlier run's nor another command's.
func TestParseAptHistoryInstalled(t *testing.T) {
	// The unit started a moment before unattended-upgrades did.
	since := aptLogTime(t, "2026-12-04 00:06:11,000")
	got := parseAptHistory(strings.NewReader(aptHistory), since)
	want := []string{"libgbm1", "libglx-mesa0", "libllvm22", "libssl3t64", "libz3-4", "linuxio", "openssl", "openssl-provider-legacy"}
	if !slices.Equal(got, want) {
		t.Fatalf("installed = %v, want %v", got, want)
	}
}

// A run whose stamp was fresh skips unattended-upgrades, so the last
// transactions are an earlier run's: they are not this run's to report.
func TestParseAptHistoryIgnoresAnEarlierRun(t *testing.T) {
	since := aptLogTime(t, "2026-12-04 09:00:00,000")
	if got := parseAptHistory(strings.NewReader(aptHistory), since); len(got) != 0 {
		t.Fatalf("installed = %v", got)
	}
}

// A transaction dpkg failed in, and one that never ended, installed nothing
// the hook can name; the one after them still counts.
func TestParseAptHistorySkipsAnUnfinishedTransaction(t *testing.T) {
	history := strings.Join([]string{
		"Start-Date: 2026-12-05  00:06:02",
		"Commandline: /usr/bin/unattended-upgrade -v",
		"Upgrade: curl:amd64 (8.14.1-2ubuntu1, 8.14.1-2ubuntu1.1)",
		"Error: Sub-process /usr/bin/dpkg returned an error code (1)",
		"End-Date: 2026-12-05  00:06:03",
		"",
		"Start-Date: 2026-12-05  00:06:04",
		"Commandline: /usr/bin/unattended-upgrade -v",
		"Upgrade: rsync:amd64 (3.4.1-1, 3.4.1-1ubuntu0.1)",
		"",
		"Start-Date: 2026-12-05  00:06:06",
		"Commandline: /usr/bin/unattended-upgrade -v",
		"Upgrade: zlib1g:amd64 (1:1.3, 1:1.3.1), zlib1g:i386 (1:1.3, 1:1.3.1)",
		"End-Date: 2026-12-05  00:06:07",
	}, "\n")
	got := parseAptHistory(strings.NewReader(history), aptLogTime(t, "2026-12-05 00:06:00,000"))
	if !slices.Equal(got, []string{"zlib1g"}) {
		t.Fatalf("installed = %v", got)
	}
}

// Every line of this run at the ERROR level makes it a failure
// (unattended-upgrades' upgrade_normal writes these three), whatever language
// the rest is in. The word in a message, or in a line with no time of its
// own, is not the level.
func TestParseAptUnattendedErrors(t *testing.T) {
	log := aptLogTranslated + strings.Join([]string{
		"2026-12-05 00:06:00,000 INFO A iniciar o script de atualizações automáticas",
		"2026-12-05 00:06:01,000 INFO a message with an ERROR in it",
		"2026-12-05 00:06:09,000 ERROR Installing the upgrades failed!",
		"2026-12-05 00:06:09,000 ERROR error message: installArchives() failed",
		"  a second line of that message, with an ERROR in it",
		"2026-12-05 00:06:09,000 ERROR dpkg returned a error! See /var/log/unattended-upgrades/unattended-upgrades-dpkg.log for details",
	}, "\n")
	errs := parseAptUnattendedErrors(strings.NewReader(log), aptLogTime(t, "2026-12-05 00:05:59,000"))
	if len(errs) != 3 || errs[0] != "Installing the upgrades failed!" || errs[1] != "error message: installArchives() failed" {
		t.Fatalf("errors = %q", errs)
	}
	if errs := parseAptUnattendedErrors(strings.NewReader(log), aptLogTime(t, "2026-12-05 09:00:00,000")); len(errs) != 0 {
		t.Fatalf("errors of an earlier run = %q", errs)
	}
}

func TestAutoUpdateAlertNamesOnePackage(t *testing.T) {
	got, _ := autoUpdateAlert("on_change", "success", autoUpdateRun{Listed: true, Upgraded: []string{"linuxio"}}, false, "inv")
	if got.Title != "Automatic updates installed 1 package" || got.Message != "linuxio" {
		t.Fatalf("alert = %q %q", got.Title, got.Message)
	}
}

func TestAutoUpdateAlertPolicyMatrix(t *testing.T) {
	cases := []struct {
		policy, result string
		upgraded       []string
		errs           []string
		reboot         bool
		want           bool
		severity       string
	}{
		{"on_failure", "success", nil, nil, false, false, ""},
		{"on_failure", "success", []string{"a"}, nil, false, false, ""},
		{"on_failure", "exit-code", nil, nil, false, true, alerts.SeverityError},
		{"on_failure", "success", nil, []string{"ERROR x"}, false, true, alerts.SeverityError},
		{"on_change", "success", nil, nil, false, false, ""},
		{"on_change", "success", []string{"a"}, nil, false, true, alerts.SeverityInfo},
		{"on_change", "success", []string{"a"}, nil, true, true, alerts.SeverityWarning},
		{"always", "success", nil, nil, false, true, alerts.SeverityInfo},
		{"always", "success", nil, nil, true, true, alerts.SeverityWarning},
	}
	for i, c := range cases {
		got, ok := autoUpdateAlert(c.policy, c.result, autoUpdateRun{Upgraded: c.upgraded, Errors: c.errs}, c.reboot, "inv-1")
		if ok != c.want {
			t.Fatalf("case %d: notify = %v, want %v", i, ok, c.want)
		}
		if ok && got.Severity != c.severity {
			t.Fatalf("case %d: severity = %s, want %s", i, got.Severity, c.severity)
		}
		if ok && (got.Source != "auto-update" || got.Key != "run" || got.OccurrenceID != "inv-1" || got.Link != "/updates") {
			t.Fatalf("case %d: identity %+v", i, got)
		}
	}
}

// The message is cut to alerts.MaxMessageLen by alerts.Raise, not here.
func TestAutoUpdateAlertLongPackageList(t *testing.T) {
	pkgs := make([]string, 0, 1000)
	for range 1000 {
		pkgs = append(pkgs, "package-with-a-long-name-"+strings.Repeat("x", 20))
	}
	got, ok := autoUpdateAlert("on_change", "success", autoUpdateRun{Upgraded: pkgs}, false, "inv")
	if !ok {
		t.Fatal("expected an alert")
	}
	if !strings.Contains(got.Title, "1000 packages") || !strings.HasSuffix(got.Message, pkgs[len(pkgs)-1]) {
		t.Fatalf("title = %q message tail = %q", got.Title, got.Message[len(got.Message)-40:])
	}
}

func TestRunAlertRaiseWritesStore(t *testing.T) {
	useTempAlertStore(t)
	code := runAlert(context.Background(), []string{"raise", "--source", "test", "--key", "k", "--title", "Hello", "--severity", "warning", "--link", "/updates"})
	if code != 0 {
		t.Fatalf("exit code %d", code)
	}
	doc, err := alerts.Load()
	if err != nil || len(doc.Alerts) != 1 || doc.Alerts[0].Severity != "warning" {
		t.Fatalf("store = %+v err = %v", doc, err)
	}
	if code := runAlert(context.Background(), []string{"resolve", "--source", "test", "--key", "k"}); code != 0 {
		t.Fatalf("resolve exit %d", code)
	}
	doc, _ = alerts.Load()
	if len(doc.Alerts) != 0 {
		t.Fatalf("resolve left %+v", doc.Alerts)
	}
}

func TestRunAlertUsageErrors(t *testing.T) {
	useTempAlertStore(t)
	if code := runAlert(context.Background(), nil); code != 1 {
		t.Fatalf("no args exit %d", code)
	}
	if code := runAlert(context.Background(), []string{"raise", "--source", "test"}); code != 1 {
		t.Fatalf("missing flags exit %d", code)
	}
	if code := runAlert(context.Background(), []string{"auto-update", "--provider", "apt", "--policy", "sometimes"}); code != 1 {
		t.Fatalf("bad policy exit %d", code)
	}
}

// A run on a host whose unattended-upgrades log is translated is reported
// from the history log all the same.
func TestRunAlertAutoUpdateAptEndToEnd(t *testing.T) {
	useTempAlertStore(t)
	useAptLogs(t, aptHistory, aptLogTranslated)
	oldEnv := lookupEnv
	lookupEnv = func(k string) string {
		return map[string]string{"SERVICE_RESULT": "success", "INVOCATION_ID": "abc"}[k]
	}
	t.Cleanup(func() { lookupEnv = oldEnv })
	stubUnitStart(t, aptLogTime(t, "2026-12-04 00:06:11,000"))

	if code := runAlert(context.Background(), []string{"auto-update", "--provider", "apt", "--policy", "on_change"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	doc, _ := alerts.Load()
	if len(doc.Alerts) != 1 || doc.Alerts[0].OccurrenceID != "abc" || doc.Alerts[0].Severity != alerts.SeverityInfo ||
		doc.Alerts[0].Title != "Automatic updates installed 8 packages" || !strings.HasPrefix(doc.Alerts[0].Message, "libgbm1 libglx-mesa0 ") {
		t.Fatalf("store = %+v", doc.Alerts)
	}
	// Same invocation again is silent.
	_ = runAlert(context.Background(), []string{"auto-update", "--provider", "apt", "--policy", "on_change"})
	doc, _ = alerts.Load()
	if doc.Alerts[0].OccurrenceCount != 1 {
		t.Fatalf("count = %d", doc.Alerts[0].OccurrenceCount)
	}

	// A later run of the unit that skipped unattended-upgrades raises
	// nothing: the logs' run is the earlier one.
	stubUnitStart(t, aptLogTime(t, "2026-12-04 09:00:00,000"))
	lookupEnv = func(k string) string {
		return map[string]string{"SERVICE_RESULT": "success", "INVOCATION_ID": "def"}[k]
	}
	if code := runAlert(context.Background(), []string{"auto-update", "--provider", "apt", "--policy", "on_change"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	doc, _ = alerts.Load()
	if len(doc.Alerts) != 1 || doc.Alerts[0].OccurrenceID != "abc" {
		t.Fatalf("store after a skipped run = %+v", doc.Alerts)
	}
}

// A start systemd does not give is the one in the run's record, so a failed
// run is still reported.
func TestRunAlertAutoUpdateAptTakesTheStartFromTheRunRecord(t *testing.T) {
	useTempAlertStore(t)
	useAptLogs(t, aptHistory, "2026-12-04 00:06:40,000 ERROR dpkg returned a error!\n")
	oldEnv := lookupEnv
	lookupEnv = func(k string) string {
		return map[string]string{"SERVICE_RESULT": "success", "INVOCATION_ID": "abc"}[k]
	}
	t.Cleanup(func() { lookupEnv = oldEnv })
	stubUnitStart(t, time.Time{})
	unitStartedAt = func(context.Context, string) (time.Time, error) {
		return time.Time{}, errors.New("no bus")
	}
	recordStartedAt = func(_ context.Context, invocationID string) time.Time {
		if invocationID != "abc" {
			t.Errorf("record asked for invocation %q", invocationID)
		}
		return aptLogTime(t, "2026-12-04 00:06:11,000")
	}

	if code := runAlert(context.Background(), []string{"auto-update", "--provider", "apt", "--policy", "on_failure"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	doc, _ := alerts.Load()
	if len(doc.Alerts) != 1 || doc.Alerts[0].Title != "Automatic updates failed" || doc.Alerts[0].Message != "dpkg returned a error!" {
		t.Fatalf("store = %+v", doc.Alerts)
	}
}

// A record the end hook wrote for a run whose beginning it never saw starts
// at the run's end, which is no start to read the logs from.
func TestRecordStart(t *testing.T) {
	began := time.Date(2026, 12, 4, 0, 6, 11, 0, time.UTC)
	for name, c := range map[string]struct {
		record jobs.Record
		want   time.Time
	}{
		"running":               {jobs.Record{StartedAt: began}, began},
		"finished":              {jobs.Record{StartedAt: began, FinishedAt: began.Add(time.Minute)}, began},
		"written at the end":    {jobs.Record{StartedAt: began, FinishedAt: began}, time.Time{}},
		"started after its end": {jobs.Record{StartedAt: began.Add(time.Millisecond), FinishedAt: began}, time.Time{}},
	} {
		if got := recordStart(c.record); !got.Equal(c.want) {
			t.Errorf("%s: start = %v, want %v", name, got, c.want)
		}
	}
}

// "Every run" for a run that installed nothing: APT's history log tells, so
// the notice says so; a provider that cannot tell, and an APT run whose
// start is not known, say only that the run ran.
func TestAlwaysWithNothingInstalled(t *testing.T) {
	useAptLogs(t, aptHistory, aptLogTranslated)
	oldEnv := lookupEnv
	lookupEnv = func(k string) string {
		return map[string]string{"SERVICE_RESULT": "success", "INVOCATION_ID": "inv-1"}[k]
	}
	t.Cleanup(func() { lookupEnv = oldEnv })

	for _, c := range []struct {
		name, provider string
		start          time.Time
		want           string
	}{
		{"dnf", "dnf", time.Time{}, "Automatic updates ran"},
		{"mint", "mint", time.Time{}, "Automatic updates ran"},
		{"apt", "apt", aptLogTime(t, "2026-12-04 09:00:00,000"), "Automatic updates installed nothing"},
		{"apt with no start", "apt", time.Time{}, "Automatic updates ran"},
	} {
		t.Run(c.name, func(t *testing.T) {
			useTempAlertStore(t)
			stubUnitStart(t, c.start)
			if code := runAlert(t.Context(), []string{"auto-update", "--provider", c.provider, "--policy", "always"}); code != 0 {
				t.Fatalf("exit %d", code)
			}
			doc, err := alerts.Load()
			if err != nil || len(doc.Alerts) != 1 {
				t.Fatalf("store = %+v err = %v", doc.Alerts, err)
			}
			if a := doc.Alerts[0]; a.ID != "auto-update/run" || a.Title != c.want || a.Severity != alerts.SeverityInfo {
				t.Fatalf("alert = %+v, want info %q", a, c.want)
			}
		})
	}
}

func TestRunAlertPendingUpdatesRaisesThenResolves(t *testing.T) {
	useTempAlertStore(t)
	output := "NOTE: This is only a simulation!\nInst zlib1g [1:1.3] (1:1.3.1 Ubuntu:resolute [amd64])\nConf zlib1g (1:1.3.1 Ubuntu:resolute [amd64])\nInst curl [8.5] (8.6 Ubuntu:resolute-security [amd64])\n"
	old := pendingExecCommand
	pendingExecCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "printf", "%s", output)
	}
	t.Cleanup(func() { pendingExecCommand = old })

	if code := runAlert(context.Background(), []string{"pending-updates", "--provider", "apt"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	doc, _ := alerts.Load()
	if len(doc.Alerts) != 1 || doc.Alerts[0].ID != "auto-update/pending" || doc.Alerts[0].Title != "2 system updates available" || doc.Alerts[0].Message != "curl zlib1g" {
		t.Fatalf("store = %+v", doc.Alerts)
	}
	first := doc.Alerts[0].OccurrenceID
	// The same set again is not a new occurrence.
	_ = runAlert(context.Background(), []string{"pending-updates", "--provider", "apt"})
	doc, _ = alerts.Load()
	if doc.Alerts[0].OccurrenceCount != 1 || doc.Alerts[0].OccurrenceID != first {
		t.Fatalf("repeat = %+v", doc.Alerts[0])
	}

	output = "NOTE: This is only a simulation!\n"
	_ = runAlert(context.Background(), []string{"pending-updates", "--provider", "apt"})
	doc, _ = alerts.Load()
	if len(doc.Alerts) != 0 {
		t.Fatalf("nothing pending kept %+v", doc.Alerts)
	}
}

func TestRunAlertPendingUpdatesReportsAptFailure(t *testing.T) {
	useTempAlertStore(t)
	old := pendingExecCommand
	pendingExecCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'E: Could not open lock' >&2; exit 100")
	}
	t.Cleanup(func() { pendingExecCommand = old })
	if code := runAlert(context.Background(), []string{"pending-updates", "--provider", "apt"}); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if code := runAlert(context.Background(), []string{"pending-updates", "--provider", "dnf"}); code != 1 {
		t.Fatalf("dnf exit %d, want 1", code)
	}
}
