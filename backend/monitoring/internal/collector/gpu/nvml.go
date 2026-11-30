//go:build amd64 && glibc

package gpu

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/mordilloSan/LinuxIO/backend/common/hwprobe"
	systemmodel "github.com/mordilloSan/LinuxIO/backend/monitoring/internal/domain/system"
)

// NVML constants and types
const (
	nvmlSuccess               int    = 0
	nvmlErrorInsufficientSize int    = 7
	nvmlErrorGPUIsLost        int    = 15 // off the bus, or otherwise inaccessible
	nvmlValueNotAvailable     uint64 = ^uint64(0)
)

type nvmlDevice uintptr

type nvmlReturn int

type nvmlMemoryV1 struct {
	Total uint64
	Free  uint64
	Used  uint64
}

type nvmlMemoryV2 struct {
	Version  uint32
	Total    uint64
	Reserved uint64
	Free     uint64
	Used     uint64
}

type nvmlUtilization struct {
	Gpu    uint32
	Memory uint32
}

// NVML process structures are part of the C ABI. Keep explicit amd64 padding;
// purego passes these arrays as opaque pointers to NVML.
type nvmlProcessInfoV1 struct {
	PID           uint32
	_             uint32
	UsedGpuMemory uint64
}
type nvmlProcessInfoV2 struct {
	PID               uint32
	_                 uint32
	UsedGpuMemory     uint64
	GPUInstanceID     uint32
	ComputeInstanceID uint32
}
type nvmlProcessUtilization struct {
	PID       uint32
	_         uint32
	TimeStamp uint64
	SMUtil    uint32
	MemUtil   uint32
	EncUtil   uint32
	DecUtil   uint32
}

// nvmlPciInfo is the v3 nvmlPciInfo_t layout (68 bytes) that
// nvmlDeviceGetPciInfo_v3 fills. A library without it gets the unversioned
// function, which may be an older ABI that writes a prefix of this struct (the
// v1/v2 struct ends in four reserved uints); every layout starts with the
// 16-byte legacy bus id read here.
type nvmlPciInfo struct {
	BusId          [16]byte
	Domain         uint32
	Bus            uint32
	Device         uint32
	PciDeviceId    uint32
	PciSubSystemId uint32
	BusIdV3        [32]byte
}

// NVML function signatures
var (
	nvmlInit                                func() nvmlReturn
	nvmlShutdown                            func() nvmlReturn
	nvmlDeviceGetCount                      func(count *uint32) nvmlReturn
	nvmlDeviceGetHandleByIndex              func(index uint32, device *nvmlDevice) nvmlReturn
	nvmlDeviceGetName                       func(device nvmlDevice, name *byte, length uint32) nvmlReturn
	nvmlDeviceGetMemoryInfo                 func(device nvmlDevice, memory uintptr) nvmlReturn
	nvmlDeviceGetUtilizationRates           func(device nvmlDevice, utilization *nvmlUtilization) nvmlReturn
	nvmlDeviceGetTemperature                func(device nvmlDevice, sensorType int, temp *uint32) nvmlReturn
	nvmlDeviceGetPowerUsage                 func(device nvmlDevice, power *uint32) nvmlReturn
	nvmlDeviceGetPciInfo                    func(device nvmlDevice, pci *nvmlPciInfo) nvmlReturn
	nvmlErrorString                         func(result nvmlReturn) string
	nvmlDeviceGetComputeRunningProcessesV3  func(device nvmlDevice, count *uint32, infos uintptr) nvmlReturn
	nvmlDeviceGetComputeRunningProcessesV2  func(device nvmlDevice, count *uint32, infos uintptr) nvmlReturn
	nvmlDeviceGetComputeRunningProcessesV1  func(device nvmlDevice, count *uint32, infos uintptr) nvmlReturn
	nvmlDeviceGetGraphicsRunningProcessesV3 func(device nvmlDevice, count *uint32, infos uintptr) nvmlReturn
	nvmlDeviceGetGraphicsRunningProcessesV2 func(device nvmlDevice, count *uint32, infos uintptr) nvmlReturn
	nvmlDeviceGetGraphicsRunningProcessesV1 func(device nvmlDevice, count *uint32, infos uintptr) nvmlReturn
	nvmlDeviceGetProcessUtilization         func(device nvmlDevice, samples uintptr, count *uint32, lastSeen uint64) nvmlReturn
)

