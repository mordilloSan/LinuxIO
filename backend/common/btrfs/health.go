package btrfs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/scheduledrun"
)

// AlertSource is the alerts source of every btrfs health alert.
const AlertSource = "btrfs"

// alertKinds are the per-filesystem alert key prefixes CheckHealth owns.
var alertKinds = []string{"health", "scrub", "space", "offline", "resync", "resynced", "bound", "spare", "rebuild", "rebuilt"}

func poolName(label, uuid string) string {
	if label != "" {
		return label
	}
	return uuid
}

func raise(ctx context.Context, obs alerts.Observation) {
	obs.Source = AlertSource
	if err := alerts.Raise(ctx, obs); err != nil {
		slog.Warn("failed to raise btrfs alert", "key", obs.Key, "error", err)
	}
}

func resolve(ctx context.Context, key string) {
	if err := alerts.Resolve(ctx, AlertSource, key); err != nil {
		slog.Warn("failed to resolve btrfs alert", "key", key, "error", err)
	}
}

// resolveRunAlert resolves the run alert key of a pool's resync or rebuild
// unit, which the scheduled run hooks raise under their own source.
func resolveRunAlert(ctx context.Context, key string) {
	if err := alerts.Resolve(ctx, scheduledrun.AlertSource, key); err != nil {
		slog.Warn("failed to resolve pool run alert", "key", key, "error", err)
	}
}

// RaiseAlerts raises or resolves the device, scrub and space alerts of a
// mounted filesystem and clears its offline alert. Unknown health neither
// raises nor resolves, so a failed read does not flap an alert.
func RaiseAlerts(ctx context.Context, fs BtrfsFilesystem) {
	name := poolName(fs.Label, fs.UUID)
	link := "/storage?pool=" + fs.UUID
	if fs.HealthKnown {
		if occurrence := errorOccurrence(fs); occurrence == "" {
			resolve(ctx, "health-"+fs.UUID)
		} else {
			raise(ctx, healthObservation(fs, name, occurrence))
		}
	}
	switch {
	case fs.Scrub.Status == "none" || fs.Scrub.Status == "running":
	case fs.Scrub.UncorrectableErrors > 0:
		occurrence := strconv.FormatUint(fs.Scrub.UncorrectableErrors, 10)
		if fs.Scrub.FinishedAt != nil {
			occurrence += "@" + strconv.FormatInt(fs.Scrub.FinishedAt.Unix(), 10)
		}
		raise(ctx, alerts.Observation{
			Key: "scrub-" + fs.UUID, Severity: alerts.SeverityError,
			Title:   fmt.Sprintf("Scrub of %s found %d uncorrectable errors", name, fs.Scrub.UncorrectableErrors),
			Message: "Some data could not be repaired from another copy. Check the disks and restore the affected files from a backup or snapshot.",
			Link:    link, OccurrenceID: occurrence,
		})
	default:
		resolve(ctx, "scrub-"+fs.UUID)
	}
	if fs.LowMetadataSpace {
		raise(ctx, alerts.Observation{
			Key: "space-" + fs.UUID, Severity: alerts.SeverityWarning,
			Title:   name + " is nearly out of metadata space",
			Message: "Metadata is over 90% full and less than 1 GiB is unallocated, so writes will start failing. Reclaim space from the pool's page, which repacks nearly empty data areas.",
			// One occurrence while it lasts: every health check sees it again.
			Link: link, OccurrenceID: "low",
		})
	} else {
		resolve(ctx, "space-"+fs.UUID)
	}
	raiseSpareAlert(ctx, fs)
	resolve(ctx, "offline-"+fs.UUID)
}

// rebuildFailed reports whether fs's automatic rebuild failed, after which
// LinuxIO does not rebuild onto that disk again by itself.
func rebuildFailed(fs BtrfsFilesystem) bool {
	return fs.Rebuild != nil && fs.Rebuild.State == RebuildFailed
}

