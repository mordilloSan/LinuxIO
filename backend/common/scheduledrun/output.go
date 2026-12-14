package scheduledrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/common/jobs"
)

// headTailWriter keeps the first and the last half of jobs.MaxOutputBytes of
// what it is given and counts the bytes between them.
type headTailWriter struct {
	half    int
	head    []byte
	tail    []byte
	skipped int
}

func newHeadTailWriter() *headTailWriter { return &headTailWriter{half: jobs.MaxOutputBytes / 2} }

func (w *headTailWriter) Write(p []byte) (int, error) {
	n := len(p)
	if room := w.half - len(w.head); room > 0 {
		k := min(room, len(p))
		w.head = append(w.head, p[:k]...)
		p = p[k:]
	}
	w.tail = append(w.tail, p...)
	// Trimming only when the tail doubles keeps the copying amortised.
	if len(w.tail) > 2*w.half {
		w.trim()
	}
	return n, nil
}

func (w *headTailWriter) trim() {
	if drop := len(w.tail) - w.half; drop > 0 {
		w.skipped += drop
		w.tail = append(w.tail[:0], w.tail[drop:]...)
	}
}

// Bytes is the output kept, with a line saying how much was left out.
func (w *headTailWriter) Bytes() []byte {
	w.trim()
	out := append([]byte(nil), w.head...)
	if w.skipped > 0 {
		out = fmt.Appendf(out, "\n[… %d bytes left out …]\n", w.skipped)
	}
	return append(out, w.tail...)
}

// syncTimeout bounds the journal sync within the limit of the whole copy, so
// a sync that a busy disk holds up leaves time to read. Tests shorten it.
var syncTimeout = 2 * time.Second

// journalOutput writes the journal lines of one invocation, in the journal's
// short-iso format, to w. --sync makes sure the lines the unit has just
// written are readable; --all keeps lines with carriage returns, colour codes
// or invalid UTF-8 instead of replacing them with "[N blob data]". The lines
// are read whatever the sync did, and its error is returned with the read's:
// a run that ended with no saved output at all was seen on busy hosts, and a
// sync that failed or took the whole limit left nothing read.
func journalOutput(ctx context.Context, invocationID string, w io.Writer) error {
	syncCtx, cancel := context.WithTimeout(ctx, syncTimeout)
	syncErr := runJournalctl(syncCtx, io.Discard, "--sync")
	cancel()
	return errors.Join(syncErr, runJournalctl(ctx, w, "--no-pager", "--quiet", "--all", "-o", "short-iso", "_SYSTEMD_INVOCATION_ID="+invocationID))
}

func runJournalctl(ctx context.Context, stdout io.Writer, args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	command := "journalctl " + strings.Join(args, " ")
	if message := strings.TrimSpace(stderr.String()); message != "" {
		return fmt.Errorf("%s: %w: %s", command, err, message)
	}
	return fmt.Errorf("%s: %w", command, err)
}