type nvmlCollector struct {
	gm              *Manager
	lib             uintptr
	devices         []nvmlDevice
	bdfs            []string
	names           []string
	processLastSeen map[string]uint64
	processOnly     bool
	isV2            bool
}

func (c *nvmlCollector) init() error {
	slog.Debug("initializing collector", "component", "nvml")
	libPath := getNVMLPath()

	lib, err := openLibrary(libPath)
	if err != nil {
		return fmt.Errorf("failed to load %s: %w", libPath, err)
	}
	c.lib = lib

	purego.RegisterLibFunc(&nvmlInit, lib, "nvmlInit")
	purego.RegisterLibFunc(&nvmlShutdown, lib, "nvmlShutdown")
	purego.RegisterLibFunc(&nvmlDeviceGetCount, lib, "nvmlDeviceGetCount")
	purego.RegisterLibFunc(&nvmlDeviceGetHandleByIndex, lib, "nvmlDeviceGetHandleByIndex")
	purego.RegisterLibFunc(&nvmlDeviceGetName, lib, "nvmlDeviceGetName")
	// Try to get v2 memory info, fallback to v1 if not available
	if hasSymbol(lib, "nvmlDeviceGetMemoryInfo_v2") {
		c.isV2 = true
		purego.RegisterLibFunc(&nvmlDeviceGetMemoryInfo, lib, "nvmlDeviceGetMemoryInfo_v2")
	} else {
		purego.RegisterLibFunc(&nvmlDeviceGetMemoryInfo, lib, "nvmlDeviceGetMemoryInfo")
	}
	purego.RegisterLibFunc(&nvmlDeviceGetUtilizationRates, lib, "nvmlDeviceGetUtilizationRates")
	purego.RegisterLibFunc(&nvmlDeviceGetTemperature, lib, "nvmlDeviceGetTemperature")
	purego.RegisterLibFunc(&nvmlDeviceGetPowerUsage, lib, "nvmlDeviceGetPowerUsage")
	purego.RegisterLibFunc(&nvmlDeviceGetPciInfo, lib, nvmlPciInfoSymbol(func(symbol string) bool {
		return hasSymbol(lib, symbol)
	}))
	purego.RegisterLibFunc(&nvmlErrorString, lib, "nvmlErrorString")
	registerNVMLProcessFunctions(lib)

	if ret := nvmlInit(); ret != nvmlReturn(nvmlSuccess) {
		return fmt.Errorf("nvmlInit failed: %v", ret)
	}

	var count uint32
	if ret := nvmlDeviceGetCount(&count); ret != nvmlReturn(nvmlSuccess) {
		return fmt.Errorf("nvmlDeviceGetCount failed: %v", ret)
	}

	for i := uint32(0); i < count; i++ {
		var device nvmlDevice
		if ret := nvmlDeviceGetHandleByIndex(i, &device); ret == nvmlReturn(nvmlSuccess) {
			c.devices = append(c.devices, device)
			c.names = append(c.names, readNVMLDeviceName(device))
			// Get BDF for power state check
			var pci nvmlPciInfo
			if ret := nvmlDeviceGetPciInfo(device, &pci); ret == nvmlReturn(nvmlSuccess) {
				busID := string(pci.BusId[:])
				if idx := strings.Index(busID, "\x00"); idx != -1 {
					busID = busID[:idx]
				}
				c.bdfs = append(c.bdfs, strings.ToLower(busID))
			} else {
				c.bdfs = append(c.bdfs, "")
			}
		}
	}
	c.processLastSeen = make(map[string]uint64, len(c.devices))
	if c.processOnly && !hasNVMLProcessListingAPI() {
		_ = nvmlShutdown()
		return errors.New("nvml process listing APIs are unavailable")
	}

	return nil
}

