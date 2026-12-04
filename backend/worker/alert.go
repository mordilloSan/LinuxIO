package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/hostcmd"
	"github.com/mordilloSan/LinuxIO/backend/common/jobs"
	"github.com/mordilloSan/LinuxIO/backend/common/scheduledrun"
	"github.com/mordilloSan/LinuxIO/backend/common/systemd"
)

const (
	alertUsage = "Usage: linuxio-worker alert raise|resolve|auto-update|pending-updates [flags]"

	aptLogTailBytes = 256 << 10
	// The service the APT notify drop-in is on; apt.systemd.daily runs
	// unattended-upgrades from it.
	aptUpgradeUnit = "apt-daily-upgrade.service"
	// unattended-upgrades' log time, Python logging's local asctime.
	aptLogTimeLayout = "2006-01-02 15:04:05,000"
	// The local time of a Start-Date line of APT's history log.
	aptHistoryTimeLayout = "2006-01-02  15:04:05"
)

var (
	aptUnattendedLogPath = "/var/log/unattended-upgrades/unattended-upgrades.log"
	aptHistoryLogPath    = "/var/log/apt/history.log"
	rebootRequiredPath   = "/run/reboot-required"
	lookupEnv            = os.Getenv
	pendingExecCommand   = exec.CommandContext
	unitStartedAt        = systemd.GetInactiveExitTimestamp
	recordStartedAt      = runRecordStartedAt
)

// runRecordStartedAt returns the start in the record the run-record hook
// wrote when this run of the update service began, or the zero time.
func runRecordStartedAt(ctx context.Context, invocationID string) time.Time {
	id, err := jobs.UnitRunID(invocationID)
	if err != nil {
		return time.Time{}
	}
	record, err := jobs.NewScheduledStore().Get(ctx, id)
	if err != nil {
		slog.Debug("update run record not read", "job_id", id, "error", err)
		return time.Time{}
	}
	return recordStart(record)
}

// recordStart returns the start of a run from its record, or the zero time
// for a record that does not hold it: the run-record hook's end, which runs
// before this hook (its drop-in sorts first), writes the record of a run
// whose beginning it never saw, and starts it at the run's end.
func recordStart(record jobs.Record) time.Time {
	if !record.FinishedAt.IsZero() && !record.StartedAt.Before(record.FinishedAt) {
		return time.Time{}
	}
	return record.StartedAt
}

func runAlert(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, alertUsage)
		return 1
	}
	var err error
	switch args[0] {
	case "raise":
		err = alertRaise(ctx, args[1:])
	case "resolve":
		err = alertResolve(ctx, args[1:])
	case "auto-update":
		err = alertAutoUpdate(ctx, args[1:])
	case "pending-updates":
		err = alertPendingUpdates(ctx, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown alert action: %s\n%s\n", args[0], alertUsage)
		return 1
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(os.Stderr, "Failed to record alert: %v\n", err)
		if errors.Is(err, fs.ErrPermission) {
			fmt.Fprintln(os.Stderr, "This command requires root")
		}
		return 1
	}
	return 0
}

func newAlertFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("linuxio-worker alert "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func alertRaise(ctx context.Context, args []string) error {
	fs := newAlertFlagSet("raise")
	var obs alerts.Observation
	var fromStdin bool
	fs.StringVar(&obs.Source, "source", "", "alert source (required)")
	fs.StringVar(&obs.Key, "key", "", "alert key (required)")
	fs.StringVar(&obs.Title, "title", "", "alert title (required)")
	fs.StringVar(&obs.Severity, "severity", alerts.SeverityInfo, "info|warning|error")
	fs.StringVar(&obs.Message, "message", "", "alert message")
	fs.BoolVar(&fromStdin, "message-stdin", false, "read the message from stdin")
	fs.StringVar(&obs.Link, "link", "", "in-app path, e.g. /updates")
	fs.StringVar(&obs.OccurrenceID, "occurrence", "", "identity of this occurrence")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if obs.Source == "" || obs.Key == "" || obs.Title == "" {
		return errors.New("--source, --key and --title are required")
	}
	if fromStdin {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, alerts.MaxMessageLen*2))
		if err != nil {
			return fmt.Errorf("read message from stdin: %w", err)
		}
		obs.Message = strings.TrimSpace(string(data))
	}
	return alerts.Raise(ctx, obs)
}

func alertResolve(ctx context.Context, args []string) error {
	fs := newAlertFlagSet("resolve")
	var source, key string
	fs.StringVar(&source, "source", "", "alert source (required)")
	fs.StringVar(&key, "key", "", "alert key (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if source == "" || key == "" {
		return errors.New("--source and --key are required")
	}
	return alerts.Resolve(ctx, source, key)
}

