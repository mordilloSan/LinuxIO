package hostcheck

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/dbusclient"
)

// unsynchronizedFor is how long the clock goes without synchronizing before
// the warning: a boot, or a network that is late, takes a few minutes.
const unsynchronizedFor = time.Hour

// NTP raises a warning when time synchronization is switched on and the
// clock has not been synchronized for an hour, as systemd-timedated reports
// both. It clears when the clock is synchronized or synchronization is
// switched off.
var NTP = Check{ID: alerts.CheckNTP, Interval: 30 * time.Minute, Run: runNTP}

// ntpState is when the check first saw the clock unsynchronized.
type ntpState struct {
	Since time.Time `json:"unsynchronized_since,omitzero"`
}

// readTimeSync reads whether time synchronization is on and whether the
// clock is synchronized; tests swap it.
var readTimeSync = func(ctx context.Context) (enabled, synchronized bool, err error) {
	err = dbusclient.Timedate.UseSession(ctx, func(session dbusclient.SystemSession) error {
		var readErr error
		if enabled, readErr = dbusclient.GetProperty[bool](session, session.Object(), dbusclient.TimedateIface, "NTP"); readErr != nil {
			return readErr
		}
		synchronized, readErr = dbusclient.GetProperty[bool](session, session.Object(), dbusclient.TimedateIface, "NTPSynchronized")
		return readErr
	})
	return enabled, synchronized, err
}

func runNTP(ctx context.Context, env *Env) ([]alerts.Observation, error) {
	enabled, synchronized, err := readTimeSync(ctx)
	if err != nil {
		// A host without systemd-timedated has nothing to watch here.
		return nil, fmt.Errorf("%w: read the time synchronization state: %w", ErrUnavailable, err)
	}
	var st ntpState
	if len(env.State) > 0 {
		_ = json.Unmarshal(env.State, &st) // one that does not parse starts the hour again
	}
	if !enabled || synchronized {
		env.State = nil
		return nil, nil
	}
	if st.Since.IsZero() || st.Since.After(env.Now) {
		st.Since = env.Now
	}
	if env.State, err = json.Marshal(st); err != nil {
		return nil, err
	}
	if env.Now.Sub(st.Since) < unsynchronizedFor {
		return nil, nil
	}
	return []alerts.Observation{{
		Severity: alerts.SeverityWarning,
		Title:    "The clock is not synchronized",
		Message:  "Time synchronization is on, and the clock has not been synchronized for an hour or more. Check the time servers and the network.",
		Link:     "/settings",
	}}, nil
}