// nvmlPciInfoSymbol names the nvmlDeviceGetPciInfo entry point to register:
// nvmlDeviceGetPciInfo_v3, which fills the nvmlPciInfo layout, or the
// unversioned symbol of a library that does not export it.
func nvmlPciInfoSymbol(exported func(symbol string) bool) string {
	if exported("nvmlDeviceGetPciInfo_v3") {
		return "nvmlDeviceGetPciInfo_v3"
	}
	return "nvmlDeviceGetPciInfo"
}

func hasNVMLProcessListingAPI() bool {
	return nvmlDeviceGetComputeRunningProcessesV3 != nil ||
		nvmlDeviceGetComputeRunningProcessesV2 != nil ||
		nvmlDeviceGetComputeRunningProcessesV1 != nil ||
		nvmlDeviceGetGraphicsRunningProcessesV3 != nil ||
		nvmlDeviceGetGraphicsRunningProcessesV2 != nil ||
		nvmlDeviceGetGraphicsRunningProcessesV1 != nil
}

func readNVMLDeviceName(device nvmlDevice) string {
	var nameBuf [64]byte
	if ret := nvmlDeviceGetName(device, &nameBuf[0], uint32(len(nameBuf))); ret != nvmlReturn(nvmlSuccess) {
		return ""
	}
	name := string(nameBuf[:])
	if end := strings.IndexByte(name, 0); end >= 0 {
		name = name[:end]
	}
	name = strings.TrimPrefix(name, "NVIDIA ")
	return strings.TrimSuffix(name, " Laptop GPU")
}

func (c *nvmlCollector) start(ctx context.Context) {
	defer nvmlShutdown()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.collect()
		}
	}
}

func (c *nvmlCollector) startProcesses(ctx context.Context) {
	defer nvmlShutdown()
	c.collectProcesses()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.collectProcesses()
		}
	}
}

func (c *nvmlCollector) collectProcesses() {
	// The library is read before the manager's lock is taken, as in collect.
	processesByDevice := make(map[string][]ProcessSample, len(c.devices))
	for i, device := range c.devices {
		id := fmt.Sprintf("%d", i)
		processesByDevice[id] = c.collectProcessSamples(id, c.names[i], device)
	}
	c.gm.Lock()
	defer c.gm.Unlock()
	c.gm.replaceGPUProcessSourceLocked(string(collectorSourceNVML), processesByDevice, true)
}

// nvmlReading is one poll of one GPU.
type nvmlReading struct {
	processes []ProcessSample
	// lost: the library says the GPU is off the bus, and its entry goes.
	lost bool
	// sampled: utilization, temperature and power were read; a suspended or
	// unreadable GPU gives no sample.
	sampled                   bool
	usage, temperature, power float64
	// memoryTotal is 0 when the memory was not read.
	memoryUsed, memoryTotal float64
}

