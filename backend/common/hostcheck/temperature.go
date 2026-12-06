package hostcheck

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
)

const (
	// coolBy is how far under its limit a temperature falls before its alert
	// clears.
	coolBy = 3
	// airflowTemperature is the ATA attribute whose normalised value is 100
	// minus the temperature, so that its threshold is the highest
	// temperature the drive accepts.
	airflowTemperature = 190
)

// Temperature raises an alert for a sensor at its own critical limit, and a
// warning for a disk at the limit its drive reports: for ATA the threshold
// of the airflow temperature attribute, where the drive sets one, and for
// NVMe the drive's own temperature warning. It clears 3 °C under the limit,
// or when an NVMe drive withdraws its warning. The data is what
// linuxio-monitoring collected.
var Temperature = Check{ID: alerts.CheckTemperature, Interval: 5 * time.Minute, Run: runTemperature}

func runTemperature(ctx context.Context, env *Env) ([]alerts.Observation, error) {
	payload, err := fetchLive(ctx)
	if err != nil {
		return nil, err
	}
	var out []alerts.Observation
	for _, group := range payload.Sensors {
		out = append(out, sensorObservations(env, group)...)
	}
	for _, name := range slices.Sorted(maps.Keys(payload.Smart)) {
		d := payload.Smart[name].Data
		thing := "disk." + name
		obs := alerts.Observation{
			Key: thing, Severity: alerts.SeverityWarning,
			Title: "Disk " + name + " is too hot",
			Link:  "/storage?drive=" + url.QueryEscape(name),
		}
		switch limit := diskTemperatureLimit(d); {
		case d.NVMeHealth != nil && d.NVMeHealth.CriticalWarning&nvmeTemperatureWarning != 0:
			obs.Message = "The drive reports its temperature outside its limits. Check the fans and the airflow."
		case limit > 0 && env.level(thing, float64(d.Temperature), []level{{raise: limit, clear: limit - coolBy}}) > 0:
			obs.Message = fmt.Sprintf("It is at the limit of %.0f °C that the drive reports. Check the fans and the airflow.", limit)
		default:
			continue
		}
		out = append(out, obs)
	}
	return out, nil
}

// diskTemperatureLimit is the highest temperature an ATA drive says it
// accepts, or 0 for a drive that names none.
func diskTemperatureLimit(d smartData) float64 {
	for _, a := range d.Attributes {
		if a.ID == airflowTemperature && a.Threshold > 0 && a.Threshold < 100 {
			return float64(100 - a.Threshold)
		}
	}
	return 0
}

// sensorObservations pairs each temperature input of a sensor chip with its
// critical limit, which lm-sensors reports as temp<N>_input and temp<N>_crit.
func sensorObservations(env *Env, group sensorGroup) []alerts.Observation {
	inputs, limits, labels := map[string]float64{}, map[string]float64{}, map[string]string{}
	for _, r := range group.Readings {
		sensor, kind, ok := strings.Cut(r.Field, "_")
		if !ok || !strings.HasPrefix(sensor, "temp") || r.Unit != "°C" {
			continue
		}
		switch kind {
		case "input":
			inputs[sensor], labels[sensor] = r.Value, strings.TrimSuffix(r.Label, " (input)")
		case "crit":
			limits[sensor] = r.Value
		}
	}
	var out []alerts.Observation
	for _, sensor := range slices.Sorted(maps.Keys(inputs)) {
		limit := limits[sensor]
		thing := group.Adapter + "." + sensor
		if limit <= 0 || env.level(thing, inputs[sensor], []level{{raise: limit, clear: limit - coolBy}}) == 0 {
			continue
		}
		out = append(out, alerts.Observation{
			Key: thing, Severity: alerts.SeverityError,
			Title:   labels[sensor] + " is at its critical temperature",
			Message: fmt.Sprintf("The sensor %s of %s reads its critical limit of %.0f °C or more. Check the fans and the airflow.", labels[sensor], group.Adapter, limit),
			Link:    "/hardware",
		})
	}
	return out
}
