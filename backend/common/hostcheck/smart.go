package hostcheck

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
)

const (
	// growthLasts is how long a count that grew keeps its disk's alert up.
	growthLasts = 24 * time.Hour
	// nvmeTemperatureWarning is the critical-warning bit an NVMe drive sets
	// while its temperature is outside its own limits; the temperature
	// check reports it.
	nvmeTemperatureWarning = 0x02
)

// Smart raises an alert for a disk whose overall SMART health is failed or
// whose NVMe critical warning is set, and a warning for one whose last
// self-test failed or whose count of reallocated, pending or uncorrectable
// sectors (media errors on NVMe, grown defects on SCSI) grew since the last
// check. A count that grew keeps the warning up for a day. The data is what
// linuxio-monitoring collected.
var Smart = Check{ID: alerts.CheckSmart, Interval: 30 * time.Minute, Run: runSmart}

// smartState is what the check keeps between runs: the counts each disk had.
type smartState struct {
	Disks map[string]diskState `json:"disks"`
}

type diskState struct {
	Name   string            `json:"name"`
	Counts map[string]uint64 `json:"counts,omitempty"`
	Grew   map[string]growth `json:"grew,omitempty"`
	GrewAt time.Time         `json:"grew_at,omitzero"`
}

// growth is a count that grew, from what it was before it first did.
type growth struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
}

// sectorCounts are the counts a failing disk grows, by SMART attribute: by
// ID for ATA, and by the name the daemon gives the NVMe and SCSI ones.
func sectorCounts(d smartData) map[string]uint64 {
	counts := map[string]uint64{}
	for _, a := range d.Attributes {
		switch {
		case a.ID == 5:
			counts["Reallocated sectors"] = a.RawValue
		case a.ID == 197:
			counts["Pending sectors"] = a.RawValue
		case a.ID == 198:
			counts["Uncorrectable sectors"] = a.RawValue
		case a.ID == 0 && a.Name == "MediaErrors":
			counts["Media errors"] = a.RawValue
		case a.ID == 0 && a.Name == "GrownDefectList":
			counts["Grown defects"] = a.RawValue
		}
	}
	return counts
}

// lastSelfTestFailed reports whether the newest entry of the disk's
// self-test log ended in a failure: ATA execution status 3 to 8, NVMe result
// 5 to 7. A test that was aborted or is still running is not one.
func lastSelfTestFailed(d smartData) bool {
	if d.ATASelfTests != nil && d.ATASelfTests.Standard != nil && len(d.ATASelfTests.Standard.Table) > 0 {
		if s := d.ATASelfTests.Standard.Table[0].Status; s != nil && s.Value != nil {
			status := *s.Value >> 4
			return status >= 3 && status <= 8
		}
	}
	if d.NVMeSelfTests != nil && len(d.NVMeSelfTests.Table) > 0 {
		if r := d.NVMeSelfTests.Table[0].Result; r != nil && r.Value != nil {
			return *r.Value >= 5 && *r.Value <= 7
		}
	}
	return false
}

func runSmart(ctx context.Context, env *Env) ([]alerts.Observation, error) {
	payload, err := fetchLive(ctx)
	if err != nil {
		return nil, err
	}
	var prev smartState
	if len(env.State) > 0 {
		// A state that does not parse is a first run: no count has grown.
		_ = json.Unmarshal(env.State, &prev)
	}
	next := smartState{Disks: map[string]diskState{}}
	names := map[string]bool{} // the device names read this time
	var out []alerts.Observation
	for _, name := range slices.Sorted(maps.Keys(payload.Smart)) {
		d := payload.Smart[name].Data
		if d.DiskType == "mdraid" {
			continue // an array, which the md check watches
		}
		// By serial number, so a disk keeps its counts when its name moves.
		id := d.SerialNumber
		if id == "" {
			id = name
		}
		st := diskNow(name, d, prev.Disks[id], env.Now)
		next.Disks[id], names[name] = st, true
		if obs, failing := diskObservation(id, name, d, st); failing {
			out = append(out, obs)
		}
	}
	// A disk the daemon left out this time (asleep, not read yet) keeps its
	// record and its alert while it is still in the machine: its name is
	// there, and not as another disk's.
	for id, was := range prev.Disks {
		if _, reported := next.Disks[id]; reported || names[was.Name] {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(env.Root, "sys/block", filepath.Base(was.Name))); statErr != nil {
			continue
		}
		next.Disks[id] = was
		out = append(out, env.unchanged(id)...)
	}
	if env.State, err = json.Marshal(next, json.Deterministic(true)); err != nil {
		return nil, fmt.Errorf("marshal the disk counts: %w", err)
	}
	return out, nil
}