// collect reads every GPU from the library and then takes the manager's lock
// to store what it read: a library call that is slow (a GPU waking up, a
// driver that hangs) must not hold up the readers of the manager. The
// collector's own state is touched by its one goroutine only.
func (c *nvmlCollector) collect() {
	readings := make([]nvmlReading, len(c.devices))
	for i := range c.devices {
		readings[i] = c.read(i)
	}

	c.gm.Lock()
	defer c.gm.Unlock()
	processesByDevice := make(map[string][]ProcessSample, len(c.devices))
	for i, r := range readings {
		id := fmt.Sprintf("%d", i)
		if r.lost {
			// Its handle stays lost until the library is initialized again,
			// so the entry would otherwise show a GPU that is gone for good.
			delete(c.gm.GpuDataMap, id)
			continue
		}
		processesByDevice[id] = r.processes
		gpu, ok := c.gm.GpuDataMap[id]
		if !ok {
			if c.names[i] == "" {
				continue
			}
			gpu = &systemmodel.GPUData{Name: c.names[i]}
			c.gm.GpuDataMap[id] = gpu
		}
		gpu.Address = hwprobe.NormalizePCIAddress(c.bdfs[i])
		if !r.sampled {
			gpu.Temperature = 0
			gpu.MemoryUsed = 0
			continue
		}
		if r.memoryTotal > 0 {
			gpu.MemoryUsed = r.memoryUsed
			gpu.MemoryTotal = r.memoryTotal
		}
		gpu.Temperature = r.temperature
		gpu.Usage += r.usage
		gpu.Power += r.power
		gpu.Count++
	}
	c.gm.replaceGPUProcessSourceLocked(string(collectorSourceNVML), processesByDevice, true)
}

// read polls GPU i through the library, with the manager unlocked.
func (c *nvmlCollector) read(i int) nvmlReading {
	device, bdf := c.devices[i], c.bdfs[i]
	r := nvmlReading{processes: c.collectProcessSamples(fmt.Sprintf("%d", i), c.names[i], device)}
	if bdf != "" && !c.isGPUActive(bdf) {
		slog.Debug("GPU is suspended, skipping", "component", "nvml", "bdf", bdf)
		return r
	}

	var utilization nvmlUtilization
	switch ret := nvmlDeviceGetUtilizationRates(device, &utilization); ret {
	case nvmlReturn(nvmlSuccess):
	case nvmlReturn(nvmlErrorGPUIsLost):
		slog.Debug("GPU is lost", "component", "nvml", "bdf", bdf)
		return nvmlReading{lost: true}
	default:
		slog.Debug("utilization failed, GPU likely suspended", "component", "nvml", "bdf", bdf, "ret", ret)
		return r
	}

	var temp uint32
	nvmlDeviceGetTemperature(device, 0, &temp) // 0 is NVML_TEMPERATURE_GPU

	// Memory: only poll if GPU is active to avoid leaving D3cold state (#1522)
	if utilization.Gpu > 0 {
		usedMem, totalMem := c.readMemory(device, bdf)
		r.memoryUsed = float64(usedMem) / 1024 / 1024 / mebibytesInAMegabyte
		r.memoryTotal = float64(totalMem) / 1024 / 1024 / mebibytesInAMegabyte
	} else {
		slog.Debug("skipping memory info, utilization is 0", "component", "nvml", "bdf", bdf)
	}

	var power uint32
	nvmlDeviceGetPowerUsage(device, &power)

	r.sampled = true
	r.temperature = float64(temp)
	r.usage = float64(utilization.Gpu)
	r.power = float64(power) / 1000.0
	return r
}

// readMemory returns the used and total memory of device in bytes, or zeros
// when NVML cannot read them.
func (c *nvmlCollector) readMemory(device nvmlDevice, bdf string) (used, total uint64) {
	if c.isV2 {
		var memory nvmlMemoryV2
		memory.Version = 0x02000028 // (2 << 24) | 40 bytes
		if ret := nvmlDeviceGetMemoryInfo(device, uintptr(unsafe.Pointer(&memory))); ret != nvmlReturn(nvmlSuccess) {
			slog.Debug("memory info v2 failed", "component", "nvml", "bdf", bdf, "ret", ret)
			return 0, 0
		}
		return memory.Used, memory.Total
	}
	var memory nvmlMemoryV1
	if ret := nvmlDeviceGetMemoryInfo(device, uintptr(unsafe.Pointer(&memory))); ret != nvmlReturn(nvmlSuccess) {
		slog.Debug("memory info failed", "component", "nvml", "bdf", bdf, "ret", ret)
		return 0, 0
	}
	return memory.Used, memory.Total
}

