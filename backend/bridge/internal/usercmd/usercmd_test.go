package usercmd

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mordilloSan/LinuxIO/backend/common/session"
)

func TestLoginShellArgvPassesArgumentsPositionally(t *testing.T) {
	argv := LoginShellArgv(session.User{Username: "linuxio-no-such-user"}, "npx", []string{"pkg", "--acp"}, []string{"--cli", "auth login"})
	require.Len(t, argv, 10)
	require.Equal(t, fallbackShell(), argv[0])
	// Interactive AND login: ~/.bashrc returns early for non-interactive
	// shells, and that is where nvm-style version managers put themselves.
	require.Equal(t, []string{"-i", "-l", "-c", `exec "$0" "$@"`, "npx", "pkg", "--acp", "--cli", "auth login"}, argv[1:])
}

// usePasswd points the package at a passwd file holding one line per name,
// each with the given shell.
func usePasswd(t *testing.T, shells map[string]string) {
	t.Helper()
	var lines strings.Builder
	for name, shell := range shells {
		lines.WriteString(name + ":x:1000:1000::/home/" + name + ":" + shell + "\n")
	}
	file := filepath.Join(t.TempDir(), "passwd")
	require.NoError(t, os.WriteFile(file, []byte(lines.String()), 0o600))
	previous := passwdFile
	passwdFile = file
	t.Cleanup(func() { passwdFile = previous })
}

func writeShell(t *testing.T, name, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
	return path
}

func TestShellIsTheUsersOwnWhenItTakesLogins(t *testing.T) {
	zsh := writeShell(t, "zsh", "#!/bin/sh\n")
	fish := writeShell(t, "fish", "#!/bin/sh\n")
	dash := writeShell(t, "dash", "#!/bin/sh\n")
	usePasswd(t, map[string]string{
		"zed":     zsh,
		"fisher":  fish,
		"plain":   dash,
		"service": "/usr/sbin/nologin",
		"denied":  "/bin/false",
		"removed": "/nonexistent/zsh",
		"unset":   "",
	})

	require.Equal(t, zsh, Shell(session.User{Username: "zed"}))
	require.Equal(t, zsh, scriptShell(session.User{Username: "zed"}))

	// fish is the terminal's shell, and no shell for a POSIX snippet.
	require.Equal(t, fish, Shell(session.User{Username: "fisher"}))
	require.Equal(t, fallbackShell(), scriptShell(session.User{Username: "fisher"}))

	// dash reads no ~/.bashrc, where version managers put their PATH: the
	// snippets keep bash for such an account.
	require.Equal(t, dash, Shell(session.User{Username: "plain"}))
	require.Equal(t, fallbackShell(), scriptShell(session.User{Username: "plain"}))

	for _, name := range []string{"service", "denied", "removed", "unset", "not-in-the-file"} {
		require.Equal(t, fallbackShell(), Shell(session.User{Username: name}), name)
	}
	require.True(t, filepath.IsAbs(fallbackShell()))
}

func TestGroupsOfListsTheUsersGroups(t *testing.T) {
	u, err := user.Current()
	require.NoError(t, err)
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		t.Skipf("non-numeric uid %q", u.Uid)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		t.Skipf("non-numeric gid %q", u.Gid)
	}
	groups, err := groupsOf(session.User{Username: u.Username, UID: uint32(uid)})
	require.NoError(t, err)
	require.Contains(t, groups, uint32(gid))

	// The name is another account's now: its groups are not the session's.
	_, err = groupsOf(session.User{Username: u.Username, UID: uint32(uid) + 1})
	require.Error(t, err)

	_, err = groupsOf(session.User{Username: "linuxio-no-such-user"})
	require.Error(t, err)
}

func TestProbeLoginShellFindsCommandsOnTheUsersPath(t *testing.T) {
	u, err := user.Current()
	require.NoError(t, err)
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		t.Skipf("non-numeric uid %q", u.Uid)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		t.Skipf("non-numeric gid %q", u.Gid)
	}
	me := session.User{Username: u.Username, UID: uint32(uid), GID: uint32(gid)}

	path, err := Path(context.Background(), me)
	require.NoError(t, err)
	require.Contains(t, path, "/usr/bin")

	require.NoError(t, ProbeLoginShell(context.Background(), me, "sh"))

	err = ProbeLoginShell(context.Background(), me, "linuxio-definitely-missing-command")
	require.Error(t, err)
	require.Contains(t, err.Error(), "linuxio-definitely-missing-command")

	err = ProbeLoginShell(context.Background(), session.User{Username: "linuxio-no-such-user"}, "sh")
	require.Error(t, err)

	// What a start-up file prints before the PATH, or a logout file after
	// it, is not part of it.
	usePasswd(t, map[string]string{
		u.Username: writeShell(t, "zsh", "#!/bin/sh\necho 'update available'\n/bin/sh \"$@\"\necho bye\n"),
	})
	noisy, err := Path(context.Background(), me)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(noisy, "/"), noisy)
	require.Contains(t, noisy, "/usr/bin")
	require.NotContains(t, noisy, "update available")
	require.NotContains(t, noisy, "bye")

	// A cancelled caller is reported as cancelled, not as a killed shell: the
	// router logs the first as "route canceled" and the second as a failure.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Path(canceled, me)
	require.ErrorIs(t, err, context.Canceled)
}

func TestLookPathIn(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "tool")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n"), 0o700))

	found, err := LookPathIn(dir+":/nonexistent", "tool")
	require.NoError(t, err)
	require.Equal(t, script, found)

	_, err = LookPathIn("/nonexistent", "tool")
	require.Error(t, err)

	// A command given with a slash is used as is, like exec.LookPath.
	found, err = LookPathIn("/nonexistent", script)
	require.NoError(t, err)
	require.Equal(t, script, found)
}
