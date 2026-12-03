package btrfs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The rebuild proof: a member of a mounted raid1 pool drops off the bus, the
// pool is written to, the same disk comes back, and the pool is rebuilt onto
// it by a device replace of the member's devid, without unmounting. The test
// VM's data disks are virtio disks on PCIe root ports of their own, so a
// disk is pulled for real (PCI remove: virtio_blk's remove runs del_gendisk)
// and comes back on the same backing file (a rescan of its port), which no
// loop device or device-mapper target can stage. LINUXIO_REBUILD_DISKS puts
// other disks in their place, the SCSI disks the rig attaches with a WWN
// (make vm-test-btrfs-integration BTRFS_REBUILD_DISKS=scsi), each deleted
// from its SCSI host as a disk that drops off its link (sd's remove runs
// del_gendisk too) and found again by a scan of its address. It runs only in
// the test VM and only on blank disks, since a PCI remove on a host would
// pull a real disk.

const (
	// The rig VM's SMBIOS serial (packaging/vm/linuxio-vm.sh define_domain).
	rigSerialPrefix = "ds=nocloud;s=http://192.168.122.1:"
	// Where the reboot phases keep what they wrote, on the VM's root disk.
	proofStatePath = "/var/lib/linuxio-rebuild-proof.json"
	nocowFlag      = 0x00800000 // FS_NOCOW_FL
	scrubReadOnly  = 1          // BTRFS_SCRUB_READONLY
)

var (
	pciAddress  = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	scsiAddress = regexp.MustCompile(`^[0-9]+:[0-9]+:[0-9]+:[0-9]+$`) // host:channel:target:lun
)

// rigDisk is a data disk of the VM that the test pulls and plugs back in: a
// virtio disk off its PCI bus, or a SCSI disk off its SCSI host.
type rigDisk struct {
	t    *testing.T
	scsi bool
	fn   string // the disk's PCI function, or its SCSI address
	port string // the PCIe root port above it, or its SCSI host, which a rescan brings it back under
	dev  string // its /dev path while plugged in, "" while pulled
	// holdUdev has the next plug stop udev's event queue before the scan and
	// return once the kernel made the disk's node, its add unprocessed;
	// releaseUdev starts the queue again.
	holdUdev bool
}

// rigDisks is what LINUXIO_REBUILD_DISKS names, three disks or their links,
// or the virtio disks vdc, vdd and vde, with what a disk that cannot be used
// does: skip the test, or fail it when the disks were named, so a run on the
// disks it asked for never passes by skipping.
func rigDisks(t *testing.T) (specs []string, unusable func(string, ...any)) {
	if env := os.Getenv("LINUXIO_REBUILD_DISKS"); env != "" {
		return strings.Fields(env), t.Fatalf
	}
	return []string{"vdc", "vdd", "vde"}, t.Skipf
}

func newRigDisk(t *testing.T, spec string, unusable func(string, ...any)) *rigDisk {
	t.Helper()
	if !filepath.IsAbs(spec) {
		spec = filepath.Join("/dev", spec)
	}
	path, err := filepath.EvalSymlinks(spec)
	if err != nil {
		unusable("no disk %s: %v", spec, err)
	}
	name := filepath.Base(path)
	target, err := filepath.EvalSymlinks(filepath.Join("/sys/block", name, "device"))
	if err != nil {
		unusable("no disk %s: %v", name, err)
	}
	d := &rigDisk{t: t, dev: "/dev/" + name}
	if hctl := filepath.Base(target); scsiAddress.MatchString(hctl) { // .../virtio9/host6/target6:0:1:0/6:0:1:0
		d.scsi, d.fn, d.port = true, hctl, "host"+strings.SplitN(hctl, ":", 2)[0]
		t.Logf("%s is %s, SCSI address %s", spec, d.dev, hctl)
		return d
	}
	fn := filepath.Dir(target) // .../0000:00:01.5/0000:06:00.0/virtio4
	d.fn, d.port = filepath.Base(fn), filepath.Base(filepath.Dir(fn))
	if !pciAddress.MatchString(d.fn) || !pciAddress.MatchString(d.port) || !strings.HasPrefix(filepath.Base(target), "virtio") {
		unusable("%s is neither a virtio disk on a PCI port of its own nor a SCSI disk: %s", name, target)
	}
	return d
}

