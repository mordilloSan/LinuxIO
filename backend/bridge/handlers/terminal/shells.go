package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/runtime"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/streamrelay"
	ipc "github.com/mordilloSan/LinuxIO/backend/common/ipc/relay"
	"github.com/mordilloSan/LinuxIO/backend/common/session"
)

const (
	// historyBytes is how much of a shell's latest output a page that comes
	// back for it is shown; historySlack is how far past that the record
	// grows before it is cut back.
	historyBytes = 256 * 1024
	historySlack = 64 * 1024
	// detachedLifetime is how long a shell waits for a page to come back for
	// it: as long as a sign-in that nobody uses lasts.
	detachedLifetime = time.Hour
	// maxShells bounds what one sign-in can leave running in the bridge.
	maxShells = 16
)

// shells are the shells a sign-in's Terminal pages have named. A named shell
// outlives its stream: a reload of the page, or a connection that drops,
// leaves it running, and the next open with its id finds it again. It ends
// when it exits, when a page closes its stream on purpose, when nobody has
// come back for it in detachedLifetime, and with the bridge.
type shells struct {
	start func(ctx context.Context, user session.User, cols, rows int) (*exec.Cmd, *os.File, error)
	// detachedLifetime and maxShells, which tests shorten.
	lifetime time.Duration
	limit    int

	mu   sync.Mutex
	byID map[string]*shell
}

func newShells() *shells {
	return &shells{
		start: func(ctx context.Context, user session.User, cols, rows int) (*exec.Cmd, *os.File, error) {
			return startPTY(ctx, user, apischema.TerminalOpenRequest{}, cols, rows)
		},
		lifetime: detachedLifetime,
		limit:    maxShells,
		byID:     map[string]*shell{},
	}
}

type shell struct {
	owner *shells
	id    string
	cmd   *exec.Cmd
	ptmx  *os.File

	readOnce sync.Once
	endOnce  sync.Once

	mu        sync.Mutex
	history   []byte // the latest output
	truncated bool   // history no longer starts where the output did
	modes     modes
	att       *attachment // nil while no page has the shell
	expiry    *time.Timer // runs while no page has the shell
	left      time.Time   // when the last page left it; zero while one has it
	ended     bool        // hung up, or gone
}

// attachment is one stream's hold on a shell.
type attachment struct {
	stream net.Conn
	// write orders what goes to the stream: the earlier output a returning
	// page is shown, then what the shell prints from there on.
	write sync.Mutex
}

// replayMark brackets the earlier output a returning page is shown. Until
// the closing one the page answers none of the questions in it (a cursor
// position, the terminal's colours): the program that asked has its answer.
type replayMark struct {
	Replay bool `json:"replay"`
}

// noticeMark tells a page why its stream is about to close, when that is not
// the end of the shell. The page prints it in place of its own line.
type noticeMark struct {
	Notice string `json:"notice"`
}

// noticeWait is how long a page taking a shell waits to tell the page that
// had it, when that page's stream takes no writes.
const noticeWait = time.Second

const (
	noticeTaken = "This shell is now open in another tab or window. Reset terminal starts a new one here."
	noticeFull  = "This sign-in has too many terminals open. Close one to open another."
)

func validShellID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range []byte(id) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// open gives the stream the shell named req.ID, starting it when the sign-in
// has none of that name, and relays the stream's input until the stream ends.
func (k *shells) open(ctx context.Context, rt runtime.Runtime, stream net.Conn, req apischema.TerminalOpenRequest) error {
	if req.Agent != "" || !validShellID(req.ID) {
		streamrelay.WriteClose(stream)
		return fmt.Errorf("%w: a kept shell has an id of letters, digits and dashes, and no agent", bridgeipc.ErrInvalidArgs)
	}
	cols, rows := initialSize(req.Cols, req.Rows)

	// The bridge going down ends the stream, and with it the writes and the
	// read below.
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	var sh *shell
	var att *attachment
	for att == nil {
		var err error
		if sh, err = k.find(ctx, rt.Session.User, req.ID, cols, rows); err != nil {
			if errors.Is(err, bridgeipc.ErrConflict) {
				if markErr := ipc.WriteProgress(stream, streamrelay.StreamID, noticeMark{Notice: noticeFull}); markErr != nil {
					slog.Debug("failed to tell a page why it gets no shell", "error", markErr)
				}
			}
			streamrelay.WriteClose(stream)
			return err
		}
		if att = sh.attach(stream, cols, rows); att == nil {
			// It ended between the two: the next round starts a new one.
			k.remove(sh)
		}
	}
	slog.Debug("terminal stream has a kept shell", "user", rt.Session.User.Username, "shell", req.ID)

	// A close or abort frame is the page ending the shell on purpose (Reset
	// terminal); a stream that just went away (a reload, a lost connection)
	// leaves the shell for the page to find again. Only the page that has the
	// shell ends it: one that lost it to a newer page may still have had a
	// close frame on its way.
	if err := streamrelay.PumpFromStream(stream, sh.ptmx, sh.resize); err == nil && sh.heldBy(att) {
		sh.end()
	}
	sh.detach(att)
	return nil
}