type autoUpdateRun struct {
	// Listed says what the run installed is known. Only APT tells, through
	// its history log; for the others a run that succeeded ran, rather than
	// installed nothing.
	Listed   bool
	Upgraded []string
	Errors   []string
}

func validNotifyPolicy(p string) bool {
	return p == "on_failure" || p == "on_change" || p == "always"
}

func alertAutoUpdate(ctx context.Context, args []string) error {
	fs := newAlertFlagSet("auto-update")
	var provider, policy string
	fs.StringVar(&provider, "provider", "", "apt|dnf|mint")
	fs.StringVar(&policy, "policy", "", "on_failure|on_change|always")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !validNotifyPolicy(policy) {
		return fmt.Errorf("invalid --policy %q", policy)
	}
	var run autoUpdateRun
	switch provider {
	case "apt":
		// A run whose stamp was fresh skips unattended-upgrades and writes
		// nothing, so only what was logged during this run is this run's.
		since, err := unitStartedAt(ctx, aptUpgradeUnit)
		if since.IsZero() {
			// unattended-upgrades' errors are the only sign of its failure,
			// so a start systemd did not give is taken from the run's record.
			since = recordStartedAt(ctx, lookupEnv("INVOCATION_ID"))
		}
		if since.IsZero() && err != nil {
			slog.Warn("update run start unknown, not reading what the run installed", "unit", aptUpgradeUnit, "error", err)
		}
		run = readAptUnattendedRun(since)
	case "dnf", "mint":
		// Only the service result is known for these providers in this slice.
	default:
		return fmt.Errorf("invalid --provider %q", provider)
	}
	_, rebootErr := os.Stat(rebootRequiredPath)
	occurrence := lookupEnv("INVOCATION_ID")
	if occurrence == "" {
		occurrence = time.Now().UTC().Format(time.RFC3339)
	}
	obs, ok := autoUpdateAlert(policy, lookupEnv("SERVICE_RESULT"), run, rebootErr == nil, occurrence)
	if !ok {
		return nil
	}
	return alerts.Raise(ctx, obs)
}

// readAptUnattendedRun reads what the run of the update service that began
// at since did: the packages from APT's history log and the errors from
// unattended-upgrades' log. Neither is told by the wording of a message,
// which unattended-upgrades translates. With no start, nothing is this
// run's.
func readAptUnattendedRun(since time.Time) autoUpdateRun {
	var run autoUpdateRun
	if since.IsZero() {
		return run
	}
	if f, err := openLogTail(aptHistoryLogPath); err == nil {
		run.Upgraded, run.Listed = parseAptHistory(f, since), true
		f.Close()
	}
	if f, err := openLogTail(aptUnattendedLogPath); err == nil {
		run.Errors = parseAptUnattendedErrors(f, since)
		f.Close()
	}
	return run
}

// openLogTail opens a log at its last aptLogTailBytes; a line or block the
// cut began in is not read as this run's.
func openLogTail(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err == nil && info.Size() > aptLogTailBytes {
		_, _ = f.Seek(info.Size()-aptLogTailBytes, io.SeekStart)
	}
	return f, nil
}

// parseAptHistory returns the packages unattended-upgrades installed,
// upgraded or downgraded since: those of the history log's transactions that
// began at or after it, that unattended-upgrade ran (it commits one for each
// set of packages) and that ended without an Error line. The log's keys are
// not translated.
// shortcut: in the hour a DST change repeats, a time can read an hour early.
func parseAptHistory(r io.Reader, since time.Time) []string {
	since = since.Truncate(time.Second)
	var installed, block []string
	thisRun, unattended := false, false
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		key, value, _ := strings.Cut(scanner.Text(), ": ")
		switch key {
		case "Start-Date":
			at, err := time.ParseInLocation(aptHistoryTimeLayout, value, time.Local)
			thisRun, unattended, block = err == nil && !at.Before(since), false, nil
		case "Commandline":
			command, _, _ := strings.Cut(value, " ")
			unattended = filepath.Base(command) == "unattended-upgrade"
		case "Install", "Upgrade", "Downgrade":
			// "name:arch (old, new), name:arch (old, new)"
			for entry := range strings.SplitSeq(value, "), ") {
				name, _, _ := strings.Cut(entry, " ")
				if name, _, _ = strings.Cut(name, ":"); name != "" {
					block = append(block, name)
				}
			}
		case "Error":
			thisRun = false
		case "End-Date":
			if thisRun && unattended {
				installed = append(installed, block...)
			}
			thisRun = false
		}
	}
	slices.Sort(installed)
	return slices.Compact(installed)
}

