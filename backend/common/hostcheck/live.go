package hostcheck

import (
	"context"
	"errors"
	"fmt"

	"github.com/mordilloSan/LinuxIO/backend/common/monitoringclient"
)

const maxLiveBytes = 4 << 20

// live is what the checks read of linuxio-monitoring's live payload
// (backend/monitoring/api, Live): the sensors and the SMART record of each
// disk. The daemon polls the disks with smartctl and leaves a sleeping one
// asleep, so the checks read it instead of polling a second time.
type live struct {
	Sensors []sensorGroup `json:"sensors"`
	Smart   map[string]struct {
		Data smartData `json:"data"`
	} `json:"smart"`
}

type sensorGroup struct {
	Adapter  string `json:"adapter"`
	Readings []struct {
		Field string  `json:"field"`
		Label string  `json:"label"`
		Unit  string  `json:"unit"`
		Value float64 `json:"value"`
	} `json:"readings"`
}

// smartValue is a smartctl value with its meaning, as a self-test's result.
type smartValue struct {
	Value *int `json:"value"`
}

type smartData struct {
	ModelName    string `json:"model_name"`
	SerialNumber string `json:"serial_number"`
	SmartStatus  string `json:"smart_status"`
	DiskType     string `json:"disk_type"`
	Temperature  uint8  `json:"temperature_celsius"`
	Attributes   []struct {
		ID        uint16 `json:"id"`
		Name      string `json:"name"`
		Threshold uint16 `json:"threshold"`
		RawValue  uint64 `json:"raw_value"`
	} `json:"attributes"`
	ATASelfTests *struct {
		Standard *struct {
			Table []struct {
				Status *smartValue `json:"status"`
			} `json:"table"`
		} `json:"standard"`
	} `json:"ata_smart_self_test_log"`
	NVMeHealth *struct {
		CriticalWarning uint64 `json:"critical_warning"`
	} `json:"nvme_smart_health_information_log"`
	NVMeSelfTests *struct {
		Table []struct {
			Result *smartValue `json:"self_test_result"`
		} `json:"table"`
	} `json:"nvme_self_test_log"`
}

var liveClient = monitoringclient.New(monitoringclient.APISocketPath, monitoringclient.APITimeout)

// fetchLive reads the daemon's live payload; tests swap it. A daemon that
// does not answer is ErrUnavailable: the checks that read it change nothing,
// and the failed-service check reports linuxio-monitoring.service.
var fetchLive = func(ctx context.Context) (live, error) {
	var payload live
	err := monitoringclient.GetAPI(ctx, liveClient, monitoringclient.RouteLive, maxLiveBytes, &payload)
	if errors.Is(err, monitoringclient.ErrUnavailable) {
		return live{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return payload, err
}
