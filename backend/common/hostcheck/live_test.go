package hostcheck

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	monitoringapi "github.com/mordilloSan/LinuxIO/backend/monitoring/api"
)

// useLive serves the daemon's own payload type to the checks, through its
// JSON, so a field the daemon renames fails here.
func useLive(t *testing.T, payload *monitoringapi.Live) {
	t.Helper()
	old := fetchLive
	t.Cleanup(func() { fetchLive = old })
	fetchLive = func(context.Context) (live, error) {
		data, err := json.Marshal(payload)
		if err != nil {
			return live{}, err
		}
		var decoded live
		return decoded, json.Unmarshal(data, &decoded)
	}
}

func ataDisk(serial, status string, attributes ...*monitoringapi.SmartAttribute) monitoringapi.LiveSmart {
	return monitoringapi.LiveSmart{Data: monitoringapi.SmartData{
		ModelName: "WDC WD40EFRX", SerialNumber: serial, SmartStatus: status, DiskType: "sat", Attributes: attributes,
	}}
}

// smartRecord is a SMART record read into the daemon's own type from the
// JSON it serves, for the parts whose types the daemon keeps to itself.
func smartRecord(t *testing.T, text string) monitoringapi.LiveSmart {
	t.Helper()
	var d monitoringapi.SmartData
	if err := json.Unmarshal([]byte(text), &d); err != nil {
		t.Fatal(err)
	}
	return monitoringapi.LiveSmart{Data: d}
}

func attribute(id uint16, raw uint64) *monitoringapi.SmartAttribute {
	return &monitoringapi.SmartAttribute{ID: id, Name: fmt.Sprintf("attr%d", id), RawValue: raw}
}

func TestSmartFailedHealth(t *testing.T) {
	advance := useTempStores(t)
	payload := &monitoringapi.Live{Smart: map[string]monitoringapi.LiveSmart{
		"sda": ataDisk("WD-1", "FAILED"),
		"sdb": ataDisk("WD-2", "PASSED"),
		"md0": {Data: monitoringapi.SmartData{SmartStatus: "FAILED", DiskType: "mdraid"}},
	}}
	useLive(t, payload)
	root := fixture(t, map[string]string{"sys/block/sda/size": "1\n", "sys/block/sdb/size": "1\n"})
	got := again(t, advance, root, Smart)
	a := got[alertKey(alerts.CheckSmart, "WD-1")]
	if len(got) != 1 || a.Severity != alerts.SeverityError || a.Title != "Disk sda (WDC WD40EFRX) is failing" ||
		a.Link != "/storage?drive=sda" || !strings.HasPrefix(a.Message, "Its overall SMART health check failed.") {
		t.Fatalf("raised: %+v", got)
	}
	payload.Smart["sda"] = ataDisk("WD-1", "PASSED")
	if got := again(t, advance, root, Smart); len(got) != 0 {
		t.Fatalf("after health passed: %+v", got)
	}
}

// A count that grew raises a warning that says from what to what, stays up
// for a day after it last grew, and follows the disk when its name moves.
func TestSmartGrowingSectorCounts(t *testing.T) {
	advance := useTempStores(t)
	payload := &monitoringapi.Live{Smart: map[string]monitoringapi.LiveSmart{"sda": ataDisk("WD-1", "PASSED", attribute(5, 8), attribute(197, 0), attribute(9, 1000))}}
	useLive(t, payload)
	root := fixture(t, map[string]string{"sys/block/sda/size": "1\n", "sys/block/sdb/size": "1\n"})
	if got := again(t, advance, root, Smart); len(got) != 0 {
		t.Fatalf("a first reading with sectors already reallocated raised: %+v", got)
	}
	// Power-on hours grow; that is no failing count.
	payload.Smart["sda"] = ataDisk("WD-1", "PASSED", attribute(5, 8), attribute(197, 0), attribute(9, 1001))
	if got := again(t, advance, root, Smart); len(got) != 0 {
		t.Fatalf("an attribute that is no sector count raised: %+v", got)
	}
	delete(payload.Smart, "sda")
	payload.Smart["sdb"] = ataDisk("WD-1", "PASSED", attribute(5, 12), attribute(197, 3))
	got := again(t, advance, root, Smart)
	a := got[alertKey(alerts.CheckSmart, "WD-1")]
	if a.Severity != alerts.SeverityWarning || a.Title != "Disk sdb (WDC WD40EFRX) reports problems" ||
		!strings.HasPrefix(a.Message, "Pending sectors grew from 0 to 3. Reallocated sectors grew from 8 to 12.") {
		t.Fatalf("after two counts grew: %+v", got)
	}
	// It grows on: the same occurrence, so a disk that loses a sector every
	// half hour is not delivered every half hour.
	payload.Smart["sdb"] = ataDisk("WD-1", "PASSED", attribute(5, 20), attribute(197, 3))
	got = again(t, advance, root, Smart)
	if a := got[alertKey(alerts.CheckSmart, "WD-1")]; a.OccurrenceCount != 1 {
		t.Fatalf("after it grew again: %+v", got)
	}
	advance(23 * time.Hour)
	if got := again(t, advance, root, Smart); len(got) != 1 || got[alertKey(alerts.CheckSmart, "WD-1")].OccurrenceCount != 1 {
		t.Fatalf("within a day of the last growth: %+v", got)
	}
	advance(time.Hour)
	if got := again(t, advance, root, Smart); len(got) != 0 {
		t.Fatalf("a day after the last growth: %+v", got)
	}
}

