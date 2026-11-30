package memory

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
)

// cgroupFiles is a cgroup's memory files as the kernel writes them; an
// empty value leaves that file out.
type cgroupFiles struct {
	max, current, swap, stat string
}

func (f fixture) cgroupTree(controllers string) {
	f.t.Helper()
	f.write(cgroupRoot+"/cgroup.controllers", controllers+"\n")
}

func (f fixture) cgroup(name string, files cgroupFiles) {
	f.t.Helper()
	dir := cgroupRoot + name
	f.mkdir(dir)
	for file, text := range map[string]string{
		"memory.max": files.max, "memory.current": files.current,
		"memory.swap.current": files.swap, "memory.stat": files.stat,
	} {
		if text != "" {
			f.write(dir+"/"+file, text+"\n")
		}
	}
}

// stat is a memory.stat with the two counters the check reads among others.
func memoryStat(file, shmem uint64) string {
	return fmt.Sprintf("anon 1000\nfile %d\nkernel 4096\nshmem %d\nswapcached 0", file, shmem)
}

func num(n uint64) string { return fmt.Sprint(n) }

// atRisk is a cgroup at 256 MiB with 100 MiB in memory, 20 MiB of it cache,
// and swap MiB in swap.
func atRisk(swap uint64) cgroupFiles {
	return cgroupFiles{max: num(256 * mib), current: num(100 * mib), swap: num(swap * mib), stat: memoryStat(20*mib, 0)}
}

func TestLimitedCgroups(t *testing.T) {
	f := newFixture(t)
	f.cgroupTree("cpuset cpu io memory pids")
	// The root has no memory.max.
	f.write(cgroupRoot+"/memory.stat", memoryStat(0, 0))
	f.cgroup("/system.slice", cgroupFiles{max: "max", current: num(gib), swap: num(gib), stat: memoryStat(0, 0)})
	f.cgroup("/system.slice/backup.service", atRisk(800))
	f.cgroup("/system.slice/no-limit.service", cgroupFiles{max: "max", current: num(100 * mib), swap: num(800 * mib), stat: memoryStat(0, 0)})
	f.cgroup("/system.slice/no-swap.service", cgroupFiles{max: num(64 * mib), current: num(60 * mib), swap: "0", stat: memoryStat(0, 0)})
	// 200 MiB in memory and 100 MiB in swap is over 256 MiB, but 150 MiB of
	// it is cache, 10 MiB of that tmpfs: 60 + 100 fits.
	f.cgroup("/system.slice/cache.service", cgroupFiles{max: num(256 * mib), current: num(200 * mib), swap: num(100 * mib), stat: memoryStat(150*mib, 10*mib)})
	// tmpfs is not dropped: 200 MiB of shmem leaves 190 MiB counted.
	f.cgroup("/system.slice/shmem.service", cgroupFiles{max: num(256 * mib), current: num(200 * mib), swap: num(100 * mib), stat: memoryStat(210*mib, 200*mib)})
	// A limit on a slice is judged on the slice: its children have none.
	f.cgroup("/limited.slice", cgroupFiles{max: num(512 * mib), current: num(300 * mib), swap: num(400 * mib), stat: memoryStat(0, 0)})
	f.cgroup("/limited.slice/a.service", cgroupFiles{max: "max", current: num(200 * mib), swap: num(300 * mib), stat: memoryStat(0, 0)})
	f.cgroup("/limited.slice/b.service", cgroupFiles{max: "max", current: num(100 * mib), swap: num(100 * mib), stat: memoryStat(0, 0)})

	got := f.host().limitedCgroups()
	want := apischema.LimitedCgroups{Cgroups: []apischema.LimitedCgroup{
		{Path: "/system.slice/backup.service", Unit: "backup.service", Limit: 256 * mib, Memory: 80 * mib, Swap: 800 * mib},
		{Path: "/limited.slice", Unit: "limited.slice", Limit: 512 * mib, Memory: 300 * mib, Swap: 400 * mib},
		{Path: "/system.slice/shmem.service", Unit: "shmem.service", Limit: 256 * mib, Memory: 190 * mib, Swap: 100 * mib},
	}}
	if !slices.Equal(got.Cgroups, want.Cgroups) || got.More != 0 {
		t.Errorf("limited cgroups =\n%+v\nwant\n%+v", got, want)
	}
}