func sysWrite(path, value string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func settle() { _ = exec.Command("udevadm", "settle", "--timeout=60").Run() }

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// pull removes the disk's PCI function, or deletes its SCSI device, as a disk
// that drops off the bus.
func (d *rigDisk) pull() {
	d.t.Helper()
	if d.dev == "" {
		d.t.Fatal("pull of a disk that is out")
	}
	dir, remove := filepath.Join("/sys/bus/pci/devices", d.fn), "remove"
	if d.scsi {
		dir, remove = filepath.Join("/sys/bus/scsi/devices", d.fn), "delete"
	}
	if err := sysWrite(filepath.Join(dir, remove), "1"); err != nil {
		d.t.Fatalf("%s %s: %v", remove, d.fn, err)
	}
	waitFor(d.t, d.fn+" to go", time.Minute, func() bool {
		_, err := os.Stat(dir)
		return errors.Is(err, os.ErrNotExist)
	})
	settle()
	d.dev = ""
}

// plug rescans the port, or the disk's address on its SCSI host, which finds
// the same disk on the same backing file, and returns the name the kernel
// gave it.
func (d *rigDisk) plug() string {
	d.t.Helper()
	if err := d.rescan(); err != nil {
		d.t.Fatal(err)
	}
	return d.dev
}

func (d *rigDisk) rescan() error {
	scan, value, blocks := filepath.Join("/sys/bus/pci/devices", d.port, "rescan"), "1", filepath.Join("/sys/bus/pci/devices", d.fn, "virtio*", "block", "*")
	if d.scsi {
		scan = filepath.Join("/sys/class/scsi_host", d.port, "scan")
		value = strings.Join(strings.Split(d.fn, ":")[1:], " ") // channel target lun
		blocks = filepath.Join("/sys/bus/scsi/devices", d.fn, "block", "*")
	}
	held := d.holdUdev
	if held {
		d.holdUdev = false
		if out, err := exec.Command("udevadm", "control", "--stop-exec-queue").CombinedOutput(); err != nil {
			return fmt.Errorf("stop udev's event queue: %w: %s", err, out)
		}
		d.t.Cleanup(startUdevQueue)
	}
	if err := sysWrite(scan, value); err != nil {
		return fmt.Errorf("rescan %s: %w", d.port, err)
	}
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		m, _ := filepath.Glob(blocks)
		if len(m) == 1 {
			dev := "/dev/" + filepath.Base(m[0])
			if _, err := os.Stat(dev); err == nil {
				d.dev = dev
				if held {
					return nil
				}
				// The disk's add event follows its partition scan, so a settle
				// can return before udev has read the disk: wait for udev's
				// entry, where a health run reads the disk's identity.
				return waitUdevEntry(dev)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("%s did not come back under %s", d.fn, d.port)
}

// releaseUdev starts udev's event queue that a held plug stopped and waits
// until udev processed the disk.
func (d *rigDisk) releaseUdev() {
	d.t.Helper()
	startUdevQueue()
	if err := waitUdevEntry(d.dev); err != nil {
		d.t.Fatal(err)
	}
}

// startUdevQueue starts udev's event queue, which a held plug stopped; it is
// the same when it runs.
func startUdevQueue() { _ = exec.Command("udevadm", "control", "--start-exec-queue").Run() }

// udevEntry returns the path of udev's database entry for the block device
// at dev, by its device number, and the by-diskseq link line an entry of
// that disk carries, "" for a disk without a sequence number.
func udevEntry(dev string) (entry, ownLink string, err error) {
	name := filepath.Base(dev)
	num, err := os.ReadFile(filepath.Join("/sys/class/block", name, "dev"))
	if err != nil {
		return "", "", err
	}
	if seq, err := os.ReadFile(filepath.Join("/sys/class/block", name, "diskseq")); err == nil {
		ownLink = "S:disk/by-diskseq/" + strings.TrimSpace(string(seq)) + "\n"
	}
	return filepath.Join(udevDataDir, "b"+strings.TrimSpace(string(num))), ownLink, nil
}

// waitUdevEntry waits until udev processed the disk at dev: its entry
// carries the disk's own by-diskseq link and is not being processed
// (ID_PROCESSING). udevadm wait --settle is not enough: it takes an entry an
// earlier disk of the device number left, which udev rewrites only once it
// processes this disk's add (docs/btrfs.md, Missing disks). A disk without a
// sequence number is left to udevadm wait.
func waitUdevEntry(dev string) error {
	entry, ownLink, err := udevEntry(dev)
	if err != nil {
		return err
	}
	if ownLink == "" {
		if out, err := exec.Command("udevadm", "wait", "--settle", "--timeout=60", dev).CombinedOutput(); err != nil {
			return fmt.Errorf("udevadm wait %s: %w: %s", dev, err, out)
		}
		return nil
	}
	deadline := time.Now().Add(time.Minute)
	for {
		data, _ := os.ReadFile(entry)
		if strings.Contains(string(data), ownLink) && !strings.Contains(string(data), "E:ID_PROCESSING=1\n") {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("udev did not process %s within a minute: its entry is %q", dev, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// diskIdentity is what a disk's own primary superblock says it is.
type diskIdentity struct {
	FSID       string
	DevID      uint64
	DevUUID    string
	Generation uint64
	Copies     []int64 // offsets of the superblock copies with the btrfs magic
}

func readIdentity(dev string) (diskIdentity, error) {
	f, err := os.Open(dev)
	if err != nil {
		return diskIdentity{}, err
	}
	defer f.Close()
	size, err := f.Seek(0, 2)
	if err != nil {
		return diskIdentity{}, err
	}
	var id diskIdentity
	sb := make([]byte, superSize)
	for _, off := range superblockOffsets(uint64(size)) {
		if _, err = f.ReadAt(sb, off); err != nil {
			return diskIdentity{}, err
		}
		if binary.LittleEndian.Uint64(sb[superMagicAt:]) != superMagic {
			continue
		}
		id.Copies = append(id.Copies, off)
		if off == superOffset {
			id.FSID = formatUUID(sb[superFSID : superFSID+16])
			id.DevID = binary.LittleEndian.Uint64(sb[superDevID:])
			id.DevUUID = formatUUID(sb[superDevUUID : superDevUUID+16])
			id.Generation = binary.LittleEndian.Uint64(sb[superGeneration:])
		}
	}
	return id, nil
}

// zeroSignatures zeroes the first MiB and every superblock copy of dev,
// whatever filesystem they hold, and makes the kernel forget it.
func zeroSignatures(dev string) error {
	f, err := openExclusive(dev, os.O_RDWR)
	if err != nil {
		return err
	}
	size, err := f.Seek(0, 2)
	if err == nil {
		_, err = f.WriteAt(make([]byte, 1<<20), 0)
	}
	for _, off := range superblockOffsets(uint64(size)) {
		if err == nil {
			_, err = f.WriteAt(make([]byte, superSize), off)
		}
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if forgetErr := controlIoctl(iocForgetDev, dev); err == nil && forgetErr != nil && !errors.Is(forgetErr, unix.ENOENT) {
		err = forgetErr
	}
	return err
}

// blank reports whether dev holds nothing: its first MiB and its superblock
// copies are zero. The open is exclusive, so a disk in use is not blank.
func blank(dev string) (bool, error) {
	f, err := openExclusive(dev, os.O_RDONLY)
	if err != nil {
		return false, err
	}
	defer f.Close()
	size, err := f.Seek(0, 2)
	if err != nil {
		return false, err
	}
	head := make([]byte, 1<<20)
	if _, err = f.ReadAt(head, 0); err != nil {
		return false, err
	}
	if slices.ContainsFunc(head, func(b byte) bool { return b != 0 }) {
		return false, nil
	}
	sb := make([]byte, superSize)
	for _, off := range superblockOffsets(uint64(size)) {
		if _, err = f.ReadAt(sb, off); err != nil {
			return false, err
		}
		if slices.ContainsFunc(sb, func(b byte) bool { return b != 0 }) {
			return false, nil
		}
	}
	return true, nil
}

// proofState is what the reboot phases keep between boots.
type proofState struct {
	UUID   string            `json:"uuid"`
	Files  map[string]string `json:"files"` // name: hex sha256
	Member uint64            `json:"member"`
}

type rebuildRig struct {
	t    *testing.T
	ctx  context.Context
	dir  string
	mnt  string
	uuid string
	// By the name of the virtio disk whose place each takes, vdc, vdd and
	// vde, which rigDisks may fill with other disks.
	disks    map[string]*rigDisk
	unusable func(string, ...any) // rigDisks'
	files    map[string][32]byte
	nocow    map[string][]byte
	keep     bool // leave the pool on the disks for the next boot
	logged   int  // kernel log lines already shown
}

func newRebuildRig(t *testing.T, wantBlank bool) *rebuildRig {
	t.Helper()
	serial, err := os.ReadFile("/sys/class/dmi/id/product_serial")
	if err != nil || !strings.HasPrefix(string(serial), rigSerialPrefix) {
		t.Skip("runs only in the LinuxIO test VM (make vm-test-btrfs-integration): it pulls its data disks off their bus")
	}
	t.Setenv("TMPDIR", "/var/tmp")
	dir := t.TempDir()
	stubStatePaths(t, dir)
	r := &rebuildRig{
		t: t, ctx: context.Background(), dir: dir, mnt: filepath.Join(dir, "mnt"),
		disks: map[string]*rigDisk{}, files: map[string][32]byte{}, nocow: map[string][]byte{},
	}
	specs, unusable := rigDisks(t)
	if len(specs) != 3 {
		t.Fatalf("LINUXIO_REBUILD_DISKS names %d disks, want 3", len(specs))
	}
	r.unusable = unusable
	for i, name := range []string{"vdc", "vdd", "vde"} {
		d := newRigDisk(t, specs[i], unusable)
		if wantBlank {
			if ok, err := blank(d.dev); err != nil || !ok {
				unusable("%s is not blank (%v); run make vm-test-btrfs-integration without VM= so the VM is reverted first", d.dev, err)
			}
		}
		r.disks[name] = d
	}
	r.must("mountpoint", os.MkdirAll(r.mnt, 0o755))
	r.kernelLog("before the test")
	t.Cleanup(r.restore)
	return r
}

// restore leaves the VM as the test found it: the pool unmounted, every
// disk plugged in and, unless a reboot phase keeps it, blank again.
func (r *rebuildRig) restore() {
	t := r.t
	if r.mounted() {
		_, _ = cancelReplace(r.mnt)
		var err error
		for range 600 {
			if err = unix.Unmount(r.mnt, 0); err == nil || errors.Is(err, unix.EINVAL) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil && !errors.Is(err, unix.EINVAL) {
			t.Errorf("cleanup: unmount %s: %v", r.mnt, err)
		}
	}
	for name, d := range r.disks {
		if d.dev == "" {
			if err := d.rescan(); err != nil {
				t.Errorf("cleanup: plug %s back: %v", name, err)
				continue
			}
		}
		if r.keep {
			continue
		}
		if err := zeroSignatures(d.dev); err != nil {
			t.Errorf("cleanup: wipe %s (was %s): %v", d.dev, name, err)
		}
	}
	settle()
}

func (r *rebuildRig) must(what string, err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

func (r *rebuildRig) mounted() bool {
	mounts, err := ListMounts(r.ctx)
	return err == nil && slices.ContainsFunc(mounts, func(x Mount) bool { return x.Mountpoint == r.mnt })
}

func (r *rebuildRig) filesystem() BtrfsFilesystem {
	r.t.Helper()
	fs, err := FindFilesystem(r.ctx, r.uuid)
	r.must("inventory", err)
	return fs
}

// kernelLog shows the kernel's btrfs and disk lines since the last call.
func (r *rebuildRig) kernelLog(label string) {
	r.t.Helper()
	out, err := exec.Command("dmesg").Output()
	if err != nil {
		r.t.Logf("dmesg: %v", err)
		return
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if r.logged > len(lines) {
		r.logged = 0
	}
	var shown []string
	for _, l := range lines[r.logged:] {
		if strings.Contains(l, "BTRFS") || strings.Contains(l, "virtio_blk") || strings.Contains(l, "btrfs") || strings.Contains(l, " sd ") || strings.Contains(l, " scsi ") {
			shown = append(shown, "    "+l)
		}
	}
	r.logged = len(lines)
	if label != "before the test" {
		r.t.Logf("kernel log, %s:\n%s", label, strings.Join(shown, "\n"))
	}
}

func (r *rebuildRig) devInfo(id uint64) (devInfoArgs, error) {
	di := devInfoArgs{DevID: id}
	err := fsIoctl(r.mnt, iocDevInfo, unsafe.Pointer(&di))
	return di, err
}

func (r *rebuildRig) generation() uint64 {
	r.t.Helper()
	info := fsInfoArgs{Flags: fsInfoFlagGeneration}
	r.must("fs info", fsIoctl(r.mnt, iocFSInfo, unsafe.Pointer(&info)))
	return info.Generation
}

// observe logs what the kernel and LinuxIO's inventory say about each
// device slot: DEV_INFO, the error counters, sysfs devinfo and devices/.
func (r *rebuildRig) observe(label string) {
	r.t.Helper()
	var b strings.Builder
	info := fsInfoArgs{Flags: fsInfoFlagGeneration}
	if err := fsIoctl(r.mnt, iocFSInfo, unsafe.Pointer(&info)); err != nil {
		fmt.Fprintf(&b, "  FS_INFO: %v\n", err)
	} else {
		fmt.Fprintf(&b, "  FS_INFO num_devices %d max_id %d generation %d\n", info.NumDevices, info.MaxID, info.Generation)
	}
	sys := filepath.Join(sysFSBtrfs, r.uuid)
	for id := uint64(0); id <= max(info.MaxID, 3); id++ {
		r.observeSlot(&b, id)
	}
	if entries, err := os.ReadDir(filepath.Join(sys, "devices")); err == nil {
		for _, e := range entries {
			link, _ := os.Readlink(filepath.Join(sys, "devices", e.Name()))
			_, statErr := os.Stat(filepath.Join(sys, "devices", e.Name()))
			fmt.Fprintf(&b, "  sysfs devices/%s -> %s (resolves: %v)\n", e.Name(), link, statErr == nil)
		}
	}
	if fs, err := FindFilesystem(r.ctx, r.uuid); err == nil {
		for _, d := range fs.Devices {
			fmt.Fprintf(&b, "  inventory device %d: path %q missing %v errors %+v\n", d.ID, d.Path, d.Missing, d.Errors)
		}
		fmt.Fprintf(&b, "  inventory degraded %v allocation %+v\n", fs.Degraded, fs.Allocation)
	}
	if state, pct, _, err := replaceStatusOf(r.mnt); err == nil {
		fmt.Fprintf(&b, "  replace status: state %d at %.1f%%\n", state, pct)
	}
	r.t.Logf("%s:\n%s", label, b.String())
}

// observeSlot writes what DEV_INFO, GET_DEV_STATS and sysfs devinfo say
// about devid id, nothing when the pool has no such device.
func (r *rebuildRig) observeSlot(b *strings.Builder, id uint64) {
	di, err := r.devInfo(id)
	switch {
	case errors.Is(err, unix.ENODEV):
		return
	case err != nil:
		fmt.Fprintf(b, "  DEV_INFO %d: %v\n", id, err)
		return
	}
	path := cstring(di.Path[:])
	alive := "no block device at that path"
	if _, statErr := os.Stat(path); statErr == nil {
		alive = "path exists"
	}
	fmt.Fprintf(b, "  DEV_INFO %d: path %q (%s) uuid %s total %d used %d\n", id, path, alive, formatUUID(di.UUID[:]), di.TotalBytes, di.BytesUsed)
	stats := devStatsArgs{DevID: id, NrItems: 5}
	if err := fsIoctl(r.mnt, iocGetDevStats, unsafe.Pointer(&stats)); err != nil {
		fmt.Fprintf(b, "    GET_DEV_STATS: %v\n", err)
	} else {
		fmt.Fprintf(b, "    GET_DEV_STATS write %d read %d flush %d corruption %d generation %d\n", stats.Values[0], stats.Values[1], stats.Values[2], stats.Values[3], stats.Values[4])
	}
	var attrs []string
	for _, a := range []string{"missing", "writeable", "in_fs_metadata", "replace_target"} {
		v, err := os.ReadFile(filepath.Join(sysFSBtrfs, r.uuid, "devinfo", strconv.FormatUint(id, 10), a))
		if err != nil {
			attrs = append(attrs, a+"=?")
			continue
		}
		attrs = append(attrs, a+"="+strings.TrimSpace(string(v)))
	}
	fmt.Fprintf(b, "    sysfs devinfo/%d: %s\n", id, strings.Join(attrs, " "))
}

// write writes n files of size random bytes and syncs.
func (r *rebuildRig) write(prefix string, n int, size int64) {
	r.t.Helper()
	for i := range n {
		name := fmt.Sprintf("%s-%02d.bin", prefix, i)
		r.files[name] = writeRandom(r.t, filepath.Join(r.mnt, name), size)
	}
	unix.Sync()
}

// writeNocow writes a nodatacow file: no checksums, overwritten in place.
func (r *rebuildRig) writeNocow(name string, size int) {
	r.t.Helper()
	f, err := os.OpenFile(filepath.Join(r.mnt, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	r.must("create "+name, err)
	defer f.Close()
	flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	r.must("flags of "+name, err)
	r.must("nodatacow "+name, unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags|nocowFlag)))
	buf := make([]byte, size)
	_, _ = rand.Read(buf)
	_, err = f.WriteAt(buf, 0)
	r.must("write "+name, err)
	r.must("sync "+name, f.Sync())
	if flags, err = unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS); err != nil || flags&nocowFlag == 0 {
		r.t.Fatalf("%s is not nodatacow: flags %#x, %v", name, flags, err)
	}
	r.nocow[name] = buf
}

// rewriteNocow overwrites n bytes at off of a nodatacow file in place.
func (r *rebuildRig) rewriteNocow(name string, off, n int) {
	r.t.Helper()
	buf := r.nocow[name]
	_, _ = rand.Read(buf[off : off+n])
	f, err := os.OpenFile(filepath.Join(r.mnt, name), os.O_RDWR, 0)
	r.must("open "+name, err)
	defer f.Close()
	_, err = f.WriteAt(buf[off:off+n], int64(off))
	r.must("rewrite "+name, err)
	r.must("sync "+name, f.Sync())
}

// verifyFiles reads every file back from the disks, not the page cache.
func (r *rebuildRig) verifyFiles(label string) {
	r.t.Helper()
	unix.Sync()
	r.must("drop caches", sysWrite("/proc/sys/vm/drop_caches", "3"))
	for name, want := range r.files {
		if got := digest(r.t, filepath.Join(r.mnt, name)); got != want {
			r.t.Fatalf("%s: %s reads back wrong", label, name)
		}
	}
	for name, buf := range r.nocow {
		if got := digest(r.t, filepath.Join(r.mnt, name)); got != sha256.Sum256(buf) {
			r.t.Fatalf("%s: nodatacow %s reads back wrong", label, name)
		}
	}
	r.t.Logf("%s: %d files and %d nodatacow files read back right", label, len(r.files), len(r.nocow))
}

// scrubReadOnly scrubs every device without repairing and returns the sum.
func (r *rebuildRig) scrubReadOnly() scrubProgress {
	r.t.Helper()
	var sum scrubProgress
	for _, d := range r.filesystem().Devices {
		if d.Missing {
			r.t.Fatalf("scrub with device %d missing", d.ID)
		}
		args := scrubArgs{DevID: uint64(d.ID), End: ^uint64(0), Flags: scrubReadOnly}
		r.must(fmt.Sprintf("read-only scrub of device %d", d.ID), blockingIoctl(r.mnt, iocScrub, unsafe.Pointer(&args)))
		p := args.Progress
		sum.DataBytesScrubbed += p.DataBytesScrubbed
		sum.TreeBytesScrubbed += p.TreeBytesScrubbed
		sum.ReadErrors += p.ReadErrors
		sum.CsumErrors += p.CsumErrors
		sum.VerifyErrors += p.VerifyErrors
		sum.NoCsum += p.NoCsum
		sum.SuperErrors += p.SuperErrors
		sum.UncorrectableErrors += p.UncorrectableErrors
		sum.CorrectedErrors += p.CorrectedErrors
		sum.UnverifiedErrors += p.UnverifiedErrors
	}
	return sum
}

// checkWhole checks that the pool is whole: every file reads back, a
// read-only scrub finds nothing, the devices are ids with none missing, and
// every chunk has the profile want gives its kind.
func (r *rebuildRig) checkWhole(label string, ids []int, want map[string]string) {
	r.t.Helper()
	r.verifyFiles(label)
	s := r.scrubReadOnly()
	r.t.Logf("%s: read-only scrub %+v", label, s)
	if s.DataBytesScrubbed == 0 || s.ReadErrors+s.CsumErrors+s.VerifyErrors+s.SuperErrors+s.UncorrectableErrors+s.CorrectedErrors+s.UnverifiedErrors != 0 {
		r.t.Fatalf("%s: read-only scrub found errors: %+v", label, s)
	}
	fs := r.filesystem()
	var got []int
	for _, d := range fs.Devices {
		if d.Missing {
			r.t.Fatalf("%s: device %d missing: %+v", label, d.ID, fs.Devices)
		}
		got = append(got, d.ID)
	}
	if !slices.Equal(got, ids) {
		r.t.Fatalf("%s: devids %v, want %v", label, got, ids)
	}
	for _, a := range fs.Allocation {
		if a.Profile != want[a.Kind] {
			r.t.Fatalf("%s: %s chunks are %s, want %s: %+v", label, a.Kind, a.Profile, want[a.Kind], fs.Allocation)
		}
	}
	r.observe(label)
}

// replaceRaw starts a replace of devid id onto target through the ioctl
// with the given source-reading mode and waits for it, as Replace does.
func (r *rebuildRig) replaceRaw(id int, target string, mode uint64) error {
	args := devReplaceArgs{Cmd: replaceCmdStart}
	putU64(args.Params[:], replaceSrcDevID, uint64(id))
	putU64(args.Params[:], replaceContReading, mode)
	copy(args.Params[replaceTgtDevName:], target)
	if err := blockingIoctl(r.mnt, iocDevReplace, unsafe.Pointer(&args)); err != nil {
		return err
	}
	if args.Result != 0 {
		return fmt.Errorf("replace result %d", args.Result)
	}
	return nil
}

// waitCopied waits until the running replace of devid id has copied at
// least n bytes, as its scrub of the source counts them. The status's
// percent is of the source's whole size and moves only when a dev extent
// is done, so it cannot say where a copy stands inside one.
func (r *rebuildRig) waitCopied(id int, n uint64, done <-chan error) {
	r.t.Helper()
	waitFor(r.t, fmt.Sprintf("the replace to copy %d MiB", n>>20), 5*time.Minute, func() bool {
		select {
		case err := <-done:
			r.t.Fatalf("the throttled replace ended before %d MiB were copied: %v", n>>20, err)
		default:
		}
		state, _, _, err := replaceStatusOf(r.mnt)
		if err != nil || state != replaceStateStarted {
			return false // the status says FINISHED, of the last replace, until this one starts
		}
		p, running, err := deviceScrubProgress(r.mnt, id)
		return err == nil && running && p.DataBytesScrubbed+p.TreeBytesScrubbed >= n
	})
}

// checkReturned checks the returned disk's own superblock against the
// member it claims to be, as a product would before erasing it.
func (r *rebuildRig) checkReturned(dev string, id uint64, devUUID string) diskIdentity {
	r.t.Helper()
	got, err := readIdentity(dev)
	r.must("identity of "+dev, err)
	gen := r.generation()
	r.t.Logf("returned disk %s: superblock fsid %s devid %d dev uuid %s generation %d, copies at %v; pool generation %d, member %d dev uuid %s",
		dev, got.FSID, got.DevID, got.DevUUID, got.Generation, got.Copies, gen, id, devUUID)
	if got.FSID != r.uuid || got.DevID != id || got.DevUUID != devUUID || got.Generation > gen {
		r.t.Fatalf("%s is not member %d of %s as it left: %+v", dev, id, r.uuid, got)
	}
	return got
}

func (r *rebuildRig) createPool(meta string, disks ...*rigDisk) {
	r.t.Helper()
	var devs []string
	for _, d := range disks {
		devs = append(devs, d.dev)
	}
	uuid, err := CreatePool(r.ctx, "linuxio-rebuild", "raid1", meta, devs, true, nil, nil)
	r.must("create pool", err)
	r.uuid = uuid
	r.must("mount", MountPool(r.ctx, devs[0], r.mnt, []string{"noatime"}, false))
	r.files, r.nocow = map[string][32]byte{}, map[string][]byte{}
}

func (r *rebuildRig) unmount() {
	r.t.Helper()
	r.must("unmount", unix.Unmount(r.mnt, 0))
}

// TestBtrfsRebuildProofIntegration pulls a member of a mounted raid1 pool off
// the bus, writes to the pool, plugs the same disk back and rebuilds the pool
// onto it with a device replace of the member's devid, without unmounting:
// on a kernel that does not call the pulled disk missing (one without
// btrfs_remove_bdev) and after a degraded mount that does, with each mode of
// reading the source, with two members and with three. It also stages what
// can go wrong: a smaller target, a clone of the member, and the returned
// disk failing again mid-replace, a replace from the pool details whose new
// disk LinuxIO's own mount erases once it is back, through the boot check
// and through Mount degraded.
//
// LINUXIO_REBUILD_PROOF_PHASE splits a check across a reboot, run by hand on
// the VM N that a make vm-test-btrfs-integration run used (its home keeps
// btrfs.test), each phase with
//
//	make vm-ssh VM=N CMD='sudo env LINUXIO_RUN_BTRFS_INTEGRATION=1 LINUXIO_REBUILD_PROOF_PHASE=keep ./btrfs.test -test.run TestBtrfsRebuildProofIntegration -test.v'
//
// targetgone alone shows what the kernel does with a replace whose target
// was pulled when nothing cancels it, which LinuxIO never lets happen: 7.0
// takes it up again at the next mount past every extent, and a kernel that
// marks a gone disk missing (7.1) finishes it onto the missing disk and
// corrupts its own memory from then on, so the VM is reverted afterwards
// (make vm-reset VM=N).
//
// keep then verify: vm-ssh shuts the VM down when it ends and the next one
// boots it. cut then resume: cut resets the VM with sysrq b mid-replace, so
// its vm-ssh fails, and the rig may not get the rebooting VM to shut down
// (it says so); resume runs on it as it is.
func TestBtrfsRebuildProofIntegration(t *testing.T) {
	if os.Getenv("LINUXIO_RUN_BTRFS_INTEGRATION") != "1" {
		t.Skip("set LINUXIO_RUN_BTRFS_INTEGRATION=1 and run as root")
	}
	if os.Geteuid() != 0 {
		t.Fatal("the btrfs integration test needs root")
	}
	phase := os.Getenv("LINUXIO_REBUILD_PROOF_PHASE")
	r := newRebuildRig(t, phase == "" || phase == "keep" || phase == "cut" || phase == "targetgone")
	var uts unix.Utsname
	r.must("uname", unix.Uname(&uts))
	t.Logf("kernel %s, phase %q", unix.ByteSliceToString(uts.Release[:]), phase)
	switch phase {
	case "":
		r.notMissing()
		r.targetFailsMidReplace(throughBootCheck)
		r.targetFailsMidReplace(throughMountDegraded)
		r.sourcePresentTargetGone(throughBootCheck)
		r.sourcePresentTargetGone(throughMount)
		r.rebuiltDiskAlone()
		r.missingState()
		r.threeMembers()
	case "targetgone":
		r.notMissing()
		r.targetLeftToTheKernel()
	case "keep":
		r.keepForReboot()
	case "verify":
		r.verifyAfterReboot()
	case "cut":
		r.cutMidReplace()
	case "resume":
		r.resumeAfterCut()
	default:
		t.Fatalf("unknown LINUXIO_REBUILD_PROOF_PHASE %q", phase)
	}
}

var raid1 = map[string]string{"data": "raid1", "metadata": "raid1", "system": "raid1"}

// dropout pulls disk d, member id, from the mounted pool, writes to the pool
// while it is out (new files and an in-place rewrite of the nodatacow file)
// and plugs it back. It returns the member's device UUID and the disk's new
// path.
func (r *rebuildRig) dropout(d *rigDisk, id uint64, prefix string) (devUUID, returned string) {
	r.t.Helper()
	di, err := r.devInfo(id)
	r.must("dev info", err)
	devUUID = formatUUID(di.UUID[:])
	was := d.dev
	r.observe("before " + prefix + ": " + was + " is member " + strconv.FormatUint(id, 10))
	r.kernelLog("before " + prefix)
	d.pull()
	pulledAt := r.generation()
	r.write(prefix, 4, 32<<20)
	r.rewriteNocow("nocow.bin", 16<<20, 16<<20)
	r.observe(fmt.Sprintf("%s: %s pulled at generation %d, pool written", prefix, was, pulledAt))
	r.kernelLog(prefix + ": pulled and written")
	returned = d.plug()
	r.t.Logf("%s: %s came back as %s (devt %s)", prefix, was, returned, devt(returned))
	r.kernelLog(prefix + ": plugged back, udev settled")
	r.observe(prefix + ": after the return and udev's scan")
	return devUUID, returned
}

func devt(dev string) string {
	var st unix.Stat_t
	if err := unix.Stat(dev, &st); err != nil {
		return err.Error()
	}
	return fmt.Sprintf("%d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev))
}

// notMissing: 7.0 without btrfs_remove_bdev keeps the pulled disk's dead
// block device and never calls it missing. The returned disk is refused by
// the kernel's scan; after its superblocks are wiped, a replace of the
// member's devid onto it with the dead source read always (_ALWAYS, which
// btrfs replace start uses; LinuxIO's Replace avoids a missing source)
// rebuilds the pool. Before that, the failure cases that need the disk out:
// a smaller target and clones of members. Since 7.1 the kernel calls the
// member missing at the pull, so what is written meanwhile goes to single
// chunks, which the replace leaves and the resync converts, as here.
func (r *rebuildRig) notMissing() {
	t := r.t
	vdc, vdd := r.disks["vdc"], r.disks["vdd"]
	r.createPool("raid1", vdc, vdd)
	r.write("before", 4, 32<<20)
	r.writeNocow("nocow.bin", 64<<20)
	devUUID, returned := r.dropout(vdd, 2, "dropout1")

	err := RegisterDevice(returned)
	t.Logf("RegisterDevice(%s) while member 2 holds its dead disk: %v", returned, err)
	r.kernelLog("after RegisterDevice")
	r.checkReturned(returned, 2, devUUID)
	r.clonesAreRefused(returned, vdc.dev)
	r.smallerTargetIsRefused()

	wiped, err := WipePoolSuperblocks(returned, r.uuid)
	t.Logf("WipePoolSuperblocks(%s): wiped %v, %v", returned, wiped, err)
	r.must("wipe the returned disk", err)
	if id, idErr := readIdentity(returned); idErr != nil || len(id.Copies) != 0 {
		t.Fatalf("after the wipe %s still has superblocks: %+v %v", returned, id, idErr)
	}
	start := time.Now()
	err = r.replaceRaw(2, returned, 0)
	t.Logf("replace(devid 2 -> %s, source read always) took %v: %v", returned, time.Since(start).Round(time.Millisecond), err)
	r.kernelLog("rebuild 1")
	r.must("rebuild onto the returned disk", err)
	_, err = ReplaceResult(r.ctx, r.uuid, 2, returned)
	r.must("replace result", err)
	r.convertIfMixed()
	r.checkWhole("after rebuild 1 (not missing, source read always)", []int{1, 2}, raid1)
	if di, _ := r.devInfo(2); formatUUID(di.UUID[:]) != devUUID {
		t.Logf("member 2's device UUID changed from %s to %s", devUUID, formatUUID(di.UUID[:]))
	} else {
		t.Logf("member 2 keeps device UUID %s across the replace", devUUID)
	}
	r.unmount()
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	r.must("register "+returned, RegisterDevice(returned))
	r.must("mount again", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole("rebuild 1 after an unmount and mount", []int{1, 2}, raid1)
}

// clonesAreRefused: a disk that carries a member's superblock, copied from
// the pool's other member (same fsid, another devid) or from the returned
// disk itself (same devid and device UUID), on a loop device.
func (r *rebuildRig) clonesAreRefused(returned, other string) {
	t := r.t
	for _, src := range []string{other, returned} {
		img := filepath.Join(r.dir, "clone-"+filepath.Base(src)+".img")
		loop := loopDevice(t, img, 8<<30)
		in, err := os.Open(src)
		r.must("open "+src, err)
		out, err := os.OpenFile(loop, os.O_RDWR, 0)
		r.must("open "+loop, err)
		sb := make([]byte, superSize)
		for _, off := range []int64{superOffset, 64 << 20} {
			_, err = in.ReadAt(sb, off)
			r.must("read "+src, err)
			_, err = out.WriteAt(sb, off)
			r.must("write "+loop, err)
		}
		r.must("sync "+loop, out.Sync())
		in.Close()
		out.Close()
		id, err := readIdentity(loop)
		r.must("identity of the clone", err)
		regErr := RegisterDevice(loop)
		t.Logf("clone of %s on %s: superblock %+v; RegisterDevice: %v", src, loop, id, regErr)
		if regErr == nil {
			t.Errorf("the kernel took a clone of %s on %s into the mounted pool", src, loop)
		}
		// LinuxIO's later mounts of the pool read every block device, and
		// refuse a pool two devices claim a disk of.
		r.must("wipe the clone "+loop, zeroSignatures(loop))
	}
	r.kernelLog("clones")
}

// smallerTargetIsRefused: a target smaller than the member is refused by
// the kernel before anything is written, and the pool is left as it was.
func (r *rebuildRig) smallerTargetIsRefused() {
	t := r.t
	loop := loopDevice(t, filepath.Join(r.dir, "small.img"), 4<<30)
	err := Replace(r.ctx, r.uuid, 2, loop, func(float64) {})
	t.Logf("Replace(devid 2 -> %s, 4 GiB of the member's 8): %v", loop, err)
	r.kernelLog("smaller target")
	if !errors.Is(err, unix.EINVAL) {
		t.Fatalf("a smaller target: %v, want EINVAL", err)
	}
	if _, err := r.devInfo(0); !errors.Is(err, unix.ENODEV) {
		t.Fatalf("a refused replace left a target device: %v", err)
	}
}

// pullTargetMidReplace pulls member 2's disk, writes, plugs it back and,
// once wiped, replaces member 2 onto it, throttled, and pulls it again while
// the copy runs. The kernel copies on to the end without the target (the
// replace's num_write_errors, which would stop it, is read in scrub.c but
// raised nowhere in 6.8, 7.0 or 7.1) and installs the dead target. On 7.0
// the commit that finishes cannot write a superblock to either dead disk, so
// the transaction aborts and the pool goes read-only, but the surviving
// disk's superblock of that commit is written first, with the replace
// cursor past every extent; a new replace is then refused. Since 7.1 the
// kernel marks the pulled target missing (btrfs_remove_bdev), the commit
// skips it, and the replace finishes "to <missing disk>" with the pool
// writable and member 2 missing. The disk comes back still carrying the
// replace target's superblock (devid 0). It returns when the replace
// started, the disk's path, and whether the commit aborted (7.0).
func (r *rebuildRig) pullTargetMidReplace(prefix string) (time.Time, string, bool) {
	t := r.t
	vdd := r.disks["vdd"]
	devUUID, returned := r.dropout(vdd, 2, prefix)
	r.checkReturned(returned, 2, devUUID)
	_, err := WipePoolSuperblocks(returned, r.uuid)
	r.must("wipe the returned disk", err)
	// Paced by the source's scrub speed limit, so it still copies when the
	// target goes.
	speed := filepath.Join(sysFSBtrfs, r.uuid, "devinfo", "2", "scrub_speed_max")
	r.must("throttle the replace", sysWrite(speed, strconv.Itoa(16<<20)))
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- r.replaceRaw(2, returned, replaceReadAvoid) }()
	r.waitCopied(2, 96<<20, done)
	state, pct, _, _ := replaceStatusOf(r.mnt)
	p, _, _ := deviceScrubProgress(r.mnt, 2)
	t.Logf("%s: replace onto %s after %v: status %.1f%% (state %d), %d MiB copied; pulling the target",
		prefix, returned, time.Since(start).Round(time.Millisecond), pct, state, (p.DataBytesScrubbed+p.TreeBytesScrubbed)>>20)
	vdd.pull()
	r.must("speed limit off", sysWrite(speed, "0"))
	var replaceErr error
	select {
	case replaceErr = <-done:
	case <-time.After(10 * time.Minute):
		t.Fatal("the replace did not end after its target was pulled")
	}
	state, pct, _, _ = replaceStatusOf(r.mnt)
	var st unix.Statfs_t
	r.must("statfs", unix.Statfs(r.mnt, &st))
	aborted := st.Flags&unix.ST_RDONLY != 0
	t.Logf("%s: replace with its target pulled returned %v; status state %d (1 started, 2 finished, 3 canceled) at %.1f%%; pool read-only %v",
		prefix, replaceErr, state, pct, aborted)
	r.kernelLog(prefix + ": target pulled mid-replace")
	r.observe(prefix + ": after the target failed mid-replace")
	if !aborted {
		missing := slices.ContainsFunc(r.filesystem().Devices, func(d BtrfsDevice) bool { return d.ID == 2 && d.Missing })
		if state != replaceStateFinished || !missing {
			t.Fatalf("%s: writable pool after the target was pulled with replace state %d and member 2 missing %v, want finished onto the missing disk", prefix, state, missing)
		}
	}
	again := vdd.plug()
	id, err := readIdentity(again)
	t.Logf("%s: the twice-returned disk is %s (devt %s): superblock %+v, %v", prefix, again, devt(again), id, err)
	r.kernelLog(prefix + ": twice-returned disk plugged")
	if aborted {
		err = r.replaceRaw(2, again, replaceReadAvoid)
		t.Logf("%s: a new replace onto %s on the read-only pool: %v", prefix, again, err)
	}
	r.unmount()
	survivor, err := readIdentity(r.disks["vdc"].dev)
	t.Logf("%s: after the unmount the surviving disk's superblock is at generation %d (%v); the failed target's at %d",
		prefix, survivor.Generation, err, id.Generation)
	return start, again, aborted
}

// mountPath is which of LinuxIO's mounts meets the pool once the new disk of
// a replace that went away mid-copy is back.
type mountPath int

const (
	throughBootCheck     mountPath = iota // MountDegradedPools, fstab naming the pool
	throughMountDegraded                  // Mount degraded on the overview: MountOfflinePool
	throughMount                          // Mount on the overview, a complete pool: MountOfflinePool, not degraded
)

func (p mountPath) String() string {
	return [...]string{"through the boot check", "through Mount degraded", "through Mount"}[p]
}

// replaces are the replaces from the pool details on record for the pool.
func (r *rebuildRig) replaces() []replaceRecord {
	r.t.Helper()
	states, err := loadPoolStates()
	r.must("pool state", err)
	return states[r.uuid].Replaces
}

// replaceAndPull replaces member 2 from the pool details onto d, throttled,
// and pulls d mid-copy. LinuxIO cancels the replace, says what its next mount
// does with the disk, and keeps the record, marked, with the device UUID the
// kernel gave the target and avoided set when member 2 was missing. The pool
// is then unmounted, forgotten by the kernel where the failure asks for a
// restart (the test's stand-in for it: the kernel's count of the pool's
// writable disks is one short until then, which refuses a read-write mount
// with EACCES), and d plugged back, carrying that target's superblock
// (devid 0), whose name it returns.
func (r *rebuildRig) replaceAndPull(label string, d *rigDisk, avoided bool) string {
	t := r.t
	onto := d.dev
	// Paced by the source's scrub speed limit, so it still copies when the
	// target goes.
	speed := filepath.Join(sysFSBtrfs, r.uuid, "devinfo", "2", "scrub_speed_max")
	r.must("throttle the replace", sysWrite(speed, strconv.Itoa(16<<20)))
	done := make(chan error, 1)
	go func() { done <- Replace(r.ctx, r.uuid, 2, onto, func(float64) {}) }()
	r.waitCopied(2, 96<<20, done)
	recs := r.replaces()
	if len(recs) != 1 || recs[0].Ended != "" || recs[0].Device != onto || recs[0].Avoided != avoided || recs[0].Target == "" {
		t.Fatalf("%s: records while the replace copies = %+v, want the replace onto %s in flight, avoided %v, its target learned", label, recs, onto, avoided)
	}
	target := recs[0].Target
	t.Logf("%s: pulling %s mid-replace, its target %s", label, onto, target)
	d.pull()
	var replaceErr error
	select {
	case replaceErr = <-done:
	case <-time.After(10 * time.Minute):
		t.Fatal("the replace did not end after its target was pulled")
	}
	_ = sysWrite(speed, "0")
	r.kernelLog(label + ": target pulled")
	t.Logf("%s: Replace = %v", label, replaceErr)
	// Where the kernel does not mark the target missing (7.0) and member 2 is
	// missing too, the pull fails a commit on both and the kernel forces the
	// pool read-only before the cancel (ErrReplaceReadOnly): the record is
	// kept, marked, all the same.
	gone, forced := errors.Is(replaceErr, ErrReplaceTargetGone), errors.Is(replaceErr, ErrReplaceReadOnly)
	if !gone && !forced || !strings.Contains(replaceErr.Error(), "LinuxIO keeps a record of that disk") {
		t.Fatalf("%s: Replace = %v, want the new disk gone, or the pool forced read-only, and the next mount's erase said", label, replaceErr)
	}
	if recs := r.replaces(); len(recs) != 1 || recs[0].Ended == "" {
		t.Fatalf("%s: records after the failure = %+v, want the replace kept, marked", label, recs)
	}
	readOnly, err := poolReadOnly(r.mnt)
	r.must("statfs", err)
	state, _, _, err := replaceStatusOf(r.mnt)
	t.Logf("%s: after the failure the pool is read-only %v, replace state %d (%v)", label, readOnly, state, err)
	if forced && (!readOnly || state != replaceStateStarted || replaceTargetMarkedMissing(r.uuid)) {
		t.Fatalf("%s: forced read-only, yet the pool is read-only %v, replace state %d, the target marked missing %v", label, readOnly, state, replaceTargetMarkedMissing(r.uuid))
	}
	if said := strings.Contains(replaceErr.Error(), "the pool stays read-only until it is mounted again: unmount it, mount it from the Disks page (Storage → Advanced), then replace device 2"); said != readOnly {
		t.Fatalf("%s: Replace = %v; want the way out said exactly when the pool is read-only (%v)", label, replaceErr, readOnly)
	}
	r.observe(label + ": after the cancel")
	r.unmount()
	if strings.Contains(replaceErr.Error(), "restart the server") {
		r.must("forget every unmounted btrfs device", controlIoctl(iocForgetDev, ""))
	}
	again := d.plug()
	id, err := readIdentity(again)
	t.Logf("%s: %s is back as %s: %+v, %v", label, onto, again, id, err)
	if err != nil || id.FSID != r.uuid || id.DevID != replaceTargetDevID || id.DevUUID != target {
		t.Fatalf("%s: %s carries %+v (%v), want the pool's replace target superblock with device UUID %s", label, again, id, err, target)
	}
	return again
}

// mountThrough mounts the pool as LinuxIO does through path, and checks
// that it erased the returned target again, mounted the pool, ended the
// replace the kernel held, and dropped the record.
func (r *rebuildRig) mountThrough(label string, path mountPath, again string) {
	t := r.t
	switch path {
	case throughBootCheck:
		writeFstab(t, fmt.Sprintf("UUID=%s %s btrfs noatime,nofail 0 0\n", r.uuid, r.mnt))
		r.must("boot check", MountDegradedPools(r.ctx, 0))
		writeFstab(t, "")
	case throughMountDegraded, throughMount:
		pools, err := FindOfflinePools(r.ctx, BlockDevices())
		r.must("offline pools", err)
		i := slices.IndexFunc(pools, func(p BtrfsOfflinePool) bool { return p.UUID == r.uuid })
		if i < 0 {
			t.Fatalf("%s: offline pools = %+v, want %s", label, pools, r.uuid)
		}
		t.Logf("%s: offline pool %+v", label, pools[i])
		r.must(path.String(), MountOfflinePool(r.ctx, pools[i], r.mnt, []string{"noatime"}, path == throughMountDegraded))
	}
	r.kernelLog(label + ": LinuxIO's mount")
	if !r.mounted() {
		t.Fatalf("%s: the pool is not mounted after LinuxIO's mount", label)
	}
	if erased, err := readIdentity(again); err != nil || len(erased.Copies) != 0 {
		t.Fatalf("%s: %s still carries superblocks after LinuxIO's mount: %+v, %v", label, again, erased, err)
	}
	state, pct, _, err := replaceStatusOf(r.mnt)
	t.Logf("%s: replace status after LinuxIO's mount: state %d at %.1f%%, %v", label, state, pct, err)
	if err != nil || state != replaceStateCanceled {
		t.Fatalf("%s: replace state %d after LinuxIO's mount (%v), want canceled", label, state, err)
	}
	if recs := r.replaces(); len(recs) != 0 {
		t.Fatalf("%s: records after LinuxIO's mount = %+v, want none", label, recs)
	}
	r.observe(label + ": after LinuxIO's mount")
}

// targetFailsMidReplace: member 2 drops out and comes back, a person
// replaces it from the pool details onto that disk, erased first (the pool
// details refuse it as the disk that dropped out otherwise), and the disk is
// pulled again mid-copy (replaceAndPull). The replace item on the other disk
// still says started, so a read-write mount with the disk would continue the
// replace onto it past the copies it missed (seen once on 7.3.4, a mount
// that registered the disk: "continuing dev_replace ... @15%"; a read-only
// mount there, as on 7.0, loaded the replace as running at 15.7%, and on
// 7.3.4 left the disk refused to a later replace in that boot with EBUSY, so
// the leg mounts with it neither way). Member 2 was missing when the replace
// started, so the copy came from the mirror, which the pool still holds:
// LinuxIO's own mount, through path, erases the disk first, mounts the pool
// degraded without it, which the kernel answers "cannot continue dev_replace,
// tgtdev is missing" (the item said started), cancels that suspended replace
// and drops the record; a person's replace onto the erased disk then makes
// the pool whole.
func (r *rebuildRig) targetFailsMidReplace(path mountPath) {
	t := r.t
	vdc, vdd := r.disks["vdc"], r.disks["vdd"]
	label := "target gone, " + path.String()
	devUUID, returned := r.dropout(vdd, 2, label)
	r.checkReturned(returned, 2, devUUID)
	_, err := WipePoolSuperblocks(returned, r.uuid)
	r.must("wipe the returned disk", err)
	again := r.replaceAndPull(label, vdd, true)
	r.mountThrough(label, path, again)
	if fs := r.filesystem(); !slices.ContainsFunc(fs.Devices, func(d BtrfsDevice) bool { return d.ID == 2 && d.Missing }) {
		t.Fatalf("%s: devices after LinuxIO's mount = %+v, want device 2 missing", label, fs.Devices)
	}

	// A person replaces the device onto the erased disk.
	r.must(label+": a person's replace", Replace(r.ctx, r.uuid, 2, again, func(float64) {}))
	_, err = ReplaceResult(r.ctx, r.uuid, 2, again)
	r.must(label+": a person's replace, checked", err)
	r.kernelLog(label + ": a person's replace")
	if recs := r.replaces(); len(recs) != 0 {
		t.Fatalf("%s: records after a person's replace = %+v, want none", label, recs)
	}
	r.convertIfMixed()
	r.checkWhole(label+": after a person's replace", []int{1, 2}, raid1)
	r.unmount()
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	r.must("register "+again, RegisterDevice(again))
	r.must("mount whole", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole(label+": after an unmount and mount", []int{1, 2}, raid1)
}

// sourcePresentTargetGone: a person replaces member 2, present and well,
// from the pool details onto the blank disk vde, which is pulled mid-copy
// (replaceAndPull). Member 2 still holds the copy the target was made from,
// so LinuxIO's mount, through path, erases the returned target, and mounts
// the pool, complete, degraded: with the replace item saying started and no
// device carrying devid 0 the kernel refuses a mount without degraded (EIO,
// "cannot mount because device replace operation is ongoing and tgtdev
// (devid 0) is missing", btrfs_init_dev_replace), which the leg shows
// through Mount with the target forgotten, before LinuxIO's own mount. The
// pool ends whole with its old member 2, and mounts again without degraded.
func (r *rebuildRig) sourcePresentTargetGone(path mountPath) {
	t := r.t
	vdc, vdd, vde := r.disks["vdc"], r.disks["vdd"], r.disks["vde"]
	label := "source present, " + path.String()
	again := r.replaceAndPull(label, vde, false)
	if path == throughMount {
		r.must("forget "+again, controlIoctl(iocForgetDev, again))
		r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
		r.must("register "+vdd.dev, RegisterDevice(vdd.dev))
		err := MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false)
		r.kernelLog(label + ": a mount without degraded and without the target")
		t.Logf("%s: a mount without degraded and without the returned target: %v", label, err)
		switch {
		case err == nil:
			r.unmount()
			t.Logf("%s: the replace item no longer said started", label)
		case !errors.Is(err, unix.EIO):
			t.Fatalf("%s: a mount without degraded and without the returned target = %v, want EIO or a mount", label, err)
		}
	}
	before := r.poolState()
	r.mountThrough(label, path, again)
	if fs := r.filesystem(); fs.Degraded {
		t.Fatalf("%s: devices after LinuxIO's mount = %+v, want none missing", label, fs.Devices)
	}
	// The degraded mount of a complete pool opens no episode (recordMount
	// marks one only with a device missing).
	if st := r.poolState(); st.Degraded != before.Degraded || st.Since != before.Since || !slices.Equal(st.Present, before.Present) || len(st.Missing) != len(before.Missing) {
		t.Fatalf("%s: pool state after LinuxIO's mount = %+v, want the episode as before it, %+v", label, st, before)
	}
	r.checkWhole(label+": after LinuxIO's mount", []int{1, 2}, raid1)
	r.unmount()
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	r.must("register "+vdd.dev, RegisterDevice(vdd.dev))
	r.must("mount whole", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole(label+": after an unmount and mount", []int{1, 2}, raid1)
}

// poolState is LinuxIO's record of the pool.
func (r *rebuildRig) poolState() poolState {
	r.t.Helper()
	states, err := loadPoolStates()
	r.must("pool state", err)
	return states[r.uuid]
}

// targetLeftToTheKernel: the replace of pullTargetMidReplace, which nothing
// cancels, after the failed finish, mounted again with the failed target
// present. The source is gone (7.0), or the member the finish installed is
// (since 7.1), so only a degraded mount is allowed. On 7.0 it resumes the
// replace from the cursor the last commit wrote, which is past every
// extent, so the replace finishes at once and the target keeps whatever it
// had: here, the disk's content from before this dropout. A scrub finds the
// stale copies of checksummed data; those of nodatacow data it cannot see.
// Since 7.1 the replace had finished onto the missing disk: the kernel
// refuses even the degraded mount while it knows the disk with the target's
// superblock, mounts once it forgets it, and nothing resumes. The stale
// member, or the target's superblock, is then erased and the pool rebuilt
// onto the disk from the start.
func (r *rebuildRig) targetLeftToTheKernel() {
	t := r.t
	vdc := r.disks["vdc"]
	start, again, aborted := r.pullTargetMidReplace("dropout2")
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	err := RegisterDevice(again)
	t.Logf("RegisterDevice(%s), the replace target on disk: %v", again, err)
	err = MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false)
	t.Logf("plain mount after the failed finish: %v", err)
	r.kernelLog("plain mount after the failed finish")
	if err == nil {
		t.Fatal("the pool mounted whole with its replace source gone")
	}
	if !aborted {
		// The replace item says finished, and the kernel refuses any mount
		// while a device of the pool carries the target's devid 0
		// (btrfs_init_dev_replace: "replace without active item"), until
		// it forgets that device; LinuxIO's erase of the disk forgets it.
		err = MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, true)
		t.Logf("degraded mount with the finished replace's target registered: %v", err)
		r.kernelLog("degraded mount with the target registered")
		if !errors.Is(err, unix.EUCLEAN) {
			t.Fatalf("degraded mount with the finished replace's target registered = %v, want EUCLEAN", err)
		}
		r.must("forget "+again, controlIoctl(iocForgetDev, again))
	}
	r.must("degraded mount", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, true))
	r.kernelLog("degraded mount after the failed finish")
	r.observe("mounted degraded after the failed finish")
	if aborted {
		err = ResumeReplace(r.ctx, r.uuid, 2, start, func(float64) {})
		t.Logf("ResumeReplace after the failed finish: %v", err)
		r.kernelLog("resumed replace")
		r.must("resumed replace", err)
		s := r.scrubReadOnly()
		t.Logf("after the resumed replace, read-only scrub: %+v", s)
		if s.CsumErrors != 0 {
			t.Logf("TRAP: the resumed replace finished with %d stale checksummed sectors on the target; nodatacow sectors are unchecked", s.CsumErrors)
		}
		r.observe("after the resumed replace")
	} else {
		r.finishedOntoMissing("degraded mount after the finish onto the missing disk")
	}

	r.unmount()
	wiped, err := WipePoolSuperblocks(again, r.uuid)
	t.Logf("WipePoolSuperblocks(%s), the stale member: wiped %v, %v", again, wiped, err)
	r.must("wipe the stale member", err)
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	r.must("degraded mount", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, true))
	r.must("rebuild onto the erased member", Replace(r.ctx, r.uuid, 2, again, func(float64) {}))
	r.kernelLog("rebuild onto the erased member")
	r.convertIfMixed()
	r.checkWhole("after the rebuild onto the erased member", []int{1, 2}, raid1)
	r.unmount()
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	r.must("register "+again, RegisterDevice(again))
	r.must("mount whole", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole("the rebuild onto the erased member after an unmount and mount", []int{1, 2}, raid1)
}

// finishedOntoMissing checks the pool as 7.1 and later leave it after a
// replace whose target was pulled: the replace finished, so nothing is left
// to resume or cancel, and member 2 is missing.
func (r *rebuildRig) finishedOntoMissing(label string) {
	r.t.Helper()
	state, pct, _, err := replaceStatusOf(r.mnt)
	r.t.Logf("%s: replace state %d at %.1f%%, %v", label, state, pct, err)
	missing := slices.ContainsFunc(r.filesystem().Devices, func(d BtrfsDevice) bool { return d.ID == 2 && d.Missing })
	if err != nil || state != replaceStateFinished || !missing {
		r.t.Fatalf("%s: replace state %d (%v) and member 2 missing %v, want the replace finished and the member missing", label, state, err, missing)
	}
}

// convertIfMixed converts the chunks a degraded mount, or the kernel with a
// member missing, allocated with one copy back to raid1, as the resync does,
// logging the allocation before.
func (r *rebuildRig) convertIfMixed() { r.convertTo(raid1) }

// convertTo converts every chunk not in want's profile for its kind back to
// it, soft, as the resync does.
func (r *rebuildRig) convertTo(want map[string]string) {
	r.t.Helper()
	fs := r.filesystem()
	if !slices.ContainsFunc(fs.Allocation, func(a BtrfsAllocation) bool { return a.Profile != want[a.Kind] }) {
		r.t.Logf("no chunk to convert: %+v", fs.Allocation)
		return
	}
	r.t.Logf("converting to %v: %+v", want, fs.Allocation)
	data, meta := want["data"], want["metadata"]
	r.must("convert", Balance(r.ctx, r.uuid, BalanceOptions{DataProfile: &data, MetadataProfile: &meta, Soft: true}, func(float64) {}))
}

// rebuiltDiskAlone: the rebuilt disk alone, its partner forgotten, mounts
// read-only and holds every file.
func (r *rebuildRig) rebuiltDiskAlone() {
	t := r.t
	vdc, vdd := r.disks["vdc"], r.disks["vdd"]
	r.unmount()
	r.must("forget "+vdc.dev, controlIoctl(iocForgetDev, vdc.dev))
	r.must("register "+vdd.dev, RegisterDevice(vdd.dev))
	r.must("mount the rebuilt disk alone", MountPool(r.ctx, vdd.dev, r.mnt, []string{"ro"}, true))
	r.verifyFiles("the rebuilt disk alone")
	r.observe("the rebuilt disk alone")
	r.unmount()
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	r.must("mount whole", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false))
	t.Log("the rebuilt disk alone holds every file")
}

// missingState: after a degraded mount without the disk, the kernel has no
// block device for the member and calls it missing, the state every kernel
// reaches after a degraded boot. The disk returns; udev's scan gives the
// member its path back. Then wipe, LinuxIO's Replace and a convert of the
// chunks written while degraded.
func (r *rebuildRig) missingState() {
	t := r.t
	vdc, vdd := r.disks["vdc"], r.disks["vdd"]
	di, err := r.devInfo(2)
	r.must("dev info", err)
	devUUID := formatUUID(di.UUID[:])
	r.unmount()
	was := vdd.dev
	// As a boot without the disk: the kernel never saw it.
	r.must("forget "+was, controlIoctl(iocForgetDev, was))
	vdd.pull()
	r.must("degraded mount", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, true))
	r.write("degraded", 4, 32<<20)
	r.rewriteNocow("nocow.bin", 32<<20, 16<<20)
	r.observe("missing: mounted degraded without " + was + ", written")
	r.kernelLog("degraded mount")
	returned := vdd.plug()
	t.Logf("missing: %s came back as %s (devt %s)", was, returned, devt(returned))
	r.kernelLog("missing: plugged back, udev settled")
	r.observe("missing: after the return and udev's scan")
	err = RegisterDevice(returned)
	t.Logf("missing: RegisterDevice(%s): %v", returned, err)
	r.kernelLog("missing: after RegisterDevice")
	r.observe("missing: after RegisterDevice")
	r.checkReturned(returned, 2, devUUID)
	wiped, err := WipePoolSuperblocks(returned, r.uuid)
	t.Logf("missing: WipePoolSuperblocks(%s): wiped %v, %v", returned, wiped, err)
	if !wiped || (err != nil && !errors.Is(err, unix.EBUSY)) {
		t.Fatalf("missing: wipe of %s: wiped %v, %v", returned, wiped, err)
	}
	if id, idErr := readIdentity(returned); idErr != nil || len(id.Copies) != 0 {
		t.Fatalf("missing: after the wipe %s still has superblocks: %+v %v", returned, id, idErr)
	}
	r.observe("missing: after the wipe")
	start := time.Now()
	err = Replace(r.ctx, r.uuid, 2, returned, func(float64) {})
	t.Logf("missing: Replace(devid 2 -> %s) took %v: %v", returned, time.Since(start).Round(time.Millisecond), err)
	r.kernelLog("missing: rebuild")
	r.must("missing: rebuild onto the returned disk", err)
	_, err = ReplaceResult(r.ctx, r.uuid, 2, returned)
	r.must("missing: replace result", err)
	r.observe("missing: after the replace, before the convert")
	p := "raid1"
	r.must("convert the degraded chunks", Balance(r.ctx, r.uuid, BalanceOptions{DataProfile: &p, MetadataProfile: &p, Soft: true}, func(float64) {}))
	r.checkWhole("missing: after rebuild and convert", []int{1, 2}, raid1)
	r.unmount()
	r.must("register "+vdc.dev, RegisterDevice(vdc.dev))
	r.must("register "+returned, RegisterDevice(returned))
	r.must("mount whole", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole("missing: after an unmount and mount", []int{1, 2}, raid1)
	r.unmount()
}

// threeMembers: three members, metadata raid1c3, the third pulled; the
// rebuild onto the returned disk, its old superblocks left on it, reads
// the source's other mirrors.
func (r *rebuildRig) threeMembers() {
	t := r.t
	vdc, vdd, vde := r.disks["vdc"], r.disks["vdd"], r.disks["vde"]
	for _, d := range []*rigDisk{vdc, vdd} {
		r.must("wipe "+d.dev, zeroSignatures(d.dev))
	}
	r.createPool("raid1c3", vdc, vdd, vde)
	want := map[string]string{"data": "raid1", "metadata": "raid1c3", "system": "raid1c3"}
	r.write("before", 4, 32<<20)
	r.writeNocow("nocow.bin", 64<<20)
	devUUID, returned := r.dropout(vde, 3, "three")
	r.checkReturned(returned, 3, devUUID)
	// Not wiped: the kernel never reads the target's own superblock.
	start := time.Now()
	err := r.replaceRaw(3, returned, replaceReadAvoid)
	t.Logf("three: replace(devid 3 -> %s, not wiped, source avoided) took %v: %v", returned, time.Since(start).Round(time.Millisecond), err)
	r.kernelLog("three: rebuild")
	r.must("three: rebuild", err)
	// Since 7.1 what was written while the member was out went to single
	// chunks, which the resync converts.
	r.convertTo(want)
	r.checkWhole("three: after the rebuild", []int{1, 2, 3}, want)
	r.unmount()
	for _, d := range []*rigDisk{vdc, vdd, vde} {
		r.must("register "+d.dev, RegisterDevice(d.dev))
	}
	r.must("mount whole", MountPool(r.ctx, vdc.dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole("three: after an unmount and mount", []int{1, 2, 3}, want)
	r.unmount()
}

func (r *rebuildRig) saveState() {
	r.t.Helper()
	s := proofState{UUID: r.uuid, Files: map[string]string{}, Member: 2}
	for name, sum := range r.files {
		s.Files[name] = hex.EncodeToString(sum[:])
	}
	for name, buf := range r.nocow {
		sum := sha256.Sum256(buf)
		s.Files[name] = hex.EncodeToString(sum[:])
	}
	b, err := json.Marshal(s)
	r.must("encode the state", err)
	f, err := os.Create(proofStatePath)
	r.must("save the state", err)
	_, err = f.Write(b)
	r.must("save the state", err)
	r.must("sync the state", f.Sync())
	r.must("close the state", f.Close())
	d, err := os.Open(filepath.Dir(proofStatePath))
	r.must("open the state folder", err)
	r.must("sync the state folder", d.Sync())
	d.Close()
}

// loadState reads what the phase before the reboot kept, and registers the
// VM's disks that carry the pool.
func (r *rebuildRig) loadState() {
	r.t.Helper()
	b, err := os.ReadFile(proofStatePath)
	if errors.Is(err, os.ErrNotExist) {
		r.t.Skip("no state from a phase before the reboot")
	}
	r.must("read the state", err)
	var s proofState
	r.must("decode the state", json.Unmarshal(b, &s))
	r.uuid = s.UUID
	for name, h := range s.Files {
		raw, _ := hex.DecodeString(h)
		r.files[name] = [32]byte(raw)
	}
	r.t.Cleanup(func() { _ = os.Remove(proofStatePath) })
	for _, d := range r.disks {
		id, err := readIdentity(d.dev)
		r.t.Logf("after the reboot %s: %+v %v", d.dev, id, err)
		if err == nil && id.FSID == r.uuid {
			err = RegisterDevice(d.dev)
			r.t.Logf("RegisterDevice(%s): %v", d.dev, err)
		}
	}
	r.kernelLog("after the reboot, registered")
}

// keepForReboot: rebuild 1, then leave the pool on the disks, unmounted,
// for verify after a reboot.
func (r *rebuildRig) keepForReboot() {
	vdc, vdd := r.disks["vdc"], r.disks["vdd"]
	r.createPool("raid1", vdc, vdd)
	r.write("before", 4, 32<<20)
	r.writeNocow("nocow.bin", 64<<20)
	devUUID, returned := r.dropout(vdd, 2, "keep")
	r.checkReturned(returned, 2, devUUID)
	_, err := WipePoolSuperblocks(returned, r.uuid)
	r.must("wipe", err)
	r.must("rebuild", r.replaceRaw(2, returned, replaceReadAvoid))
	r.checkWhole("keep: after the rebuild", []int{1, 2}, raid1)
	r.unmount()
	r.saveState()
	r.keep = true
}

// verifyAfterReboot: the rebuilt pool mounts whole after a reboot.
func (r *rebuildRig) verifyAfterReboot() {
	r.loadState()
	r.must("mount", MountPool(r.ctx, r.disks["vdc"].dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole("after the reboot", []int{1, 2}, raid1)
	r.unmount()
}

// cutMidReplace: rebuild 1 cut by a power loss (sysrq b, an immediate reset
// with nothing written back) while the replace copies.
func (r *rebuildRig) cutMidReplace() {
	t := r.t
	vdc, vdd := r.disks["vdc"], r.disks["vdd"]
	r.createPool("raid1", vdc, vdd)
	r.write("before", 4, 32<<20)
	r.writeNocow("nocow.bin", 64<<20)
	devUUID, returned := r.dropout(vdd, 2, "cut")
	r.checkReturned(returned, 2, devUUID)
	_, err := WipePoolSuperblocks(returned, r.uuid)
	r.must("wipe", err)
	r.must("throttle the replace", sysWrite(filepath.Join(sysFSBtrfs, r.uuid, "devinfo", "2", "scrub_speed_max"), strconv.Itoa(16<<20)))
	done := make(chan error, 1)
	go func() { done <- r.replaceRaw(2, returned, replaceReadAvoid) }()
	r.waitCopied(2, 128<<20, done)
	r.saveState()
	r.keep = true
	_, pct, _, _ := replaceStatusOf(r.mnt)
	t.Logf("cut: power loss at %.1f%% of the replace onto %s", pct, returned)
	r.kernelLog("cut: just before the power loss")
	_ = sysWrite("/proc/sysrq-trigger", "b")
	time.Sleep(time.Minute)
	t.Fatal("the VM did not reset")
}

// resumeAfterCut: the next boot after the power loss mid-replace.
func (r *rebuildRig) resumeAfterCut() {
	t := r.t
	r.loadState()
	pools, err := FindOfflinePools(r.ctx, []string{r.disks["vdc"].dev, r.disks["vdd"].dev, r.disks["vde"].dev})
	t.Logf("offline pools after the cut: %+v %v", pools, err)
	err = MountPool(r.ctx, r.disks["vdc"].dev, r.mnt, []string{"noatime"}, false)
	t.Logf("resume: plain mount: %v", err)
	r.kernelLog("resume: plain mount")
	if err == nil {
		r.observe("resume: mounted without degraded")
	} else {
		r.must("degraded mount", MountPool(r.ctx, r.disks["vdc"].dev, r.mnt, []string{"noatime"}, true))
		r.kernelLog("resume: degraded mount")
		r.observe("resume: mounted degraded")
	}
	err = ResumeReplace(r.ctx, r.uuid, 2, time.Unix(1, 0), func(float64) {})
	t.Logf("resume: ResumeReplace: %v", err)
	r.kernelLog("resume: replace followed")
	r.observe("resume: after the resumed replace")
	r.must("resumed replace", err)
	r.convertIfMixed()
	r.checkWhole("resume: after the resumed replace", []int{1, 2}, raid1)
	r.unmount()
	for _, d := range r.disks {
		if id, err := readIdentity(d.dev); err == nil && id.FSID == r.uuid {
			r.must("register "+d.dev, RegisterDevice(d.dev))
		}
	}
	r.must("mount whole", MountPool(r.ctx, r.disks["vdc"].dev, r.mnt, []string{"noatime"}, false))
	r.checkWhole("resume: after an unmount and mount", []int{1, 2}, raid1)
	r.unmount()
}
