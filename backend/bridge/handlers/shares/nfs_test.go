package shares

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/linksafe"
)

// useTempExports points exportsFile at a fresh temporary file, stubs the
// availability gate and exportfs reload, and returns the file path.
func useTempExports(t *testing.T, initial string) string {
	t.Helper()
	origFile, origLock, origAvail, origApply := exportsFile, confLockFile, nfsServerAvailable, applyNFSExports
	t.Cleanup(func() {
		exportsFile, confLockFile, nfsServerAvailable, applyNFSExports = origFile, origLock, origAvail, origApply
	})

	dir := t.TempDir()
	exportsFile, confLockFile = filepath.Join(dir, "exports"), filepath.Join(dir, "lock")
	nfsServerAvailable = func() (bool, error) { return true, nil }
	applyNFSExports = func(context.Context) error { return nil }
	if initial != "" {
		require.NoError(t, os.WriteFile(exportsFile, []byte(initial), 0o644))
	}
	return exportsFile
}

var localClient = []apischema.NFSClient{{Host: "10.0.0.0/24", Options: []string{"rw", "sync", "anonuid=1000"}}}

func TestCreateNFSShareDirectoryIsWorldTraversableDespiteUmask(t *testing.T) {
	useTempExports(t, "")
	oldUmask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldUmask) })

	dir := filepath.Join(t.TempDir(), "share")
	require.NoError(t, CreateNFSShare(context.Background(), dir, localClient))

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}

func TestMkdirShareDirChmodsEveryCreatedLevel(t *testing.T) {
	oldUmask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldUmask) })

	root := t.TempDir()
	require.NoError(t, os.Chmod(root, 0o700))
	parent := filepath.Join(root, "shares")
	dir := filepath.Join(parent, "public")
	require.NoError(t, mkdirShareDir(dir))

	for _, d := range []string{parent, dir} {
		info, err := os.Stat(d)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o755), info.Mode().Perm(), d)
	}
	info, err := os.Stat(root)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "existing parent keeps its mode")
}

// A root bridge makes a share's missing folders without following a symlink
// in a folder anyone but root can write: a local user who may write a folder
// on the path could have put one at a name the share is about to make. The
// refusal names where the link points, and nothing is made there. Without
// root every folder of the test is such a folder.
func TestMkdirShareDirNeverGoesThroughALinkAUserCouldPlant(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root the test's folders are root's, whose links are followed")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	victim, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	link := filepath.Join(base, "shares")
	require.NoError(t, os.Symlink(victim, link))

	err = mkdirShareDirFor(filepath.Join(link, "public"), linksafe.Owner{Set: true})
	require.ErrorIs(t, err, bridgeipc.ErrForbidden)
	require.ErrorContains(t, err, link+" is a link to "+victim)

	// The same link put at the name after the walk, between the check and
	// the mkdirat, is not entered either.
	parent, err := os.Open(base)
	require.NoError(t, err)
	defer parent.Close()
	require.NoError(t, os.Symlink(victim, filepath.Join(base, "late")))
	_, err = mkdirShareDirAt(parent, "late")
	require.Error(t, err)

	entries, err := os.ReadDir(victim)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A link in a folder only root can write is root's own, so the walk follows
// it: /bin -> usr/bin on a merged /usr.
func TestMkdirShareDirFollowsALinkInARootFolder(t *testing.T) {
	if info, err := os.Lstat("/bin"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Skip("/bin is not a link on this host")
	}
	require.NoError(t, mkdirShareDirFor("/bin", linksafe.Owner{Set: true}))
}

// Between mkdirat and openat whoever may write the parent can put another
// folder at the name; only one that is still empty, as a new folder is, gets
// the share's mode.
func TestChmodFreshDirLeavesAFolderWithEntries(t *testing.T) {
	oldUmask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldUmask) })
	base := t.TempDir()
	empty, full := filepath.Join(base, "empty"), filepath.Join(base, "full")
	require.NoError(t, os.Mkdir(empty, 0o700))
	require.NoError(t, os.Mkdir(full, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(full, "theirs"), nil, 0o600))

	for path, want := range map[string]os.FileMode{empty: 0o755, full: 0o700} {
		dir, err := os.Open(path)
		require.NoError(t, err)
		require.NoError(t, chmodFreshDir(dir, 0o755), path)
		require.NoError(t, dir.Close())
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, want, info.Mode().Perm(), path)
	}
}

