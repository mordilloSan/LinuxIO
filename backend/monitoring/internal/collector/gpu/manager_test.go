package gpu

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	systemmodel "github.com/mordilloSan/LinuxIO/backend/monitoring/internal/domain/system"
	"github.com/mordilloSan/LinuxIO/backend/monitoring/internal/units"
)

func startManagerForTest(t *testing.T, gm *Manager) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		gm.Stop()
	})
	require.NoError(t, gm.Start(ctx))
}

// withoutNVMLLibrary makes NVML fail to load for the test. PATH hides
// nvidia-smi and not the library, which the dynamic loader finds on its own.
func withoutNVMLLibrary(t *testing.T) {
	t.Helper()
	name := nvmlLibraryName
	nvmlLibraryName = filepath.Join(t.TempDir(), "libnvidia-ml.so.1")
	t.Cleanup(func() { nvmlLibraryName = name })
}

// gpuDataForTest copies a GPU entry under the manager's mutex. Collector
// goroutines create and mutate GpuDataMap entries while holding that same
// lock, so a test running alongside them must not read the map directly. The
// copy is shallow: the returned Engines map still aliases manager state, so it
// must not be read from a test with a collector running.
func gpuDataForTest(gm *Manager, id string) (systemmodel.GPUData, bool) {
	gm.Lock()
	defer gm.Unlock()
	gpu, ok := gm.GpuDataMap[id]
	if !ok {
		return systemmodel.GPUData{}, false
	}
	return *gpu, true
}

func TestParseNvidiaData(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantData  map[string]systemmodel.GPUData
		wantValid bool
	}{
		{
			name:  "valid multi-gpu data",
			input: "0, NVIDIA GeForce RTX 3050 Ti Laptop GPU, 48, 12, 4096, 26.3, 12.73\n1, NVIDIA A100-PCIE-40GB, 38, 74, 40960, [N/A], 36.79",
			wantData: map[string]systemmodel.GPUData{
				"0": {
					Name:        "GeForce RTX 3050 Ti",
					Temperature: 48.0,
					MemoryUsed:  12.0 / 1.024,
					MemoryTotal: 4096.0 / 1.024,
					Usage:       26.3,
					Power:       12.73,
					Count:       1,
				},
				"1": {
					Name:        "A100-PCIE-40GB",
					Temperature: 38.0,
					MemoryUsed:  74.0 / 1.024,
					MemoryTotal: 40960.0 / 1.024,
					Usage:       0.0,
					Power:       36.79,
					Count:       1,
				},
			},
			wantValid: true,
		},
		{
			name: "more valid multi-gpu data",
			input: `0, NVIDIA A10, 45, 19676, 23028, 0, 58.98
1, NVIDIA A10, 45, 19638, 23028, 0, 62.35
2, NVIDIA A10, 44, 21700, 23028, 0, 59.57
3, NVIDIA A10, 45, 18222, 23028, 0, 61.76`,
			wantData: map[string]systemmodel.GPUData{
				"0": {
					Name:        "A10",
					Temperature: 45.0,
					MemoryUsed:  19676.0 / 1.024,
					MemoryTotal: 23028.0 / 1.024,
					Usage:       0.0,
					Power:       58.98,
					Count:       1,
				},
				"1": {
					Name:        "A10",
					Temperature: 45.0,
					MemoryUsed:  19638.0 / 1.024,
					MemoryTotal: 23028.0 / 1.024,
					Usage:       0.0,
					Power:       62.35,
					Count:       1,
				},
				"2": {
					Name:        "A10",
					Temperature: 44.0,
					MemoryUsed:  21700.0 / 1.024,
					MemoryTotal: 23028.0 / 1.024,
					Usage:       0.0,
					Power:       59.57,
					Count:       1,
				},
				"3": {
					Name:        "A10",
					Temperature: 45.0,
					MemoryUsed:  18222.0 / 1.024,
					MemoryTotal: 23028.0 / 1.024,
					Usage:       0.0,
					Power:       61.76,
					Count:       1,
				},
			},
			wantValid: true,
		},
		{
			name:      "empty input",
			input:     "",
			wantData:  map[string]systemmodel.GPUData{},
			wantValid: false,
		},
		{
			name:      "malformed data",
			input:     "bad, data, here",
			wantData:  map[string]systemmodel.GPUData{},
			wantValid: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gm := &Manager{
				GpuDataMap: make(map[string]*systemmodel.GPUData),
			}
			valid := gm.parseNvidiaData([]byte(tt.input))
			assert.Equal(t, tt.wantValid, valid)

			if tt.wantValid {
				for id, want := range tt.wantData {
					got := gm.GpuDataMap[id]
					require.NotNil(t, got)
					assert.Equal(t, want.Name, got.Name)
					assert.InDelta(t, want.Temperature, got.Temperature, 0.01)
					assert.InDelta(t, want.MemoryUsed, got.MemoryUsed, 0.01)
					assert.InDelta(t, want.MemoryTotal, got.MemoryTotal, 0.01)
					assert.InDelta(t, want.Usage, got.Usage, 0.01)
					assert.InDelta(t, want.Power, got.Power, 0.01)
					assert.InDelta(t, want.Count, got.Count, 1e-9)
				}
			}
		})
	}
}

func TestParseAmdData(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantData  map[string]systemmodel.GPUData
		wantValid bool
	}{
		{
			name: "valid single gpu data",
			input: `{
				"card0": {
					"GUID": "34756",
					"Temperature (Sensor edge) (C)": "47.0",
					"Current Socket Graphics Package Power (W)": "9.215",
					"GPU use (%)": "0",
					"VRAM Total Memory (B)": "536870912",
					"VRAM Total Used Memory (B)": "482263040",
					"Card Series": "Rembrandt [Radeon 680M]"
				}
			}`,
			wantData: map[string]systemmodel.GPUData{
				"34756": {
					Name:        "Rembrandt [Radeon 680M]",
					Temperature: 47.0,
					MemoryUsed:  482263040.0 / (1024 * 1024),
					MemoryTotal: 536870912.0 / (1024 * 1024),
					Usage:       0.0,
					Power:       9.215,
					Count:       1,
				},
			},
			wantValid: true,
		},
		{
			name: "valid multi gpu data",
			input: `{
				"card0": {
					"GUID": "34756",
					"Temperature (Sensor edge) (C)": "47.0",
					"Current Socket Graphics Package Power (W)": "9.215",
					"GPU use (%)": "0",
					"VRAM Total Memory (B)": "536870912",
					"VRAM Total Used Memory (B)": "482263040",
					"Card Series": "Rembrandt [Radeon 680M]"
				},
				"card1": {
					"GUID": "38294",
					"Temperature (Sensor edge) (C)": "49.0",
					"Temperature (Sensor junction) (C)": "49.0",
					"Temperature (Sensor memory) (C)": "62.0",
					"Average Graphics Package Power (W)": "19.0",
					"GPU use (%)": "20.3",
					"VRAM Total Memory (B)": "25753026560",
					"VRAM Total Used Memory (B)": "794341376",
					"Card Series": "Navi 31 [Radeon RX 7900 XT]"
				}
			}`,
			wantData: map[string]systemmodel.GPUData{
				"34756": {
					Name:        "Rembrandt [Radeon 680M]",
					Temperature: 47.0,
					MemoryUsed:  482263040.0 / (1024 * 1024),
					MemoryTotal: 536870912.0 / (1024 * 1024),
					Usage:       0.0,
					Power:       9.215,
					Count:       1,
				},
				"38294": {
					Name:        "Navi 31 [Radeon RX 7900 XT]",
					Temperature: 49.0,
					MemoryUsed:  794341376.0 / (1024 * 1024),
					MemoryTotal: 25753026560.0 / (1024 * 1024),
					Usage:       20.3,
					Power:       19.0,
					Count:       1,
				},
			},
			wantValid: true,
		},
		{
			name:  "invalid json",
			input: "{bad json",
		},
		{
			name:      "invalid json",
			input:     "{bad json",
			wantData:  map[string]systemmodel.GPUData{},
			wantValid: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gm := &Manager{
				GpuDataMap: make(map[string]*systemmodel.GPUData),
			}
			valid := gm.parseAmdData([]byte(tt.input))
			assert.Equal(t, tt.wantValid, valid)

			if tt.wantValid {
				for id, want := range tt.wantData {
					got := gm.GpuDataMap[id]
					require.NotNil(t, got)
					assert.Equal(t, want.Name, got.Name)
					assert.InDelta(t, want.Temperature, got.Temperature, 0.01)
					assert.InDelta(t, want.MemoryUsed, got.MemoryUsed, 0.01)
					assert.InDelta(t, want.MemoryTotal, got.MemoryTotal, 0.01)
					assert.InDelta(t, want.Usage, got.Usage, 0.01)
					assert.InDelta(t, want.Power, got.Power, 0.01)
					assert.InDelta(t, want.Count, got.Count, 1e-9)
				}
			}
		})
	}
}

func TestParseNvtopData(t *testing.T) {
	input, err := os.ReadFile("testdata/nvtop.json")
	require.NoError(t, err)

	gm := &Manager{
		GpuDataMap: make(map[string]*systemmodel.GPUData),
	}
	valid := gm.parseNvtopData(input)
	require.True(t, valid)

	g0, ok := gm.GpuDataMap["n0"]
	require.True(t, ok)
	assert.Equal(t, "NVIDIA GeForce RTX 3050 Ti Laptop GPU", g0.Name)
	assert.InDelta(t, 48.0, g0.Temperature, 1e-9)
	assert.InDelta(t, 5.0, g0.Usage, 1e-9)
	assert.InDelta(t, 13.0, g0.Power, 1e-9)
	assert.InDelta(t, units.BytesToMegabytes(349372416), g0.MemoryUsed, 1e-9)
	assert.InDelta(t, units.BytesToMegabytes(4294967296), g0.MemoryTotal, 1e-9)
	assert.InDelta(t, 1.0, g0.Count, 1e-9)

	g1, ok := gm.GpuDataMap["n1"]
	require.True(t, ok)
	assert.Equal(t, "AMD Radeon 680M", g1.Name)
	assert.InDelta(t, 48.0, g1.Temperature, 1e-9)
	assert.InDelta(t, 12.0, g1.Usage, 1e-9)
	assert.InDelta(t, 9.0, g1.Power, 1e-9)
	assert.InDelta(t, units.BytesToMegabytes(1213784064), g1.MemoryUsed, 1e-9)
	assert.InDelta(t, units.BytesToMegabytes(16929173504), g1.MemoryTotal, 1e-9)
	assert.InDelta(t, 1.0, g1.Count, 1e-9)
}

func TestUpdateNvtopSnapshotsKeepsDeviceAssociationWhenOrderChanges(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	gm := &Manager{
		GpuDataMap: make(map[string]*systemmodel.GPUData),
	}

	firstBatch := []nvtopSnapshot{
		{
			DeviceName: "NVIDIA GeForce RTX 3050 Ti Laptop GPU",
			GpuUtil:    strPtr("20%"),
			PowerDraw:  strPtr("10W"),
		},
		{
			DeviceName: "AMD Radeon 680M",
			GpuUtil:    strPtr("30%"),
			PowerDraw:  strPtr("20W"),
		},
	}
	secondBatchSwapped := []nvtopSnapshot{
		{
			DeviceName: "AMD Radeon 680M",
			GpuUtil:    strPtr("40%"),
			PowerDraw:  strPtr("25W"),
		},
		{
			DeviceName: "NVIDIA GeForce RTX 3050 Ti Laptop GPU",
			GpuUtil:    strPtr("50%"),
			PowerDraw:  strPtr("15W"),
		},
	}

	require.True(t, gm.updateNvtopSnapshots(firstBatch))
	require.True(t, gm.updateNvtopSnapshots(secondBatchSwapped))

	nvidia := gm.GpuDataMap["n0"]
	require.NotNil(t, nvidia)
	assert.Equal(t, "NVIDIA GeForce RTX 3050 Ti Laptop GPU", nvidia.Name)
	assert.InDelta(t, 70.0, nvidia.Usage, 1e-9)
	assert.InDelta(t, 25.0, nvidia.Power, 1e-9)
	assert.InDelta(t, 2.0, nvidia.Count, 1e-9)

	amd := gm.GpuDataMap["n1"]
	require.NotNil(t, amd)
	assert.Equal(t, "AMD Radeon 680M", amd.Name)
	assert.InDelta(t, 70.0, amd.Usage, 1e-9)
	assert.InDelta(t, 45.0, amd.Power, 1e-9)
	assert.InDelta(t, 2.0, amd.Count, 1e-9)
}

