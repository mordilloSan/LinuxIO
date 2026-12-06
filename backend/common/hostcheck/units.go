package hostcheck

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/scheduledrun"
	"github.com/mordilloSan/LinuxIO/backend/common/systemd"
)

// listUnits is swapped by tests.
var listUnits = systemd.ListUnitsWithPrefix

// Units raises a warning for a system unit in the failed state, and an alert
// when the unit is one of LinuxIO's own. It skips the units the settings
// name, and those whose failed run LinuxIO already reports: the scheduled
// scripts and the units of the run-record hook (docs/watched-conditions.md).
//
// The failed instances of one template (sshd@, LinuxIO's own sign-in) are one
// alert: a socket that starts a unit per connection would otherwise let
// whoever connects, with no sudo, raise an alert and an email each time.
var Units = Check{ID: alerts.CheckUnits, Interval: 5 * time.Minute, Run: runUnits}

// templateOf is the template of an instance unit, "sshd@.service" for
// "sshd@4-10.0.0.2.service", and "" for any other unit.
func templateOf(unit string) string {
	at, dot := strings.Index(unit, "@"), strings.LastIndex(unit, ".")
	if at <= 0 || dot <= at+1 {
		return ""
	}
	return unit[:at+1] + unit[dot:]
}

// unitsState is what the check keeps between runs: the units that were
// failed at the last run, or starting again after that.
type unitsState struct {
	Failed []string `json:"failed,omitempty"`
}

// ownSession reports whether unit belongs to one user's own session, whose
// user can fail and start it at will: an alert for it would be that user's
// to raise as often as they like.
func ownSession(unit string) bool {
	return strings.HasPrefix(unit, "user@") || strings.HasPrefix(unit, "user-runtime-dir@")
}

func runUnits(ctx context.Context, env *Env) ([]alerts.Observation, error) {
	units, err := listUnits(ctx, "")
	if err != nil {
		return nil, err
	}
	var prev unitsState
	if len(env.State) > 0 {
		_ = json.Unmarshal(env.State, &prev) // one that does not parse: no unit is starting again
	}
	// By what the alert is about: the unit, or the template of an instance.
	failed := map[string][]systemd.UnitStatus{}
	var next unitsState
	for _, unit := range units {
		// Started again after it failed counts as failed until that start
		// ends, so a unit that fails at every start keeps its one alert.
		if unit.ActiveState != "failed" && (unit.ActiveState != "activating" || !slices.Contains(prev.Failed, unit.Name)) {
			continue
		}
		thing := unit.Name
		if template := templateOf(unit.Name); template != "" {
			thing = template
		}
		if ownSession(unit.Name) || slices.Contains(env.Setting.Ignore, unit.Name) || slices.Contains(env.Setting.Ignore, thing) {
			continue
		}
		if _, reported := scheduledrun.KindOf(unit.Name, ""); reported {
			continue
		}
		failed[thing] = append(failed[thing], unit)
		next.Failed = append(next.Failed, unit.Name)
	}
	if env.State, err = json.Marshal(next, json.Deterministic(true)); err != nil {
		return nil, fmt.Errorf("marshal the failed units: %w", err)
	}
	var out []alerts.Observation
	for _, thing := range slices.Sorted(maps.Keys(failed)) {
		out = append(out, unitObservation(thing, failed[thing]))
	}
	return out, nil
}

// unitObservation is the alert of a failed unit, or of the failed instances
// of one template: named when it is one, and counted as "several" when more,
// so that a tenth instance is not a tenth delivery.
func unitObservation(thing string, failed []systemd.UnitStatus) alerts.Observation {
	obs := alerts.Observation{Key: thing, Severity: alerts.SeverityWarning, Link: "/services"}
	if strings.HasPrefix(thing, "linuxio") {
		obs.Severity = alerts.SeverityError
	}
	if len(failed) > 1 {
		obs.Title = "Several " + thing + " units failed"
		obs.Message = "More than one unit of this template is in the failed state. The Services page lists them and their logs say why; systemctl reset-failed clears the ones that were looked at."
		obs.OccurrenceID = "several"
		return obs
	}
	unit := failed[0]
	obs.Title = unit.Name + " failed"
	obs.Message = "The unit is in the failed state. Its log says why."
	if unit.Description != "" && unit.Description != unit.Name {
		obs.Message = unit.Description + ". " + obs.Message
	}
	if link := "/services?service=" + url.QueryEscape(unit.Name); strings.HasSuffix(unit.Name, ".service") && len(link) <= alerts.MaxLinkLen {
		obs.Link = link
	}
	if unit.Name != thing {
		obs.OccurrenceID = digest(unit.Name) // another instance is another failure
	}
	return obs
}
