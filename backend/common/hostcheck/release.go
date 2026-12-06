package hostcheck

import (
	"context"
	"fmt"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/packagekit"
)

// linuxioPackage is the name LinuxIO's DEB and RPM are installed under.
const linuxioPackage = "linuxio"

// findUpdate is swapped by tests.
var findUpdate = packagekit.FindUpdateByName

// Release raises a notice when PackageKit lists an update to the linuxio
// package, the lookup behind the version in the page's footer. It reads
// PackageKit's cache and refreshes nothing, so it sees a release once the
// package lists were refreshed. A lookup that fails changes nothing and does
// not fail the run: PackageKit is busy or locked out during every update, and
// the Updates page is where its errors are shown.
var Release = Check{ID: alerts.CheckRelease, Interval: 24 * time.Hour, Run: runRelease}

func runRelease(ctx context.Context, _ *Env) ([]alerts.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	update, err := findUpdate(ctx, linuxioPackage)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if update == "" {
		return nil, nil
	}
	return []alerts.Observation{{
		Severity: alerts.SeverityInfo,
		Title:    "LinuxIO " + update + " is available",
		Message:  "A new release of LinuxIO can be installed from the Updates page.",
		Link:     "/updates", OccurrenceID: update,
	}}, nil
}