// healthObservation describes device errors, or a pool running without
// some of its disks.
func healthObservation(fs BtrfsFilesystem, name, occurrence string) alerts.Observation {
	obs := alerts.Observation{
		Key: "health-" + fs.UUID, Severity: alerts.SeverityError,
		Title:   "Btrfs filesystem " + name + " needs attention",
		Message: "Device errors were reported: " + occurrence,
		Link:    "/storage?pool=" + fs.UUID, OccurrenceID: occurrence,
	}
	missing := 0
	returned := false
	var dropped []string
	for _, d := range fs.Devices {
		switch {
		case d.DroppedOut:
			missing++
			dropped = append(dropped, d.Path)
		case d.Missing:
			missing++
			returned = returned || d.Path != ""
		}
	}
	if missing > 0 {
		obs.Title = fmt.Sprintf("Pool %s is running without %d of %d disks", name, missing, len(fs.Devices))
		switch {
		case rebuildFailed(fs):
			// LinuxIO no longer rebuilds onto that disk by itself, and the
			// pool may be read-only, which the rebuild's alert then says.
			obs.Message = fmt.Sprintf("Its data is available from the other disks, but with less redundancy. The automatic rebuild of device %d failed, and LinuxIO does not rebuild onto that disk again by itself: see the rebuild's alert, and replace the device from the pool details.", fs.Rebuild.DeviceID)
		case len(dropped) > 0 && fs.AutoRebuild:
			obs.Message = strings.Join(dropped, ", ") + " dropped out while the pool was mounted. Its data is available from the other disks, but with less redundancy. Reconnect the disk: once two health checks in a row have seen it back, LinuxIO erases it and rebuilds the pool onto it, then resyncs the pool. Or replace the disk from the pool details."
		case len(dropped) > 0:
			// The kernel keeps the dropped disk's block device until the pool
			// is unmounted, whether the disk is back or not (markDroppedOut).
			obs.Message = strings.Join(dropped, ", ") + " dropped out while the pool was mounted. Its data is available from the other disks, but with less redundancy, and the pool takes the disk back only when it is mounted again: reconnect it, then unmount the pool and mount it again from the Disks page (Storage → Advanced), or reboot; LinuxIO then resyncs the pool. Or replace the disk from the pool details."
		case returned && fs.AutoRebuild:
			obs.Message = "A missing disk is connected again, but it gets no writes until the pool is mounted again. Once two health checks in a row have seen it back, LinuxIO erases it and rebuilds the pool onto it, then resyncs the pool."
		case returned:
			obs.Message = "A missing disk is connected again, but it gets no writes until the pool is mounted again. Reboot, and LinuxIO resyncs the pool."
		case fs.AutoRebuild:
			obs.Message = "Its data is available, but with less redundancy until every disk is back. Reconnect the missing disk, and LinuxIO rebuilds the pool onto it; or replace it from the pool details."
		default:
			obs.Message = "Its data is available, but with less redundancy until every disk is back. Replace the missing disk from the pool details, or reconnect it and reboot; LinuxIO then resyncs the pool."
		}
		obs.Message += " Reported: " + occurrence + "."
	}
	return obs
}