func TestUpdateNvtopProcessSnapshotsParsesKnownZeroAndClearsStaleSamples(t *testing.T) {
	raw := func(value string) jsontext.Value { return jsontext.Value(value) }
	gm := &Manager{GpuDataMap: make(map[string]*systemmodel.GPUData)}

	require.True(t, gm.updateNvtopProcessSnapshots([]nvtopSnapshot{{
		DeviceName: "Example GPU",
		Processes: []nvtopProcess{{
			PID:              raw(`"42"`),
			GPUUsage:         raw(`"0%"`),
			GPUMemBytesAlloc: raw(`"0"`),
			Encode:           raw(`"10%"`),
			Decode:           raw(`"20%"`),
		}},
	}}))
	assert.Empty(t, gm.GpuDataMap, "process-only snapshots must not alter aggregate GPU data")

	samples := gm.ProcessSamples()
	require.Len(t, samples, 1)
	assert.Equal(t, int32(42), samples[0].PID)
	require.NotNil(t, samples[0].GPUUtilization)
	assert.Zero(t, *samples[0].GPUUtilization)
	require.NotNil(t, samples[0].MemoryBytes)
	assert.Zero(t, *samples[0].MemoryBytes)
	require.NotNil(t, samples[0].EncodeUtilization)
	assert.InDelta(t, 10.0, *samples[0].EncodeUtilization, 1e-9)
	require.NotNil(t, samples[0].DecodeUtilization)
	assert.InDelta(t, 20.0, *samples[0].DecodeUtilization, 1e-9)

	require.True(t, gm.updateNvtopProcessSnapshots([]nvtopSnapshot{{DeviceName: "Example GPU"}}))
	assert.Empty(t, gm.ProcessSamples(), "an empty process list must remove exited processes")
}

func TestNvtopProcessReplacementPreservesOtherSourcesAndPreference(t *testing.T) {
	raw := func(value string) jsontext.Value { return jsontext.Value(value) }
	gm := &Manager{
		GpuDataMap:         make(map[string]*systemmodel.GPUData),
		processSamples:     make(map[string][]ProcessSample),
		processSourceReady: make(map[string]bool),
	}
	gm.Lock()
	gm.replaceGPUProcessSourceLocked(string(collectorSourceNVML), map[string][]ProcessSample{
		"0": {{DeviceID: "0", DeviceName: "Example GPU", PID: 42, Source: string(collectorSourceNVML)}},
	}, true)
	gm.Unlock()
	require.True(t, gm.updateNvtopProcessSnapshots([]nvtopSnapshot{{
		DeviceName: "Example GPU",
		Processes:  []nvtopProcess{{PID: raw(`"42"`), GPUUsage: raw(`"25%"`)}},
	}}))
	assert.Len(t, gm.ProcessSamples(), 2, "source-scoped replacement must preserve NVML fallback samples")

	gm.setGPUProcessSourcePreference(nvtopCmd)
	preferred := gm.ProcessSamples()
	require.Len(t, preferred, 1)
	assert.Equal(t, nvtopCmd, preferred[0].Source)

	gm.clearGPUProcessSource(nvtopCmd)
	fallback := gm.ProcessSamples()
	require.Len(t, fallback, 1)
	assert.Equal(t, string(collectorSourceNVML), fallback[0].Source)
}

func TestParseCollectorPriority(t *testing.T) {
	got := parseCollectorPriority(" nvml, nvidia-smi, intel_gpu_top, amd_sysfs, nvtop, rocm-smi, bad ")
	want := []collectorSource{
		collectorSourceNVML,
		collectorSourceNvidiaSMI,
		collectorSourceIntelGpuTop,
		collectorSourceAmdSysfs,
		collectorSourceNVTop,
		collectorSourceRocmSMI,
	}
	assert.Equal(t, want, got)
}

func TestParseJetsonData(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantMetrics *systemmodel.GPUData
	}{
		{
			name:  "valid data",
			input: "11-14-2024 22:54:33 RAM 4300/30698MB GR3D_FREQ 45% tj@52.468C VDD_GPU_SOC 2171mW",
			wantMetrics: &systemmodel.GPUData{
				Name:        "GPU",
				MemoryUsed:  4300.0,
				MemoryTotal: 30698.0,
				Usage:       45.0,
				Temperature: 52.468,
				Power:       2.171,
				Count:       1,
			},
		},
		{
			name:  "more valid data",
			input: "11-15-2024 08:38:09 RAM 6185/7620MB (lfb 8x2MB) SWAP 851/3810MB (cached 1MB) CPU [15%@729,11%@729,14%@729,13%@729,11%@729,8%@729] EMC_FREQ 43%@2133 GR3D_FREQ 63%@[621] NVDEC off NVJPG off NVJPG1 off VIC off OFA off APE 200 cpu@53.968C soc2@52.437C soc0@50.75C gpu@53.343C tj@53.968C soc1@51.656C VDD_IN 12479mW/12479mW VDD_CPU_GPU_CV 4667mW/4667mW VDD_SOC 2817mW/2817mW",
			wantMetrics: &systemmodel.GPUData{
				Name:        "GPU",
				MemoryUsed:  6185.0,
				MemoryTotal: 7620.0,
				Usage:       63.0,
				Temperature: 53.968,
				Power:       4.667,
				Count:       1,
			},
		},
		{
			name:  "orin nano",
			input: "06-18-2025 11:25:24 RAM 3452/7620MB (lfb 25x4MB) SWAP 1518/16384MB (cached 174MB) CPU [1%@1420,2%@1420,0%@1420,2%@1420,2%@729,1%@729] GR3D_FREQ 0% cpu@50.031C soc2@49.031C soc0@50C gpu@49.031C tj@50.25C soc1@50.25C VDD_IN 4824mW/4824mW VDD_CPU_GPU_CV 518mW/518mW VDD_SOC 1475mW/1475mW",
			wantMetrics: &systemmodel.GPUData{
				Name:        "GPU",
				MemoryUsed:  3452.0,
				MemoryTotal: 7620.0,
				Usage:       0.0,
				Temperature: 50.25,
				Power:       0.518,
				Count:       1,
			},
		},
		{
			name:  "missing temperature",
			input: "11-14-2024 22:54:33 RAM 4300/30698MB GR3D_FREQ 45% VDD_GPU_SOC 2171mW",
			wantMetrics: &systemmodel.GPUData{
				Name:        "GPU",
				MemoryUsed:  4300.0,
				MemoryTotal: 30698.0,
				Usage:       45.0,
				Power:       2.171,
				Count:       1,
			},
		},
		{
			name:  "orin-style output with GPU@ temp and VDD_SYS_GPU power",
			input: "RAM 3276/7859MB (lfb 5x4MB) SWAP 1626/12122MB (cached 181MB) CPU [44%@1421,49%@2031,67%@2034,17%@1420,25%@1419,8%@1420] EMC_FREQ 1%@1866 GR3D_FREQ 0%@114 APE 150 MTS fg 1% bg 1% PLL@42.5C MCPU@42.5C PMIC@50C Tboard@38C GPU@39.5C BCPU@42.5C thermal@41.3C Tdiode@39.25C VDD_SYS_GPU 182/182 VDD_SYS_SOC 730/730 VDD_4V0_WIFI 0/0 VDD_IN 5297/5297 VDD_SYS_CPU 1917/1917 VDD_SYS_DDR 1241/1241",
			wantMetrics: &systemmodel.GPUData{
				Name:        "GPU",
				MemoryUsed:  3276.0,
				MemoryTotal: 7859.0,
				Usage:       0.0,
				Power:       0.182, // 182mW -> 0.182W
				Temperature: 39.5,
				Count:       1,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gm := &Manager{
				GpuDataMap: make(map[string]*systemmodel.GPUData),
			}
			parser := gm.getJetsonParser()
			valid := parser([]byte(tt.input))
			assert.True(t, valid)

			got := gm.GpuDataMap["0"]
			require.NotNil(t, got)
			assert.Equal(t, tt.wantMetrics.Name, got.Name)
			assert.InDelta(t, tt.wantMetrics.MemoryUsed, got.MemoryUsed, 0.01)
			assert.InDelta(t, tt.wantMetrics.MemoryTotal, got.MemoryTotal, 0.01)
			assert.InDelta(t, tt.wantMetrics.Usage, got.Usage, 0.01)
			if tt.wantMetrics.Temperature > 0 {
				assert.InDelta(t, tt.wantMetrics.Temperature, got.Temperature, 0.01)
			}
			assert.InDelta(t, tt.wantMetrics.Power, got.Power, 0.01)
			assert.InDelta(t, tt.wantMetrics.Count, got.Count, 1e-9)
		})
	}
}

