package hostcheck

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
)

// sshLoginLevels: raised at 50 failed logins in a day, cleared under 25.
var sshLoginLevels = []level{{raise: 50, clear: 25}}

// sshJournalMatch selects what the SSH server itself logged: the lines of a
// process called sshd, sshd-session or sshd-auth that runs as root. journald
// sets both fields, so a line another user logs under sshd's name is left
// out.
var sshJournalMatch = []string{"_UID=0", "_COMM=sshd", "_COMM=sshd-session", "_COMM=sshd-auth"}

// SSHLogins raises a warning when the SSH server refused 50 or more logins
// in the last 24 hours: its "Failed password for ..." lines and those of the
// other methods, read from the journal.
var SSHLogins = Check{ID: alerts.CheckSSHLogins, Interval: 30 * time.Minute, Run: runSSHLogins}

// failedSSHLogins counts the SSH server's refused logins since a time ago;
// tests swap it.
var failedSSHLogins = func(ctx context.Context, since time.Duration) (int, error) {
	args := append([]string{"--quiet", "--no-pager", "--output=cat", fmt.Sprintf("--since=-%ds", int(since.Seconds()))}, sshJournalMatch...)
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("%w: journalctl: %w", ErrUnavailable, err)
	}
	failed := countFailedLogins(bufio.NewReader(stdout))
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("journalctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return failed, nil
}

// countFailedLogins counts sshd's lines for a refused login, "Failed
// password for root from ...", whatever the method. A line longer than the
// reader's buffer is read in pieces and counts once.
func countFailedLogins(r *bufio.Reader) int {
	failed := 0
	for {
		line, more, err := r.ReadLine()
		if err != nil {
			return failed
		}
		if bytes.HasPrefix(line, []byte("Failed ")) {
			failed++
		}
		for more && err == nil {
			_, more, err = r.ReadLine()
		}
	}
}

func runSSHLogins(ctx context.Context, env *Env) ([]alerts.Observation, error) {
	failed, err := failedSSHLogins(ctx, 24*time.Hour)
	if err != nil {
		return nil, err
	}
	if env.level("", float64(failed), sshLoginLevels) == 0 {
		return nil, nil
	}
	return []alerts.Observation{{
		Severity: alerts.SeverityWarning,
		Title:    "Many SSH logins are failing",
		Message:  "The SSH server refused 50 or more logins in the last 24 hours. If they are not yours, someone is guessing passwords: allow sign-in by key only, or limit who can reach SSH.",
		Link:     "/logs",
	}}, nil
}