// parseAptUnattendedErrors returns the messages of the lines
// unattended-upgrades logged at the ERROR level at or after since. The
// level's name is not translated; a line with no time of its own (the rest
// of a message of several lines) is left out.
func parseAptUnattendedErrors(r io.Reader, since time.Time) []string {
	since = since.Truncate(time.Millisecond)
	var errs []string
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if len(line) < len(aptLogTimeLayout) {
			continue
		}
		at, err := time.ParseInLocation(aptLogTimeLayout, line[:len(aptLogTimeLayout)], time.Local)
		if err != nil || at.Before(since) {
			continue
		}
		if msg, found := strings.CutPrefix(line[len(aptLogTimeLayout):], " ERROR "); found {
			errs = append(errs, strings.TrimSpace(msg))
		}
	}
	return errs
}

// autoUpdateAlert decides whether a run deserves an alert under policy and
// builds it. serviceResult is systemd's $SERVICE_RESULT; empty means success.
func autoUpdateAlert(policy, serviceResult string, run autoUpdateRun, rebootRequired bool, occurrence string) (alerts.Observation, bool) {
	failed := (serviceResult != "" && serviceResult != "success") || len(run.Errors) > 0
	changed := len(run.Upgraded) > 0
	if !(failed || (policy == "on_change" && changed) || policy == "always") {
		return alerts.Observation{}, false
	}
	obs := alerts.Observation{
		Source: scheduledrun.UpdateAlertSource, Key: scheduledrun.UpdateAlertKey, Link: "/updates", OccurrenceID: occurrence,
		Severity: alerts.SeverityInfo,
	}
	var parts []string
	switch {
	case failed:
		obs.Severity = alerts.SeverityError
		obs.Title = "Automatic updates failed"
		if serviceResult != "" && serviceResult != "success" {
			parts = append(parts, "Service result: "+serviceResult+".")
		}
		parts = append(parts, run.Errors...)
	case changed:
		noun := "packages"
		if len(run.Upgraded) == 1 {
			noun = "package"
		}
		obs.Title = fmt.Sprintf("Automatic updates installed %d %s", len(run.Upgraded), noun)
		parts = append(parts, strings.Join(run.Upgraded, " "))
	case run.Listed:
		obs.Title = "Automatic updates installed nothing"
	default:
		obs.Title = "Automatic updates ran"
	}
	if rebootRequired {
		if obs.Severity == alerts.SeverityInfo {
			obs.Severity = alerts.SeverityWarning
		}
		parts = append(parts, "Reboot required.")
	}
	obs.Message = strings.Join(parts, "\n")
	return obs, true
}

// alertPendingUpdates runs after the package lists were refreshed: it
// raises one info alert naming the packages an upgrade would install and
// clears it once nothing is pending.
func alertPendingUpdates(ctx context.Context, args []string) error {
	fs := newAlertFlagSet("pending-updates")
	var provider string
	fs.StringVar(&provider, "provider", "", "apt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if provider != "apt" {
		return fmt.Errorf("invalid --provider %q", provider)
	}
	// --quiet=2 leaves only the Inst/Conf/Remv lines of the simulation.
	aptArgs := []string{"--simulate", "--quiet=2", "dist-upgrade"}
	out, err := pendingExecCommand(ctx, "apt-get", aptArgs...).CombinedOutput()
	if err != nil {
		return hostcmd.OutputError("apt-get", aptArgs, out, err)
	}
	pending := parseAptSimulation(strings.NewReader(string(out)))
	if len(pending) == 0 {
		return alerts.Resolve(ctx, "auto-update", "pending")
	}
	sum := sha256.Sum256([]byte(strings.Join(pending, "\n")))
	title := fmt.Sprintf("%d system updates available", len(pending))
	if len(pending) == 1 {
		title = "1 system update available"
	}
	return alerts.Raise(ctx, alerts.Observation{
		Source: "auto-update", Key: "pending", Severity: alerts.SeverityInfo, Link: "/updates",
		Title: title, Message: strings.Join(pending, " "), OccurrenceID: hex.EncodeToString(sum[:]),
	})
}

// parseAptSimulation returns the sorted package names of the "Inst" lines
// of an apt-get --simulate run.
func parseAptSimulation(r io.Reader) []string {
	var pending []string
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		if name, ok := strings.CutPrefix(scanner.Text(), "Inst "); ok {
			if fields := strings.Fields(name); len(fields) > 0 {
				pending = append(pending, fields[0])
			}
		}
	}
	slices.Sort(pending)
	return pending
}
