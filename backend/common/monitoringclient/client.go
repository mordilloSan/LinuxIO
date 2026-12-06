// Package monitoringclient is the transport to the linuxio-monitoring daemon's
// unix sockets, shared by the bridge and by the worker's watched conditions.
// The payload types stay with their readers: the bridge decodes the daemon's
// api package, and a check decodes the few fields it reads.
package monitoringclient

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/version"
)

// The daemon's world-readable socket and its live route. They are the
// daemon's (backend/monitoring/api) and are repeated here because common does
// not import a daemon; a test of the bridge's client fails when one drifts.
const (
	APISocketPath = version.RunDir + "/monitoring/api.sock"
	RouteLive     = "/api/v1/live"
	// APITimeout bounds one read of api.sock.
	APITimeout = 15 * time.Second
)

// ErrUnavailable marks a daemon that cannot be reached.
var ErrUnavailable = errors.New("linuxio-monitoring unavailable")

// ErrOversize marks a reply longer than its limit: a bad reply, not an
// unreachable daemon.
var ErrOversize = errors.New("oversized reply")

// New is an HTTP client that reaches the daemon socket at socketPath.
func New(socketPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
				return dialer.DialContext(ctx, "unix", socketPath)
			},
		},
	}
}

// Reply is one daemon response with its body read (and bounded).
type Reply struct {
	Status     string
	StatusCode int
	Body       []byte
}

// StatusError is a daemon reply other than 200 OK on a read route.
type StatusError struct{ Reply }

func (e *StatusError) Error() string { return "unexpected status " + e.Status }

// Exchange sends one request to a daemon socket and reads at most limit bytes
// of the reply, failing with ErrOversize if there is more. A nil payload sends
// no body. Transport failures come back unwrapped so callers can tell a dial
// retry from a bad reply.
func Exchange(ctx context.Context, client *http.Client, method, path string, payload []byte, limit int64) (Reply, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, body)
	if err != nil {
		return Reply{}, fmt.Errorf("create %s request: %w", path, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return Reply{}, fmt.Errorf("read %s response: %w", path, err)
	}
	if int64(len(data)) > limit {
		return Reply{}, fmt.Errorf("%s response exceeds %d bytes: %w", path, limit, ErrOversize)
	}
	return Reply{Status: resp.Status, StatusCode: resp.StatusCode, Body: data}, nil
}

// GetJSON reads one JSON document from a daemon socket. Transport failures
// wrap ErrUnavailable (an oversized reply does not), an expired ctx returns its
// own error, and any status but 200 returns a *StatusError carrying the reply.
func GetJSON(ctx context.Context, client *http.Client, path string, limit int64, out any) error {
	rep, err := Exchange(ctx, client, http.MethodGet, path, nil, limit)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrOversize) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if rep.StatusCode != http.StatusOK {
		return &StatusError{rep}
	}
	if err := json.Unmarshal(rep.Body, out); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("decode %s response: %w", path, err)
	}
	return ctx.Err()
}

// GetAPI reads a world-readable route on api.sock through client. Every
// failure to get a good reply, a non-200 status included, counts as the
// daemon being unavailable.
func GetAPI(ctx context.Context, client *http.Client, path string, limit int64, out any) error {
	err := GetJSON(ctx, client, path, limit, out)
	if status, ok := errors.AsType[*StatusError](err); ok {
		return fmt.Errorf("%w: %s returned %s", ErrUnavailable, path, status.Status)
	}
	return err
}
