// Package swapinfo reads the active swap devices from /proc/swaps, for the
// Memory overflow status of the bridge and the swap check of the worker.
package swapinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mordilloSan/LinuxIO/backend/common/octalescape"
)

// The kinds of swap device. A zram device is a partition to the kernel and
// is told apart by its name.
const (
	KindFile      = "file"
	KindPartition = "partition"
	KindZram      = "zram"
)

// Device is one active swap device, with its sizes in bytes.
type Device struct {
	Path     string
	Kind     string
	Size     uint64
	Used     uint64
	Priority int
}

const procSwaps = "/proc/swaps"

// Read parses /proc/swaps under root ("/" on the host, a fixture tree in
// tests): a header line, then one line per active device with its path,
// type, size and used in KiB, and priority.
func Read(root string) ([]Device, error) {
	data, err := os.ReadFile(filepath.Join(root, procSwaps))
	if err != nil {
		return nil, fmt.Errorf("read swap devices: %w", err)
	}
	var devices []Device
	lines := strings.Split(string(data), "\n")
	for i, line := range lines[1:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		device, err := parseLine(line)
		if err != nil {
			return nil, fmt.Errorf("parse %s line %d: %w", procSwaps, i+2, err)
		}
		devices = append(devices, device)
	}
	return devices, nil
}

func parseLine(line string) (Device, error) {
	fields := strings.Fields(line)
	if len(fields) != 5 {
		return Device{}, fmt.Errorf("want 5 fields, got %d", len(fields))
	}
	device := Device{Path: octalescape.Unescape(fields[0])}
	switch fields[1] {
	case "file":
		device.Kind = KindFile
	case "partition":
		device.Kind = KindPartition
		if IsZramDevice(device.Path) {
			device.Kind = KindZram
		}
	default:
		return Device{}, fmt.Errorf("unknown swap type %q", fields[1])
	}
	size, err := strconv.ParseUint(fields[2], 10, 64)
	if err != nil {
		return Device{}, fmt.Errorf("size: %w", err)
	}
	used, err := strconv.ParseUint(fields[3], 10, 64)
	if err != nil {
		return Device{}, fmt.Errorf("used: %w", err)
	}
	device.Priority, err = strconv.Atoi(fields[4])
	if err != nil {
		return Device{}, fmt.Errorf("priority: %w", err)
	}
	device.Size, device.Used = size*1024, used*1024
	return device, nil
}

// IsZramDevice reports whether path names a zram block device, /dev/zram<N>.
func IsZramDevice(path string) bool {
	name, ok := strings.CutPrefix(path, "/dev/")
	return ok && IsZramName(name)
}

// IsZramName reports whether name is a zram block device name, zram<N>.
func IsZramName(name string) bool {
	n, ok := strings.CutPrefix(name, "zram")
	if !ok || n == "" {
		return false
	}
	_, err := strconv.ParseUint(n, 10, 32)
	return err == nil
}
