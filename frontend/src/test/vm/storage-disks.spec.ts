import {
  expect,
  test,
  type Locator,
  type Page,
  jobIds,
  signInSettled,
  signOutIfSignedIn,
  vmDistro,
  vmSsh,
  waitForJob,
} from "./vm";

// docs/storage-disks.md: a blank data disk is initialized and partitioned
// from its Partitions tab, a volume group on it gets logical volumes from
// the LVM page, and an md array on it loses, gains and swaps members from
// the Disks page. The disk is one the shared e2e pool does not hold, and the
// file leaves it blank. The tests build on each other.

const PART_MOUNT = "/mnt/e2e-part";
const MD_MOUNT = "/mnt/e2e-md";
const VG = "e2evg";
const MD = "/dev/md/e2e-md";
const MiB = 1024 * 1024;

const root = (script: string) => vmSsh("sudo bash -s", script);

/** The data disks that hold nothing, the last first: read from the disks, not from udev's record. */
const blankDisks = async () =>
  (
    await vmSsh(
      `for d in vde vdd vdc vdb; do [ -z "$(sudo blkid -p -o export /dev/$d)" ] && echo $d; done; true`,
    )
  )
    .split("\n")
    .filter(Boolean);

// The disk this file works on is named in a file on the VM, so the clean-up
// of a run cut short finds it: its mounts, array and volume group go, then
// every signature on it and its partition table.
const MARK = "/var/tmp/e2e-storage-disk";
const CLEAN = String.raw`
[ -e ${MARK} ] || exit 0
disk=$(cat ${MARK})
umount ${PART_MOUNT} ${MD_MOUNT} 2>/dev/null
sed -i '\#[[:space:]]\(${PART_MOUNT}\|${MD_MOUNT}\)[[:space:]]#d' /etc/fstab
systemctl daemon-reload
vgremove -ff -y ${VG} >/dev/null 2>&1
for md in /dev/md/e2e-md /dev/md[0-9]*; do
  [ -b "$md" ] && mdadm --detail "$md" 2>/dev/null | grep -q "/dev/$disk" && mdadm --stop "$md" >/dev/null 2>&1
done
for part in /dev/$disk?*; do
  [ -b "$part" ] || continue
  mdadm --zero-superblock "$part" >/dev/null 2>&1
  wipefs -aq "$part"
done
sgdisk -Z /dev/$disk >/dev/null 2>&1
wipefs -aq /dev/$disk
udevadm settle
rmdir ${PART_MOUNT} ${MD_MOUNT} 2>/dev/null
rm -f ${MARK}
`;
// Asked of the package manager, which fails when one of them is missing:
// `command -v` of several names succeeds when it finds any.
const TOOLS =
  vmDistro === "fedora"
    ? "rpm -q mdadm lvm2 gdisk >/dev/null || dnf install -y -q mdadm lvm2 gdisk"
    : "dpkg -s mdadm lvm2 gdisk >/dev/null 2>&1 || env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 mdadm lvm2 gdisk >/dev/null";

test.beforeAll(async () => {
  test.setTimeout(300_000);
  await root(`${TOOLS}\n${CLEAN}`);
});
test.afterAll(() => root(CLEAN));
// A failed test prints what the VM says about the array and its mount: the md
// test lost both a moment after its Add dialog opened (Ubuntu, 2026-12-25),
// and the next file's revert takes the journal that would say why.
test.afterEach(async ({ page }, testInfo) => {
  if (testInfo.status !== testInfo.expectedStatus) {
    console.log(
      await vmSsh(
        `findmnt ${MD_MOUNT}; cat /proc/mdstat; sudo journalctl -b --no-pager -o short-monotonic --since=-6min | grep -E 'md12|e2e.md|mnt-e2e|EXT4-fs|mdadm|Unmount' | tail -n 80; true`,
      ),
    );
  }
  await signOutIfSignedIn(page);
});
// A test that failed leaves the ones after it nothing to work on.
test.describe.configure({ mode: "serial" });

/** Picks option in the select named label of scope: its list opens outside the scope. */
async function pick(scope: Locator, label: string, option: string | RegExp) {
  await scope.getByRole("combobox", { name: label }).click();
  await scope.page().getByRole("option", { name: option }).click();
}

const said = (page: Page, text: string) =>
  expect(page.getByText(text, { exact: true }).first()).toBeVisible({
    timeout: 30_000,
  });

const disk = async () => (await vmSsh(`cat ${MARK}`)).trim();

