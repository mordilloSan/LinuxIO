package memory

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
)

// cgroupRoot is where systemd mounts the cgroup v2 hierarchy.
const cgroupRoot = "/sys/fs/cgroup"

const (
	// maxLimitedCgroups is how many cgroups at risk the status lists; the
	// rest are counted.
	maxLimitedCgroups = 10
	// The walk's bound: it reads cgroups at most maxCgroupDepth levels below
	// the root, and at most maxCgroupsWalked of them, so a deep or huge tree
	// costs the status read no more than that. A cgroup past either is not
	// judged.
	maxCgroupDepth   = 16
	maxCgroupsWalked = 4096
	// maxCgroupEntries is how many entries of one cgroup folder are read, its
	// own files included, so a folder someone filled with cgroups costs the
	// status read no more than that; which of them are then seen is the
	// kernel's order. No folder the bound lets the walk finish has more.
	maxCgroupEntries = 8192
)

// limitedCgroups returns the memory cgroups whose processes taking swap away
// may get killed (cgroupAtRisk), the most swap first. It reads the cgroup v2 tree
// only: on a host without one (cgroup v1 or hybrid), or whose memory
// controller is not in it, it returns none. A cgroup whose files cannot be
// read is left out; nothing here fails the status.
func (h hostRoot) limitedCgroups() apischema.LimitedCgroups {
	// cgroup.controllers at the root lists the controllers the v2 hierarchy
	// has; a hybrid host's /sys/fs/cgroup is a tmpfs without the file.
	controllers, ok, err := h.readOptional(filepath.Join(cgroupRoot, "cgroup.controllers"))
	// Never nil: the contract is LimitedCgroup[], and a nil slice may encode
	// as null.
	none := apischema.LimitedCgroups{Cgroups: []apischema.LimitedCgroup{}}
	if err != nil {
		slog.Debug("read cgroup controllers failed", "error", err)
		return none
	}
	if !ok || !slices.Contains(strings.Fields(controllers), "memory") {
		return none
	}
	walk := cgroupWalk{found: none.Cgroups, left: maxCgroupsWalked}
	walk.below(h.path(cgroupRoot), "", 0)
	if walk.left == 0 {
		slog.Debug("cgroup walk stopped at its bound", "cgroups", maxCgroupsWalked)
	}
	found := walk.found
	slices.SortFunc(found, func(a, b apischema.LimitedCgroup) int {
		return cmp.Or(cmp.Compare(b.Swap, a.Swap), strings.Compare(a.Path, b.Path))
	})
	if len(found) <= maxLimitedCgroups {
		return apischema.LimitedCgroups{Cgroups: found}
	}
	return apischema.LimitedCgroups{Cgroups: found[:maxLimitedCgroups], More: len(found) - maxLimitedCgroups}
}

// cgroupWalk judges the cgroups of a tree within the walk's bound: left is
// how many more it may read.
type cgroupWalk struct {
	found []apischema.LimitedCgroup
	left  int
}

// below judges each cgroup in dir, the cgroup named name at depth levels
// below the root, and the cgroups below them, in name order.
func (w *cgroupWalk) below(dir, name string, depth int) {
	for _, child := range childCgroups(dir) {
		if w.left == 0 {
			return
		}
		w.left--
		childDir, childName := filepath.Join(dir, child), name+"/"+child
		if cgroup, ok := cgroupAtRisk(childDir, childName); ok {
			w.found = append(w.found, cgroup)
		}
		if depth+1 < maxCgroupDepth {
			w.below(childDir, childName, depth+1)
		}
	}
}

