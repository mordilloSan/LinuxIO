package terminal

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/creack/pty"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/acpagents"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/runtime"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/streamrelay"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/usercmd"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/userconfig"
	"github.com/mordilloSan/LinuxIO/backend/common/session"
)

// ptyBufSize keeps terminal output frames small so bursts stay interactive.
const ptyBufSize = 4096

// agentHome resolves the home directory agents are installed under. It is a
// seam so tests can install a fake agent outside the real home.
var agentHome = userconfig.Homedir

// HandleTerminalSession handles a yamux stream dedicated to terminal I/O.
// This bypasses result/progress JSON encoding after the JSON request envelope opens the stream.
func HandleTerminalSession(ctx context.Context, rt runtime.Runtime, stream net.Conn, req apischema.TerminalOpenRequest) error {
	sess := rt.Session
	slog.Debug("starting terminal stream", "user", sess.User.Username, "cols", req.Cols, "rows", req.Rows)

	cols, rows := initialSize(req.Cols, req.Rows)
	cmd, ptmx, err := startPTY(ctx, sess.User, req, cols, rows)
	if err != nil {
		streamrelay.WriteClose(stream)
		return err
	}

	// Either relay direction ending (or ctx) tears the session down, which
	// unblocks the other side: a dead stream must not leave the PTY relay
	// stuck in an idle read, and vice versa.
	streamrelay.Run(ctx, stream, streamrelay.Local{
		Reader:  ptmx,
		Writer:  ptmx,
		BufSize: ptyBufSize,
		Resize: func(cols, rows uint16) {
			if err := pty.Setsize(ptmx, &pty.Winsize{Cols: cols, Rows: rows}); err != nil {
				slog.Debug("failed to resize terminal PTY", "cols", cols, "rows", rows, "error", err)
			}
		},
		Teardown: func() {
			if cmd.Process != nil {
				if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP); err != nil {
					slog.Debug("failed to send SIGHUP to terminal process group", "error", err)
				}
			}
			if err := ptmx.Close(); err != nil {
				slog.Debug("failed to close terminal PTY", "error", err)
			}
		},
	})

	if err := cmd.Wait(); err != nil {
		slog.Debug("terminal process exited with error", "error", err)
	}
	return nil
}

// startPTY starts the user's login shell, or the sign-in command of the agent
// the request names, on a new PTY of the given size.
func startPTY(ctx context.Context, user session.User, req apischema.TerminalOpenRequest, cols, rows int) (*exec.Cmd, *os.File, error) {
	shellPath := usercmd.Shell(user)
	argv := []string{shellPath}
	if req.Agent != "" {
		launch, err := resolveLoginAgent(ctx, user, req.Agent)
		if err != nil {
			return nil, nil, err
		}
		// The agent's variables are set by env, after the shell's start-up
		// files have run: one that exports CLAUDE_CONFIG_DIR for the user's
		// own Claude Code would otherwise send the sign-in to a profile the
		// chat, which starts without a shell, does not read.
		agentArgv := append(slices.Clone(launch.Env), launch.Path)
		argv = usercmd.LoginShellArgv(user, "/usr/bin/env", append(agentArgv, launch.Args...), req.Args)
	}
	cmd, err := usercmd.Command(ctx, user, argv[0], argv[1:]...)
	if err != nil {
		return nil, nil, fmt.Errorf("look up terminal user %s: %w", user.Username, err)
	}
	cmd.Env = append(cmd.Env,
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
		"SHELL="+shellPath,
	)
	if req.Agent != "" {
		// CLI login flows print the URL and prompt for a code instead of
		// trying to open a browser on the server.
		cmd.Env = append(cmd.Env, "NO_BROWSER=1")
	} else {
		// A leading dash is how login(1) and sshd ask for a login shell, and
		// every shell reads it; "-l" is not a flag of all of them.
		cmd.Args[0] = "-" + filepath.Base(shellPath)
	}
	// usercmd already starts a new session and drops privileges when the
	// bridge runs as root; the PTY must also become the controlling terminal.
	cmd.SysProcAttr.Setctty = true

	// Sized before the shell starts, so it never reads a 0x0 terminal.
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: safeUint16(cols), Rows: safeUint16(rows)})
	if err != nil {
		return nil, nil, fmt.Errorf("start terminal PTY for user %s: %w", user.Username, err)
	}
	return cmd, ptmx, nil
}

// initialSize returns the requested terminal size, defaulting unset values.
func initialSize(reqCols, reqRows int) (cols, rows int) {
	cols, rows = 120, 32
	if reqCols > 0 {
		cols = reqCols
	}
	if reqRows > 0 {
		rows = reqRows
	}
	return cols, rows
}

// resolveLoginAgent resolves the installed agent whose login flow the PTY
// runs. Like the assistant relay it never installs anything: an agent that is
// unknown, not installed or missing its CLI is an error.
func resolveLoginAgent(ctx context.Context, user session.User, id string) (acpagents.Command, error) {
	if _, ok := acpagents.Lookup(id); !ok {
		return acpagents.Command{}, fmt.Errorf("terminal: unknown agent %q", id)
	}
	userPath, err := usercmd.Path(ctx, user)
	if err != nil {
		return acpagents.Command{}, fmt.Errorf("terminal: %w", err)
	}
	home, err := agentHome(user.Username)
	if err != nil {
		return acpagents.Command{}, fmt.Errorf("terminal: %w", err)
	}
	launch, err := acpagents.Launch(id, home, userPath)
	if err != nil {
		return acpagents.Command{}, fmt.Errorf("terminal: %w: %w", bridgeipc.ErrConflict, err)
	}
	// The sign-in has to land in the profile the chat reads.
	profile, err := acpagents.Profile(ctx, user, id, home)
	if err != nil {
		return acpagents.Command{}, fmt.Errorf("terminal: %w", err)
	}
	launch.Env = append(launch.Env, profile...)
	return launch, nil
}

func safeUint16(val int) uint16 {
	if val < 0 {
		return 0
	}
	if val > 65535 {
		return 65535
	}
	return uint16(val)
}
