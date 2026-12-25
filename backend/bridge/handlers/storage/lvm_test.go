package storage

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
)

func stubLVMCommand(t *testing.T, fn func(context.Context, string, ...string) ([]byte, error)) {
	t.Helper()
	orig := lvmCommand
	t.Cleanup(func() { lvmCommand = orig })
	lvmCommand = fn
}

func TestListLogicalVolumesReturnsCommandError(t *testing.T) {
	boom := errors.New("permission denied")
	stubLVMCommand(t, func(context.Context, string, ...string) ([]byte, error) { return nil, boom })

	if _, err := ListLogicalVolumes(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

func TestListLVMExitFiveReturnsError(t *testing.T) {
	// lvm2 exits 5 (ECMD_FAILED) for lock and permission failures, not just "no objects".
	exitErr := exec.Command("sh", "-c", "exit 5").Run()
	stubLVMCommand(t, func(context.Context, string, ...string) ([]byte, error) { return nil, exitErr })

	if _, err := ListVolumeGroups(t.Context()); !errors.Is(err, exitErr) {
		t.Fatalf("err = %v, want %v", err, exitErr)
	}
}

func TestListLVMAbsentToolReturnsEmptyList(t *testing.T) {
	stubLVMCommand(t, func(context.Context, string, ...string) ([]byte, error) { return nil, exec.ErrNotFound })

	pvs, err := ListPhysicalVolumes(t.Context())
	if err != nil || pvs == nil || len(pvs) != 0 {
		t.Fatalf("pvs = %#v, err = %v, want empty non-nil list", pvs, err)
	}
}

func TestListLogicalVolumesMatchesMountByMapperPath(t *testing.T) {
	stubLVMCommand(t, func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"report":[{"lv":[{"lv_name":"root","vg_name":"vg0","lv_size":"1024","lv_path":"/dev/vg0/root","lv_dm_path":"/dev/mapper/vg0-root","lv_attr":"-wi-ao----"}]}]}`), nil
	})
	origParts := listPartitions
	t.Cleanup(func() { listPartitions = origParts })
	listPartitions = func(bool) ([]disk.PartitionStat, error) {
		return []disk.PartitionStat{{Device: "/dev/mapper/vg0-root", Mountpoint: t.TempDir(), Fstype: "ext4"}}, nil
	}

	lvs, err := ListLogicalVolumes(t.Context())
	if err != nil {
		t.Fatalf("ListLogicalVolumes: %v", err)
	}
	if len(lvs) != 1 || lvs[0].FSType != "ext4" || lvs[0].Mountpoint == "" || lvs[0].Path != "/dev/vg0/root" {
		t.Fatalf("lvs = %#v, want mounted ext4 volume with display path /dev/vg0/root", lvs)
	}
}

func TestLVResizeCommandOnlyGrowsAVolumeWithNoFilesystem(t *testing.T) {
	if name, args := lvResizeCommand(true, "2G", "/dev/vg0/data"); name != "lvresize" || !slices.Equal(args, []string{"-r", "-L", "2G", "/dev/vg0/data"}) {
		t.Fatalf("with a filesystem: %s %v", name, args)
	}
	// lvresize would shrink it without asking; lvextend refuses a smaller size.
	if name, args := lvResizeCommand(false, "2G", "/dev/vg0/data"); name != "lvextend" || !slices.Equal(args, []string{"-L", "2G", "/dev/vg0/data"}) {
		t.Fatalf("without a filesystem: %s %v", name, args)
	}
}

func TestResizeLogicalVolumeStopsWhenTheFilesystemCannotBeRead(t *testing.T) {
	boom := errors.New("blkid: permission denied")
	stubLVMCommand(t, func(context.Context, string, ...string) ([]byte, error) { return nil, boom })

	if _, err := ResizeLogicalVolume(t.Context(), "vg0", "data", "2G"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v before any resize", err, boom)
	}
}
