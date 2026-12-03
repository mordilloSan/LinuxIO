//go:build amd64 && glibc

package gpu

import (
	"slices"
	"testing"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	systemmodel "github.com/mordilloSan/LinuxIO/backend/monitoring/internal/domain/system"
)

// nvmlBuffer turns the address a reader hands NVML back into the slice it
// points to, as the C library does. checkptr cannot know that the address came
// from a live Go slice and refuses the conversion under -race, so it is off
// here.
//
//go:nocheckptr
func nvmlBuffer[T any](ptr uintptr, count uint32) []T {
	return unsafe.Slice((*T)(unsafe.Pointer(ptr)), count)
}

func TestReadNVMLProcessesV3(t *testing.T) {
	fn := func(_ nvmlDevice, count *uint32, ptr uintptr) nvmlReturn {
		if ptr == 0 {
			*count = 2
			return nvmlReturn(nvmlErrorInsufficientSize)
		}
		items := nvmlBuffer[nvmlProcessInfoV2](ptr, *count)
		items[0].PID = 42
		items[0].UsedGpuMemory = 4096
		items[1].PID = 43
		items[1].UsedGpuMemory = nvmlValueNotAvailable
		return nvmlReturn(nvmlSuccess)
	}
	got := readNVMLProcesses(0, fn, 3)
	if len(got) != 2 || got[0].pid != 42 || got[0].memory == nil || *got[0].memory != 4096 || got[1].memory != nil {
		t.Fatalf("unexpected process samples: %#v", got)
	}
}

func TestNVMLProcessABISizes(t *testing.T) {
	if got := unsafe.Sizeof(nvmlProcessInfoV1{}); got != 16 {
		t.Fatalf("nvmlProcessInfoV1 size = %d, want 16", got)
	}
	if got := unsafe.Sizeof(nvmlProcessInfoV2{}); got != 24 {
		t.Fatalf("nvmlProcessInfoV2 size = %d, want 24", got)
	}
	if got := unsafe.Sizeof(nvmlPciInfo{}); got != 68 {
		t.Fatalf("nvmlPciInfo size = %d, want 68 (v3 layout, the largest ABI)", got)
	}
	if got := unsafe.Sizeof(nvmlProcessUtilization{}); got != 32 {
		t.Fatalf("nvmlProcessUtilization size = %d, want 32", got)
	}
}

func TestReadNVMLProcessesV1(t *testing.T) {
	fn := func(_ nvmlDevice, count *uint32, ptr uintptr) nvmlReturn {
		if ptr == 0 {
			*count = 1
			return nvmlReturn(nvmlErrorInsufficientSize)
		}
		items := nvmlBuffer[nvmlProcessInfoV1](ptr, *count)
		items[0].PID = 7
		items[0].UsedGpuMemory = 128
		return nvmlReturn(nvmlSuccess)
	}
	got := readNVMLProcesses(0, fn, 1)
	if len(got) != 1 || got[0].pid != 7 || got[0].memory == nil || *got[0].memory != 128 {
		t.Fatalf("unexpected v1 process samples: %#v", got)
	}
}

func TestReadNVMLProcessUtilizationUsesNewestSample(t *testing.T) {
	fn := func(_ nvmlDevice, ptr uintptr, count *uint32, lastSeen uint64) nvmlReturn {
		if lastSeen != 100 {
			t.Fatalf("lastSeen = %d, want 100", lastSeen)
		}
		if ptr == 0 {
			*count = 3
			return nvmlReturn(nvmlErrorInsufficientSize)
		}
		items := nvmlBuffer[nvmlProcessUtilization](ptr, *count)
		items[0] = nvmlProcessUtilization{PID: 42, TimeStamp: 110, SMUtil: 10}
		items[1] = nvmlProcessUtilization{PID: 42, TimeStamp: 120, SMUtil: 20}
		items[2] = nvmlProcessUtilization{PID: 43, TimeStamp: 115, SMUtil: 30}
		return nvmlReturn(nvmlSuccess)
	}

	got, nextLastSeen := readNVMLProcessUtilization(0, fn, 100)
	if nextLastSeen != 120 || len(got) != 2 || got[0].PID != 42 || got[0].SMUtil != 20 || got[1].PID != 43 {
		t.Fatalf("unexpected utilization samples: next=%d items=%#v", nextLastSeen, got)
	}
}

