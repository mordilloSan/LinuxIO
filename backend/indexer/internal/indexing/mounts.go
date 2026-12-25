package indexing

import (
	"bufio"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mordilloSan/LinuxIO/backend/common/octalescape"
	indexerapi "github.com/mordilloSan/LinuxIO/backend/indexer/api"
)

// loadMountPointsFn is swappable in tests.
var loadMountPointsFn = loadMountPoints

// loadMountPoints reads /proc/self/mountinfo and returns the paths the walk
// may leave out (readMountPoints).
func loadMountPoints() map[string]string {
	if runtime.GOOS != "linux" {
		return map[string]string{}
	}

	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		slog.Warn("unable to read mountinfo", "error", err)
		return map[string]string{}
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			slog.Warn("unable to close mountinfo file", "error", closeErr)
		}
	}()
	return readMountPoints(file)
}

// readMountPoints returns the paths the walk may leave out, from the lines of
// a mountinfo: the mount points of network and iSCSI filesystems and of
// containers' overlays, keyed to their filesystem type, and the snapshot
// folder of every btrfs top level mounted, keyed to snapshotFolder.
func readMountPoints(mountinfo io.Reader) map[string]string {
	mounts := make(map[string]string)
	scanner := bufio.NewScanner(mountinfo)
	for scanner.Scan() {
		mountPoint, root, fsType, source, options, ok := parseMountInfo(scanner.Text())
		if !ok {
			continue
		}
		if fsType == overlayFSType {
			if isContainerOverlay(mountPoint, options) {
				mounts[mountPoint] = fsType
			}
			continue
		}
		if indexerapi.ExternalFilesystem(fsType, source) {
			mounts[mountPoint] = fsType
		}
		// The top level itself: a subvolume or a folder of the pool
		// mounted here has another root, and no snapshots in that folder.
		if fsType == btrfsFSType && root == "/" {
			mounts[filepath.Join(mountPoint, snapshotFolder)] = snapshotFolder
		}
	}
	if err := scanner.Err(); err != nil {
		slog.Warn("error while scanning mountinfo", "error", err)
	}
	return mounts
}

// parseMountInfo reads one line of a mountinfo. root is the folder of the
// filesystem that is mounted, "/" for the whole of it.
func parseMountInfo(line string) (mountPoint, root, fsType, source, options string, ok bool) {
	parts := strings.Split(line, " - ")
	if len(parts) != 2 {
		return "", "", "", "", "", false
	}

	pre := strings.Fields(parts[0])
	post := strings.Fields(parts[1])
	if len(pre) < 5 || len(post) < 2 {
		return "", "", "", "", "", false
	}
	// The filesystem's own options, where an overlay names its folders.
	if len(post) > 2 {
		options = octalescape.Unescape(post[2])
	}

	mountPoint = filepath.Clean(octalescape.Unescape(pre[4]))
	root = octalescape.Unescape(pre[3])
	fsType = strings.ToLower(post[0])
	source = strings.ToLower(post[1])
	return mountPoint, root, fsType, source, options, true
}