func TestSmartSelfTestAndNVMeWarning(t *testing.T) {
	advance := useTempStores(t)
	// The newest self-test comes first; 0x70 is a read failure, 0 passed.
	sata := func(status int) monitoringapi.LiveSmart {
		return smartRecord(t, fmt.Sprintf(`{"serial_number":"WD-1","smart_status":"PASSED","disk_type":"sat",
			"ata_smart_self_test_log":{"standard":{"table":[{"status":{"value":%d}},{"status":{"value":112}}]}}}`, status))
	}
	nvme := func(warning int) monitoringapi.LiveSmart {
		return smartRecord(t, fmt.Sprintf(`{"serial_number":"S4EW","smart_status":"PASSED","disk_type":"nvme",
			"nvme_smart_health_information_log":{"critical_warning":%d}}`, warning))
	}
	payload := &monitoringapi.Live{Smart: map[string]monitoringapi.LiveSmart{"sda": sata(0x70), "nvme0n1": nvme(0x04 | nvmeTemperatureWarning)}}
	useLive(t, payload)
	got := again(t, advance, "/", Smart)
	if a := got[alertKey(alerts.CheckSmart, "WD-1")]; a.Severity != alerts.SeverityWarning || !strings.HasPrefix(a.Message, "Its last self-test failed.") {
		t.Fatalf("failed self-test: %+v", got)
	}
	if a := got[alertKey(alerts.CheckSmart, "S4EW")]; a.Severity != alerts.SeverityError || !strings.HasPrefix(a.Message, "It reports an NVMe critical warning: its reliability is degraded.") {
		t.Fatalf("NVMe critical warning: %+v", got)
	}
	// A newer test that passed, and a warning that is only the temperature.
	payload.Smart["sda"], payload.Smart["nvme0n1"] = sata(0), nvme(nvmeTemperatureWarning)
	if got := again(t, advance, "/", Smart); len(got) != 0 {
		t.Fatalf("after both cleared: %+v", got)
	}
}

// A disk the daemon leaves out keeps its alert while it is in the machine,
// and loses it when it is gone; a daemon that is down changes nothing.
func TestSmartDiskNotReported(t *testing.T) {
	advance := useTempStores(t)
	payload := &monitoringapi.Live{Smart: map[string]monitoringapi.LiveSmart{"sda": ataDisk("WD-1", "FAILED")}}
	useLive(t, payload)
	root := fixture(t, map[string]string{"sys/block/sda/size": "1\n"})
	again(t, advance, root, Smart)
	delete(payload.Smart, "sda")
	if got := again(t, advance, root, Smart); len(got) != 1 || got[alertKey(alerts.CheckSmart, "WD-1")].OccurrenceCount != 1 {
		t.Fatalf("a disk left out of the payload: %+v", got)
	}
	fetchLive = func(context.Context) (live, error) { return live{}, fmt.Errorf("%w: no socket", ErrUnavailable) }
	if got := again(t, advance, root, Smart); len(got) != 1 {
		t.Fatalf("with the daemon down: %+v", got)
	}
	useLive(t, payload)
	if got := again(t, advance, fixture(t, nil), Smart); len(got) != 0 {
		t.Fatalf("after the disk was taken out: %+v", got)
	}
}

// The title names the device, so the name a reboot gives the disk is said
// again; and a new disk under the old one's name ends the old one's alert.
func TestSmartDiskRenamedAndReplaced(t *testing.T) {
	advance := useTempStores(t)
	payload := &monitoringapi.Live{Smart: map[string]monitoringapi.LiveSmart{"sdb": ataDisk("WD-1", "FAILED")}}
	useLive(t, payload)
	root := fixture(t, map[string]string{"sys/block/sdb/size": "1\n", "sys/block/sdd/size": "1\n"})
	again(t, advance, root, Smart)
	payload.Smart = map[string]monitoringapi.LiveSmart{"sdd": ataDisk("WD-1", "FAILED"), "sdb": ataDisk("WD-2", "PASSED")}
	got := again(t, advance, root, Smart)
	if a := got[alertKey(alerts.CheckSmart, "WD-1")]; len(got) != 1 || a.Title != "Disk sdd (WDC WD40EFRX) is failing" || a.OccurrenceCount != 2 {
		t.Fatalf("after the disk was renamed: %+v", got)
	}
	// Swapped for a new disk that takes its name, while /sys/block/sdd stays.
	payload.Smart = map[string]monitoringapi.LiveSmart{"sdd": ataDisk("WD-3", "PASSED"), "sdb": ataDisk("WD-2", "PASSED")}
	if got := again(t, advance, root, Smart); len(got) != 0 {
		t.Fatalf("after the disk was replaced: %+v", got)
	}
}

