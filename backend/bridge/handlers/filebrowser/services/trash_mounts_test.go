package services

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/fsroot"
)

// What the Trash takes on disk is asked for from every folder the file
// browser shows, so the look for trashes stays off a mount that may not
// answer (a network filesystem) and off an automount point nothing is
// mounted on, which looking would mount.
func TestLocalMountPointsLeaveOutNetworkMountsAndIdleAutomounts(t *testing.T) {
	mountinfo := strings.Join([]string{
		`22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw`,
		`40 22 0:35 / /mnt/nas rw,relatime shared:20 - nfs4 nas:/export rw`,
		`41 22 0:36 / /mnt/share rw,relatime shared:21 - cifs //nas/share rw`,
		`42 22 0:37 / /mnt/idle rw,relatime shared:22 - autofs systemd-1 rw`,
		// An automount point with its disk mounted on it: the disk decides.
		`43 22 0:38 / /mnt/disk rw,relatime shared:23 - autofs systemd-1 rw`,
		`44 43 8:17 / /mnt/disk rw,relatime shared:24 - ext4 /dev/sdb1 rw`,
		// And one with a network share mounted on it.
		`45 22 0:39 / /mnt/net rw,relatime shared:25 - autofs /etc/auto.net rw`,
		`46 45 0:40 / /mnt/net rw,relatime shared:26 - nfs nas:/net rw`,
		`47 22 0:41 / /mnt/with\040space rw,relatime - btrfs /dev/sdc rw`,
		// A disk mounted inside a network share is reached through the share.
		`48 40 8:33 / /mnt/nas/usb rw,relatime - ext4 /dev/sdd1 rw`,
		`not a mountinfo line`,
	}, "\n")

	points, away := localMountPoints(mountinfo)
	require.Equal(t, []string{"/", "/mnt/disk", "/mnt/with space"}, points)
	require.Equal(t, []string{"/mnt/nas", "/mnt/share", "/mnt/idle", "/mnt/net"}, away)
	require.True(t, under("/mnt/nas/alice/.local/share/Trash", away))
	require.False(t, under("/mnt/nasty/.Trash-1000", away))
	require.False(t, under("/home/alice/.local/share/Trash", away))
	// A server whose root is a network filesystem has no local trash.
	require.True(t, under("/home/alice/.local/share/Trash", []string{"/"}))
}

// A home on a network share: its trash is not opened, and the answer says
// that what the trashes take is not all known.
func TestTrashFilesInUseStaysOffAHomeOnANetworkMount(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	_, err = MoveToTrash(t.Context(), createTestFile(t, home, "kept.txt", []byte("data")), home, uid, gid, false)
	require.NoError(t, err)

	mounts := func(homeFS string) {
		saved := readMountinfo
		readMountinfo = func() ([]byte, error) {
			return []byte("22 1 8:2 / / rw - ext4 /dev/sda2 rw\n40 22 0:35 / " + home + " rw - " + homeFS + " rw\n"), nil
		}
		t.Cleanup(func() { readMountinfo = saved })
	}

	mounts("ext4 /dev/sdb1")
	inUse, unread, err := TrashFilesInUse(t.Context(), home, uid)
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(home, ".local/share/Trash/files")}, inUse)
	require.False(t, unread)

	mounts("nfs4 nas:/home")
	inUse, unread, err = TrashFilesInUse(t.Context(), home, uid)
	require.NoError(t, err)
	require.Empty(t, inUse)
	require.True(t, unread)
}

// Anyone can make a .Trash on a mount all may write to, such as /dev/shm. A
// link there is not followed into the mount it names; the user's own
// .Trash-<uid> beside it still counts.
func TestTrashDirsOnRefuseALinkedSharedTrash(t *testing.T) {
	root, err := fsroot.Open()
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	uid := strconv.Itoa(os.Geteuid())
	point, elsewhere := t.TempDir(), t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(elsewhere, uid), 0o700))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(point, ".Trash")))
	own := filepath.Join(point, ".Trash-"+uid)
	require.NoError(t, os.Mkdir(own, 0o700))

	require.Equal(t, []string{"/home/x/.local/share/Trash", own}, trashDirsOn(root, "/home/x", os.Geteuid(), []string{point}))

	// A real shared .Trash with the user's folder in it counts as before.
	require.NoError(t, os.Remove(filepath.Join(point, ".Trash")))
	require.NoError(t, os.MkdirAll(filepath.Join(point, ".Trash", uid), 0o700))
	require.Equal(t, []string{"/home/x/.local/share/Trash", filepath.Join(point, ".Trash", uid), own}, trashDirsOn(root, "/home/x", os.Geteuid(), []string{point}))
}