// diskNow is a disk's record after this reading: its counts, and which of
// them grew since the record was (a first reading, with no record, grows
// none). A count that grew stays grown for growthLasts after it last did.
func diskNow(name string, d smartData, was diskState, at time.Time) diskState {
	st := diskState{Name: name, Counts: sectorCounts(d), Grew: maps.Clone(was.Grew), GrewAt: was.GrewAt}
	if at.Sub(st.GrewAt) >= growthLasts {
		st.Grew, st.GrewAt = nil, time.Time{}
	}
	for label, count := range st.Counts {
		before, had := was.Counts[label]
		if !had || count <= before {
			continue
		}
		if st.Grew == nil {
			st.Grew = map[string]growth{}
		}
		g, growing := st.Grew[label]
		if !growing {
			g.From = before
		}
		g.To = count
		st.Grew[label], st.GrewAt = g, at
	}
	return st
}

// diskObservation is the alert of a disk with something wrong, saying all
// that is.
func diskObservation(id, name string, d smartData, st diskState) (alerts.Observation, bool) {
	// kinds is what is wrong without its figures, for the occurrence.
	var reasons, kinds []string
	severity := alerts.SeverityWarning
	if d.SmartStatus == "FAILED" {
		reasons, kinds, severity = append(reasons, "Its overall SMART health check failed."), append(kinds, "health"), alerts.SeverityError
	}
	if d.NVMeHealth != nil {
		if flags := d.NVMeHealth.CriticalWarning &^ nvmeTemperatureWarning; flags != 0 {
			reasons, kinds, severity = append(reasons, "It reports an NVMe critical warning: "+nvmeWarning(flags)+"."), append(kinds, fmt.Sprint("nvme ", flags)), alerts.SeverityError
		}
	}
	if lastSelfTestFailed(d) {
		reasons, kinds = append(reasons, "Its last self-test failed."), append(kinds, "self-test")
	}
	for _, label := range slices.Sorted(maps.Keys(st.Grew)) {
		reasons, kinds = append(reasons, fmt.Sprintf("%s grew from %d to %d.", label, st.Grew[label].From, st.Grew[label].To)), append(kinds, label)
	}
	if len(reasons) == 0 {
		return alerts.Observation{}, false
	}
	disk := "Disk " + name
	if d.ModelName != "" {
		disk += " (" + d.ModelName + ")"
	}
	title := disk + " reports problems"
	if severity == alerts.SeverityError {
		title = disk + " is failing"
	}
	return alerts.Observation{
		Key: id, Severity: severity, Title: title,
		Message: strings.Join(reasons, " ") + " Back up what is on it and plan to replace it.",
		Link:    "/storage?drive=" + url.QueryEscape(name),
		// What is wrong, and on which device name, is the occurrence: another
		// reason is delivered again, and so is the name a reboot gave the
		// disk, which the title says. A count that grows further is not.
		OccurrenceID: severity + "-" + digest(name+"\n"+strings.Join(kinds, "\n")),
	}, true
}

// nvmeWarning names the bits of an NVMe critical warning.
func nvmeWarning(flags uint64) string {
	var parts []string
	for _, bit := range []struct {
		mask uint64
		text string
	}{
		{0x01, "its spare space is below the threshold"},
		{0x04, "its reliability is degraded"},
		{0x08, "it has become read-only"},
		{0x10, "its volatile memory backup failed"},
		{0x20, "its persistent memory region is unreliable"},
	} {
		if flags&bit.mask != 0 {
			parts = append(parts, bit.text)
			flags &^= bit.mask
		}
	}
	if flags != 0 {
		parts = append(parts, fmt.Sprintf("flags 0x%02x", flags))
	}
	return strings.Join(parts, ", ")
}