/** Opens the Partitions tab of the drive and returns its table's row of name. */
async function partitions(page: Page, drive: string) {
  await page.goto("/storage/disks");
  await page.getByRole("button", { name: `Drive details ${drive}` }).click();
  await page.getByRole("tab", { name: "Partitions" }).click();
  return (name: string) =>
    page
      .getByRole("table", { name: "Partitions" })
      .getByRole("row")
      .filter({ has: page.getByRole("cell", { name, exact: true }) });
}

test("a blank disk is initialized, and a partition on it is created, formatted, mounted and deleted", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const [drive] = await blankDisks();
  expect(drive, "a blank data disk").toBeTruthy();
  await vmSsh(`echo ${drive} | sudo tee ${MARK} >/dev/null`);
  const dev = `/dev/${drive}`;
  const part = `${dev}1`;
  await signInSettled(page);
  const row = await partitions(page, drive);

  await page.getByRole("button", { name: "Initialize disk" }).click();
  await page
    .getByRole("dialog", { name: "Initialize disk" })
    .getByRole("button", { name: "Initialize" })
    .click();
  await said(page, "Disk initialized");
  expect(await vmSsh(`sudo blkid -p -s PTTYPE -o value ${dev}`)).toBe("gpt\n");

  await row("Free space")
    .getByRole("button", { name: "Create partition" })
    .click();
  const create = page.getByRole("dialog", { name: "Create partition" });
  await create.getByLabel("Size").fill("512");
  await pick(create, "Unit", "MiB");
  await create.getByRole("button", { name: "Create", exact: true }).click();
  await expect(create).toBeHidden({ timeout: 30_000 });
  expect(
    await vmSsh(`sudo blockdev --getsize64 ${part}`),
    "the partition has the size asked for",
  ).toBe(`${512 * MiB}\n`);
  expect(
    await vmSsh(`sudo blkid -p -o export ${part} | grep -c '^TYPE=' || true`),
  ).toBe("0\n");

  await row(`${drive}1`).getByRole("button", { name: "Format" }).click();
  const format = page.getByRole("dialog", { name: `Format ${part}` });
  await pick(format, "Filesystem", /^ext4/);
  await format.getByLabel("Label").fill("e2e-part");
  await format.getByRole("button", { name: "Format", exact: true }).click();
  await expect(format).toBeHidden({ timeout: 60_000 });
  await expect
    .poll(
      () => vmSsh(`sudo blkid -p -s TYPE -s LABEL -o value ${part} | sort`),
      {
        timeout: 60_000,
      },
    )
    .toBe("e2e-part\next4\n");

  await row(`${drive}1`).getByRole("button", { name: "Mount" }).click();
  const mount = page.getByRole("dialog", { name: `Mount ${part}` });
  await mount.getByLabel("Mount point").fill(PART_MOUNT);
  await mount.getByRole("checkbox", { name: "Mount at boot" }).check();
  await mount.getByRole("button", { name: "Mount", exact: true }).click();
  await said(page, "Filesystem mounted");
  expect(await vmSsh(`findmnt -no SOURCE,FSTYPE ${PART_MOUNT}`)).toBe(
    `${part} ext4\n`,
  );
  expect(
    await vmSsh(`awk '$2 == "${PART_MOUNT}" {print $3}' /etc/fstab`),
    "a mount at boot is in fstab",
  ).toBe("ext4\n");

  // A mounted partition is neither formatted nor deleted.
  await expect(
    row(`${drive}1`).getByRole("button", { name: "Delete" }),
  ).toBeDisabled();
  // Unmounted where the page unmounts a volume, its line in fstab with it.
  await page.goto("/storage/disks");
  await page.getByRole("button", { name: `Volume ${PART_MOUNT}` }).click();
  await page.getByRole("button", { name: "Unmount", exact: true }).click();
  const unmount = page.getByRole("dialog", { name: "Unmount filesystem" });
  await unmount
    .getByRole("checkbox", { name: "Also remove from /etc/fstab" })
    .check();
  await unmount.getByRole("button", { name: "Unmount" }).click();
  await said(page, "Filesystem unmounted");
  expect(await vmSsh(`findmnt -no SOURCE ${PART_MOUNT} || true`)).toBe("");
  expect(await vmSsh(`awk '$2 == "${PART_MOUNT}"' /etc/fstab`)).toBe("");

  await partitions(page, drive);
  await row(`${drive}1`).getByRole("button", { name: "Delete" }).click();
  await page
    .getByRole("dialog", { name: "Delete partition" })
    .getByRole("button", { name: "Delete" })
    .click();
  await said(page, "Partition deleted");
  expect(await vmSsh(`lsblk -rno NAME ${dev}`)).toBe(`${drive}\n`);
});

