package terminal

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/require"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/runtime"
	ipc "github.com/mordilloSan/LinuxIO/backend/common/ipc/relay"
	"github.com/mordilloSan/LinuxIO/backend/common/session"
)

const shellTestWait = 10 * time.Second

// scriptedShells are kept shells that run script with sh on a PTY.
func scriptedShells(t *testing.T, script string) *shells {
	t.Helper()
	k := newShells()
	k.start = func(ctx context.Context, _ session.User, cols, rows int) (*exec.Cmd, *os.File, error) {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: safeUint16(cols), Rows: safeUint16(rows)})
		return cmd, ptmx, err
	}
	// Whatever a test leaves running ends with it.
	t.Cleanup(func() {
		k.mu.Lock()
		left := make([]*shell, 0, len(k.byID))
		for _, sh := range k.byID {
			left = append(left, sh)
		}
		k.mu.Unlock()
		for _, sh := range left {
			sh.end()
		}
	})
	return k
}

// page is the browser's end of one terminal stream.
type page struct {
	t      *testing.T
	conn   net.Conn
	frames chan *ipc.StreamFrame
	done   chan error
}

func openPage(t *testing.T, k *shells, id string) *page {
	t.Helper()
	client, server := net.Pipe()
	p := &page{t: t, conn: client, frames: make(chan *ipc.StreamFrame, 1024), done: make(chan error, 1)}
	rt := runtime.Runtime{Session: &session.Session{SessionID: "shells-test"}}
	go func() {
		defer server.Close()
		p.done <- k.open(context.Background(), rt, server, apischema.TerminalOpenRequest{Cols: 80, Rows: 24, ID: id})
	}()
	go func() {
		defer close(p.frames)
		for {
			frame, err := ipc.ReadRelayFrame(client)
			if err != nil {
				return
			}
			p.frames <- frame
		}
	}()
	t.Cleanup(func() { _ = client.Close() })
	return p
}

// next is the stream's next frame, or nil when the stream has ended.
func (p *page) next() *ipc.StreamFrame {
	p.t.Helper()
	select {
	case frame := <-p.frames:
		return frame
	case <-time.After(shellTestWait):
		p.t.Fatal("no frame from the terminal stream")
		return nil
	}
}

// output reads data frames until they hold want, and returns all it read.
func (p *page) output(want string) string {
	p.t.Helper()
	var got bytes.Buffer
	for !strings.Contains(got.String(), want) {
		frame := p.next()
		if frame == nil {
			p.t.Fatalf("the stream ended before %q, after %q", want, got.String())
		}
		if frame.Opcode == ipc.OpStreamData {
			got.Write(frame.Payload)
		}
	}
	return got.String()
}

// notice reads frames up to the end of the stream and returns the notice the
// bridge gave for closing it, or "" when it gave none.
func (p *page) notice() string {
	p.t.Helper()
	var mark noticeMark
	for frame := p.next(); frame != nil; frame = p.next() {
		if frame.Opcode == ipc.OpStreamProgress {
			require.NoError(p.t, json.Unmarshal(frame.Payload, &mark))
		}
	}
	return mark.Notice
}

// replayMarkIs reads the next frame as a replay mark.
func (p *page) replayMarkIs(want bool) {
	p.t.Helper()
	frame := p.next()
	require.NotNil(p.t, frame)
	require.Equal(p.t, ipc.OpStreamProgress, frame.Opcode)
	var mark replayMark
	require.NoError(p.t, json.Unmarshal(frame.Payload, &mark))
	require.Equal(p.t, want, mark.Replay)
}

func (p *page) types(text string) {
	p.t.Helper()
	require.NoError(p.t, ipc.WriteRelayFrame(p.conn, &ipc.StreamFrame{Opcode: ipc.OpStreamData, StreamID: 1, Payload: []byte(text)}))
}

// ends waits for the stream's handler to return.
func (p *page) ends() error {
	p.t.Helper()
	select {
	case err := <-p.done:
		return err
	case <-time.After(shellTestWait):
		p.t.Fatal("the terminal stream's handler did not return")
		return nil
	}
}

func (k *shells) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.byID)
}

func requireNoShells(t *testing.T, k *shells) {
	t.Helper()
	require.Eventually(t, func() bool { return k.count() == 0 }, shellTestWait, 10*time.Millisecond)
}

func TestKeptShellIsFoundAgainWithItsEarlierOutput(t *testing.T) {
	k := scriptedShells(t, "echo started-$$; exec cat")

	first := openPage(t, k, "tab-1")
	started := strings.TrimSpace(first.output("\n"))
	require.True(t, strings.HasPrefix(started, "started-"), started)

	// The page reloads: its stream goes away with no close frame.
	require.NoError(t, first.conn.Close())
	require.NoError(t, first.ends())
	require.Equal(t, 1, k.count())

	// The same shell, by its pid, and what it printed between the marks.
	second := openPage(t, k, "tab-1")
	second.replayMarkIs(true)
	require.Contains(t, second.output("\n"), started)
	second.replayMarkIs(false)

	// It is live: cat gives back what the page types.
	second.types("ping\n")
	second.output("ping")
}