func TestGetCurrentData(t *testing.T) {
	t.Run("calculates averages with per-cache-key delta tracking", func(t *testing.T) {
		gm := &Manager{
			GpuDataMap: map[string]*systemmodel.GPUData{
				"0": {
					Name:        "GPU1",
					Temperature: 50,
					MemoryUsed:  2048,
					MemoryTotal: 4096,
					Usage:       100, // 100 over 2 counts = 50 avg
					Power:       200, // 200 over 2 counts = 100 avg
					Count:       2,
				},
				"1": {
					Name:        "GPU1",
					Temperature: 60,
					MemoryUsed:  3072,
					MemoryTotal: 8192,
					Usage:       30,
					Power:       60,
					Count:       1,
				},
				"2": {
					Name:        "GPU 2",
					Temperature: 70,
					MemoryUsed:  4096,
					MemoryTotal: 8192,
					Usage:       200,
					Power:       400,
					Count:       1,
				},
			},
		}

		cacheKey := uint16(5000)
		result := gm.GetCurrentData(cacheKey)

		// Verify name disambiguation
		assert.Equal(t, "GPU1 0", result["0"].Name)
		assert.Equal(t, "GPU1 1", result["1"].Name)
		assert.Equal(t, "GPU 2", result["2"].Name)

		// Check averaged values in the result
		assert.InDelta(t, 50.0, result["0"].Usage, 0.01)
		assert.InDelta(t, 100.0, result["0"].Power, 0.01)
		assert.InDelta(t, 30.0, result["1"].Usage, 0.01)
		assert.InDelta(t, 60.0, result["1"].Power, 0.01)

		// Verify that accumulators in the original map are NOT reset (they keep growing)
		assert.InDelta(t, 2, gm.GpuDataMap["0"].Count, 1e-9, "GPU 0 Count should remain at 2")
		assert.InDelta(t, 100, gm.GpuDataMap["0"].Usage, 1e-9, "GPU 0 Usage should remain at 100")
		assert.InDelta(t, 200.0, gm.GpuDataMap["0"].Power, 1e-9, "GPU 0 Power should remain at 200")
		assert.InDelta(t, 1.0, gm.GpuDataMap["1"].Count, 1e-9, "GPU 1 Count should remain at 1")
		assert.InDelta(t, 30.0, gm.GpuDataMap["1"].Usage, 1e-9, "GPU 1 Usage should remain at 30")
		assert.InDelta(t, 60.0, gm.GpuDataMap["1"].Power, 1e-9, "GPU 1 Power should remain at 60")

		// Verify snapshots were stored for this cache key
		assert.NotNil(t, gm.lastSnapshots[cacheKey]["0"])
		assert.Equal(t, uint32(2), gm.lastSnapshots[cacheKey]["0"].count)
		assert.InDelta(t, 100.0, gm.lastSnapshots[cacheKey]["0"].usage, 1e-9)
		assert.InDelta(t, 200.0, gm.lastSnapshots[cacheKey]["0"].power, 1e-9)
	})

	t.Run("handles zero count without panicking", func(t *testing.T) {
		gm := &Manager{
			GpuDataMap: map[string]*systemmodel.GPUData{
				"0": {
					Name:  "TestGPU",
					Count: 0,
					Usage: 0,
					Power: 0,
				},
			},
		}

		cacheKey := uint16(5000)
		var result map[string]systemmodel.GPUData
		assert.NotPanics(t, func() {
			result = gm.GetCurrentData(cacheKey)
		})

		// Check that usage and power are 0
		assert.InDelta(t, 0.0, result["0"].Usage, 1e-9)
		assert.InDelta(t, 0.0, result["0"].Power, 1e-9)

		// Verify count remains 0
		assert.InDelta(t, 0, gm.GpuDataMap["0"].Count, 1e-9)
	})

	t.Run("uses last average when no new data arrives", func(t *testing.T) {
		gm := &Manager{
			GpuDataMap: map[string]*systemmodel.GPUData{
				"0": {
					Name:        "TestGPU",
					Temperature: 55.0,
					MemoryUsed:  1500,
					MemoryTotal: 8000,
					Usage:       100, // Will average to 50
					Power:       200, // Will average to 100
					Count:       2,
				},
			},
		}

		cacheKey := uint16(5000)

		// First collection - should calculate averages and store them
		result1 := gm.GetCurrentData(cacheKey)
		assert.InDelta(t, 50.0, result1["0"].Usage, 0.01)
		assert.InDelta(t, 100.0, result1["0"].Power, 0.01)
		assert.InDelta(t, 2, gm.GpuDataMap["0"].Count, 1e-9, "Count should remain at 2")

		// Update temperature but no new usage/power data (count stays same)
		gm.GpuDataMap["0"].Temperature = 60.0
		gm.GpuDataMap["0"].MemoryUsed = 1600

		// Second collection - should use last averages since count hasn't changed (delta = 0)
		result2 := gm.GetCurrentData(cacheKey)
		assert.InDelta(t, 50.0, result2["0"].Usage, 0.01, "Should use last average")
		assert.InDelta(t, 100.0, result2["0"].Power, 0.01, "Should use last average")
		assert.InDelta(t, 60.0, result2["0"].Temperature, 0.01, "Should use current temperature")
		assert.InDelta(t, 1600.0, result2["0"].MemoryUsed, 0.01, "Should use current memory")
		assert.InDelta(t, 2, gm.GpuDataMap["0"].Count, 1e-9, "Count should still be 2")
	})

	t.Run("tracks separate averages per cache key", func(t *testing.T) {
		gm := &Manager{
			GpuDataMap: map[string]*systemmodel.GPUData{
				"0": {
					Name:        "TestGPU",
					Temperature: 55.0,
					MemoryUsed:  1500,
					MemoryTotal: 8000,
					Usage:       100, // Initial: 100 over 2 counts = 50 avg
					Power:       200, // Initial: 200 over 2 counts = 100 avg
					Count:       2,
				},
			},
		}

		cacheKey1 := uint16(5000)
		cacheKey2 := uint16(10000)

		// First check with cacheKey1 - baseline
		result1 := gm.GetCurrentData(cacheKey1)
		assert.InDelta(t, 50.0, result1["0"].Usage, 0.01, "CacheKey1: Initial average should be 50")
		assert.InDelta(t, 100.0, result1["0"].Power, 0.01, "CacheKey1: Initial average should be 100")

		// Simulate GPU activity - accumulate more data
		gm.GpuDataMap["0"].Usage += 60  // Now total: 160
		gm.GpuDataMap["0"].Power += 150 // Now total: 350
		gm.GpuDataMap["0"].Count += 3   // Now total: 5

		// Check with cacheKey1 again - should get delta since last cacheKey1 check
		result2 := gm.GetCurrentData(cacheKey1)
		assert.InDelta(t, 20.0, result2["0"].Usage, 0.01, "CacheKey1: Delta average should be 60/3 = 20")
		assert.InDelta(t, 50.0, result2["0"].Power, 0.01, "CacheKey1: Delta average should be 150/3 = 50")

		// Check with cacheKey2 for the first time - it starts where cacheKey1,
		// which read last, stands, not at the daemon's start (160/5 = 32)
		result3 := gm.GetCurrentData(cacheKey2)
		assert.InDelta(t, 20.0, result3["0"].Usage, 0.01, "CacheKey2: cacheKey1's latest window, 60/3 = 20")
		assert.InDelta(t, 50.0, result3["0"].Power, 0.01, "CacheKey2: cacheKey1's latest window, 150/3 = 50")

		// Simulate more GPU activity
		gm.GpuDataMap["0"].Usage += 80  // Now total: 240
		gm.GpuDataMap["0"].Power += 160 // Now total: 510
		gm.GpuDataMap["0"].Count += 2   // Now total: 7

		// Check with cacheKey1 - should get delta since last cacheKey1 check
		result4 := gm.GetCurrentData(cacheKey1)
		assert.InDelta(t, 40.0, result4["0"].Usage, 0.01, "CacheKey1: New delta average should be 80/2 = 40")
		assert.InDelta(t, 80.0, result4["0"].Power, 0.01, "CacheKey1: New delta average should be 160/2 = 80")

		// Check with cacheKey2 - should get delta since last cacheKey2 check
		result5 := gm.GetCurrentData(cacheKey2)
		assert.InDelta(t, 40.0, result5["0"].Usage, 0.01, "CacheKey2: Delta average should be 80/2 = 40")
		assert.InDelta(t, 80.0, result5["0"].Power, 0.01, "CacheKey2: Delta average should be 160/2 = 80")

		// Verify snapshots exist for both cache keys
		assert.NotNil(t, gm.lastSnapshots[cacheKey1])
		assert.NotNil(t, gm.lastSnapshots[cacheKey2])
		assert.NotNil(t, gm.lastSnapshots[cacheKey1]["0"])
		assert.NotNil(t, gm.lastSnapshots[cacheKey2]["0"])
	})
}

// A caller's first read averages over the newest window another caller
// read, not over everything since the daemon started, and between samples
// each caller is served its own last average, not the last one anyone got.
func TestGetCurrentDataWindowsPerCaller(t *testing.T) {
	gm := &Manager{
		GpuDataMap: map[string]*systemmodel.GPUData{
			"0": {Name: "TestGPU", Temperature: 55, Usage: 100, Power: 200, Count: 2},
		},
	}
	const history, live = uint16(5000), uint16(10000)
	gpu := gm.GpuDataMap["0"]

	assert.InDelta(t, 50.0, gm.GetCurrentData(history)["0"].Usage, 0.01, "history: 100/2")
	gpu.Usage, gpu.Count = gpu.Usage+60, gpu.Count+3 // 160 over 5

	first := gm.GetCurrentData(live)["0"]
	assert.InDelta(t, 20.0, first.Usage, 0.01, "live's first read: since history's read, 60/3, not 160/5")

	gpu.Usage, gpu.Count = gpu.Usage+90, gpu.Count+1 // 250 over 6
	assert.InDelta(t, 37.5, gm.GetCurrentData(history)["0"].Usage, 0.01, "history: 150/4")
	assert.InDelta(t, 90.0, gm.GetCurrentData(live)["0"].Usage, 0.01, "live: 90/1")

	// No sample since: each caller keeps its own last average.
	assert.InDelta(t, 37.5, gm.GetCurrentData(history)["0"].Usage, 0.01)
	assert.InDelta(t, 90.0, gm.GetCurrentData(live)["0"].Usage, 0.01)
}

// nvtop alone keeps retrying after a failure, as the other collectors do,
// instead of handing over to a fallback that starts nothing.
func TestNvtopAloneRetriesAfterAFailure(t *testing.T) {
	retryWaitTime = time.Millisecond
	t.Cleanup(func() { retryWaitTime = 5 * time.Second })

	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GPU_COLLECTOR", "nvtop")
	// Shell built-ins only: PATH holds nothing but the fake nvtop.
	ran := filepath.Join(dir, "ran")
	script := fmt.Sprintf(`#!/bin/sh
if [ ! -e %[1]s ]; then : > %[1]s; echo 'not-json'; exit 1; fi
echo '[{"device_name":"NVIDIA Test GPU","temp":"52C","power_draw":"31W","gpu_util":"37%%","mem_total":"4294967296","mem_used":"536870912","processes":[]}]'`, ran)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nvtop"), []byte(script), 0o755))

	gm, err := NewManager()
	require.NoError(t, err)
	require.NotNil(t, gm)
	startManagerForTest(t, gm)

	require.Eventually(t, func() bool {
		gpu, ok := gpuDataForTest(gm, "n0")
		return ok && gpu.Count > 0
	}, 10*time.Second, 5*time.Millisecond)
	_, err = os.Stat(ran)
	require.NoError(t, err, "the first run failed")
}

func TestCalculateDeltaCount(t *testing.T) {
	gm := &Manager{}

	t.Run("with no previous snapshot", func(t *testing.T) {
		delta := gm.calculateDeltaCount(10, nil)
		assert.Equal(t, uint32(10), delta, "Should return current count when no snapshot exists")
	})

	t.Run("with previous snapshot", func(t *testing.T) {
		snapshot := &gpuSnapshot{count: 5}
		delta := gm.calculateDeltaCount(15, snapshot)
		assert.Equal(t, uint32(10), delta, "Should return difference between current and snapshot")
	})

	t.Run("with same count", func(t *testing.T) {
		snapshot := &gpuSnapshot{count: 10}
		delta := gm.calculateDeltaCount(10, snapshot)
		assert.Equal(t, uint32(0), delta, "Should return zero when count hasn't changed")
	})
}

func TestCalculateDeltas(t *testing.T) {
	gm := &Manager{}

	t.Run("with no previous snapshot", func(t *testing.T) {
		gpu := &systemmodel.GPUData{
			Usage:    100.5,
			Power:    250.75,
			PowerPkg: 300.25,
		}
		deltaUsage, deltaPower, deltaPowerPkg := gm.calculateDeltas(gpu, nil)
		assert.InDelta(t, 100.5, deltaUsage, 1e-9)
		assert.InDelta(t, 250.75, deltaPower, 1e-9)
		assert.InDelta(t, 300.25, deltaPowerPkg, 1e-9)
	})

	t.Run("with previous snapshot", func(t *testing.T) {
		gpu := &systemmodel.GPUData{
			Usage:    150.5,
			Power:    300.75,
			PowerPkg: 400.25,
		}
		snapshot := &gpuSnapshot{
			usage:    100.5,
			power:    250.75,
			powerPkg: 300.25,
		}
		deltaUsage, deltaPower, deltaPowerPkg := gm.calculateDeltas(gpu, snapshot)
		assert.InDelta(t, 50.0, deltaUsage, 0.01)
		assert.InDelta(t, 50.0, deltaPower, 0.01)
		assert.InDelta(t, 100.0, deltaPowerPkg, 0.01)
	})
}

