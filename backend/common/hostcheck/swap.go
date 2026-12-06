package hostcheck

import (
	"context"
	"path/filepath"
	"strconv"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/swapinfo"
)

// swapLevels: nearly full at 80%, and not cleared until below 70%.
var swapLevels = []level{{raise: 80, clear: 70}}

// Swap raises "Overflow nearly full" when all swap together is 80% used, and
// for a zram device that is 80% used while other swap stands behind it: the
// compressed memory is then full and the slower device takes over. A zram
// device that is the only swap is the first case. A host with no swap raises
// nothing.
var Swap = Check{ID: alerts.CheckSwap, Interval: 5 * time.Minute, Run: runSwap}

func runSwap(_ context.Context, env *Env) ([]alerts.Observation, error) {
	devices, err := swapinfo.Read(env.Root)
	if err != nil {
		return nil, err
	}
	var out []alerts.Observation
	var size, used uint64
	for _, d := range devices {
		size, used = size+d.Size, used+d.Used
		name := filepath.Base(d.Path)
		if d.Kind != swapinfo.KindZram || len(devices) == 1 {
			continue
		}
		if l := env.level(name, percent(d.Used, d.Size), swapLevels); l > 0 {
			out = append(out, alerts.Observation{
				Key: name, Severity: alerts.SeverityWarning,
				Title:   "Overflow nearly full: " + name,
				Message: "The compressed memory device " + name + " is 80% used or more. What no longer fits goes to the slower swap behind it.",
				Link:    "/", OccurrenceID: strconv.Itoa(l),
			})
		}
	}
	if l := env.level("", percent(used, size), swapLevels); l > 0 {
		out = append(out, alerts.Observation{
			Severity: alerts.SeverityWarning,
			Title:    "Overflow nearly full",
			Message:  "Swap is 80% used or more. When it is full, the kernel stops programs to free memory.",
			Link:     "/", OccurrenceID: strconv.Itoa(l),
		})
	}
	return out, nil
}
