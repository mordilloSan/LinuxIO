package hostcheck

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/iolimit"
	"github.com/mordilloSan/LinuxIO/backend/common/version"
)

const (
	// certificateWarning is how long before its end the certificate raises
	// the warning.
	certificateWarning = 14 * 24 * time.Hour
	maxCertificateSize = 1 << 20
)

// CertificatePath is the certificate linuxio-webserver makes and serves
// (backend/webserver/tlsserver, whose test holds this name to its own). The
// web server renews it 30 days before its end, when it starts.
var CertificatePath = filepath.Join(version.WebserverStateDir, "certificates", "0-self-signed.cert")

// Certificate raises a warning when LinuxIO's HTTPS certificate ends within
// 14 days, which means the web server has not started since the certificate
// came within 30 days of its end. A host whose web server never started has
// no certificate and raises nothing.
var Certificate = Check{ID: alerts.CheckCertificate, Interval: 30 * time.Minute, Run: runCertificate}

func runCertificate(_ context.Context, env *Env) ([]alerts.Observation, error) {
	// The folder is the web server's, so a link in it is not followed, and
	// the open does not wait on a FIFO put where the certificate goes.
	f, err := os.OpenFile(filepath.Join(env.Root, CertificatePath), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open LinuxIO's certificate: %w", err)
	}
	defer func() { _ = f.Close() }()
	if info, statErr := f.Stat(); statErr != nil || !info.Mode().IsRegular() {
		return nil, errors.New("LinuxIO's certificate is not a regular file")
	}
	data, err := iolimit.ReadAll(f, maxCertificateSize)
	if err != nil {
		return nil, fmt.Errorf("read LinuxIO's certificate: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("LinuxIO's certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse LinuxIO's certificate: %w", err)
	}
	if cert.NotAfter.Sub(env.Now) > certificateWarning {
		return nil, nil
	}
	title := "LinuxIO's HTTPS certificate ends on " + cert.NotAfter.UTC().Format("2 January 2006")
	if !cert.NotAfter.After(env.Now) {
		title = "LinuxIO's HTTPS certificate has ended"
	}
	return []alerts.Observation{{
		Severity: alerts.SeverityWarning,
		Title:    title,
		Message:  "The web server renews its certificate when it starts, and it has not started since the certificate came due. Restart LinuxIO to renew it: linuxio restart.",
		// The certificate is the occurrence, and so is its having ended.
		OccurrenceID: strconv.FormatInt(cert.NotAfter.Unix(), 10) + "-" + strconv.FormatBool(cert.NotAfter.After(env.Now)),
	}}, nil
}