func TestCalculateIntelGPUUsage(t *testing.T) {
	gm := &Manager{}

	t.Run("with no previous snapshot", func(t *testing.T) {
		gpuAvg := &systemmodel.GPUData{
			Engines: make(map[string]float64),
		}
		gpu := &systemmodel.GPUData{
			Engines: map[string]float64{
				"Render/3D": 80.0,
				"Video":     40.0,
				"Compute":   60.0,
			},
		}
		maxUsage := gm.calculateIntelGPUUsage(gpuAvg, gpu, nil, 2)

		assert.InDelta(t, 40.0, maxUsage, 1e-9, "Should return max engine usage (80/2=40)")
		assert.InDelta(t, 40.0, gpuAvg.Engines["Render/3D"], 1e-9)
		assert.InDelta(t, 20.0, gpuAvg.Engines["Video"], 1e-9)
		assert.InDelta(t, 30.0, gpuAvg.Engines["Compute"], 1e-9)
	})

	t.Run("with previous snapshot", func(t *testing.T) {
		gpuAvg := &systemmodel.GPUData{
			Engines: make(map[string]float64),
		}
		gpu := &systemmodel.GPUData{
			Engines: map[string]float64{
				"Render/3D": 180.0,
				"Video":     100.0,
				"Compute":   140.0,
			},
		}
		snapshot := &gpuSnapshot{
			engines: map[string]float64{
				"Render/3D": 80.0,
				"Video":     40.0,
				"Compute":   60.0,
			},
		}
		maxUsage := gm.calculateIntelGPUUsage(gpuAvg, gpu, snapshot, 5)

		// Deltas: Render/3D=100, Video=60, Compute=80 over 5 counts
		assert.InDelta(t, 20.0, maxUsage, 1e-9, "Should return max engine delta (100/5=20)")
		assert.InDelta(t, 20.0, gpuAvg.Engines["Render/3D"], 1e-9)
		assert.InDelta(t, 12.0, gpuAvg.Engines["Video"], 1e-9)
		assert.InDelta(t, 16.0, gpuAvg.Engines["Compute"], 1e-9)
	})

	t.Run("handles missing engine in snapshot", func(t *testing.T) {
		gpuAvg := &systemmodel.GPUData{
			Engines: make(map[string]float64),
		}
		gpu := &systemmodel.GPUData{
			Engines: map[string]float64{
				"Render/3D": 100.0,
				"NewEngine": 50.0,
			},
		}
		snapshot := &gpuSnapshot{
			engines: map[string]float64{
				"Render/3D": 80.0,
				// NewEngine doesn't exist in snapshot
			},
		}
		maxUsage := gm.calculateIntelGPUUsage(gpuAvg, gpu, snapshot, 2)

		assert.InDelta(t, 25.0, maxUsage, 1e-9)
		assert.InDelta(t, 10.0, gpuAvg.Engines["Render/3D"], 1e-9, "Should use delta for existing engine")
		assert.InDelta(t, 25.0, gpuAvg.Engines["NewEngine"], 1e-9, "Should use full value for new engine")
	})
}

func TestUpdateInstantaneousValues(t *testing.T) {
	gm := &Manager{}

	t.Run("updates temperature, memory used and total", func(t *testing.T) {
		gpuAvg := &systemmodel.GPUData{
			Temperature: 50.123,
			MemoryUsed:  1000.456,
			MemoryTotal: 8000.789,
		}
		gpu := &systemmodel.GPUData{
			Temperature: 75.567,
			MemoryUsed:  2500.891,
			MemoryTotal: 8192.234,
		}

		gm.updateInstantaneousValues(gpuAvg, gpu)

		assert.InDelta(t, 75.57, gpuAvg.Temperature, 1e-9, "Should update and round temperature")
		assert.InDelta(t, 2500.89, gpuAvg.MemoryUsed, 1e-9, "Should update and round memory used")
		assert.InDelta(t, 8192.23, gpuAvg.MemoryTotal, 1e-9, "Should update and round memory total")
	})
}

func TestStoreSnapshot(t *testing.T) {
	gm := &Manager{
		lastSnapshots: make(map[uint16]map[string]*gpuSnapshot),
	}

	t.Run("stores standard GPU snapshot", func(t *testing.T) {
		cacheKey := uint16(5000)
		gm.lastSnapshots[cacheKey] = make(map[string]*gpuSnapshot)

		gpu := &systemmodel.GPUData{
			Count:    10.0,
			Usage:    150.5,
			Power:    250.75,
			PowerPkg: 300.25,
		}

		gm.storeSnapshot("0", gpu, cacheKey)

		snapshot := gm.lastSnapshots[cacheKey]["0"]
		assert.NotNil(t, snapshot)
		assert.Equal(t, uint32(10), snapshot.count)
		assert.InDelta(t, 150.5, snapshot.usage, 1e-9)
		assert.InDelta(t, 250.75, snapshot.power, 1e-9)
		assert.InDelta(t, 300.25, snapshot.powerPkg, 1e-9)
		assert.Nil(t, snapshot.engines, "Should not have engines for standard GPU")
	})

	t.Run("stores Intel GPU snapshot with engines", func(t *testing.T) {
		cacheKey := uint16(10000)
		gm.lastSnapshots[cacheKey] = make(map[string]*gpuSnapshot)

		gpu := &systemmodel.GPUData{
			Count:    5.0,
			Usage:    100.0,
			Power:    200.0,
			PowerPkg: 250.0,
			Engines: map[string]float64{
				"Render/3D": 80.0,
				"Video":     40.0,
			},
		}

		gm.storeSnapshot("0", gpu, cacheKey)

		snapshot := gm.lastSnapshots[cacheKey]["0"]
		assert.NotNil(t, snapshot)
		assert.Equal(t, uint32(5), snapshot.count)
		assert.NotNil(t, snapshot.engines, "Should have engines for Intel GPU")
		assert.InDelta(t, 80.0, snapshot.engines["Render/3D"], 1e-9)
		assert.InDelta(t, 40.0, snapshot.engines["Video"], 1e-9)
		assert.Len(t, snapshot.engines, 2)
	})

	t.Run("overwrites existing snapshot", func(t *testing.T) {
		cacheKey := uint16(5000)
		gm.lastSnapshots[cacheKey] = make(map[string]*gpuSnapshot)

		// Store initial snapshot
		gpu1 := &systemmodel.GPUData{Count: 5.0, Usage: 100.0, Power: 200.0}
		gm.storeSnapshot("0", gpu1, cacheKey)

		// Store updated snapshot
		gpu2 := &systemmodel.GPUData{Count: 10.0, Usage: 250.0, Power: 400.0}
		gm.storeSnapshot("0", gpu2, cacheKey)

		snapshot := gm.lastSnapshots[cacheKey]["0"]
		assert.Equal(t, uint32(10), snapshot.count, "Should overwrite previous count")
		assert.InDelta(t, 250.0, snapshot.usage, 1e-9, "Should overwrite previous usage")
		assert.InDelta(t, 400.0, snapshot.power, 1e-9, "Should overwrite previous power")
	})
}

func TestCountGPUNames(t *testing.T) {
	t.Run("returns empty map for no GPUs", func(t *testing.T) {
		gm := &Manager{
			GpuDataMap: make(map[string]*systemmodel.GPUData),
		}
		counts := gm.countGPUNames()
		assert.Empty(t, counts)
	})

	t.Run("counts unique GPU names", func(t *testing.T) {
		gm := &Manager{
			GpuDataMap: map[string]*systemmodel.GPUData{
				"0": {Name: "GPU A"},
				"1": {Name: "GPU B"},
				"2": {Name: "GPU C"},
			},
		}
		counts := gm.countGPUNames()
		assert.Equal(t, 1, counts["GPU A"])
		assert.Equal(t, 1, counts["GPU B"])
		assert.Equal(t, 1, counts["GPU C"])
		assert.Len(t, counts, 3)
	})

	t.Run("counts duplicate GPU names", func(t *testing.T) {
		gm := &Manager{
			GpuDataMap: map[string]*systemmodel.GPUData{
				"0": {Name: "RTX 4090"},
				"1": {Name: "RTX 4090"},
				"2": {Name: "RTX 4090"},
				"3": {Name: "RTX 3080"},
			},
		}
		counts := gm.countGPUNames()
		assert.Equal(t, 3, counts["RTX 4090"])
		assert.Equal(t, 1, counts["RTX 3080"])
		assert.Len(t, counts, 2)
	})
}

func TestGPUDiscoveryLogMessage(t *testing.T) {
	assert.Equal(t, "GPU collector detected", gpuDiscoveryLogMessage("auto", []collectorSource{collectorSourceIntelGpuTop}, ""))
	assert.Equal(t, "GPU collectors detected", gpuDiscoveryLogMessage("auto", []collectorSource{collectorSourceNVML, collectorSourceIntelGpuTop}, ""))
	assert.Equal(t, "GPU monitoring disabled", gpuDiscoveryLogMessage("disabled", nil, "SKIP_GPU=true"))
	assert.Equal(t, "no GPU collector detected", gpuDiscoveryLogMessage("auto", nil, "no GPU collector detected"))
}

func TestInitializeSnapshots(t *testing.T) {
	t.Run("initializes all maps from scratch", func(t *testing.T) {
		gm := &Manager{}
		cacheKey := uint16(5000)

		gm.initializeSnapshots(cacheKey)

		assert.NotNil(t, gm.lastAvgData)
		assert.NotNil(t, gm.lastSnapshots)
		assert.NotNil(t, gm.lastSnapshots[cacheKey])
	})

	t.Run("initializes only missing maps", func(t *testing.T) {
		gm := &Manager{
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {}},
		}
		cacheKey := uint16(5000)

		gm.initializeSnapshots(cacheKey)

		assert.NotNil(t, gm.lastAvgData, "Should preserve existing lastAvgData")
		assert.NotNil(t, gm.lastSnapshots)
		assert.NotNil(t, gm.lastSnapshots[cacheKey])
	})

	t.Run("adds new cache key to existing snapshots", func(t *testing.T) {
		existingKey := uint16(5000)
		newKey := uint16(10000)

		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				existingKey: {"0": {count: 10}},
			},
		}

		gm.initializeSnapshots(newKey)

		assert.NotNil(t, gm.lastSnapshots[existingKey], "Should preserve existing cache key")
		assert.NotNil(t, gm.lastSnapshots[newKey], "Should add new cache key")
		assert.NotNil(t, gm.lastSnapshots[existingKey]["0"], "Should preserve existing snapshot data")
	})
}