test("a volume group on the disk gets a logical volume, which is resized and deleted", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const dev = `/dev/${await disk()}`;
  // One partition for the volume group and four for the array of the next
  // test: the page creates neither a volume group nor an array.
  await root(String.raw`
set -e
sgdisk -n1:0:+1G -n2:0:+256M -n3:0:+256M -n4:0:+256M -n5:0:+256M ${dev} >/dev/null
udevadm settle
pvcreate -ff -y ${dev}1 >/dev/null
vgcreate ${VG} ${dev}1 >/dev/null
udevadm settle
`);
  const volumes = () =>
    vmSsh(
      `sudo lvs --noheadings --units m -o lv_name,lv_size ${VG} | awk '{print $1, $2}'`,
    );
  await signInSettled(page);
  await page.goto("/storage/lvm");

  await page.getByRole("button", { name: "Create LV" }).click();
  const create = page.getByRole("dialog", { name: "Create Logical Volume" });
  await pick(create, "Volume Group", new RegExp(`^${VG}`));
  await create.getByLabel("Logical Volume Name").fill("data");
  await create.getByLabel("Size").fill("200M");
  await create.getByRole("button", { name: "Create", exact: true }).click();
  await said(page, "Logical volume data created successfully");
  expect(await volumes()).toBe("data 200.00m\n");

  const row = page
    .getByRole("table", { name: "LVM logical volumes" })
    .getByRole("row")
    .filter({ hasText: `/dev/${VG}/data` });
  await row.getByRole("button", { name: "Resize" }).click();
  const resize = page.getByRole("dialog", { name: "Resize Logical Volume" });
  // The field starts at the size the volume has.
  await expect(resize.getByLabel("New Size")).toHaveValue("200M");
  await resize.getByLabel("New Size").fill("400M");
  await resize.getByRole("button", { name: "Resize", exact: true }).click();
  await said(page, "Logical volume data resized successfully");
  expect(await volumes()).toBe("data 400.00m\n");

  // It holds no filesystem LinuxIO could shrink with it, and may hold
  // anything else: it is grown and never shrunk.
  const before = await jobIds();
  await row.getByRole("button", { name: "Resize" }).click();
  await resize.getByLabel("New Size").fill("100M");
  await resize.getByRole("button", { name: "Resize", exact: true }).click();
  const refused = await waitForJob("storage.resize_lv", before, "failed");
  expect(refused.error?.message).toMatch(/^lvextend /);
  expect(await volumes()).toBe("data 400.00m\n");
  await resize.getByRole("button", { name: "Cancel" }).click();

  await row.getByRole("button", { name: "Delete" }).click();
  await page
    .getByRole("dialog", { name: "Delete Logical Volume" })
    .getByRole("button", { name: "Delete", exact: true })
    .click();
  await said(page, "Logical volume data deleted successfully");
  expect(await volumes()).toBe("");
});

