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
	"github.com/mordilloSan/LinuxIO/backend/common/btrfs"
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
// device, as the kernel numbers them, and at btrfs pools: not tmpfs, overlays
// or network filesystems, and not the read-only images of snaps and
// installers. A pool's figure is df's, which is close to its page's: what it
// stores, of that and the room the kernel counts for more data. The btrfs
// health check watches its metadata.
var Filesystem = Check{ID: alerts.CheckFilesystem, Interval: 5 * time.Minute, Run: runFilesystem}

// mount is one filesystem of the mount table.
type mount struct {
	device     string // major:minor; "" for a btrfs pool, which has one a subvolume
	mountPoint string
	source     string
	// key is what the alert is about by a name a reboot keeps: the mount
	// point, or a pool's UUID, which every mount of the pool shares.
	key  string
	link string
}

// listPoolMounts lists the btrfs mounts, each with its pool's UUID; tests
// swap it.
var listPoolMounts = btrfs.ListMounts

// usage is how full a filesystem is, in percent; inodes is 0 for a
// filesystem that counts none.
type usage struct{ space, inodes float64 }

// readUsage is swapped by tests.
var readUsage = statUsage

// statUsage reads the usage of the filesystem mounted at m through one
// handle, and reports false when the path no longer holds that filesystem:
// unmounted since, mounted over, or a folder on its way swapped for a link or
// renamed.
func statUsage(m mount) (usage, bool, error) {
	flags := unix.O_PATH
	if m.device == "" {
		flags = unix.O_RDONLY | unix.O_DIRECTORY // a pool is asked which it is, which a path handle cannot be
	}
	fd, err := unix.Open(m.mountPoint, flags|unix.O_CLOEXEC, 0)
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
	if m.device != "" && fmt.Sprintf("%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev)) != m.device {
		return usage{}, false, nil
	}
	// A pool's subvolumes each have a device number of their own, none of
	// them the mount table's, so a pool is known by its UUID, which is its
	// key: the path may lead to another pool by now.
	if m.device == "" {
		uuid, idErr := btrfs.UUIDOf(fd)
		if errors.Is(idErr, btrfs.ErrNotOnFilesystem) || idErr == nil && uuid != m.key {
			return usage{}, false, nil
		}
		if idErr != nil {
			return usage{}, false, fmt.Errorf("identify the pool at %s: %w", m.mountPoint, idErr)
		}
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return usage{}, false, fmt.Errorf("statfs %s: %w", m.mountPoint, err)
	}
	// As df counts: the blocks root keeps in reserve are not free.
	used := fs.Blocks - fs.Bfree
	return usage{space: percent(used, used+fs.Bavail), inodes: percent(fs.Files-fs.Ffree, fs.Files)}, true, nil
}

func runFilesystem(ctx context.Context, env *Env) ([]alerts.Observation, error) {
	mounts, err := readMounts(env.Root)
	if err != nil {
		return nil, err
	}
	pools, err := poolMounts(ctx)
	if err != nil {
		return nil, err
	}
	var out []alerts.Observation
	for _, m := range append(mounts, pools...) {
		use, ok, err := readUsage(m)
		// No key is "inodes:/..." or "inodes:<uuid>": a mount point starts
		// at /, and a UUID has no colon.
		key, inodesKey := m.key, "inodes:"+m.key
		if err != nil {
			slog.Debug("filesystem not read, its alerts stay as they are", "mount_point", m.mountPoint, "error", err)
			out = append(out, env.unchanged(key)...)
			out = append(out, env.unchanged(inodesKey)...)
			continue
		}
		if !ok {
			continue
		}
		link := m.link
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
		// Keyed by where it is mounted, which a reboot keeps and a device
		// number does not.
		mountPoint := octalescape.Unescape(fields[4])
		mounts = append(mounts, mount{
			device: device, mountPoint: mountPoint, source: octalescape.Unescape(fields[sep+2]),
			key: mountPoint, link: "/storage?fs=" + url.QueryEscape(mountPoint),
		})
	}
	return mounts, nil
}

// poolMounts is the btrfs pools to check: the first writable mount of each,
// and LinuxIO's own mount of a pool's top level only when it has no other,
// since the alert names where the pool is mounted.
func poolMounts(ctx context.Context) ([]mount, error) {
	all, err := listPoolMounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the btrfs mounts: %w", err)
	}
	var mounts []mount
	seen := map[string]bool{}
	for _, own := range []bool{false, true} {
		for _, m := range all {
			if m.UUID == "" || seen[m.UUID] || slices.Contains(m.Options, "ro") || strings.HasPrefix(m.Mountpoint, btrfs.TopLevelDir+"/") != own {
				continue
			}
			seen[m.UUID] = true
			mounts = append(mounts, mount{mountPoint: m.Mountpoint, source: m.Device, key: m.UUID, link: "/storage?pool=" + m.UUID})
		}
	}
	return mounts, nil
}

func readOnly(options string) bool {
	return slices.Contains(strings.Split(options, ","), "ro")
}