func TestTemperatureSensors(t *testing.T) {
	advance := useTempStores(t)
	reading := func(label, field string, value float64) monitoringapi.SensorReading {
		return monitoringapi.SensorReading{Label: label, Field: field, Kind: monitoringapi.SensorReadingKindNumber, Unit: "°C", Value: value}
	}
	group := func(core0 float64) []monitoringapi.SensorGroup {
		return []monitoringapi.SensorGroup{{Adapter: "coretemp-isa-0000", Readings: []monitoringapi.SensorReading{
			reading("Core 0 (input)", "temp2_input", core0), reading("Core 0 (crit)", "temp2_crit", 100),
			reading("Package id 0 (input)", "temp1_input", 60), reading("Package id 0 (crit)", "temp1_crit", 100),
			reading("No limit (input)", "temp3_input", 150),
			{Label: "fan1 (input)", Field: "fan1_input", Unit: "RPM", Value: 5000},
		}}}
	}
	payload := &monitoringapi.Live{Sensors: group(99)}
	useLive(t, payload)
	if got := again(t, advance, "/", Temperature); len(got) != 0 {
		t.Fatalf("under the limit: %+v", got)
	}
	payload.Sensors = group(100)
	got := again(t, advance, "/", Temperature)
	a := got["temperature.coretemp-isa-0000.temp2"]
	if len(got) != 1 || a.Severity != alerts.SeverityError || a.Title != "Core 0 is at its critical temperature" || a.Link != "/hardware" {
		t.Fatalf("at the limit: %+v", got)
	}
	payload.Sensors = group(97.5)
	if got := again(t, advance, "/", Temperature); len(got) != 1 {
		t.Fatalf("less than 3 °C under the limit: %+v", got)
	}
	payload.Sensors = group(96.9)
	if got := again(t, advance, "/", Temperature); len(got) != 0 {
		t.Fatalf("3 °C under the limit: %+v", got)
	}
}

func TestTemperatureDisks(t *testing.T) {
	advance := useTempStores(t)
	sata := func(celsius uint8) monitoringapi.LiveSmart {
		d := ataDisk("WD-1", "PASSED", &monitoringapi.SmartAttribute{ID: 190, Name: "Airflow_Temperature_Cel", Value: uint16(100 - int(celsius)), Threshold: 45})
		d.Data.Temperature = celsius
		return d
	}
	noLimit := ataDisk("WD-2", "PASSED", &monitoringapi.SmartAttribute{ID: 194, Name: "Temperature_Celsius"})
	noLimit.Data.Temperature = 70
	nvme := func(warning int) monitoringapi.LiveSmart {
		return smartRecord(t, fmt.Sprintf(`{"disk_type":"nvme","temperature_celsius":80,"nvme_smart_health_information_log":{"critical_warning":%d}}`, warning))
	}
	payload := &monitoringapi.Live{Smart: map[string]monitoringapi.LiveSmart{"sda": sata(54), "sdb": noLimit, "nvme0n1": nvme(nvmeTemperatureWarning)}}
	useLive(t, payload)
	got := again(t, advance, "/", Temperature)
	if a := got["temperature.disk.nvme0n1"]; len(got) != 1 || a.Severity != alerts.SeverityWarning || a.Title != "Disk nvme0n1 is too hot" {
		t.Fatalf("an NVMe temperature warning: %+v", got)
	}
	payload.Smart["nvme0n1"], payload.Smart["sda"] = nvme(0), sata(55)
	got = again(t, advance, "/", Temperature)
	if a := got["temperature.disk.sda"]; len(got) != 1 || !strings.Contains(a.Message, "limit of 55 °C") || a.Link != "/storage?drive=sda" {
		t.Fatalf("a SATA disk at its limit: %+v", got)
	}
	payload.Smart["sda"] = sata(53)
	if got := again(t, advance, "/", Temperature); len(got) != 1 {
		t.Fatalf("2 °C under the limit: %+v", got)
	}
	payload.Smart["sda"] = sata(51)
	if got := again(t, advance, "/", Temperature); len(got) != 0 {
		t.Fatalf("4 °C under the limit: %+v", got)
	}
}