func registerNVMLProcessFunctions(lib uintptr) {
	nvmlDeviceGetComputeRunningProcessesV3 = nil
	nvmlDeviceGetComputeRunningProcessesV2 = nil
	nvmlDeviceGetComputeRunningProcessesV1 = nil
	nvmlDeviceGetGraphicsRunningProcessesV3 = nil
	nvmlDeviceGetGraphicsRunningProcessesV2 = nil
	nvmlDeviceGetGraphicsRunningProcessesV1 = nil
	nvmlDeviceGetProcessUtilization = nil
	switch {
	case hasSymbol(lib, "nvmlDeviceGetComputeRunningProcesses_v3"):
		purego.RegisterLibFunc(&nvmlDeviceGetComputeRunningProcessesV3, lib, "nvmlDeviceGetComputeRunningProcesses_v3")
	case hasSymbol(lib, "nvmlDeviceGetComputeRunningProcesses_v2"):
		purego.RegisterLibFunc(&nvmlDeviceGetComputeRunningProcessesV2, lib, "nvmlDeviceGetComputeRunningProcesses_v2")
	case hasSymbol(lib, "nvmlDeviceGetComputeRunningProcesses"):
		purego.RegisterLibFunc(&nvmlDeviceGetComputeRunningProcessesV1, lib, "nvmlDeviceGetComputeRunningProcesses")
	}
	switch {
	case hasSymbol(lib, "nvmlDeviceGetGraphicsRunningProcesses_v3"):
		purego.RegisterLibFunc(&nvmlDeviceGetGraphicsRunningProcessesV3, lib, "nvmlDeviceGetGraphicsRunningProcesses_v3")
	case hasSymbol(lib, "nvmlDeviceGetGraphicsRunningProcesses_v2"):
		purego.RegisterLibFunc(&nvmlDeviceGetGraphicsRunningProcessesV2, lib, "nvmlDeviceGetGraphicsRunningProcesses_v2")
	case hasSymbol(lib, "nvmlDeviceGetGraphicsRunningProcesses"):
		purego.RegisterLibFunc(&nvmlDeviceGetGraphicsRunningProcessesV1, lib, "nvmlDeviceGetGraphicsRunningProcesses")
	}
	if hasSymbol(lib, "nvmlDeviceGetProcessUtilization") {
		purego.RegisterLibFunc(&nvmlDeviceGetProcessUtilization, lib, "nvmlDeviceGetProcessUtilization")
	}
}

type nvmlProcessInfo struct {
	pid    int32
	memory *uint64
}

func readNVMLProcesses(device nvmlDevice, fn func(nvmlDevice, *uint32, uintptr) nvmlReturn, version int) []nvmlProcessInfo {
	if fn == nil {
		return nil
	}
	count := uint32(0)
	ret := fn(device, &count, 0)
	if (ret != nvmlReturn(nvmlSuccess) && ret != nvmlReturn(nvmlErrorInsufficientSize)) || count == 0 {
		return nil
	}
	if count > 65536 {
		return nil
	}
	if version >= 2 {
		items := make([]nvmlProcessInfoV2, count)
		if fn(device, &count, uintptr(unsafe.Pointer(&items[0]))) != nvmlReturn(nvmlSuccess) {
			return nil
		}
		if count > uint32(len(items)) {
			return nil
		}
		out := make([]nvmlProcessInfo, 0, count)
		for _, item := range items[:count] {
			if item.PID > 0 {
				out = append(out, nvmlProcessInfo{int32(item.PID), nvmlProcessMemory(item.UsedGpuMemory)})
			}
		}
		return out
	}
	items := make([]nvmlProcessInfoV1, count)
	if fn(device, &count, uintptr(unsafe.Pointer(&items[0]))) != nvmlReturn(nvmlSuccess) {
		return nil
	}
	if count > uint32(len(items)) {
		return nil
	}
	out := make([]nvmlProcessInfo, 0, count)
	for _, item := range items[:count] {
		if item.PID > 0 {
			out = append(out, nvmlProcessInfo{int32(item.PID), nvmlProcessMemory(item.UsedGpuMemory)})
		}
	}
	return out
}

