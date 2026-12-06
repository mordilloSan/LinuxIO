package hostcheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mordilloSan/LinuxIO/backend/common/alerts"
	"github.com/mordilloSan/LinuxIO/backend/common/octalescape"
)

// filesystemLevels: a notice at 85%, a warning at 90%, an alert at 95%. One
// point under the level it is at lowers it, and under 84% clears it.
var (
	filesystemLevels     = []level{{raise: 85, clear: 84}, {raise: 90, clear: 89}, {raise: 95, clear: 94}}
	filesystemSeverities = []string{alerts.SeverityInfo, alerts.SeverityWarning, alerts.SeverityError}
)

// Filesystem raises an alert for a mounted filesystem whose space or inodes
// are 85%, 90% or 95% used. It looks only at writable filesystems on a block
// device, as the kernel numbers them: not tmpfs, overlays or network
// filesystems, not the read-only images of snaps and installers, and not
// btrfs, whose pools the btrfs health check watches.
var Filesystem = Check{ID: alerts.CheckFilesystem, Interval: 5 * time.Minute, Run: runFilesystem}

// mount is one filesystem of the mount table.
type mount struct {
	device     string // major:minor
	mountPoint string
	source     string
}

// usage is how full a filesystem is, in percent; inodes is 0 for a
// filesystem that counts none.
type usage struct{ space, inodes float64 }

// readUsage is swapped by tests.
var readUsage = statUsage

// statUsage reads the usage of the filesystem mounted at m through one
// handle, and reports false when the path no longer holds that filesystem:
// unmounted since, mounted over, or a folder on its way swapped for a link.
func statUsage(m mount) (usage, bool, error) {
	fd, err := unix.Open(m.mountPoint, unix.O_PATH|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) {
		return usage{}, false, nil
	}
	if err != nil {
		return usage{}, false, fmt.Errorf("open %s: %w", m.mountPoint, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return usage{}, false, fmt.Errorf("stat %s: %w", m.mountPoint, err)
	}
	if fmt.Sprintf("%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev)) != m.device {
		return usage{}, false, nil
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return usage{}, false, fmt.Errorf("statfs %s: %w", m.mountPoint, err)
	}
	// As df counts: the blocks root keeps in reserve are not free.
	used := fs.Blocks - fs.Bfree
	return usage{space: percent(used, used+fs.Bavail), inodes: percent(fs.Files-fs.Ffree, fs.Files)}, true, nil
}

func runFilesystem(_ context.Context, env *Env) ([]alerts.Observation, error) {
	mounts, err := readMounts(env.Root)
	if err != nil {
		return nil, err
	}
	var out []alerts.Observation
	for _, m := range mounts {
		use, ok, err := readUsage(m)
		// By where it is mounted, which a reboot keeps and a device number
		// does not; no mount point is "inodes:/...", since each starts at /.
		key, inodesKey := m.mountPoint, "inodes:"+m.mountPoint
		if err != nil {
			slog.Debug("filesystem not read, its alerts stay as they are", "mount_point", m.mountPoint, "error", err)
			out = append(out, env.unchanged(key)...)
			out = append(out, env.unchanged(inodesKey)...)
			continue
		}
		if !ok {
			continue
		}
		link := "/storage?fs=" + url.QueryEscape(m.mountPoint)
		if len(link) > alerts.MaxLinkLen {
			link = "/storage"
		}
		if l := env.level(key, use.space, filesystemLevels); l > 0 {
			out = append(out, alerts.Observation{
				Key: key, Severity: filesystemSeverities[l-1],
				Title:   fmt.Sprintf("%s is %.0f%% full", m.mountPoint, filesystemLevels[l-1].raise),
				Message: fmt.Sprintf("The filesystem on %s has less than %.0f%% of its space left.", m.source, 100-filesystemLevels[l-1].raise),
				Link:    link, OccurrenceID: strconv.Itoa(l),
			})
		}
		if l := env.level(inodesKey, use.inodes, filesystemLevels); l > 0 {
			out = append(out, alerts.Observation{
				Key: inodesKey, Severity: filesystemSeverities[l-1],
				Title:   fmt.Sprintf("%s has used %.0f%% of its inodes", m.mountPoint, filesystemLevels[l-1].raise),
				Message: fmt.Sprintf("The filesystem on %s can hold few more files, however much space is free: each file takes one inode.", m.source),
				Link:    link, OccurrenceID: strconv.Itoa(l),
			})
		}
	}
	return out, nil
}

// readMounts reads the filesystems to check from the mount table: the first
// mount of each.
func readMounts(root string) ([]mount, error) {
	data, err := os.ReadFile(filepath.Join(root, "proc/self/mountinfo"))
	if err != nil {
		return nil, fmt.Errorf("read the mount table: %w", err)
	}
	var mounts []mount
	seen := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		// ID, parent, major:minor, root, mount point, options, optional
		// fields ending at "-", then the type, the source and the
		// superblock's options.
		fields := strings.Fields(line)
		sep := slices.Index(fields, "-")
		if sep < 6 || len(fields) < sep+4 {
			continue
		}
		device, fsType := fields[2], fields[sep+1]
		switch {
		case strings.HasPrefix(device, "0:"), fsType == "btrfs", seen[device]:
			continue
		case readOnly(fields[5]) || readOnly(fields[sep+3]):
			continue
		}
		seen[device] = true
		mounts = append(mounts, mount{device: device, mountPoint: octalescape.Unescape(fields[4]), source: octalescape.Unescape(fields[sep+2])})
	}
	return mounts, nil
}

func readOnly(options string) bool {
	return slices.Contains(strings.Split(options, ","), "ro")
}