// childCgroups returns the names of the cgroups in dir, sorted, from at most
// maxCgroupEntries of the folder's entries. cgroupfs holds no symlinks, and
// one would not count as a folder. A cgroup removed during the walk is gone;
// one that cannot be listed is not judged.
func childCgroups(dir string) []string {
	f, err := os.Open(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Debug("read cgroup failed", "path", dir, "error", err)
		}
		return nil
	}
	defer f.Close()
	entries, err := f.ReadDir(maxCgroupEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		slog.Debug("read cgroup failed", "path", dir, "error", err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return names
}

// cgroupAtRisk judges the cgroup in dir, named name below the root, from the
// files the kernel documents in Documentation/admin-guide/cgroup-v2.rst,
// "Memory Interface Files":
//
//   - memory.max: the hard limit, "max" for none. Usage that reaches it and
//     cannot be reduced invokes the OOM killer in the cgroup.
//   - memory.current: the memory the cgroup and its descendants use now.
//   - memory.swap.current: the swap the cgroup and its descendants use now.
//   - memory.stat: "file" is page cache, tmpfs and shared memory included;
//     "shmem" is the part of it that is backed by swap and cannot simply be
//     dropped. file less shmem is the cache the kernel can drop to make room.
//
// swapoff reads each page back into memory charged to the cgroup that owns
// it, so a cgroup is at risk when it has a limit, something in swap, and
// what it holds once its cache is dropped plus its swap is over the limit.
// The counters are hierarchical, so a limit on a parent is judged on the
// parent alone, and a child without a limit of its own reads "max". The
// swap cache is counted in both memory.current and memory.swap.current, so
// the sum errs towards a warning. A file that is missing or cannot be read
// leaves the cgroup out.
func cgroupAtRisk(dir, name string) (apischema.LimitedCgroup, bool) {
	limitText, err := readCgroupFile(dir, "memory.max")
	if err != nil || limitText == "max" {
		return apischema.LimitedCgroup{}, false
	}
	limit, err := strconv.ParseUint(limitText, 10, 64)
	if err != nil {
		slog.Debug("parse cgroup file failed", "path", filepath.Join(dir, "memory.max"), "error", err)
		return apischema.LimitedCgroup{}, false
	}
	swap, ok := readCgroupUint(dir, "memory.swap.current")
	if !ok || swap == 0 {
		return apischema.LimitedCgroup{}, false
	}
	current, ok := readCgroupUint(dir, "memory.current")
	if !ok {
		return apischema.LimitedCgroup{}, false
	}
	stat, err := readCgroupFile(dir, "memory.stat")
	if err != nil {
		return apischema.LimitedCgroup{}, false
	}
	file, shmem := statValue(stat, "file"), statValue(stat, "shmem")
	counted := current - min(current, file-min(file, shmem))
	if counted+swap <= limit {
		return apischema.LimitedCgroup{}, false
	}
	unit, container := cgroupOwner(name)
	return apischema.LimitedCgroup{ContainerID: container, Limit: limit, Memory: counted, Path: name, Swap: swap, Unit: unit}, true
}

// readCgroupFile reads one of the cgroup's files, trimmed. A file that is
// not there, as memory.swap.current without swap accounting or a cgroup
// removed meanwhile, is an error the caller skips without a log.
func readCgroupFile(dir, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Debug("read cgroup file failed", "path", filepath.Join(dir, name), "error", err)
		}
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// readCgroupUint reads a cgroup file that holds one number of bytes.
func readCgroupUint(dir, name string) (uint64, bool) {
	text, err := readCgroupFile(dir, name)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		slog.Debug("parse cgroup file failed", "path", filepath.Join(dir, name), "error", err)
		return 0, false
	}
	return n, true
}

// statValue is the value of key in memory.stat's "key value" lines, or 0
// when it is missing or not a number.
func statValue(stat, key string) uint64 {
	for line := range strings.Lines(stat) {
		if value, ok := strings.CutPrefix(line, key+" "); ok {
			n, _ := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			return n
		}
	}
	return 0
}

// cgroupOwner names what the cgroup is from its last component: a systemd
// unit (a service, scope or slice), and a container's id for Docker with the
// systemd driver (docker-<id>.scope) or the cgroupfs driver (docker/<id>),
// and Podman (libpod-<id>.scope).
func cgroupOwner(name string) (unit, containerID string) {
	parent, base := path.Split(name)
	for _, suffix := range []string{".service", ".scope", ".slice"} {
		if strings.HasSuffix(base, suffix) {
			unit = base
		}
	}
	for _, prefix := range []string{"docker-", "libpod-"} {
		if id, ok := strings.CutPrefix(base, prefix); ok {
			if id, ok = strings.CutSuffix(id, ".scope"); ok && isContainerID(id) {
				return unit, id
			}
		}
	}
	if path.Base(parent) == "docker" && isContainerID(base) {
		return unit, base
	}
	return unit, ""
}

// isContainerID reports whether s is a full container id: 64 lowercase hex
// digits.
func isContainerID(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}