test("an md array gains a spare, loses a failed disk, swaps another and is checked", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const dev = `/dev/${await disk()}`;
  // A mirror of two partitions with a filesystem mounted on it: the Disks
  // page draws an array something is built on or mounted from.
  await root(String.raw`
set -e
mdadm --create ${MD} --run --level=1 --raid-devices=2 --metadata=1.2 ${dev}2 ${dev}3 >/dev/null 2>&1
mdadm --wait ${MD} || true
mkfs.ext4 -q -F ${MD}
mkdir -p ${MD_MOUNT}
mount ${MD} ${MD_MOUNT}
echo kept > ${MD_MOUNT}/kept.txt
udevadm settle
`);
  const array = (await vmSsh(`readlink -f ${MD}`)).trim();
  const name = array.slice("/dev/".length);
  /** The array's disks and their states as mdadm lists them, such as "/dev/vde2 active sync". */
  const state = async () =>
    (
      await vmSsh(
        `sudo mdadm --detail ${array} | awk '$1 ~ /^[0-9-]+$/ && $NF ~ "^/dev/" {d = $NF; $1 = $2 = $3 = $4 = $NF = ""; gsub(/^ +| +$/, ""); print d, $0}' | sort`,
      )
    )
      .trim()
      .split("\n");
  const idle = () =>
    expect
      .poll(
        async () =>
          (await vmSsh(`cat /sys/block/${name}/md/sync_action`)).trim(),
        { message: `${array} has no sync running`, timeout: 120_000 },
      )
      .toBe("idle");
  await signInSettled(page);
  await page.goto("/storage/disks");
  await page.getByRole("button", { name: array, exact: true }).click();
  await expect(
    page.getByRole("heading", { name: `Details · ${array}` }),
  ).toBeVisible();
  const member = (part: string) =>
    page
      .getByRole("table", { name: "RAID disks" })
      .getByRole("row")
      .filter({ hasText: part });

  await page.getByRole("button", { name: "Add disk" }).click();
  const add = page.getByRole("dialog", { name: `Add a spare to ${array}` });
  await pick(add, "Device", new RegExp(`^${dev}4 `));
  await add.getByRole("button", { name: "Add", exact: true }).click();
  await said(page, "Disk added as a spare");
  expect(await state()).toEqual([
    `${dev}2 active sync`,
    `${dev}3 active sync`,
    `${dev}4 spare`,
  ]);

  // The array rebuilds onto its spare when a disk is marked failed.
  await member(`${dev}3`)
    .getByRole("button", { name: `Mark ${dev}3 failed` })
    .click();
  await page
    .getByRole("dialog", { name: "Mark disk failed" })
    .getByRole("button", { name: "Mark failed" })
    .click();
  await said(page, "Disk marked failed");
  await expect
    .poll(state, {
      message: "the spare takes the failed disk's place",
      timeout: 60_000,
    })
    .toEqual([`${dev}2 active sync`, `${dev}3 faulty`, `${dev}4 active sync`]);

  await member(`${dev}3`)
    .getByRole("button", { name: `Remove ${dev}3` })
    .click();
  await page
    .getByRole("dialog", { name: "Remove disk" })
    .getByRole("button", { name: "Remove", exact: true })
    .click();
  await said(page, "Disk removed");
  expect(await state()).toEqual([`${dev}2 active sync`, `${dev}4 active sync`]);

  // A replace copies onto the new disk while the old one still serves, and
  // marks the old one failed when the copy is whole.
  await idle();
  await member(`${dev}2`)
    .getByRole("button", { name: `Replace ${dev}2` })
    .click();
  const replace = page.getByRole("dialog", { name: `Replace ${dev}2` });
  await pick(replace, "New device", new RegExp(`^${dev}5 `));
  await replace.getByRole("button", { name: "Replace", exact: true }).click();
  await said(page, "Replacement started");
  await expect
    .poll(state, { message: `${dev}5 replaces ${dev}2`, timeout: 60_000 })
    .toEqual([`${dev}2 faulty`, `${dev}4 active sync`, `${dev}5 active sync`]);

  await idle();
  const last = async () =>
    (await vmSsh(`cat /sys/block/${name}/md/last_sync_action`)).trim();
  expect(await last(), "the last sync was the replace's").not.toBe("check");
  await page.getByRole("button", { name: "Check", exact: true }).click();
  await expect
    .poll(last, { message: "the kernel checks the array", timeout: 60_000 })
    .toBe("check");
  await idle();
  expect(await vmSsh(`cat ${MD_MOUNT}/kept.txt`)).toBe("kept\n");
});

test("a self-test of a disk without SMART fails and says so", async ({
  page,
}) => {
  // The rig's disks, virtio and SCSI alike, have no SMART (smartctl: "device
  // lacks SMART capability"), so no test here can run one to its end: this
  // is what the page does with such a disk.
  test.setTimeout(180_000);
  const drive = await disk();
  await vmSsh(
    vmDistro === "fedora"
      ? "command -v smartctl >/dev/null || sudo dnf install -y -q smartmontools"
      : "command -v smartctl >/dev/null || sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 smartmontools >/dev/null",
  );
  const before = await jobIds();
  await signInSettled(page);
  await page.goto("/storage/disks");
  await page.getByRole("button", { name: `Drive details ${drive}` }).click();
  await page.getByRole("tab", { name: "Self-Tests" }).click();
  await page.getByRole("button", { name: "Short Test" }).click();
  const failed = await waitForJob("storage.run_smart_test", before, "failed");
  // Nothing was started: the drive is read first, and the test only after it.
  expect(failed.error?.message).toMatch(
    new RegExp(`^read /dev/${drive} before the self-test: `),
  );
});