// raiseOfflineAlert flags an unmounted pool: an error when disks are
// missing or the boot check refused it, a warning when it is merely
// unmounted. A pool that shows only on parts of other devices (no disk of
// its own, see FindOfflinePools) gets an alert that says where it shows. blocked is why the boot check did not mount it, if it did not;
// a changed reason is a new occurrence, so it replaces the message raised
// earlier. wayOut, when the refusal says what to do, takes the place of the
// advice to mount the pool from the overview, which would refuse it the same
// way.
func raiseOfflineAlert(ctx context.Context, pool BtrfsOfflinePool, blocked, wayOut string) {
	name := poolName(pool.Label, pool.UUID)
	missing := missingDisks(pool)
	obs := alerts.Observation{
		Key: "offline-" + pool.UUID, Severity: alerts.SeverityWarning,
		Title:   "Pool " + name + " is not mounted",
		Message: "The pool is complete but not mounted. Mount it from the Disks page (Storage → Advanced).",
		Link:    "/storage", OccurrenceID: strconv.Itoa(missing),
	}
	switch {
	case len(pool.Devices) == 0:
		// The pool shows only on parts of other devices: it lacks no disk
		// to reconnect and has none to mount degraded.
		where := lackedOnLeg(pool)
		if blocked != "" {
			obs.Severity = alerts.SeverityError
		}
		obs.Message = "The pool is not mounted: " + where + ". Start the array, multipath disk or volume that device belongs to; LinuxIO mounts a pool only from its own disks."
		// Where it shows is part of the occurrence, beside whether fstab
		// wants the pool mounted.
		blocked += "|" + where
	case missing > 0:
		obs.Severity = alerts.SeverityError
		obs.Title = fmt.Sprintf("Pool %s is missing %d of %d disks", name, missing, pool.NumDevices)
		obs.Message = "The pool is not mounted because disks are missing. Reconnect them, or mount it degraded and replace the missing disk."
		if blocked != "" {
			obs.Message = "LinuxIO did not mount the pool degraded because " + blocked + ". " + cmp.Or(wayOut, "Reconnect the missing disks; mount it degraded only if they are gone for good.")
		}
	case blocked != "":
		obs.Severity = alerts.SeverityError
		obs.Message = "LinuxIO did not mount the pool because " + blocked + ". " + cmp.Or(wayOut, "Check the disks before you mount the pool from the Disks page (Storage → Advanced).")
	}
	if blocked != "" {
		sum := sha256.Sum256([]byte(blocked))
		obs.OccurrenceID += "/" + hex.EncodeToString(sum[:4])
	}
	raise(ctx, obs)
}

// raiseResyncAlert shows a pool that ran with a disk missing while it waits
// for or runs its resync, and reports whether the resync should start: every
// disk is back and no scrub is running.
func raiseResyncAlert(ctx context.Context, fs BtrfsFilesystem, state poolState) bool {
	key := "resync-" + fs.UUID
	if !fs.HealthKnown {
		return false
	}
	if !state.Degraded || fs.Degraded {
		resolve(ctx, key)
		return false
	}
	if state.Rebuild != nil {
		// An automatic rebuild that is not verified may have left a disk
		// with stale copies; its own alert says what to do.
		return false
	}
	name := poolName(fs.Label, fs.UUID)
	if state.ResyncFailures >= maxResyncAttempts {
		raise(ctx, alerts.Observation{
			Key: key, Severity: alerts.SeverityError,
			Title:   "Resync of pool " + name + " failed",
			Message: fmt.Sprintf("The returned disk may still hold stale copies. The last of %d attempts failed: %s. Fix the cause, then mount the pool again (or reboot) to retry.", state.ResyncFailures, state.ResyncError),
			Link:    "/storage?pool=" + fs.UUID, OccurrenceID: strconv.Itoa(state.ResyncFailures),
		})
		return false
	}
	resolve(ctx, "resynced-"+fs.UUID)
	title, message := "Pool "+name+" is resyncing a returned disk", "A disk that missed writes while the pool ran without it is back. LinuxIO scrubs the pool to rewrite its stale copies, then restores redundancy to data written without it."
	if len(state.Missing) == 0 {
		// A replace put a new disk in every slot the episode lacked.
		title, message = "Pool "+name+" is resyncing", "Every disk of the pool is in use again. LinuxIO scrubs the pool to check every copy, then restores redundancy to data written while a disk was missing."
	}
	raise(ctx, alerts.Observation{
		Key: key, Severity: alerts.SeverityWarning,
		Title:   title,
		Message: message,
		// One occurrence while it lasts: every health check sees it again.
		Link: "/storage?pool=" + fs.UUID, OccurrenceID: "resyncing",
	})
	return fs.Scrub.Status != "running"
}

// HealthActions are the units a health run starts: the resync of each pool
// in Resync and the automatic rebuild of each in Rebuild.
type HealthActions struct {
	Resync  []string
	Rebuild []string
}

