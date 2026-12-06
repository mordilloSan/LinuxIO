package hostcheck

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/dbusclient"
)

// Every watched condition the settings can name is run, and no other.
func TestAllCoversTheSettingsChecks(t *testing.T) {
	var ids []string
	for _, check := range All() {
		ids = append(ids, check.ID)
		if check.Interval < 5*time.Minute || check.Run == nil {
			t.Errorf("check %s: interval %v, run %v", check.ID, check.Interval, check.Run != nil)
		}
	}
	if !slices.Equal(ids, alerts.CheckIDs) {
		t.Fatalf("checks = %v, the settings name %v", ids, alerts.CheckIDs)
	}
}

func useTimeSync(t *testing.T, enabled, synchronized *bool, err *error) {
	t.Helper()
	old := readTimeSync
	t.Cleanup(func() { readTimeSync = old })
	readTimeSync = func(context.Context) (bool, bool, error) { return *enabled, *synchronized, *err }
}

// The clock raises after an hour unsynchronized, and clears when it
// synchronizes or synchronization is switched off.
func TestNTP(t *testing.T) {
	advance := useTempStores(t)
	enabled, synchronized := true, false
	var fail error
	useTimeSync(t, &enabled, &synchronized, &fail)
	for i := range 2 {
		if got := again(t, advance, "/", NTP); len(got) != 0 {
			t.Fatalf("run %d, less than an hour unsynchronized: %+v", i, got)
		}
	}
	got := again(t, advance, "/", NTP)
	if a := got["ntp"]; a.Title != "The clock is not synchronized" || a.Severity != alerts.SeverityWarning {
		t.Fatalf("after an hour: %+v", got)
	}
	fail = errors.New("org.freedesktop.DBus.Error.ServiceUnknown")
	if got := again(t, advance, "/", NTP); len(got) != 1 {
		t.Fatalf("without an answer: %+v", got)
	}
	fail, synchronized = nil, true
	if got := again(t, advance, "/", NTP); len(got) != 0 {
		t.Fatalf("synchronized: %+v", got)
	}
	// The hour starts again.
	synchronized = false
	if got := again(t, advance, "/", NTP); len(got) != 0 {
		t.Fatalf("unsynchronized again, first run: %+v", got)
	}
	advance(2 * time.Hour)
	enabled = false
	if got := again(t, advance, "/", NTP); len(got) != 0 {
		t.Fatalf("synchronization switched off: %+v", got)
	}
}

// certificateFixture writes a certificate that ends at notAfter where the
// web server keeps its own.
func certificateFixture(t *testing.T, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: notAfter.Add(-395 * 24 * time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return fixture(t, map[string]string{CertificatePath: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))})
}

func TestCertificate(t *testing.T) {
	advance := useTempStores(t)
	at := now()
	if got := again(t, advance, certificateFixture(t, at.Add(40*24*time.Hour)), Certificate); len(got) != 0 {
		t.Fatalf("40 days left: %+v", got)
	}
	if got := again(t, advance, fixture(t, nil), Certificate); len(got) != 0 {
		t.Fatalf("no certificate yet: %+v", got)
	}
	ends := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	got := again(t, advance, certificateFixture(t, ends), Certificate)
	if a := got["certificate"]; a.Title != "LinuxIO's HTTPS certificate ends on 18 December 2026" || a.Severity != alerts.SeverityWarning {
		t.Fatalf("10 days left: %+v", got)
	}
	advance(12 * 24 * time.Hour)
	got = again(t, advance, certificateFixture(t, ends), Certificate)
	if a := got["certificate"]; a.Title != "LinuxIO's HTTPS certificate has ended" || a.OccurrenceCount != 2 {
		t.Fatalf("after its end: %+v", got)
	}
	// The web server started and made a new one.
	if got := again(t, advance, certificateFixture(t, now().Add(395*24*time.Hour)), Certificate); len(got) != 0 {
		t.Fatalf("renewed: %+v", got)
	}
}

// A file that is no certificate, or a link where the certificate is,
// changes nothing.
func TestCertificateUnreadableChangesNothing(t *testing.T) {
	advance := useTempStores(t)
	again(t, advance, certificateFixture(t, now().Add(24*time.Hour)), Certificate)
	for name, root := range map[string]string{
		"not PEM": fixture(t, map[string]string{CertificatePath: "hello"}),
		"a link": func() string {
			root := fixture(t, map[string]string{"etc/shadow": "root:x"})
			path := filepath.Join(root, CertificatePath)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "etc/shadow"), path); err != nil {
				t.Fatal(err)
			}
			return root
		}(),
		// Opening a FIFO for reading waits for a writer; the check must not.
		"a FIFO": func() string {
			root := fixture(t, nil)
			path := filepath.Join(root, CertificatePath)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
			return root
		}(),
	} {
		advance(Certificate.Interval)
		if err := Run(t.Context(), root, []Check{Certificate}); err == nil {
			t.Errorf("%s: the run did not fail", name)
		}
		if len(raisedAlerts(t)) != 1 {
			t.Errorf("%s: the alert was resolved", name)
		}
	}
}