func TestReadNVMLProcessesIgnoresFailures(t *testing.T) {
	fn := func(_ nvmlDevice, count *uint32, _ uintptr) nvmlReturn { *count = 0; return nvmlReturn(3) }
	if got := readNVMLProcesses(0, fn, 1); got != nil {
		t.Fatalf("expected nil, got %#v", got)
	}
}

func TestNVMLPciInfoSymbol(t *testing.T) {
	tests := []struct {
		name    string
		exports []string
		want    string
	}{
		{
			name:    "prefers v3",
			exports: []string{"nvmlDeviceGetPciInfo", "nvmlDeviceGetPciInfo_v2", "nvmlDeviceGetPciInfo_v3"},
			want:    "nvmlDeviceGetPciInfo_v3",
		},
		{
			name:    "falls back to the unversioned symbol",
			exports: []string{"nvmlDeviceGetPciInfo", "nvmlDeviceGetPciInfo_v2"},
			want:    "nvmlDeviceGetPciInfo",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			has := func(symbol string) bool { return slices.Contains(tt.exports, symbol) }
			if got := nvmlPciInfoSymbol(has); got != tt.want {
				t.Fatalf("nvmlPciInfoSymbol() = %q, want %q", got, tt.want)
			}
		})
	}
}

// stubNVMLDevices stands in for the library: utilization answers each device
// (the handle is its index) with what it returns, 50% busy on success; the
// temperature is 60 and the power 30 W, and the memory is not read. The process listing is as on a
// library that exports none of it, save the compute list, which names one
// process per device.
func stubNVMLDevices(t *testing.T, utilization func(device nvmlDevice) nvmlReturn) {
	t.Helper()
	oldUtil, oldTemp, oldPower, oldMem, oldProcs := nvmlDeviceGetUtilizationRates, nvmlDeviceGetTemperature, nvmlDeviceGetPowerUsage, nvmlDeviceGetMemoryInfo, nvmlDeviceGetComputeRunningProcessesV3
	t.Cleanup(func() {
		nvmlDeviceGetUtilizationRates, nvmlDeviceGetTemperature, nvmlDeviceGetPowerUsage, nvmlDeviceGetMemoryInfo, nvmlDeviceGetComputeRunningProcessesV3 = oldUtil, oldTemp, oldPower, oldMem, oldProcs
	})
	nvmlDeviceGetMemoryInfo = func(nvmlDevice, uintptr) nvmlReturn { return nvmlReturn(nvmlErrorInsufficientSize) }
	nvmlDeviceGetUtilizationRates = func(device nvmlDevice, u *nvmlUtilization) nvmlReturn {
		u.Gpu = 50
		return utilization(device)
	}
	nvmlDeviceGetTemperature = func(_ nvmlDevice, _ int, temp *uint32) nvmlReturn {
		*temp = 60
		return nvmlReturn(nvmlSuccess)
	}
	nvmlDeviceGetPowerUsage = func(_ nvmlDevice, power *uint32) nvmlReturn {
		*power = 30000
		return nvmlReturn(nvmlSuccess)
	}
	nvmlDeviceGetComputeRunningProcessesV3 = func(device nvmlDevice, count *uint32, ptr uintptr) nvmlReturn {
		if ptr == 0 {
			*count = 1
			return nvmlReturn(nvmlErrorInsufficientSize)
		}
		nvmlBuffer[nvmlProcessInfoV2](ptr, *count)[0].PID = 100 + uint32(device)
		return nvmlReturn(nvmlSuccess)
	}
}

func twoNVMLDevices() *nvmlCollector {
	return &nvmlCollector{
		gm:      &Manager{GpuDataMap: map[string]*systemmodel.GPUData{}},
		devices: []nvmlDevice{0, 1},
		bdfs:    []string{"", ""},
		names:   []string{"GPU A", "GPU B"},
		isV2:    true,
	}
}