func (k *shells) find(ctx context.Context, user session.User, id string, cols, rows int) (*shell, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if sh := k.byID[id]; sh != nil {
		return sh, nil
	}
	if len(k.byID) >= k.limit {
		// The place goes to the shell a page is asking for, from the one
		// nobody has come back for the longest (a closed tab's, mostly).
		// With a page on every shell there is none to take.
		forgotten := k.longestLeft()
		if forgotten == nil {
			return nil, fmt.Errorf("%w: this sign-in has %d shells open already", bridgeipc.ErrConflict, k.limit)
		}
		delete(k.byID, forgotten.id)
		forgotten.end()
	}
	cmd, ptmx, err := k.start(ctx, user, cols, rows)
	if err != nil {
		return nil, err
	}
	sh := &shell{owner: k, id: id, cmd: cmd, ptmx: ptmx, modes: newModes()}
	k.byID[id] = sh
	return sh, nil
}

// longestLeft is the shell no page has had for the longest, or nil when every
// shell has one. The caller holds k.mu.
func (k *shells) longestLeft() *shell {
	var forgotten *shell
	var since time.Time
	for _, sh := range k.byID {
		sh.mu.Lock()
		left := sh.left
		sh.mu.Unlock()
		if !left.IsZero() && (forgotten == nil || left.Before(since)) {
			forgotten, since = sh, left
		}
	}
	return forgotten
}

func (k *shells) remove(sh *shell) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.byID[sh.id] == sh {
		delete(k.byID, sh.id)
	}
}

// attach makes stream the one page that has the shell, shows it the shell's
// earlier output and starts the shell's reader if this is its first page. A
// page that had the shell loses it: the newest one wins, which is what lets
// a reloaded page take its shell before the bridge has seen the old
// connection close. It returns nil for a shell that has ended.
func (sh *shell) attach(stream net.Conn, cols, rows int) *attachment {
	att := &attachment{stream: stream}
	att.write.Lock()

	sh.mu.Lock()
	if sh.ended {
		sh.mu.Unlock()
		att.write.Unlock()
		return nil
	}
	old := sh.att
	sh.att = att
	sh.left = time.Time{}
	if sh.expiry != nil {
		sh.expiry.Stop()
		sh.expiry = nil
	}
	replay := sh.replay()
	sh.mu.Unlock()

	if old != nil {
		// A write of the shell's output may be under way. The deadline ends
		// one to a stream that takes no writes, so the page that has the
		// shell now waits no longer than that for the notice's turn.
		_ = old.stream.SetWriteDeadline(time.Now().Add(noticeWait))
		old.write.Lock()
		if err := ipc.WriteProgress(old.stream, streamrelay.StreamID, noticeMark{Notice: noticeTaken}); err != nil {
			slog.Debug("failed to tell a page that its shell went to another", "error", err)
		}
		old.write.Unlock()
		_ = old.stream.Close()
	}
	if replay != nil {
		err := ipc.WriteProgress(stream, streamrelay.StreamID, replayMark{Replay: true})
		if err == nil {
			// It ends with io.EOF when all of the replay is written.
			_ = streamrelay.PumpToStream(stream, bytes.NewReader(replay), 0)
			err = ipc.WriteProgress(stream, streamrelay.StreamID, replayMark{Replay: false})
		}
		if err != nil {
			slog.Debug("failed to show a kept shell's earlier output", "error", err)
		}
	}
	att.write.Unlock()

	// Only now: nothing a shell prints is read before a page is there for it.
	sh.readOnce.Do(func() { go sh.read() })
	if replay != nil {
		sh.resize(safeUint16(cols), safeUint16(rows))
		sh.redraw()
	}
	return att
}

// detach takes the shell from the page that had it and starts its wait for
// another.
func (sh *shell) detach(att *attachment) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.att != att || sh.ended {
		return
	}
	sh.att = nil
	sh.left = time.Now()
	sh.expiry = time.AfterFunc(sh.owner.lifetime, sh.end)
}

func (sh *shell) heldBy(att *attachment) bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.att == att
}

// end hangs the shell up. The reader, which sees the PTY close, does the rest.
func (sh *shell) end() {
	sh.endOnce.Do(func() {
		// From here no page is given it: one that asks gets a new shell.
		sh.mu.Lock()
		sh.ended = true
		sh.mu.Unlock()
		if sh.cmd.Process != nil {
			if err := syscall.Kill(-sh.cmd.Process.Pid, syscall.SIGHUP); err != nil {
				slog.Debug("failed to send SIGHUP to terminal process group", "error", err)
			}
		}
		if err := sh.ptmx.Close(); err != nil {
			slog.Debug("failed to close terminal PTY", "error", err)
		}
	})
}