func TestCountFailedLogins(t *testing.T) {
	journal := strings.Join([]string{
		"Server listening on 0.0.0.0 port 22.",
		"Failed password for root from 203.0.113.7 port 51234 ssh2",
		"Failed password for invalid user admin from 203.0.113.7 port 51240 ssh2",
		"Invalid user admin from 203.0.113.7 port 51240",
		"Failed publickey for miguel from 192.0.2.10 port 40000 ssh2: ED25519 SHA256:abc",
		"Accepted publickey for miguel from 192.0.2.10 port 40001 ssh2",
		"pam_unix(sshd:auth): authentication failure; logname= uid=0 euid=0 tty=ssh ruser= rhost=203.0.113.7  user=root",
		"Failed " + strings.Repeat("x", 9000),
		"Connection closed by authenticating user root 203.0.113.7 port 51234 [preauth]",
	}, "\n") + "\n"
	if got := countFailedLogins(bufio.NewReaderSize(strings.NewReader(journal), 4096)); got != 4 {
		t.Fatalf("failed logins = %d, want 4", got)
	}
}

func TestSSHLogins(t *testing.T) {
	advance := useTempStores(t)
	old := failedSSHLogins
	t.Cleanup(func() { failedSSHLogins = old })
	failed, fail := 0, error(nil)
	failedSSHLogins = func(_ context.Context, since time.Duration) (int, error) {
		if since != 24*time.Hour {
			t.Errorf("counted over %v, want 24 hours", since)
		}
		return failed, fail
	}
	for _, step := range []struct {
		failed int
		raised bool
	}{{49, false}, {50, true}, {25, true}, {24, false}} {
		failed = step.failed
		got := again(t, advance, "/", SSHLogins)
		if _, raised := got["ssh-logins"]; raised != step.raised {
			t.Fatalf("with %d failed logins: %+v", step.failed, got)
		}
	}
	failed = 500
	again(t, advance, "/", SSHLogins)
	fail = fmt.Errorf("%w: journalctl: not found", ErrUnavailable)
	if got := again(t, advance, "/", SSHLogins); len(got) != 1 {
		t.Fatalf("without a journal: %+v", got)
	}
}

// The journal match names fields journald sets itself, so a line another
// user logs as "sshd" is not counted.
func TestSSHJournalMatchUsesTrustedFields(t *testing.T) {
	for _, match := range sshJournalMatch {
		if !strings.HasPrefix(match, "_") {
			t.Errorf("match %q is a field any process can set", match)
		}
	}
	if !slices.Contains(sshJournalMatch, "_UID=0") {
		t.Error("the match does not ask for root's lines")
	}
}

func TestRelease(t *testing.T) {
	advance := useTempStores(t)
	old := findUpdate
	t.Cleanup(func() { findUpdate = old })
	update, fail := "", error(nil)
	findUpdate = func(_ context.Context, name string) (string, error) {
		if name != "linuxio" {
			t.Errorf("looked up %q", name)
		}
		return update, fail
	}
	if got := again(t, advance, "/", Release); len(got) != 0 {
		t.Fatalf("no update: %+v", got)
	}
	update = "0.62.0-1"
	got := again(t, advance, "/", Release)
	if a := got["release"]; a.Title != "LinuxIO 0.62.0-1 is available" || a.Severity != alerts.SeverityInfo || a.Link != "/updates" {
		t.Fatalf("an update: %+v", got)
	}
	// A lookup that fails, as during every update, and a host without
	// PackageKit change nothing and do not fail the run.
	update, fail = "", errors.New("could not get the package manager lock")
	if got := again(t, advance, "/", Release); len(got) != 1 {
		t.Fatalf("after a failed lookup: %+v", got)
	}
	fail = fmt.Errorf("packagekit: %w", dbusclient.ErrPackageKitUnavailable)
	if got := again(t, advance, "/", Release); len(got) != 1 {
		t.Fatalf("without PackageKit: %+v", got)
	}
	// A newer release is a new occurrence; installed, it clears.
	update, fail = "0.63.0-1", nil
	if got := again(t, advance, "/", Release); got["release"].OccurrenceCount != 2 {
		t.Fatalf("a newer release: %+v", got)
	}
	update = ""
	if got := again(t, advance, "/", Release); len(got) != 0 {
		t.Fatalf("after the update: %+v", got)
	}
}