// A file that is missing, cannot be read or does not parse leaves its
// cgroup out and fails nothing.
func TestLimitedCgroupsSkipsWhatCannotBeRead(t *testing.T) {
	f := newFixture(t)
	f.cgroupTree("memory")
	noSwapFile := atRisk(800)
	noSwapFile.swap = ""
	f.cgroup("/no-swap-accounting.scope", noSwapFile)
	noStat := atRisk(800)
	noStat.stat = ""
	f.cgroup("/no-stat.scope", noStat)
	unreadable := atRisk(800)
	unreadable.current = ""
	f.cgroup("/unreadable.scope", unreadable)
	// A folder where the file should be fails its read, as root too.
	f.mkdir(cgroupRoot + "/unreadable.scope/memory.current")
	badMax := atRisk(800)
	badMax.max = "lots"
	f.cgroup("/bad-max.scope", badMax)
	f.cgroup("/ok.scope", atRisk(400))

	got := f.host().limitedCgroups()
	if len(got.Cgroups) != 1 || got.Cgroups[0].Path != "/ok.scope" || got.More != 0 {
		t.Errorf("limited cgroups = %+v, want /ok.scope alone", got)
	}
}

// A cgroup v1 or hybrid host, or a v2 tree without the memory controller,
// has nothing to judge.
func TestLimitedCgroupsNeedsTheMemoryControllerInCgroupV2(t *testing.T) {
	for name, controllers := range map[string]string{"no cgroup v2": "", "no memory controller": "cpu io pids"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if controllers != "" {
				f.cgroupTree(controllers)
			}
			f.cgroup("/system.slice/backup.service", atRisk(800))
			// An empty list, not nil, which may encode as null.
			if got := f.host().limitedCgroups(); got.Cgroups == nil || len(got.Cgroups) != 0 || got.More != 0 {
				t.Errorf("limited cgroups = %#v, want an empty list", got)
			}
		})
	}
}

func TestLimitedCgroupsListsTheMostSwapFirstAndCountsTheRest(t *testing.T) {
	f := newFixture(t)
	f.cgroupTree("memory")
	for i := range maxLimitedCgroups + 2 {
		f.cgroup(fmt.Sprintf("/s%02d.service", i), atRisk(uint64(200+i)))
	}
	got := f.host().limitedCgroups()
	if len(got.Cgroups) != maxLimitedCgroups || got.More != 2 {
		t.Fatalf("listed %d and %d more, want %d and 2 more", len(got.Cgroups), got.More, maxLimitedCgroups)
	}
	for i, cgroup := range got.Cgroups {
		if want := fmt.Sprintf("/s%02d.service", maxLimitedCgroups+1-i); cgroup.Path != want {
			t.Errorf("cgroup %d = %s, want %s", i, cgroup.Path, want)
		}
	}
}

func TestLimitedCgroupsStopsAtItsDepth(t *testing.T) {
	f := newFixture(t)
	f.cgroupTree("memory")
	deepest := strings.Repeat("/d", maxCgroupDepth)
	f.cgroup(deepest, atRisk(800))
	f.cgroup(deepest+"/past.scope", atRisk(900))
	got := f.host().limitedCgroups()
	if len(got.Cgroups) != 1 || got.Cgroups[0].Path != deepest {
		t.Errorf("limited cgroups = %+v, want %s alone", got, deepest)
	}
}

// The walk reads at most maxCgroupsWalked cgroups, in name order: one past
// them is not judged, and a tree with nothing at risk gives an empty list.
func TestLimitedCgroupsStopsAtItsCount(t *testing.T) {
	f := newFixture(t)
	f.cgroupTree("memory")
	for i := range maxCgroupsWalked - 1 {
		f.mkdir(fmt.Sprintf("%s/a%04d.scope", cgroupRoot, i))
	}
	if got := f.host().limitedCgroups(); got.Cgroups == nil || len(got.Cgroups) != 0 {
		t.Fatalf("limited cgroups = %#v, want an empty list", got)
	}
	f.cgroup("/y.service", atRisk(800))
	f.cgroup("/z.service", atRisk(900))
	got := f.host().limitedCgroups()
	if len(got.Cgroups) != 1 || got.Cgroups[0].Path != "/y.service" {
		t.Errorf("limited cgroups = %+v, want /y.service, the last cgroup within the bound, alone", got)
	}
}

func TestCgroupOwner(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tests := []struct {
		name, unit, container string
	}{
		{name: "/system.slice/backup.service", unit: "backup.service"},
		{name: "/user.slice/user-1000.slice/session-2.scope", unit: "session-2.scope"},
		{name: "/limited.slice", unit: "limited.slice"},
		{name: "/system.slice/docker-" + id + ".scope", unit: "docker-" + id + ".scope", container: id},
		{name: "/machine.slice/libpod-" + id + ".scope", unit: "libpod-" + id + ".scope", container: id},
		{name: "/docker/" + id, container: id},
		{name: "/system.slice/docker-" + id[:12] + ".scope", unit: "docker-" + id[:12] + ".scope"},
		{name: "/docker/" + strings.ToUpper(id)},
		{name: "/other/" + id},
		{name: "/my-group"},
	}
	for _, test := range tests {
		unit, container := cgroupOwner(test.name)
		if unit != test.unit || container != test.container {
			t.Errorf("cgroupOwner(%q) = %q, %q; want %q, %q", test.name, unit, container, test.unit, test.container)
		}
	}
}