// read is the shell's one reader, from its first page to the end of its PTY.
func (sh *shell) read() {
	buf := make([]byte, ptyBufSize)
	for {
		n, err := sh.ptmx.Read(buf)
		if n > 0 {
			sh.output(buf[:n])
		}
		if err != nil {
			break
		}
	}
	sh.finish()
}

// finish runs once, when the shell is gone: it exited, or end closed its PTY.
func (sh *shell) finish() {
	sh.end()

	sh.mu.Lock()
	sh.ended = true
	att := sh.att
	sh.att = nil
	if sh.expiry != nil {
		sh.expiry.Stop()
		sh.expiry = nil
	}
	sh.mu.Unlock()
	sh.owner.remove(sh)

	if att != nil {
		att.write.Lock()
		streamrelay.WriteClose(att.stream)
		att.write.Unlock()
		// Ends the read of the stream's handler.
		_ = att.stream.Close()
	}
	if err := sh.cmd.Wait(); err != nil {
		slog.Debug("terminal process exited with error", "error", err)
	}
}

// output records what the shell printed and passes it to the page that has
// the shell. With no page it is only recorded, so the shell never waits for
// one.
func (sh *shell) output(data []byte) {
	sh.mu.Lock()
	sh.record(data)
	att := sh.att
	sh.mu.Unlock()
	if att == nil {
		return
	}
	att.write.Lock()
	err := streamrelay.WriteData(att.stream, data)
	att.write.Unlock()
	if err != nil {
		// The stream's handler sees the same and gives the shell up.
		slog.Debug("failed to write terminal output to its stream", "error", err)
	}
}

func (sh *shell) record(data []byte) {
	sh.modes.feed(data)
	sh.history = append(sh.history, data...)
	if len(sh.history) > historyBytes+historySlack {
		n := copy(sh.history, sh.history[len(sh.history)-historyBytes:])
		sh.history = sh.history[:n]
		sh.truncated = true
	}
}

// replay is what a page that comes back is shown: the modes the shell's
// terminal is in that the recorded output does not set, having been set
// before it, and then that output. The modes go first: the output never
// touches them, it is drawn on the screen it was printed on, and it may end
// in the middle of a sequence that the shell's next output finishes. It is
// nil for a shell that has printed nothing.
func (sh *shell) replay() []byte {
	history := sh.history
	if len(history) == 0 {
		return nil
	}
	if sh.truncated {
		history = wholeFrom(history)
	}
	shown := newModes()
	shown.feed(history)
	return append(sh.modes.since(&shown), history...)
}

// wholeFrom drops the start of a record whose beginning was cut off, a cut
// that can fall inside a character or an escape sequence: up to the next
// line, or failing that the next carriage return or escape sequence, or the
// rest of a character.
func wholeFrom(history []byte) []byte {
	if i := bytes.IndexByte(history, '\n'); i >= 0 {
		return history[i+1:]
	}
	if i := bytes.IndexAny(history, "\r\x1b"); i >= 0 {
		return history[i:]
	}
	for len(history) > 0 && history[0]&0xC0 == 0x80 {
		history = history[1:]
	}
	return history
}

func (sh *shell) resize(cols, rows uint16) {
	if err := pty.Setsize(sh.ptmx, &pty.Winsize{Cols: cols, Rows: rows}); err != nil {
		slog.Debug("failed to resize terminal PTY", "cols", cols, "rows", rows, "error", err)
	}
}

// redraw asks whatever has the terminal to draw itself again, as after a
// resize. The recorded output cannot rebuild the screen of a full-screen
// program, which paints over what it drew before; the program can, and the
// kernel sends no signal for a size that did not change.
func (sh *shell) redraw() {
	conn, err := sh.ptmx.SyscallConn()
	if err != nil {
		slog.Debug("failed to reach the terminal PTY for a redraw", "error", err)
		return
	}
	var foreground int
	var ioctlErr error
	if err := conn.Control(func(fd uintptr) {
		foreground, ioctlErr = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
	}); err != nil {
		ioctlErr = err
	}
	// A process group id of 0 or 1 would address this process's own group,
	// or every process there is.
	if ioctlErr != nil || foreground <= 1 {
		slog.Debug("failed to read the terminal's foreground process group", "group", foreground, "error", ioctlErr)
		return
	}
	// The terminal can still name a group that has ended, whose number may
	// be another's by now: only a group of the shell's own session is asked.
	if sid, err := unix.Getsid(foreground); err != nil || sh.cmd.Process == nil || sid != sh.cmd.Process.Pid {
		return
	}
	if err := syscall.Kill(-foreground, syscall.SIGWINCH); err != nil {
		slog.Debug("failed to ask the terminal's foreground process group to redraw", "error", err)
	}
}