func nvmlProcessMemory(value uint64) *uint64 {
	if value == nvmlValueNotAvailable {
		return nil
	}
	v := value
	return &v
}

func (c *nvmlCollector) collectProcessSamples(id, name string, device nvmlDevice) []ProcessSample {
	if c.processLastSeen == nil {
		c.processLastSeen = make(map[string]uint64)
	}
	merged := make(map[int32]ProcessSample)
	add := func(items []nvmlProcessInfo) {
		for _, item := range items {
			sample := merged[item.pid]
			sample.DeviceID = id
			sample.DeviceName = name
			sample.PID = item.pid
			sample.Source = string(collectorSourceNVML)
			if item.memory != nil {
				sample.MemoryBytes = item.memory
			}
			merged[item.pid] = sample
		}
	}
	for _, pair := range []struct {
		fn      func(nvmlDevice, *uint32, uintptr) nvmlReturn
		version int
	}{{nvmlDeviceGetComputeRunningProcessesV3, 3}, {nvmlDeviceGetComputeRunningProcessesV2, 2}, {nvmlDeviceGetComputeRunningProcessesV1, 1}, {nvmlDeviceGetGraphicsRunningProcessesV3, 3}, {nvmlDeviceGetGraphicsRunningProcessesV2, 2}, {nvmlDeviceGetGraphicsRunningProcessesV1, 1}} {
		add(readNVMLProcesses(device, pair.fn, pair.version))
	}
	lastSeen := c.processLastSeen[id]
	utilization, nextLastSeen := readNVMLProcessUtilization(device, nvmlDeviceGetProcessUtilization, lastSeen)
	if nextLastSeen > lastSeen {
		c.processLastSeen[id] = nextLastSeen
	}
	for _, item := range utilization {
		if sample, ok := merged[int32(item.PID)]; ok {
			sample.GPUUtilization = nvmlProcessPercent(item.SMUtil)
			sample.EncodeUtilization = nvmlProcessPercent(item.EncUtil)
			sample.DecodeUtilization = nvmlProcessPercent(item.DecUtil)
			merged[int32(item.PID)] = sample
		}
	}
	items := make([]ProcessSample, 0, len(merged))
	for _, item := range merged {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].PID < items[j].PID })
	return items
}

func readNVMLProcessUtilization(
	device nvmlDevice,
	fn func(nvmlDevice, uintptr, *uint32, uint64) nvmlReturn,
	lastSeen uint64,
) ([]nvmlProcessUtilization, uint64) {
	if fn == nil {
		return nil, lastSeen
	}
	count := uint32(0)
	ret := fn(device, 0, &count, lastSeen)
	if (ret != nvmlReturn(nvmlSuccess) && ret != nvmlReturn(nvmlErrorInsufficientSize)) || count == 0 || count > 65536 {
		return nil, lastSeen
	}
	items := make([]nvmlProcessUtilization, count)
	if fn(device, uintptr(unsafe.Pointer(&items[0])), &count, lastSeen) != nvmlReturn(nvmlSuccess) || count > uint32(len(items)) {
		return nil, lastSeen
	}

	latest := make(map[uint32]nvmlProcessUtilization, count)
	nextLastSeen := lastSeen
	for _, item := range items[:count] {
		if previous, ok := latest[item.PID]; !ok || item.TimeStamp > previous.TimeStamp {
			latest[item.PID] = item
		}
		if item.TimeStamp > nextLastSeen {
			nextLastSeen = item.TimeStamp
		}
	}
	result := make([]nvmlProcessUtilization, 0, len(latest))
	for _, item := range latest {
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].PID < result[j].PID })
	return result, nextLastSeen
}

func nvmlProcessPercent(value uint32) *float64 {
	if value > 100 {
		return nil
	}
	percent := float64(value)
	return &percent
}