func TestCreateNFSShareAppendsOnFreshLine(t *testing.T) {
	file := useTempExports(t, "/srv/a\t*(ro)")

	require.NoError(t, CreateNFSShare(context.Background(), filepath.Join(t.TempDir(), "b"), localClient))

	data, err := os.ReadFile(file)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	require.Len(t, lines, 2)
	assert.Equal(t, "/srv/a\t*(ro)", lines[0])
}

func TestAppendToConfFileConcurrentKeepsEveryLine(t *testing.T) {
	path := useTempExports(t, "")

	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			assert.NoError(t, appendToConfFile(context.Background(), path, fmt.Sprintf("/srv/%d\n", i)))
		})
	}
	wg.Wait()

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, n, strings.Count(string(content), "\n"))
}

func TestNFSShareRewriteKeepsOtherLines(t *testing.T) {
	file := useTempExports(t, "# keep\n/srv/a\t*(ro)\n/srv/b\t*(ro)\n")

	require.NoError(t, UpdateNFSShare(context.Background(), "/srv/a", localClient))
	require.NoError(t, DeleteNFSShare(context.Background(), "/srv/b"))

	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "# keep\n/srv/a\t10.0.0.0/24(rw,sync,anonuid=1000)\n", string(data))
}

func TestNFSShareRejectsUnsafeInput(t *testing.T) {
	file := useTempExports(t, "/srv/x\t*(ro)\n")
	root := t.TempDir()

	tests := []struct {
		name    string
		path    string
		clients []apischema.NFSClient
	}{
		{"no clients", root + "/a", nil},
		{"host with space", root + "/a", []apischema.NFSClient{{Host: "a (rw) /etc *"}}},
		{"host with newline", root + "/a", []apischema.NFSClient{{Host: "a\n/etc"}}},
		{"option with newline", root + "/a", []apischema.NFSClient{{Host: "a", Options: []string{"rw\n/etc *"}}}},
		{"root path", "/", localClient},
		{"root via dotdot", "/a/..", localClient},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Error(t, CreateNFSShare(context.Background(), tt.path, tt.clients))
			require.Error(t, UpdateNFSShare(context.Background(), tt.path, tt.clients), "update")
		})
	}

	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "/srv/x\t*(ro)\n", string(data))
}

func TestCreateNFSShareDuplicateCheckUsesCleanedPath(t *testing.T) {
	file := useTempExports(t, "/srv/x/\t*(ro)\n")

	for _, path := range []string{"/srv/x", "/srv/x/", "/srv//x"} {
		require.Error(t, CreateNFSShare(context.Background(), path, localClient), path)
	}

	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "/srv/x/\t*(ro)\n", string(data))
}

func TestReviveMountDaemonStartsItOnlyBesideARunningServer(t *testing.T) {
	origState, origStart := nfsUnitState, nfsStartUnit
	t.Cleanup(func() { nfsUnitState, nfsStartUnit = origState, origStart })
	noBus := errors.New("no bus")
	for _, tc := range []struct {
		name                 string
		server, mountd       string
		serverErr, mountdErr error
		startErr             error
		want                 []string
	}{
		{name: "the daemon ended beside a running server", server: "active", mountd: "inactive", want: []string{nfsMountdUnit}},
		{name: "the daemon failed beside a running server", server: "active", mountd: "failed", want: []string{nfsMountdUnit}},
		{name: "a start that fails is logged, not returned", server: "active", mountd: "inactive", startErr: errors.New("masked"), want: []string{nfsMountdUnit}},
		{name: "the daemon runs", server: "active", mountd: "active"},
		{name: "the daemon is starting", server: "active", mountd: "activating"},
		{name: "the server does not run", server: "inactive", mountd: "inactive"},
		{name: "the server's state cannot be read", serverErr: noBus, mountd: "inactive"},
		{name: "the daemon's state cannot be read", server: "active", mountdErr: noBus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var started []string
			nfsUnitState = func(_ context.Context, unit string) (string, error) {
				if unit == nfsServerUnit {
					return tc.server, tc.serverErr
				}
				return tc.mountd, tc.mountdErr
			}
			nfsStartUnit = func(_ context.Context, unit string) error {
				started = append(started, unit)
				return tc.startErr
			}
			reviveMountDaemon(t.Context())
			require.Equal(t, tc.want, started)
		})
	}
}
