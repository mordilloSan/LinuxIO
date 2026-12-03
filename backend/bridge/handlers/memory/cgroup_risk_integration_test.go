package memory

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
)

// TestMemoryLimitedCgroupIntegration parks data on a swap file from a cgroup
// of its own, as the drain test does, then gives that cgroup a memory limit
// above what it holds in memory, so the limit takes nothing from it now, and
// below that plus what it has in swap. The real status must list the cgroup
// with the kernel's own numbers, and once the limit is lifted must not.
// Nothing is turned off under the limit: that would have the cgroup's OOM
// killer close the holders, the test itself among them.
//
// LINUXIO_MEMORY_DRAIN_DEVICE names the swap file the data parks on, and
// LINUXIO_MEMORY_DRAIN_MIB how much. It needs root, so it runs only in the
// disposable test VM: `make vm-test-memory-integration`.
func TestMemoryLimitedCgroupIntegration(t *testing.T) {
	if os.Getenv("LINUXIO_RUN_MEMORY_INTEGRATION") != "1" {
		t.Skip("set LINUXIO_RUN_MEMORY_INTEGRATION=1 and run as root in the test VM")
	}
	device := os.Getenv("LINUXIO_MEMORY_DRAIN_DEVICE")
	if os.Geteuid() != 0 || device == "" {
		t.Skip("needs root and LINUXIO_MEMORY_DRAIN_DEVICE")
	}
	parkMiB := envInt(t, "LINUXIO_MEMORY_DRAIN_MIB", 256)
	if parkMiB < drainHolders {
		t.Fatalf("LINUXIO_MEMORY_DRAIN_MIB=%d, want at least 1 MiB for each of the %d holders", parkMiB, drainHolders)
	}
	e := newExecutor(func(apischema.SwapProgress) {})
	stopSwapAheadOf(t, e, device)
	enterDrainCgroup(t)
	startDrainHolders(t, parkMiB/drainHolders)
	reclaimDrainCgroup(t, e, device, uint64(parkMiB/drainHolders*drainHolders)<<20)

	name := "/" + filepath.Base(drainTestCgroup)
	current, swap := cgroupCounter(t, "memory.current"), cgroupCounter(t, "memory.swap.current")
	// Half the swap above what is in memory, in whole pages: the write
	// reclaims nothing, and the swap would not fit back under it.
	limit := (current + swap/2) &^ 4095
	setCgroupMax(t, strconv.FormatUint(limit, 10))
	t.Cleanup(func() { setCgroupMax(t, "max") })

	got, ok := limitedCgroupNamed(t, name)
	if !ok {
		t.Fatalf("%s with %d MiB in memory, %d MiB in swap and a limit of %d MiB is not listed", name, current>>20, swap>>20, limit>>20)
	}
	readLimit := cgroupCounter(t, "memory.max")
	swapNow, currentNow := cgroupCounter(t, "memory.swap.current"), cgroupCounter(t, "memory.current")
	file, shmem := cgroupStat(t, "file"), cgroupStat(t, "shmem")
	t.Logf("listed %+v; the kernel reads memory.max %d, memory.current %d, memory.swap.current %d, file %d, shmem %d", got, readLimit, currentNow, swapNow, file, shmem)
	if got.Limit != readLimit {
		t.Errorf("limit = %d, want memory.max %d", got.Limit, readLimit)
	}
	// Pages can move between the reads; a few MiB is the slack.
	const slack = 4 << 20
	if diff(got.Swap, swapNow) > slack {
		t.Errorf("swap = %d, want memory.swap.current %d", got.Swap, swapNow)
	}
	if counted := currentNow - min(currentNow, file-min(file, shmem)); diff(got.Memory, counted) > slack {
		t.Errorf("memory = %d, want memory.current less the cache it can drop, %d", got.Memory, counted)
	}
	if got.Memory+got.Swap <= got.Limit || got.Unit != "" || got.ContainerID != "" {
		t.Errorf("listed %+v, want memory and swap over the limit, and no unit or container", got)
	}

	setCgroupMax(t, "max")
	if got, ok := limitedCgroupNamed(t, name); ok {
		t.Errorf("listed %+v with its limit lifted", got)
	}
}

// limitedCgroupNamed reads the status and returns the cgroup it lists under
// name.
func limitedCgroupNamed(t *testing.T, name string) (apischema.LimitedCgroup, bool) {
	t.Helper()
	status, err := GetSwapStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cgroups := status.LimitedCgroups.Cgroups
	i := slices.IndexFunc(cgroups, func(c apischema.LimitedCgroup) bool { return c.Path == name })
	if i < 0 {
		return apischema.LimitedCgroup{}, false
	}
	return cgroups[i], true
}

// cgroupCounter reads one of the test cgroup's files that holds a number of
// bytes.
func cgroupCounter(t *testing.T, file string) uint64 {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(drainTestCgroup, file))
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(text)), 10, 64)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return n
}

func setCgroupMax(t *testing.T, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(drainTestCgroup, "memory.max"), []byte(value), 0); err != nil {
		t.Errorf("set memory.max to %s: %v", value, err)
	}
}

func diff(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}