func TestCalculateGPUAverage(t *testing.T) {
	t.Run("returns cached average when deltaCount is zero", func(t *testing.T) {
		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				5000: {
					"0": {count: 10, usage: 100, power: 200},
				},
			},
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {
				"0": {Usage: 50.0, Power: 100.0},
			}},
		}

		gpu := &systemmodel.GPUData{
			Count:       10.0, // Same as snapshot, so delta = 0
			Usage:       100.0,
			Power:       200.0,
			Temperature: 50.0, // Non-zero to avoid "suspended" check
		}

		result := gm.calculateGPUAverage("0", gpu, 5000)

		assert.InDelta(t, 50.0, result.Usage, 1e-9, "Should return cached average")
		assert.InDelta(t, 100.0, result.Power, 1e-9, "Should return cached average")
	})

	t.Run("returns zero value when GPU is suspended", func(t *testing.T) {
		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				5000: {
					"0": {count: 10, usage: 100, power: 200},
				},
			},
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {
				"0": {Usage: 50.0, Power: 100.0},
			}},
		}

		gpu := &systemmodel.GPUData{
			Name:        "Test GPU",
			Count:       10.0,
			Temperature: 0,
			MemoryUsed:  0,
		}

		result := gm.calculateGPUAverage("0", gpu, 5000)

		assert.InDelta(t, 0.0, result.Usage, 1e-9, "Should return zero usage")
		assert.InDelta(t, 0.0, result.Power, 1e-9, "Should return zero power")
	})

	// An Intel GPU reports engines but no temperature or memory, so between
	// samples it carries its last average forward instead of reading as zero.
	t.Run("carries last average for an engine GPU between samples", func(t *testing.T) {
		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				5000: {"0": {count: 10, engines: map[string]float64{"Render/3D": 300}}},
			},
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {
				"0": {Name: "Intel GPU", Usage: 30, Engines: map[string]float64{"Render/3D": 30}},
			}},
		}
		gpu := &systemmodel.GPUData{
			Name:    "Intel GPU",
			Count:   10, // no new sample since the snapshot
			Engines: map[string]float64{"Render/3D": 300},
		}

		result := gm.calculateGPUAverage("0", gpu, 5000)

		assert.InDelta(t, 30.0, result.Usage, 1e-9)
		assert.InDelta(t, 30.0, result.Engines["Render/3D"], 1e-9)
		assert.Equal(t, "Intel GPU", result.Name)

		// With no average yet, the GPU keeps its name.
		delete(gm.lastAvgData[5000], "0")
		assert.Equal(t, "Intel GPU", gm.calculateGPUAverage("0", gpu, 5000).Name)
	})

	t.Run("calculates average for standard GPU", func(t *testing.T) {
		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				5000: {},
			},
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {}},
		}

		gpu := &systemmodel.GPUData{
			Name:  "Test GPU",
			Count: 4.0,
			Usage: 200.0, // 200 / 4 = 50
			Power: 400.0, // 400 / 4 = 100
		}

		result := gm.calculateGPUAverage("0", gpu, 5000)

		assert.InDelta(t, 50.0, result.Usage, 1e-9)
		assert.InDelta(t, 100.0, result.Power, 1e-9)
		assert.Equal(t, "Test GPU", result.Name)
	})

	t.Run("calculates average for Intel GPU with engines", func(t *testing.T) {
		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				5000: {},
			},
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {}},
		}

		gpu := &systemmodel.GPUData{
			Name:     "Intel GPU",
			Count:    5.0,
			Power:    500.0,
			PowerPkg: 600.0,
			Engines: map[string]float64{
				"Render/3D": 100.0, // 100 / 5 = 20
				"Video":     50.0,  // 50 / 5 = 10
			},
		}

		result := gm.calculateGPUAverage("0", gpu, 5000)

		assert.InDelta(t, 100.0, result.Power, 1e-9)
		assert.InDelta(t, 120.0, result.PowerPkg, 1e-9)
		assert.InDelta(t, 20.0, result.Usage, 1e-9, "Should use max engine usage")
		assert.InDelta(t, 20.0, result.Engines["Render/3D"], 1e-9)
		assert.InDelta(t, 10.0, result.Engines["Video"], 1e-9)
	})

	t.Run("calculates delta from previous snapshot", func(t *testing.T) {
		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				5000: {
					"0": {
						count:    2,
						usage:    50.0,
						power:    100.0,
						powerPkg: 120.0,
					},
				},
			},
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {}},
		}

		gpu := &systemmodel.GPUData{
			Name:     "Test GPU",
			Count:    7.0,   // Delta = 7 - 2 = 5
			Usage:    200.0, // Delta = 200 - 50 = 150, avg = 150/5 = 30
			Power:    350.0, // Delta = 350 - 100 = 250, avg = 250/5 = 50
			PowerPkg: 420.0, // Delta = 420 - 120 = 300, avg = 300/5 = 60
		}

		result := gm.calculateGPUAverage("0", gpu, 5000)

		assert.InDelta(t, 30.0, result.Usage, 1e-9)
		assert.InDelta(t, 50.0, result.Power, 1e-9)
	})

	t.Run("stores result in lastAvgData", func(t *testing.T) {
		gm := &Manager{
			lastSnapshots: map[uint16]map[string]*gpuSnapshot{
				5000: {},
			},
			lastAvgData: map[uint16]map[string]systemmodel.GPUData{5000: {}},
		}

		gpu := &systemmodel.GPUData{
			Count: 2.0,
			Usage: 100.0,
			Power: 200.0,
		}

		result := gm.calculateGPUAverage("0", gpu, 5000)

		assert.Equal(t, result, gm.lastAvgData[5000]["0"], "Should store calculated average")
	})
}