func TestKeptShellGoesToTheNewestPage(t *testing.T) {
	k := scriptedShells(t, "echo started; exec cat")

	first := openPage(t, k, "tab-1")
	first.output("started")

	// A second page asks for the shell while the first still has it.
	second := openPage(t, k, "tab-1")
	second.replayMarkIs(true)
	second.output("started")
	second.replayMarkIs(false)

	// The first is told why and closed, and the shell goes on for the second.
	require.Equal(t, noticeTaken, first.notice())
	require.NoError(t, first.ends())
	require.Equal(t, 1, k.count())
	second.types("still here\n")
	second.output("still here")
}

func TestKeptShellEndsWhenThePageClosesItsStream(t *testing.T) {
	k := scriptedShells(t, "echo started; exec cat")

	p := openPage(t, k, "tab-1")
	p.output("started")
	// Reset terminal: a close frame, not a lost connection.
	require.NoError(t, ipc.WriteStreamClose(p.conn, 1))
	require.NoError(t, p.ends())
	requireNoShells(t, k)
}

func TestKeptShellThatExitsClosesItsPageAndIsForgotten(t *testing.T) {
	k := scriptedShells(t, "echo bye")

	p := openPage(t, k, "tab-1")
	p.output("bye")
	for frame := p.next(); frame != nil && frame.Opcode != ipc.OpStreamClose; frame = p.next() {
	}
	require.NoError(t, p.ends())
	requireNoShells(t, k)

	// The id is free: the next open starts a shell, with nothing to replay.
	again := openPage(t, k, "tab-1")
	require.Equal(t, ipc.OpStreamData, again.next().Opcode)
}

func TestKeptShellNobodyComesBackForEnds(t *testing.T) {
	k := scriptedShells(t, "echo started; exec cat")
	k.lifetime = 50 * time.Millisecond

	p := openPage(t, k, "tab-1")
	p.output("started")
	require.NoError(t, p.conn.Close())
	require.NoError(t, p.ends())
	requireNoShells(t, k)
}

func TestKeptShellsAreBoundedAndTakeOnlyAPlainID(t *testing.T) {
	k := scriptedShells(t, "echo started; exec cat")
	k.limit = 1

	first := openPage(t, k, "tab-1")
	first.output("started")
	// A page has every shell: there is none to give up, and the page that
	// asks is told so.
	refused := openPage(t, k, "tab-2")
	require.Equal(t, noticeFull, refused.notice())
	require.ErrorIs(t, refused.ends(), bridgeipc.ErrConflict)

	for _, id := range []string{"../etc", "a b", strings.Repeat("a", 65)} {
		require.ErrorIs(t, openPage(t, k, id).ends(), bridgeipc.ErrInvalidArgs, id)
	}
	require.Equal(t, 1, k.count())

	// A shell nobody has gives its place to the one a page asks for.
	require.NoError(t, first.conn.Close())
	require.NoError(t, first.ends())
	openPage(t, k, "tab-2").output("started")
	require.Eventually(t, func() bool {
		k.mu.Lock()
		defer k.mu.Unlock()
		return len(k.byID) == 1 && k.byID["tab-2"] != nil
	}, shellTestWait, 10*time.Millisecond)
}

func TestReplayStartsOnALineAndRestoresModesSetBeforeIt(t *testing.T) {
	sh := &shell{modes: newModes()}
	require.Nil(t, sh.replay())

	// A full-screen program started, then printed more than is recorded.
	sh.record([]byte("\x1b[?1049h\x1b[?1h"))
	line := strings.Repeat("x", 99) + "\n"
	for range (historyBytes + 2*historySlack) / len(line) {
		sh.record([]byte(line))
	}
	// Its last line, with bracketed paste on, is in the record.
	sh.record([]byte("\x1b[?2004htail"))

	replay := string(sh.replay())
	require.LessOrEqual(t, len(replay), historyBytes+historySlack+64)
	// The modes set before the record began come first, then the record
	// from the start of a line, not from the byte it was cut at.
	require.True(t, strings.HasPrefix(replay, "\x1b[?1049h\x1b[?1h"+line), replay[:40])
	// It ends as the output did, so what the shell prints next follows on;
	// the mode set in it is not repeated.
	require.True(t, strings.HasSuffix(replay, line+"\x1b[?2004htail"), replay[len(replay)-40:])
	require.Equal(t, 1, strings.Count(replay, "\x1b[?2004h"))
}

func TestWholeFromDropsTheCutStartOfARecord(t *testing.T) {
	// To the next line when there is one.
	require.Equal(t, "next", string(wholeFrom([]byte("31mcut\nnext"))))
	// A progress line has none: to its next carriage return or sequence.
	require.Equal(t, "\r 50%", string(wholeFrom([]byte("31m 49%\r 50%"))))
	require.Equal(t, "\x1b[0mdone", string(wholeFrom([]byte("1mbold\x1b[0mdone"))))
	// Or past the rest of a character: the last two bytes of "é€".
	require.Equal(t, "x", string(wholeFrom([]byte("\x82\xacx"))))
}
