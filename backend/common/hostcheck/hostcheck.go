// Package hostcheck is the watched conditions of the host: small checks, each
// on its own interval, that linuxio-worker check runs from one timer. A check
// says what holds now; the runner raises that through the alert store and
// resolves what the check no longer reports. See docs/watched-conditions.md.
package hostcheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/atomicfile"
	"github.com/mordilloSan/LinuxIO/backend/common/filelock"
	"github.com/mordilloSan/LinuxIO/backend/common/version"
)

const (
	// Source is the source of every alert a check raises.
	Source = "host"

	stateVersion = 1
	// dueSlack is how much sooner than its interval a check runs again: the
	// timer fires every five minutes give or take systemd's accuracy, and a
	// five-minute check must not skip every other run for a few seconds.
	dueSlack = 150 * time.Second
	lockWait = 30 * time.Second
	// keyHashAt is where a key that had to change gets a hash of the name
	// it was made from, so two names never share one alert.
	keyHashAt = 55
)

// ErrUnavailable is returned by a check whose data source is not there (a
// daemon that is not running, a service the host does not have). The run
// changes nothing for it, like any failed check, and does not fail for it.
var ErrUnavailable = errors.New("not available")

// StatePath holds when each check last ran and what a check remembers
// between runs. Tests override it.
var StatePath = filepath.Join(version.DataDir, "checks.json")

var now = time.Now

// Check is one watched condition.
type Check struct {
	ID       string
	Interval time.Duration
	// Run reports everything that holds now, one observation per thing
	// watched: Key names the thing ("" when the check has one alert), and
	// Source is filled in by the runner. An alert of the check that Run no
	// longer reports is resolved. An error changes nothing.
	Run func(ctx context.Context, env *Env) ([]alerts.Observation, error)
}

// Env is what a check runs with.
type Env struct {
	// Root is where /proc, /sys and /etc are found: "/" on the host, a
	// fixture tree in tests.
	Root string
	// Setting is what the administrator set for this check.
	Setting alerts.CheckSetting
	// State is what the check kept at its last run, and what it sets is kept
	// for its next.
	State jsontext.Value
	Now   time.Time

	id     string
	raised map[string]alerts.Alert
}

// level is one limit of a value: raised at raise, and cleared only below
// clear, so a value at the line does not flip.
type level struct{ raise, clear float64 }

// levelOf returns the level value is at among levels, counted from 1, or 0
// for none: the highest it reaches, or that it has not fallen out of, given
// the level was it was at before.
func levelOf(value float64, was int, levels []level) int {
	for i := len(levels); i > 0; i-- {
		if l := levels[i-1]; value >= l.raise || (i <= was && value >= l.clear) {
			return i
		}
	}
	return 0
}

// level is levelOf for the thing's alert as the store has it: a check keeps
// the level in the occurrence, so none of its own state is needed.
func (e *Env) level(thing string, value float64, levels []level) int {
	a, raised := e.raised[alertKey(e.id, thing)]
	was, err := strconv.Atoi(a.OccurrenceID)
	if raised && err != nil {
		was = 1 // an alert with one level names none
	}
	return levelOf(value, was, levels)
}

// unchanged is the thing's alert as it is in the store, for a thing a check
// could not read: reporting it again neither raises nor resolves it.
func (e *Env) unchanged(thing string) []alerts.Observation {
	a, ok := e.raised[alertKey(e.id, thing)]
	if !ok {
		return nil
	}
	return []alerts.Observation{{Key: thing, Severity: a.Severity, Title: a.Title, Message: a.Message, Link: a.Link, OccurrenceID: a.OccurrenceID}}
}

// alertKey is the key of the check's alert for thing: the check's ID, then
// the thing. A name the store's alphabet or length would change gets a hash
// of the whole name, so two things never share an alert.
func alertKey(id, thing string) string {
	if thing == "" {
		return id
	}
	raw := id + "." + thing
	key := alerts.NormalizeKey(raw)
	if key == raw {
		return key
	}
	sum := sha256.Sum256([]byte(raw))
	return key[:min(len(key), keyHashAt)] + "-" + hex.EncodeToString(sum[:4])
}

// ownedBy reports whether key is an alert of the check id.
func ownedBy(id, key string) bool {
	return key == id || strings.HasPrefix(key, id+".")
}

type state struct {
	Version int `json:"version"`
	// Build is the LinuxIO version that wrote the file. Another one runs
	// every check at once: an upgrade is what ends the alert of a release
	// that can be installed, and a new build may judge a condition anew.
	Build  string                `json:"build,omitzero"`
	Checks map[string]checkState `json:"checks"`
}

type checkState struct {
	LastRun time.Time      `json:"last_run"`
	Data    jsontext.Value `json:"data,omitzero"`
}

