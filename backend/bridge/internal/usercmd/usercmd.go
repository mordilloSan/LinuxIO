// Package usercmd builds commands that run as the session user inside that
// user's login environment. The terminal, assistant and package handlers all
// spawn through it so the credential switch and PATH resolution exist once.
package usercmd

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/userconfig"
	"github.com/mordilloSan/LinuxIO/backend/common/session"
)

const probeTimeout = 5 * time.Second

// passwdFile is a seam for tests.
var passwdFile = "/etc/passwd"

// scriptShells take the `-i -l -c` snippets Path and LoginShellArgv run and
// read a start-up file of their own when interactive (~/.bashrc, ~/.zshrc),
// which is where version managers add themselves to the PATH. An account
// whose shell is sh or dash keeps bash for them, as before.
var scriptShells = []string{"bash", "zsh"}

// pathMark starts the line the PATH probe prints, so it is found among
// whatever the shell's start-up and logout files print around it.
const pathMark = "linuxio-path="

// Shell is the shell the Terminal page starts: the user's own from
// /etc/passwd when that is a program that takes logins, otherwise bash when
// it is installed, otherwise sh.
func Shell(u session.User) string {
	if shell := passwdShell(u.Username); shell != "" {
		return shell
	}
	return fallbackShell()
}

func fallbackShell() string {
	for _, name := range []string{"bash", "sh"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return "/bin/sh"
}

// scriptShell is Shell when it is one of scriptShells, so a PATH set in
// ~/.zshrc is the one found; any other shell (sh, or one with a syntax of
// its own such as fish) is used by the Terminal page only.
func scriptShell(u session.User) string {
	if shell := Shell(u); slices.Contains(scriptShells, filepath.Base(shell)) {
		return shell
	}
	return fallbackShell()
}

// passwdShell is the user's shell in /etc/passwd, or "" when the file has no
// line for the user (an LDAP or SSSD account), or the line names no program
// or one that refuses logins.
func passwdShell(username string) string {
	data, err := os.ReadFile(passwdFile)
	if err != nil {
		slog.Warn("failed to read the passwd file for the user's shell", "error", err)
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) != 7 || fields[0] != username {
			continue
		}
		shell := fields[6]
		if base := filepath.Base(shell); base == "nologin" || base == "false" {
			return ""
		}
		if !filepath.IsAbs(shell) || isExecutable(shell) != nil {
			return ""
		}
		return shell
	}
	return ""
}

// LoginShellArgv runs command through the user's interactive login shell so
// `npx` resolves on the user's own PATH, as it would in the Terminal page.
// Interactive matters: ~/.bashrc returns early for non-interactive shells,
// and that is where nvm-style version managers add themselves. The command
// and arguments are passed positionally to `exec "$0" "$@"`; nothing is
// interpolated into the shell script. Only used where a PTY is attached;
// pipe-based spawns use Path instead to keep bash's job-control warnings out
// of the child's stderr.
func LoginShellArgv(u session.User, command string, args, extra []string) []string {
	argv := []string{scriptShell(u), "-i", "-l", "-c", `exec "$0" "$@"`, command}
	argv = append(argv, args...)
	return append(argv, slices.Clone(extra)...)
}

// Path returns the PATH the user's interactive login shell ends up with,
// evaluated as that user. Stdin is /dev/null and stderr is discarded, so the
// "no job control" warnings bash prints without a tty never reach a caller.
func Path(ctx context.Context, u session.User) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	// The PATH goes on a marked line of its own: what a start-up file prints
	// before it (a greeting, an update notice) or a logout file after it must
	// not become part of it.
	cmd, err := Command(ctx, u, scriptShell(u), "-i", "-l", "-c", `printf '\n`+pathMark+`%s\n' "$PATH"`)
	if err != nil {
		return "", err
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		// A caller that gave up, or the timeout, is the reason the shell was
		// killed: report that, so a cancelled request is not logged as a
		// failed one.
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		return "", fmt.Errorf("read %s's login-shell PATH: %w", u.Username, err)
	}
	_, marked, _ := strings.Cut(stdout.String(), "\n"+pathMark)
	path, _, _ := strings.Cut(marked, "\n")
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("%s's login shell reported an empty PATH", u.Username)
	}
	return path, nil
}

// Command builds a command that runs as u in u's home directory, in its own
// session, with HOME, USER and LOGNAME set for u. Credentials are only
// switched when the bridge runs as root, to the user's and the user's groups.
func Command(ctx context.Context, u session.User, name string, args ...string) (*exec.Cmd, error) {
	home, err := userconfig.Homedir(u.Username)
	if err != nil {
		return nil, fmt.Errorf("resolve %s's home directory: %w", u.Username, err)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "HOME="+home, "USER="+u.Username, "LOGNAME="+u.Username)
	// logind makes this folder for the PAM session linuxio-auth opens. A root
	// bridge has no XDG_RUNTIME_DIR of its own to hand down, and without one
	// `systemctl --user` and rootless containers find no user bus.
	runtimeDir := "/run/user/" + strconv.FormatUint(uint64(u.UID), 10)
	if info, statErr := os.Stat(runtimeDir); statErr == nil && info.IsDir() {
		cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+runtimeDir)
	}
	sysAttr := &syscall.SysProcAttr{Setsid: true}
	if os.Geteuid() == 0 {
		groups, err := groupsOf(u)
		if err != nil {
			return nil, err
		}
		sysAttr.Credential = &syscall.Credential{Uid: u.UID, Gid: u.GID, Groups: groups}
	}
	cmd.SysProcAttr = sysAttr
	return cmd, nil
}

// groupsOf is the user's group list, as initgroups sets it at a login. A
// Credential without one starts the process in no supplementary group at
// all, so files the user reaches through a group would be refused. The list
// is looked up by name, so a name that now belongs to another uid (an account
// deleted and made again during the session) is refused: its groups are not
// this session's.
func groupsOf(u session.User) ([]uint32, error) {
	username := u.Username
	account, err := user.Lookup(username)
	if err != nil {
		return nil, fmt.Errorf("look up %s's groups: %w", username, err)
	}
	if account.Uid != strconv.FormatUint(uint64(u.UID), 10) {
		return nil, fmt.Errorf("%s is uid %s now, not the session's %d", username, account.Uid, u.UID)
	}
	ids, err := account.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("read %s's groups: %w", username, err)
	}
	groups := make([]uint32, 0, len(ids))
	for _, id := range ids {
		gid, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("read %s's group %q: %w", username, id, err)
		}
		groups = append(groups, uint32(gid))
	}
	return groups, nil
}

// LookPathIn is exec.LookPath against an explicit PATH value. A command that
// contains a slash is used as given.
func LookPathIn(path, command string) (string, error) {
	if strings.Contains(command, "/") {
		if err := isExecutable(command); err != nil {
			return "", err
		}
		return command, nil
	}
	for dir := range strings.SplitSeq(path, ":") {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, command)
		if isExecutable(candidate) == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s not found on PATH", command)
}

func isExecutable(file string) error {
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", file)
	}
	return nil
}

// ProbeLoginShell reports whether command resolves on the user's own PATH as
// their interactive login shell sees it, which is also how agents are run.
func ProbeLoginShell(ctx context.Context, u session.User, command string) error {
	path, err := Path(ctx, u)
	if err != nil {
		return fmt.Errorf("probe %s: %w", command, err)
	}
	if _, err := LookPathIn(path, command); err != nil {
		return fmt.Errorf("%s not found on %s's login-shell PATH", command, u.Username)
	}
	return nil
}