// CheckHealth reads every mounted filesystem and unmounted pool, records
// their state for the boot check, decides each pool's automatic rebuild,
// updates their alerts and drops the alerts of pools that no longer exist.
// It returns the pools whose resync or rebuild should start. The health
// timer runs it so problems surface without anyone logged in.
func CheckHealth(ctx context.Context) (HealthActions, error) {
	var actions HealthActions
	filesystems, err := ListFilesystems(ctx)
	if err != nil {
		return actions, err
	}
	pools, err := FindOfflinePools(ctx, BlockDevices())
	if err != nil {
		return actions, err
	}
	states, err := recordFilesystems(ctx, filesystems)
	if err != nil {
		// Alerts still update; only the resync and the boot check's
		// generation record wait for a readable state file.
		slog.Warn("failed to record btrfs pool state", "path", PoolStatePath, "error", err)
	}
	unbindPoolMounts(ctx, filesystems)
	live := map[string]bool{}
	if states != nil {
		actions.Rebuild = checkRebuilds(ctx, filesystems, states)
	}
	for _, fs := range filesystems {
		RaiseAlerts(ctx, fs)
		// Without the states, an episode reads as none: the resync alert
		// stays as it was and no resync starts.
		if states != nil && raiseResyncAlert(ctx, fs, states[fs.UUID]) {
			actions.Resync = append(actions.Resync, fs.UUID)
		}
		live[fs.UUID] = true
	}
	for _, pool := range pools {
		blocked, wayOut := "", ""
		if len(bootMounts(pool.UUID)) > 0 {
			blocked, wayOut = refusal(pool, states[pool.UUID])
		}
		raiseOfflineAlert(ctx, pool, blocked, wayOut)
		// What systemd does with a mount ends with the mount.
		resolve(ctx, "bound-"+pool.UUID)
		live[pool.UUID] = true
	}
	resolveStale(ctx, live)
	return actions, nil
}

// resolveStale resolves the alerts of filesystems that are neither mounted
// nor found on any disk, such as destroyed pools, and the run alerts of their
// resync and rebuild units, which no later run of those units will clear.
func resolveStale(ctx context.Context, live map[string]bool) {
	doc, err := alerts.Load()
	if err != nil {
		slog.Warn("failed to read alerts", "error", err)
		return
	}
	for _, a := range doc.Alerts {
		switch a.Source {
		case AlertSource:
			kind, uuid, ok := strings.Cut(a.Key, "-")
			if !ok || live[uuid] {
				continue
			}
			for _, k := range alertKinds {
				if kind == k {
					resolve(ctx, a.Key)
				}
			}
		case scheduledrun.AlertSource:
			if uuid, ok := scheduledrun.PoolRunAlertPool(a.Key); ok && !live[uuid] {
				resolveRunAlert(ctx, a.Key)
			}
		}
	}
}

// maxOccurrenceLen mirrors the alerts package's occurrence ID limit.
const maxOccurrenceLen = 128

// errorOccurrence describes the non-zero error counters per devid (for
// example "2:w5,g1;missing"), hashed when too long for an alert occurrence
// ID. It is empty for a healthy filesystem.
func errorOccurrence(fs BtrfsFilesystem) string {
	var parts []string
	for _, d := range fs.Devices {
		var counters []string
		for _, c := range []struct {
			prefix string
			n      uint64
		}{{"w", d.Errors.Write}, {"r", d.Errors.Read}, {"f", d.Errors.Flush}, {"c", d.Errors.Corruption}, {"g", d.Errors.Generation}} {
			// Every read, write and flush sent to a disk that dropped out
			// fails, so those counts rise with each run while the pool is
			// used: the dropout is the occurrence, not each count.
			if d.DroppedOut && c.prefix != "c" && c.prefix != "g" {
				continue
			}
			if c.n > 0 {
				counters = append(counters, c.prefix+strconv.FormatUint(c.n, 10))
			}
		}
		if len(counters) > 0 {
			parts = append(parts, strconv.Itoa(d.ID)+":"+strings.Join(counters, ","))
		}
	}
	if fs.Degraded {
		parts = append(parts, "missing")
		if rebuildFailed(fs) {
			// A new occurrence, so the alert takes the advice that follows.
			parts = append(parts, "rebuild failed")
		}
	}
	id := strings.Join(parts, ";")
	if len(id) > maxOccurrenceLen {
		sum := sha256.Sum256([]byte(id))
		return hex.EncodeToString(sum[:])
	}
	return id
}