// The library is read with the manager unlocked, so a slow call does not hold
// up the manager's readers.
func TestNVMLCollectReadsTheLibraryOutsideTheManagersLock(t *testing.T) {
	c := twoNVMLDevices()
	free := func(call string) {
		if !c.gm.TryLock() {
			t.Fatalf("%s called with the manager locked", call)
		}
		c.gm.Unlock()
	}
	stubNVMLDevices(t, func(nvmlDevice) nvmlReturn {
		free("utilization")
		return nvmlReturn(nvmlSuccess)
	})
	nvmlDeviceGetMemoryInfo = func(nvmlDevice, uintptr) nvmlReturn {
		free("memory info")
		return nvmlReturn(nvmlErrorInsufficientSize)
	}
	c.collect()
	c.collectProcesses()
	gpu := c.gm.GpuDataMap["1"]
	if gpu == nil || gpu.Usage != 50 || gpu.Temperature != 60 || gpu.Power != 30 || gpu.Count != 1 {
		t.Fatalf("GPU 1 = %+v, want one sample of 50%%, 60 degrees and 30 W", gpu)
	}
}

// A GPU the library reports lost has its entry and its processes removed; one
// it cannot read for another reason, as while suspended, keeps its entry with
// no sample; and a lost GPU the library reads again gets its entry back.
func TestNVMLCollectDropsALostGPU(t *testing.T) {
	c := twoNVMLDevices()
	answer := nvmlReturn(nvmlSuccess)
	stubNVMLDevices(t, func(device nvmlDevice) nvmlReturn {
		if device == 1 {
			return answer
		}
		return nvmlReturn(nvmlSuccess)
	})
	processesOf := func(id string) int {
		return len(c.gm.processSamples[gpuProcessSampleKey(string(collectorSourceNVML), id)])
	}
	c.collect()
	if len(c.gm.GpuDataMap) != 2 || processesOf("1") != 1 {
		t.Fatalf("entries = %v, processes of GPU 1 = %d; want both GPUs and one process", c.gm.GpuDataMap, processesOf("1"))
	}

	answer = nvmlReturn(9) // NVML_ERROR_DRIVER_NOT_LOADED: unreadable, not lost
	c.collect()
	if gpu := c.gm.GpuDataMap["1"]; gpu == nil || gpu.Count != 1 || gpu.Temperature != 0 || processesOf("1") != 1 {
		t.Fatalf("an unreadable GPU 1 = %+v, want its entry kept with no new sample", gpu)
	}

	answer = nvmlReturn(nvmlErrorGPUIsLost)
	c.collect()
	if _, ok := c.gm.GpuDataMap["1"]; ok || processesOf("1") != 0 {
		t.Fatalf("a lost GPU 1: entries = %v, processes = %d; want neither", c.gm.GpuDataMap, processesOf("1"))
	}
	if gpu := c.gm.GpuDataMap["0"]; gpu == nil || gpu.Count != 3 || processesOf("0") != 1 {
		t.Fatalf("GPU 0 = %+v, want it sampled three times with its process", gpu)
	}

	answer = nvmlReturn(nvmlSuccess)
	c.collect()
	if gpu := c.gm.GpuDataMap["1"]; gpu == nil || gpu.Name != "GPU B" || gpu.Count != 1 {
		t.Fatalf("GPU 1 read again = %+v, want a new entry with one sample", gpu)
	}
}

// TestNVMLCollectorReadsTheHostGPU runs the collector against the host's own
// NVML, where there is one: every other test here hands the readers a fake.
func TestNVMLCollectorReadsTheHostGPU(t *testing.T) {
	lib, err := openLibrary(getNVMLPath())
	if err != nil {
		t.Skipf("no NVML library on this host: %v", err)
	}
	require.NoError(t, purego.Dlclose(lib))

	gm, err := NewManager()
	require.NoError(t, err)
	require.NotNil(t, gm)

	collector := &nvmlCollector{gm: gm}
	if err := collector.init(); err != nil {
		t.Skipf("NVML is installed but has no GPU to read: %v", err)
	}
	t.Cleanup(func() { nvmlShutdown() })
	if len(collector.devices) == 0 {
		t.Skip("NVML reports no GPU")
	}

	collector.collect()

	gpu, ok := gpuDataForTest(gm, "0")
	require.True(t, ok, "the first GPU NVML lists is in the map after a collect")
	assert.NotEmpty(t, gpu.Name)
}