//nolint:gocognit // upstream go-monitoring test, kept whole
func TestGPUCapabilitiesAndPriority(t *testing.T) {
	// Save original PATH
	hasAmdSysfs := (&Manager{}).hasAmdSysfs()

	tests := []struct {
		name           string
		setupCommands  func(string) error
		wantNvidiaSmi  bool
		wantRocmSmi    bool
		wantTegrastats bool
		wantNvtop      bool
		wantErr        bool
	}{
		{
			name: "nvidia-smi not available",
			setupCommands: func(_ string) error {
				return nil
			},
			wantNvidiaSmi:  false,
			wantRocmSmi:    false,
			wantTegrastats: false,
			wantNvtop:      false,
			wantErr:        true,
		},
		{
			name: "nvidia-smi available",
			setupCommands: func(tempDir string) error {
				path := filepath.Join(tempDir, "nvidia-smi")
				script := `#!/bin/sh
echo "test"`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			wantNvidiaSmi:  true,
			wantTegrastats: false,
			wantRocmSmi:    false,
			wantNvtop:      false,
			wantErr:        false,
		},
		{
			name: "rocm-smi available",
			setupCommands: func(tempDir string) error {
				path := filepath.Join(tempDir, "rocm-smi")
				script := `#!/bin/sh
echo "test"`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			wantNvidiaSmi:  false,
			wantRocmSmi:    true,
			wantTegrastats: false,
			wantNvtop:      false,
			wantErr:        false,
		},
		{
			name: "tegrastats available",
			setupCommands: func(tempDir string) error {
				path := filepath.Join(tempDir, "tegrastats")
				script := `#!/bin/sh
echo "test"`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			wantNvidiaSmi:  false,
			wantRocmSmi:    false,
			wantTegrastats: true,
			wantNvtop:      false,
			wantErr:        false,
		},
		{
			name: "nvtop available",
			setupCommands: func(tempDir string) error {
				path := filepath.Join(tempDir, "nvtop")
				script := `#!/bin/sh
echo "[]"`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			wantNvidiaSmi:  false,
			wantRocmSmi:    false,
			wantTegrastats: false,
			wantNvtop:      true,
			wantErr:        false,
		},
		{
			name: "no gpu tools available",
			setupCommands: func(_ string) error {
				t.Setenv("PATH", "")
				return nil
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			t.Setenv("PATH", tempDir)
			if err := tt.setupCommands(tempDir); err != nil {
				t.Fatal(err)
			}

			gm := &Manager{}
			caps := gm.discoverGpuCapabilities()
			var err error
			if !hasAnyGpuCollector(caps) {
				err = errors.New(noGPUFoundMsg)
			}
			priorities := gm.resolveAutoCollectorPriority(caps)
			hasPriority := func(source collectorSource) bool {
				return slices.Contains(priorities, source)
			}
			gotNvidiaSmi := hasPriority(collectorSourceNvidiaSMI)
			gotRocmSmi := hasPriority(collectorSourceRocmSMI)
			gotTegrastats := caps.hasTegrastats
			gotNvtop := caps.hasNvtop

			t.Logf("nvidiaSmi: %v, rocmSmi: %v, tegrastats: %v", gotNvidiaSmi, gotRocmSmi, gotTegrastats)

			wantErr := tt.wantErr
			if hasAmdSysfs && (tt.name == "nvidia-smi not available" || tt.name == "no gpu tools available") {
				wantErr = false
			}
			if wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantNvidiaSmi, gotNvidiaSmi)
			assert.Equal(t, tt.wantRocmSmi, gotRocmSmi)
			assert.Equal(t, tt.wantTegrastats, gotTegrastats)
			assert.Equal(t, tt.wantNvtop, gotNvtop)
		})
	}
}

//nolint:gocognit // upstream go-monitoring test, kept whole
func TestCollectorStartHelpers(t *testing.T) {
	// Set up temp dir with the commands
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	tests := []struct {
		name     string
		command  string
		setup    func(t *testing.T) error
		validate func(t *testing.T, gm *Manager)
		gm       *Manager
	}{
		{
			name:    "nvidia-smi collector",
			command: "nvidia-smi",
			setup: func(t *testing.T) error {
				path := filepath.Join(dir, "nvidia-smi")
				script := `#!/bin/sh
echo "0, NVIDIA Test GPU, 50, 1024, 4096, 25, 100"`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			validate: func(t *testing.T, gm *Manager) {
				gpu, exists := gpuDataForTest(gm, "0")
				assert.True(t, exists)
				if exists {
					assert.Equal(t, "Test GPU", gpu.Name)
					assert.InDelta(t, 50.0, gpu.Temperature, 1e-9)

				}
			},
		},
		{
			name:    "rocm-smi collector",
			command: "rocm-smi",
			setup: func(t *testing.T) error {
				path := filepath.Join(dir, "rocm-smi")
				script := `#!/bin/sh
echo '{"card0": {"Temperature (Sensor edge) (C)": "49.0", "Current Socket Graphics Package Power (W)": "28.159", "GPU use (%)": "0", "VRAM Total Memory (B)": "536870912", "VRAM Total Used Memory (B)": "445550592", "Card Series": "Rembrandt [Radeon 680M]", "Card Model": "0x1681", "Card Vendor": "Advanced Micro Devices, Inc. [AMD/ATI]", "Card SKU": "REMBRANDT", "Subsystem ID": "0x8a22", "Device Rev": "0xc8", "Node ID": "1", "GUID": "34756", "GFX Version": "gfx1035"}}'`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			validate: func(t *testing.T, gm *Manager) {
				gpu, exists := gpuDataForTest(gm, "34756")
				assert.True(t, exists)
				if exists {
					assert.Equal(t, "Rembrandt [Radeon 680M]", gpu.Name)
					assert.InDelta(t, 49.0, gpu.Temperature, 0.01)
					assert.InDelta(t, 28.159, gpu.Power, 0.01)
				}
			},
		},
		{
			name:    "tegrastats collector",
			command: "tegrastats",
			setup: func(t *testing.T) error {
				path := filepath.Join(dir, "tegrastats")
				script := `#!/bin/sh
echo "11-14-2024 22:54:33 RAM 1024/4096MB GR3D_FREQ 80% tj@70C VDD_GPU_SOC 1000mW"`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			validate: func(t *testing.T, gm *Manager) {
				gpu, exists := gpuDataForTest(gm, "0")
				assert.True(t, exists)
				if exists {
					assert.InDelta(t, 70.0, gpu.Temperature, 0.1)
				}
			},
			gm: &Manager{
				GpuDataMap: map[string]*systemmodel.GPUData{
					"0": {},
				},
			},
		},
		{
			name:    "nvtop collector",
			command: "nvtop",
			setup: func(t *testing.T) error {
				path := filepath.Join(dir, "nvtop")
				script := `#!/bin/sh
echo '[{"device_name":"NVIDIA Test GPU","temp":"52C","power_draw":"31W","gpu_util":"37%","mem_total":"4294967296","mem_used":"536870912","processes":[]}]'`
				if err := os.WriteFile(path, []byte(script), 0755); err != nil {
					return err
				}
				return nil
			},
			validate: func(t *testing.T, gm *Manager) {
				gpu, exists := gpuDataForTest(gm, "n0")
				assert.True(t, exists)
				if exists {
					assert.Equal(t, "NVIDIA Test GPU", gpu.Name)
					assert.InDelta(t, 52.0, gpu.Temperature, 1e-9)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.setup(t); err != nil {
				t.Fatal(err)
			}
			if tt.gm == nil {
				tt.gm = &Manager{
					GpuDataMap: make(map[string]*systemmodel.GPUData),
				}
			}
			tt.gm.ctx, tt.gm.cancel = context.WithCancel(context.Background())
			t.Cleanup(tt.gm.Stop)
			switch tt.command {
			case nvidiaSmiCmd:
				tt.gm.startNvidiaSmiCollector(tt.gm.ctx, "4")
			case rocmSmiCmd:
				tt.gm.startRocmSmiCollector(tt.gm.ctx, 4300*time.Millisecond)
			case tegraStatsCmd:
				tt.gm.startTegraStatsCollector(tt.gm.ctx, "3700")
			case nvtopCmd:
				tt.gm.startNvtopCollector(tt.gm.ctx, "30", nil)
			default:
				t.Fatalf("unknown test command %q", tt.command)
			}
			time.Sleep(50 * time.Millisecond) // Give collector time to run
			tt.validate(t, tt.gm)
		})
	}
}

func TestNewManagerPriorityNvtopFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GPU_COLLECTOR", "nvtop,nvidia-smi")

	nvtopPath := filepath.Join(dir, "nvtop")
	nvtopScript := `#!/bin/sh
echo 'not-json'`
	require.NoError(t, os.WriteFile(nvtopPath, []byte(nvtopScript), 0755))

	nvidiaPath := filepath.Join(dir, "nvidia-smi")
	nvidiaScript := `#!/bin/sh
echo "0, NVIDIA Priority GPU, 45, 512, 2048, 12, 25"`
	require.NoError(t, os.WriteFile(nvidiaPath, []byte(nvidiaScript), 0755))

	gm, err := NewManager()
	require.NoError(t, err)
	require.NotNil(t, gm)
	startManagerForTest(t, gm)

	time.Sleep(150 * time.Millisecond)
	gpu, ok := gpuDataForTest(gm, "0")
	require.True(t, ok)
	assert.Equal(t, "Priority GPU", gpu.Name)
	assert.InDelta(t, 45.0, gpu.Temperature, 1e-9)
}

func TestNewManagerPriorityMixedCollectors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GPU_COLLECTOR", "intel_gpu_top,rocm-smi")

	intelPath := filepath.Join(dir, "intel_gpu_top")
	intelScript := `#!/bin/sh
echo "Freq MHz      IRQ RC6     Power W     IMC MiB/s             RCS             VCS"
echo " req  act       /s   %   gpu   pkg     rd     wr       %  se  wa       %  se  wa"
echo "226  223      338  58  2.00  2.69   1820    965   0.00    0   0    0.00   0   0"
echo "189  187      412  67  1.80  2.45   1950    823   8.50    2   1    15.00   1   0"
`
	require.NoError(t, os.WriteFile(intelPath, []byte(intelScript), 0755))

	rocmPath := filepath.Join(dir, "rocm-smi")
	rocmScript := `#!/bin/sh
echo '{"card0": {"Temperature (Sensor edge) (C)": "49.0", "Current Socket Graphics Package Power (W)": "28.159", "GPU use (%)": "0", "VRAM Total Memory (B)": "536870912", "VRAM Total Used Memory (B)": "445550592", "Card Series": "Rembrandt [Radeon 680M]", "GUID": "34756"}}'
`
	require.NoError(t, os.WriteFile(rocmPath, []byte(rocmScript), 0755))

	gm, err := NewManager()
	require.NoError(t, err)
	require.NotNil(t, gm)
	startManagerForTest(t, gm)

	time.Sleep(150 * time.Millisecond)
	_, intelOk := gpuDataForTest(gm, "i0")
	_, amdOk := gpuDataForTest(gm, "34756")
	assert.True(t, intelOk)
	assert.True(t, amdOk)
}

func TestNewManagerPriorityNvmlFallbackToNvidiaSmi(t *testing.T) {
	withoutNVMLLibrary(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GPU_COLLECTOR", "nvml,nvidia-smi")

	nvidiaPath := filepath.Join(dir, "nvidia-smi")
	nvidiaScript := `#!/bin/sh
echo "0, NVIDIA Fallback GPU, 41, 256, 1024, 8, 14"`
	require.NoError(t, os.WriteFile(nvidiaPath, []byte(nvidiaScript), 0755))

	gm, err := NewManager()
	require.NoError(t, err)
	require.NotNil(t, gm)
	startManagerForTest(t, gm)

	time.Sleep(150 * time.Millisecond)
	gpu, ok := gpuDataForTest(gm, "0")
	require.True(t, ok)
	assert.Equal(t, "Fallback GPU", gpu.Name)
}

func TestNewManagerConfiguredCollectorsMustStart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	t.Run("configured valid collector unavailable", func(t *testing.T) {
		t.Setenv("GPU_COLLECTOR", "nvidia-smi")
		gm, err := NewManager()
		require.NoError(t, err)
		require.NotNil(t, gm)
		err = gm.Start(context.Background())
		gm.Stop()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no configured GPU collectors are available")
	})

	t.Run("configured collector list has only unknown entries", func(t *testing.T) {
		t.Setenv("GPU_COLLECTOR", "bad,unknown")
		gm, err := NewManager()
		require.NoError(t, err)
		require.NotNil(t, gm)
		err = gm.Start(context.Background())
		gm.Stop()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no configured GPU collectors are available")
	})
}

func TestCollectorDefinitionsNvmlDoesNotRequireNvidiaSmi(t *testing.T) {
	gm := &Manager{}
	definitions := gm.collectorDefinitions(context.Background(), gpuCapabilities{})
	require.Contains(t, definitions, collectorSourceNVML)
	assert.True(t, definitions[collectorSourceNVML].available)
}

func TestNewManagerConfiguredNvmlBypassesCapabilityGate(t *testing.T) {
	withoutNVMLLibrary(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GPU_COLLECTOR", "nvml")

	gm, err := NewManager()
	require.NoError(t, err)
	require.NotNil(t, gm)
	err = gm.Start(context.Background())
	gm.Stop()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no configured GPU collectors are available")
	assert.NotContains(t, err.Error(), noGPUFoundMsg)
}

func TestNewManagerJetsonIgnoresCollectorConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GPU_COLLECTOR", "nvidia-smi")

	tegraPath := filepath.Join(dir, "tegrastats")
	tegraScript := `#!/bin/sh
echo "11-14-2024 22:54:33 RAM 1024/4096MB GR3D_FREQ 80% tj@70C VDD_GPU_SOC 1000mW"`
	require.NoError(t, os.WriteFile(tegraPath, []byte(tegraScript), 0755))

	gm, err := NewManager()
	require.NoError(t, err)
	require.NotNil(t, gm)
	startManagerForTest(t, gm)

	time.Sleep(100 * time.Millisecond)
	gpu, ok := gpuDataForTest(gm, "0")
	require.True(t, ok)
	assert.Equal(t, "GPU", gpu.Name)
}

// TestAccumulationTableDriven tests the accumulation behavior for all three GPU types
//
//nolint:gocognit // upstream go-monitoring test, kept whole
func TestAccumulation(t *testing.T) {
	type expectedGPUValues struct {
		temperature float64
		memoryUsed  float64
		memoryTotal float64
		usage       float64
		power       float64
		count       float64
		avgUsage    float64
		avgPower    float64
	}

	tests := []struct {
		name           string
		initialGPUData map[string]*systemmodel.GPUData
		dataSamples    [][]byte
		parser         func(*Manager) func([]byte) bool
		expectedValues map[string]expectedGPUValues
	}{
		{
			name: "Jetson GPU accumulation",
			initialGPUData: map[string]*systemmodel.GPUData{
				"0": {
					Name:        "Jetson",
					Temperature: 0,
					Usage:       0,
					Power:       0,
					Count:       0,
				},
			},
			dataSamples: [][]byte{
				[]byte("11-14-2024 22:54:33 RAM 1024/4096MB GR3D_FREQ 30% tj@50.5C VDD_GPU_SOC 1000mW"),
				[]byte("11-14-2024 22:54:33 RAM 1024/4096MB GR3D_FREQ 40% tj@60.5C VDD_GPU_SOC 1200mW"),
				[]byte("11-14-2024 22:54:33 RAM 1024/4096MB GR3D_FREQ 50% tj@70.5C VDD_GPU_SOC 1400mW"),
			},
			parser: func(gm *Manager) func([]byte) bool {
				return gm.getJetsonParser()
			},
			expectedValues: map[string]expectedGPUValues{
				"0": {
					temperature: 70.5,  // Last value
					memoryUsed:  1024,  // Last value
					memoryTotal: 4096,  // Last value
					usage:       120.0, // Accumulated: 30 + 40 + 50
					power:       3.6,   // Accumulated: 1.0 + 1.2 + 1.4
					count:       3,
					avgUsage:    40.0, // 120 / 3
					avgPower:    1.2,  // 3.6 / 3
				},
			},
		},
		{
			name:           "NVIDIA GPU accumulation",
			initialGPUData: map[string]*systemmodel.GPUData{
				// NVIDIA parser will create the GPU data entries
			},
			dataSamples: [][]byte{
				[]byte("0, NVIDIA GeForce RTX 3080, 50, 5000, 10000, 30, 200"),
				[]byte("0, NVIDIA GeForce RTX 3080, 60, 6000, 10000, 40, 250"),
				[]byte("0, NVIDIA GeForce RTX 3080, 70, 7000, 10000, 50, 300"),
			},
			parser: func(gm *Manager) func([]byte) bool {
				return gm.parseNvidiaData
			},
			expectedValues: map[string]expectedGPUValues{
				"0": {
					temperature: 70.0,            // Last value
					memoryUsed:  7000.0 / 1.024,  // Last value
					memoryTotal: 10000.0 / 1.024, // Last value
					usage:       120.0,           // Accumulated: 30 + 40 + 50
					power:       750.0,           // Accumulated: 200 + 250 + 300
					count:       3,
					avgUsage:    40.0,  // 120 / 3
					avgPower:    250.0, // 750 / 3
				},
			},
		},
		{
			name:           "AMD GPU accumulation",
			initialGPUData: map[string]*systemmodel.GPUData{
				// AMD parser will create the GPU data entries
			},
			dataSamples: [][]byte{
				[]byte(`{"card0": {"GUID": "34756", "Temperature (Sensor edge) (C)": "50.0", "Current Socket Graphics Package Power (W)": "100.0", "GPU use (%)": "30", "VRAM Total Memory (B)": "10737418240", "VRAM Total Used Memory (B)": "1073741824", "Card Series": "Radeon RX 6800"}}`),
				[]byte(`{"card0": {"GUID": "34756", "Temperature (Sensor edge) (C)": "60.0", "Current Socket Graphics Package Power (W)": "150.0", "GPU use (%)": "40", "VRAM Total Memory (B)": "10737418240", "VRAM Total Used Memory (B)": "2147483648", "Card Series": "Radeon RX 6800"}}`),
				[]byte(`{"card0": {"GUID": "34756", "Temperature (Sensor edge) (C)": "70.0", "Current Socket Graphics Package Power (W)": "200.0", "GPU use (%)": "50", "VRAM Total Memory (B)": "10737418240", "VRAM Total Used Memory (B)": "3221225472", "Card Series": "Radeon RX 6800"}}`),
			},
			parser: func(gm *Manager) func([]byte) bool {
				return gm.parseAmdData
			},
			expectedValues: map[string]expectedGPUValues{
				"34756": {
					temperature: 70.0,                          // Last value
					memoryUsed:  3221225472.0 / (1024 * 1024),  // Last value
					memoryTotal: 10737418240.0 / (1024 * 1024), // Last value
					usage:       120.0,                         // Accumulated: 30 + 40 + 50
					power:       450.0,                         // Accumulated: 100 + 150 + 200
					count:       3,
					avgUsage:    40.0,  // 120 / 3
					avgPower:    150.0, // 450 / 3
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a new Manager for each test
			gm := &Manager{
				GpuDataMap: tt.initialGPUData,
			}

			// Get the parser function
			parser := tt.parser(gm)

			// Process each data sample
			for i, sample := range tt.dataSamples {
				valid := parser(sample)
				assert.True(t, valid, "Sample %d should be valid", i)
			}

			// Check accumulated values
			for id, expected := range tt.expectedValues {
				gpu, exists := gm.GpuDataMap[id]
				assert.True(t, exists, "GPU with ID %s should exist", id)
				if !exists {
					continue
				}

				assert.InDelta(t, expected.temperature, gpu.Temperature, 1e-9, "Temperature should match")
				assert.InDelta(t, expected.memoryUsed, gpu.MemoryUsed, 1e-9, "Memory used should match")
				assert.InDelta(t, expected.memoryTotal, gpu.MemoryTotal, 1e-9, "Memory total should match")
				assert.InDelta(t, expected.usage, gpu.Usage, 1e-9, "Usage should match")
				assert.InDelta(t, expected.power, gpu.Power, 1e-9, "Power should match")
				assert.InDelta(t, expected.count, gpu.Count, 1e-9, "Count should match")
			}

			// Verify average calculation in GetCurrentData
			cacheKey := uint16(5000)
			result := gm.GetCurrentData(cacheKey)
			for id, expected := range tt.expectedValues {
				gpu, exists := result[id]
				assert.True(t, exists, "GPU with ID %s should exist in GetCurrentData result", id)
				if !exists {
					continue
				}

				assert.InDelta(t, expected.temperature, gpu.Temperature, 1e-9, "Temperature in GetCurrentData should match")
				assert.InDelta(t, expected.avgUsage, gpu.Usage, 1e-9, "Average usage in GetCurrentData should match")
				assert.InDelta(t, expected.avgPower, gpu.Power, 1e-9, "Average power in GetCurrentData should match")
			}

			// Verify that accumulators in the original map are NOT reset (they keep growing)
			for id, expected := range tt.expectedValues {
				gpu, exists := gm.GpuDataMap[id]
				assert.True(t, exists, "GPU with ID %s should still exist after GetCurrentData", id)
				if !exists {
					continue
				}
				assert.InDelta(t, expected.count, gpu.Count, 1e-9, "Count should remain at accumulated value for GPU ID %s", id)
				assert.InDelta(t, expected.usage, gpu.Usage, 1e-9, "Usage should remain at accumulated value for GPU ID %s", id)
				assert.InDelta(t, expected.power, gpu.Power, 1e-9, "Power should remain at accumulated value for GPU ID %s", id)
			}
		})
	}
}

func TestIntelUpdateFromStats(t *testing.T) {
	gm := &Manager{
		GpuDataMap: make(map[string]*systemmodel.GPUData),
	}

	// First sample with power and two engines
	sample1 := intelGpuStats{
		PowerGPU: 10.5,
		Engines: map[string]float64{
			"Render/3D": 20.0,
			"Video":     5.0,
		},
	}

	ok := gm.updateIntelFromStats(&sample1)
	assert.True(t, ok)

	gpu := gm.GpuDataMap["i0"]
	require.NotNil(t, gpu)
	assert.Equal(t, "GPU", gpu.Name)
	assert.InDelta(t, 10.5, gpu.Power, 1e-9)
	assert.InDelta(t, 20.0, gpu.Engines["Render/3D"], 1e-9)
	assert.InDelta(t, 5.0, gpu.Engines["Video"], 1e-9)
	assert.InDelta(t, float64(1), gpu.Count, 1e-9)

	// Second sample with zero power (should not add) and additional engine busy
	sample2 := intelGpuStats{
		PowerGPU: 0.0,
		Engines: map[string]float64{
			"Render/3D": 10.0,
			"Video":     2.5,
			"Blitter":   1.0,
		},
	}
	// zero power should not increment power accumulator

	ok = gm.updateIntelFromStats(&sample2)
	assert.True(t, ok)

	gpu = gm.GpuDataMap["i0"]
	require.NotNil(t, gpu)
	assert.InDelta(t, 10.5, gpu.Power, 1e-9)
	assert.InDelta(t, 30.0, gpu.Engines["Render/3D"], 1e-9) // 20 + 10
	assert.InDelta(t, 7.5, gpu.Engines["Video"], 1e-9)      // 5 + 2.5
	assert.InDelta(t, 1.0, gpu.Engines["Blitter"], 1e-9)
	assert.InDelta(t, float64(2), gpu.Count, 1e-9)
}

func TestIntelCollectorStreaming(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	// Create a fake intel_gpu_top that prints -l format with four samples (first will be skipped) and exits
	scriptPath := filepath.Join(dir, "intel_gpu_top")
	script := `#!/bin/sh
echo "Freq MHz      IRQ RC6     Power W     IMC MiB/s             RCS             BCS             VCS"
echo " req  act       /s   %   gpu   pkg     rd     wr       %  se  wa       %  se  wa       %  se  wa"
echo "373  373      224  45  1.50  4.13   2554    714   12.34   0   0    0.00   0   0    5.00   0   0"
echo "226  223      338  58  2.00  2.69   1820    965   0.00    0   0    0.00   0   0    0.00   0   0"
echo "189  187      412  67  1.80  2.45   1950    823   8.50    2   1    15.00   1   0    22.00  0   1"
echo "298  295      278  51  2.20  3.12   1675    942   5.75    1   2    9.50    3   1    12.00  1   0"`
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	gm := &Manager{
		GpuDataMap: make(map[string]*systemmodel.GPUData),
	}

	// Run the collector once; it should read four samples but skip the first and return
	if err := gm.collectIntelStats(context.Background()); err != nil {
		t.Fatalf("collectIntelStats error: %v", err)
	}

	gpu := gm.GpuDataMap["i0"]
	require.NotNil(t, gpu)
	// Power should be sum of samples 2-4 (first is skipped): 2.0 + 1.8 + 2.2 = 6.0
	assert.InDelta(t, 6.0, gpu.Power, 1e-9)
	assert.InDelta(t, 8.26, gpu.PowerPkg, 0.01) // Allow small floating point differences
	// Engines aggregated from samples 2-4
	assert.InDelta(t, 14.25, gpu.Engines["Render/3D"], 1e-9) // 0.00 + 8.50 + 5.75
	assert.InDelta(t, 34.0, gpu.Engines["Video"], 1e-9)      // 0.00 + 22.00 + 12.00
	assert.InDelta(t, 24.5, gpu.Engines["Blitter"], 1e-9)    // 0.00 + 15.00 + 9.50
	// Count should be 3 samples (first is skipped)
	assert.InDelta(t, float64(3), gpu.Count, 1e-9)
}

func TestParseIntelHeaders(t *testing.T) {
	tests := []struct {
		name              string
		header1           string
		header2           string
		wantEngineNames   []string
		wantFriendlyNames []string
		wantPowerIndex    int
		wantPreEngineCols int
	}{
		{
			name:              "basic headers with RCS BCS VCS",
			header1:           "Freq MHz      IRQ RC6     Power W     IMC MiB/s             RCS             BCS             VCS",
			header2:           " req  act       /s   %   gpu   pkg     rd     wr       %  se  wa       %  se  wa       %  se  wa",
			wantEngineNames:   []string{"RCS", "BCS", "VCS"},
			wantFriendlyNames: []string{"Render/3D", "Blitter", "Video"},
			wantPowerIndex:    4, // "gpu" is at index 4
			wantPreEngineCols: 8, // 17 total cols - 3*3 = 8
		},
		{
			name:              "basic headers with RCS BCS VCS using index in name",
			header1:           "Freq MHz      IRQ RC6     Power W     IMC MiB/s           RCS/0           BCS/1           VCS/2",
			header2:           " req  act       /s   %   gpu   pkg     rd     wr       %  se  wa       %  se  wa       %  se  wa",
			wantEngineNames:   []string{"RCS", "BCS", "VCS"},
			wantFriendlyNames: []string{"Render/3D", "Blitter", "Video"},
			wantPowerIndex:    4, // "gpu" is at index 4
			wantPreEngineCols: 8, // 17 total cols - 3*3 = 8
		},
		{
			name:              "headers with only RCS",
			header1:           "Freq MHz      IRQ RC6     Power W     IMC MiB/s             RCS",
			header2:           " req  act       /s   %   gpu   pkg     rd     wr       %  se  wa",
			wantEngineNames:   []string{"RCS"},
			wantFriendlyNames: []string{"Render/3D"},
			wantPowerIndex:    4,
			wantPreEngineCols: 8, // 11 total - 3*1 = 8
		},
		{
			name:              "headers with VECS and CCS",
			header1:           "Freq MHz      IRQ RC6     Power W     IMC MiB/s             VECS            CCS",
			header2:           " req  act       /s   %   gpu   pkg     rd     wr       %  se  wa     %  se  wa",
			wantEngineNames:   []string{"VECS", "CCS"},
			wantFriendlyNames: []string{"VideoEnhance", "Compute"},
			wantPowerIndex:    4,
			wantPreEngineCols: 8, // 14 total - 3*2 = 8
		},
		{
			name:              "no engines",
			header1:           "Freq MHz      IRQ RC6     Power W     IMC MiB/s",
			header2:           " req  act       /s   %   gpu   pkg     rd     wr",
			wantEngineNames:   nil, // no engines found, slices remain nil
			wantFriendlyNames: nil,
			wantPowerIndex:    -1, // no engines, so no search
			wantPreEngineCols: 0,
		},
		{
			name:              "power index not found",
			header1:           "Freq MHz      IRQ RC6     Power W     IMC MiB/s             RCS",
			header2:           " req  act       /s   %   pkg   cpu     rd     wr       %  se  wa", // no "gpu"
			wantEngineNames:   []string{"RCS"},
			wantFriendlyNames: []string{"Render/3D"},
			wantPowerIndex:    -1, // "gpu" not found
			wantPreEngineCols: 8,  // 11 total - 3*1 = 8
		},
		{
			name:              "empty headers",
			header1:           "",
			header2:           "",
			wantEngineNames:   nil, // empty input, slices remain nil
			wantFriendlyNames: nil,
			wantPowerIndex:    -1,
			wantPreEngineCols: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gm := &Manager{}
			engineNames, friendlyNames, powerIndex, preEngineCols := gm.parseIntelHeaders(tt.header1, tt.header2)

			assert.Equal(t, tt.wantEngineNames, engineNames)
			assert.Equal(t, tt.wantFriendlyNames, friendlyNames)
			assert.Equal(t, tt.wantPowerIndex, powerIndex)
			assert.Equal(t, tt.wantPreEngineCols, preEngineCols)
		})
	}
}

func TestParseIntelData(t *testing.T) {
	tests := []struct {
		name          string
		line          string
		engineNames   []string
		friendlyNames []string
		powerIndex    int
		preEngineCols int
		wantPowerGPU  float64
		wantEngines   map[string]float64
		wantErr       error
	}{
		{
			name:          "basic data with power and engines",
			line:          "373  373      224  45  1.50  4.13   2554    714   12.34   0   0    0.00   0   0    5.00   0   0",
			engineNames:   []string{"RCS", "BCS", "VCS"},
			friendlyNames: []string{"Render/3D", "Blitter", "Video"},
			powerIndex:    4,
			preEngineCols: 8,
			wantPowerGPU:  1.50,
			wantEngines: map[string]float64{
				"Render/3D": 12.34,
				"Blitter":   0.00,
				"Video":     5.00,
			},
		},
		{
			name:          "data with zero power",
			line:          "226  223      338  58  0.00  2.69   1820    965   0.00    0   0    0.00   0   0    0.00   0   0",
			engineNames:   []string{"RCS", "BCS", "VCS"},
			friendlyNames: []string{"Render/3D", "Blitter", "Video"},
			powerIndex:    4,
			preEngineCols: 8,
			wantPowerGPU:  0.00,
			wantEngines: map[string]float64{
				"Render/3D": 0.00,
				"Blitter":   0.00,
				"Video":     0.00,
			},
		},
		{
			name:          "data with no power index",
			line:          "373  373      224  45  1.50  4.13   2554    714   12.34   0   0    0.00   0   0    5.00   0   0",
			engineNames:   []string{"RCS", "BCS", "VCS"},
			friendlyNames: []string{"Render/3D", "Blitter", "Video"},
			powerIndex:    -1,
			preEngineCols: 8,
			wantPowerGPU:  0.0, // no power parsed
			wantEngines: map[string]float64{
				"Render/3D": 12.34,
				"Blitter":   0.00,
				"Video":     5.00,
			},
		},
		{
			name:          "data with insufficient columns",
			line:          "373  373      224  45  1.50", // too few columns
			engineNames:   []string{"RCS", "BCS", "VCS"},
			friendlyNames: []string{"Render/3D", "Blitter", "Video"},
			powerIndex:    4,
			preEngineCols: 8,
			wantPowerGPU:  0.0,
			wantEngines:   nil, // empty sample returned
			wantErr:       errNoValidData,
		},
		{
			name:          "empty line",
			line:          "",
			engineNames:   []string{"RCS"},
			friendlyNames: []string{"Render/3D"},
			powerIndex:    4,
			preEngineCols: 8,
			wantPowerGPU:  0.0,
			wantEngines:   nil,
			wantErr:       errNoValidData,
		},
		{
			name:          "data with invalid power value",
			line:          "373  373      224  45  N/A  4.13   2554    714   12.34   0   0    0.00   0   0    5.00   0   0",
			engineNames:   []string{"RCS", "BCS", "VCS"},
			friendlyNames: []string{"Render/3D", "Blitter", "Video"},
			powerIndex:    4,
			preEngineCols: 8,
			wantPowerGPU:  0.0, // N/A can't be parsed
			wantEngines: map[string]float64{
				"Render/3D": 12.34,
				"Blitter":   0.00,
				"Video":     5.00,
			},
		},
		{
			name:          "data with invalid engine value",
			line:          "373  373      224  45  1.50  4.13   2554    714   N/A     0   0    0.00   0   0    5.00   0   0",
			engineNames:   []string{"RCS", "BCS", "VCS"},
			friendlyNames: []string{"Render/3D", "Blitter", "Video"},
			powerIndex:    4,
			preEngineCols: 8,
			wantPowerGPU:  1.50,
			wantEngines: map[string]float64{
				"Render/3D": 0.0, // N/A becomes 0
				"Blitter":   0.00,
				"Video":     5.00,
			},
		},
		{
			name:          "data with no engines",
			line:          "373  373      224  45  1.50  4.13   2554    714",
			engineNames:   []string{},
			friendlyNames: []string{},
			powerIndex:    4,
			preEngineCols: 8,
			wantPowerGPU:  1.50,
			wantEngines:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gm := &Manager{}
			sample, err := gm.parseIntelData(tt.line, tt.engineNames, tt.friendlyNames, tt.powerIndex, tt.preEngineCols)
			assert.Equal(t, tt.wantErr, err)

			assert.InDelta(t, tt.wantPowerGPU, sample.PowerGPU, 1e-9)
			assert.Equal(t, tt.wantEngines, sample.Engines)
		})
	}
}

func TestIntelCollectorDeviceEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	// Prepare a file to capture args
	argsFile := filepath.Join(dir, "args.txt")

	// Create a fake intel_gpu_top that records its arguments and prints minimal valid output
	scriptPath := filepath.Join(dir, "intel_gpu_top")
	script := fmt.Sprintf(`#!/bin/sh
echo "$@" > %s
echo "Freq MHz      IRQ RC6     Power W     IMC MiB/s             RCS             VCS"
echo " req  act       /s   %%   gpu   pkg     rd     wr       %%  se  wa       %%  se  wa"
echo "226  223      338  58  2.00  2.69   1820    965   0.00    0   0    0.00   0   0"
echo "189  187      412  67  1.80  2.45   1950    823   8.50    2   1    15.00   1   0"
`, argsFile)
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	// Set device selector via prefixed env var
	t.Setenv("INTEL_GPU_DEVICE", "sriov")

	gm := &Manager{GpuDataMap: make(map[string]*systemmodel.GPUData)}
	if err := gm.collectIntelStats(context.Background()); err != nil {
		t.Fatalf("collectIntelStats error: %v", err)
	}

	// Verify that -d sriov was passed
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("failed reading args file: %v", err)
	}
	argsStr := strings.TrimSpace(string(data))
	require.Contains(t, argsStr, "-d sriov")
	require.Contains(t, argsStr, "-s ")
	require.Contains(t, argsStr, "-l")
}

func TestRocmSmiCollectorRecoversAfterTransientFailures(t *testing.T) {
	retryWaitTime = time.Millisecond
	t.Cleanup(func() { retryWaitTime = 5 * time.Second })

	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	// The first maxFailureRetries+1 runs print nothing parsable, later runs succeed.
	counter := filepath.Join(dir, "runs")
	script := fmt.Sprintf(`#!/bin/sh
echo x >> %[1]s
if [ "$(wc -l < %[1]s)" -le %[2]d ]; then echo 'not-json'; exit 0; fi
echo '{"card0": {"GUID": "1", "Temperature (Sensor edge) (C)": "50.0", "GPU use (%%)": "10", "VRAM Total Memory (B)": "1048576", "VRAM Total Used Memory (B)": "1048576", "Card Series": "Radeon"}}'`, counter, maxFailureRetries+1)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rocm-smi"), []byte(script), 0o755))

	gm := &Manager{GpuDataMap: make(map[string]*systemmodel.GPUData)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		gm.Stop()
	})
	gm.startRocmSmiCollector(ctx, time.Millisecond)

	require.Eventually(t, func() bool {
		gpu, ok := gpuDataForTest(gm, "1")
		return ok && gpu.Count > 0
	}, 10*time.Second, 5*time.Millisecond)
}

func TestRetryDelayDoublesUpToMax(t *testing.T) {
	assert.Equal(t, retryWaitTime, retryDelay(0))
	assert.Equal(t, retryWaitTime, retryDelay(1))
	assert.Equal(t, 2*retryWaitTime, retryDelay(2))
	assert.Equal(t, 8*retryWaitTime, retryDelay(4))
	assert.Equal(t, maxRetryWait, retryDelay(100))
}

// writeNvidiaSmi installs a fake nvidia-smi on PATH that runs script.
func writeNvidiaSmi(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	require.NoError(t, os.WriteFile(filepath.Join(dir, nvidiaSmiCmd), []byte("#!/bin/sh\n"+script), 0o755))
}

func nvidiaCollectorForTest(gm *Manager) gpuCollector {
	return gpuCollector{name: nvidiaSmiCmd, bufSize: 1024, parse: gm.parseNvidiaData}
}

// A line the parser rejects is skipped, and blank lines are ignored, so one
// bad line does not lose the samples around it.
func TestGPUCollectSkipsRejectedLines(t *testing.T) {
	writeNvidiaSmi(t, `echo "0, GPU A, 50, 1024, 4096, 25, 100"
echo "not a sample"
echo ""
echo "1, GPU B, 60, 2048, 4096, 50, 150"
`)
	gm := &Manager{GpuDataMap: make(map[string]*systemmodel.GPUData)}
	collector := nvidiaCollectorForTest(gm)

	hasValidData, err := collector.collect(context.Background())

	require.NoError(t, err)
	assert.True(t, hasValidData)
	for _, id := range []string{"0", "1"} {
		_, ok := gpuDataForTest(gm, id)
		assert.True(t, ok, "GPU %s", id)
	}
}

func TestGPUCollectWithoutValidDataReportsFirstLine(t *testing.T) {
	writeNvidiaSmi(t, `echo "first bad line"
echo "second bad line"
`)
	gm := &Manager{GpuDataMap: make(map[string]*systemmodel.GPUData)}
	collector := nvidiaCollectorForTest(gm)

	hasValidData, err := collector.collect(context.Background())

	assert.False(t, hasValidData)
	require.ErrorIs(t, err, errNoValidData)
	assert.ErrorContains(t, err, "first bad line")
}

// A collector whose tool keeps failing is started again with a growing wait
// instead of stopping for good, and picks up once the tool works.
func TestGPUCollectorRestartsAfterRunsWithoutValidData(t *testing.T) {
	retryWaitTime = time.Millisecond
	t.Cleanup(func() { retryWaitTime = 5 * time.Second })

	dir := t.TempDir()
	counter := filepath.Join(dir, "runs")
	writeNvidiaSmi(t, fmt.Sprintf(`echo x >> %[1]s
if [ "$(wc -l < %[1]s)" -le 3 ]; then echo 'NVIDIA-SMI has failed'; exit 9; fi
echo "0, NVIDIA Test GPU, 50, 1024, 4096, 25, 100"
`, counter))

	gm := &Manager{GpuDataMap: make(map[string]*systemmodel.GPUData)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		gm.Stop()
	})
	gm.startNvidiaSmiCollector(ctx, "4")

	require.Eventually(t, func() bool {
		gpu, ok := gpuDataForTest(gm, "0")
		return ok && gpu.Count > 0
	}, 10*time.Second, 5*time.Millisecond)
}