// loadState reads the state file. One that is missing or does not parse is
// an empty state: every check is then due, which is what a first run does.
func loadState() state {
	st := state{Version: stateVersion, Checks: map[string]checkState{}}
	data, err := os.ReadFile(StatePath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("check state unreadable, every check is due", "path", StatePath, "error", err)
		}
		return st
	}
	var read state
	if err := json.Unmarshal(data, &read); err != nil || read.Version != stateVersion || read.Checks == nil {
		slog.Warn("check state does not parse, every check is due", "path", StatePath, "error", err)
		return st
	}
	return read
}

func saveState(st state) error {
	data, err := json.Marshal(st, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("marshal check state: %w", err)
	}
	if err := atomicfile.Write(StatePath, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", StatePath, err)
	}
	return nil
}

// due reports whether a check that last ran at last runs now. A last run in
// the future, as after the clock was set back, is due.
func due(last, at time.Time, interval time.Duration) bool {
	return last.IsZero() || last.After(at) || at.Sub(last) >= interval-dueSlack
}

// Run runs the checks that are due, under the state file's lock so two runs
// never overlap. A check switched off is not run and its alerts are
// resolved. A check that fails changes nothing, is run again next time and
// fails the run, unless what it reads is not there (ErrUnavailable).
func Run(ctx context.Context, root string, checks []Check) error {
	return filelock.RunExclusive(ctx, StatePath+".lock", func() error {
		return run(ctx, root, checks)
	}, filelock.WithTimeout(lockWait))
}

func run(ctx context.Context, root string, checks []Check) error {
	settings := alerts.NotificationsOrDefaults()
	doc, err := alerts.Load()
	if err != nil {
		return err
	}
	st := loadState()
	if st.Build != version.Version {
		for id, kept := range st.Checks {
			kept.LastRun = time.Time{}
			st.Checks[id] = kept
		}
		st.Build = version.Version
	}
	at := now()
	var failed []error
	for _, check := range checks {
		if ctx.Err() != nil {
			failed = append(failed, ctx.Err())
			break
		}
		raised := map[string]alerts.Alert{}
		for _, a := range doc.Alerts {
			if a.Source == Source && ownedBy(check.ID, a.Key) {
				raised[a.Key] = a
			}
		}
		setting := settings.Checks[check.ID]
		if setting.Off {
			failed = append(failed, resolveAll(ctx, raised, nil)...)
			delete(st.Checks, check.ID)
			continue
		}
		kept := st.Checks[check.ID]
		if !due(kept.LastRun, at, check.Interval) {
			continue
		}
		env := &Env{Root: root, Setting: setting, State: kept.Data, Now: at, id: check.ID, raised: raised}
		ran, errs := apply(ctx, check, env)
		failed = append(failed, errs...)
		if ran {
			st.Checks[check.ID] = checkState{LastRun: at, Data: env.State}
		}
	}
	if err := saveState(st); err != nil {
		failed = append(failed, err)
	}
	return errors.Join(failed...)
}

// apply runs one check, raises what it reports and resolves what it no longer
// does. It reports whether the check ran: one that failed, or whose data is
// not there, has changed nothing and is due again at the next run, and so is
// one whose alert could not be stored.
func apply(ctx context.Context, check Check, env *Env) (bool, []error) {
	observations, err := check.Run(ctx, env)
	if errors.Is(err, ErrUnavailable) {
		slog.Debug("check skipped, its data is not available", "check", check.ID, "error", err)
		return false, nil
	}
	if err != nil {
		return false, []error{fmt.Errorf("check %s: %w", check.ID, err)}
	}
	var failed []error
	holds := map[string]bool{}
	for _, obs := range observations {
		obs.Source, obs.Key = Source, alertKey(check.ID, obs.Key)
		if obs.OccurrenceID == "" {
			// One occurrence while it lasts: every run sees it again.
			obs.OccurrenceID = obs.Severity
		}
		holds[obs.Key] = true
		if err := alerts.Raise(ctx, obs); err != nil {
			failed = append(failed, fmt.Errorf("raise %s: %w", obs.Key, err))
		}
	}
	failed = append(failed, resolveAll(ctx, env.raised, holds)...)
	return len(failed) == 0, failed
}

// digest is a short name for s in an occurrence: text that changes is a new
// occurrence, whatever its length.
func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}

// resolveAll resolves the raised alerts that are not in holds.
func resolveAll(ctx context.Context, raised map[string]alerts.Alert, holds map[string]bool) []error {
	var failed []error
	for key := range raised {
		if holds[key] {
			continue
		}
		if err := alerts.Resolve(ctx, Source, key); err != nil {
			failed = append(failed, fmt.Errorf("resolve %s: %w", key, err))
		}
	}
	return failed
}

// percent is part of whole in percent, 0 for an empty whole.
func percent(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}
