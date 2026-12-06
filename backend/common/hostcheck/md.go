package hostcheck

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
)

// MD raises an alert for an md array that runs without one of its disks, as
// the kernel counts them in /sys/block/md*/md/degraded, and a warning while
// the array rebuilds, which is also how mdadm builds a new RAID 5 and changes
// a level. An array that is whole again, gone, or of a level with no
// redundancy to lose clears it; one that is assembled and not running has no
// count, and keeps the alert it had.
var MD = Check{ID: alerts.CheckMD, Interval: 5 * time.Minute, Run: runMD}

func runMD(_ context.Context, env *Env) ([]alerts.Observation, error) {
	dirs, err := filepath.Glob(filepath.Join(env.Root, "sys/block/md*/md"))
	if err != nil {
		return nil, err
	}
	var out []alerts.Observation
	for _, dir := range dirs {
		name := filepath.Base(filepath.Dir(dir))
		data, err := os.ReadFile(filepath.Join(dir, "degraded"))
		if errors.Is(err, fs.ErrNotExist) {
			// No count: RAID 0 and linear have none, and an array that did
			// not start has none either, which is no recovery.
			if state, _ := os.ReadFile(filepath.Join(dir, "array_state")); strings.TrimSpace(string(state)) == "inactive" {
				out = append(out, env.unchanged(name)...)
			}
			continue
		}
		missing, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || parseErr != nil {
			out = append(out, env.unchanged(name)...)
			continue
		}
		if missing == 0 {
			continue
		}
		obs := alerts.Observation{Key: name, Link: "/storage?raid=" + name}
		action, _ := os.ReadFile(filepath.Join(dir, "sync_action"))
		if a := strings.TrimSpace(string(action)); a == "recover" || a == "reshape" {
			obs.Severity, obs.OccurrenceID = alerts.SeverityWarning, "rebuilding"
			obs.Title = "RAID array " + name + " is rebuilding"
			obs.Message = "Until the rebuild ends its data is not protected against the loss of another disk. The Storage page shows how far it is."
		} else {
			disks := "one of its disks"
			if missing > 1 {
				disks = fmt.Sprintf("%d of its disks", missing)
			}
			obs.Severity, obs.OccurrenceID = alerts.SeverityError, strconv.Itoa(missing)
			obs.Title = "RAID array " + name + " is running without " + disks
			obs.Message = "Its data is no longer protected against the loss of another disk. Replace the missing disk and let the array rebuild."
		}
		out = append(out, obs)
	}
	return out, nil
}