// The restart loop ends when its context does, even while waiting.
func TestGPUCollectorStartStopsOnCancel(t *testing.T) {
	writeNvidiaSmi(t, `exit 1
`)
	gm := &Manager{GpuDataMap: make(map[string]*systemmodel.GPUData)}
	collector := nvidiaCollectorForTest(gm)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)
		collector.start(ctx)
	}()
	time.Sleep(20 * time.Millisecond) // let it fail and enter its wait
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("collector did not stop after cancel")
	}
}

func TestGetCurrentDataZeroesStaleGPU(t *testing.T) {
	gm := &Manager{GpuDataMap: map[string]*systemmodel.GPUData{
		"0": {Name: "GPU", Temperature: 50, MemoryUsed: 1024, Usage: 20, Count: 2},
	}}

	live := gm.GetCurrentData(5000)
	assert.InDelta(t, 50.0, live["0"].Temperature, 1e-9)

	stamp := gm.sampleSeen["0"]
	stamp.at = time.Now().Add(-2 * gpuStaleAfter)
	gm.sampleSeen["0"] = stamp

	stale := gm.GetCurrentData(5000)
	assert.Equal(t, systemmodel.GPUData{Name: "GPU"}, stale["0"])

	gm.GpuDataMap["0"].Count++
	recovered := gm.GetCurrentData(5000)
	assert.InDelta(t, 50.0, recovered["0"].Temperature, 1e-9)
}
