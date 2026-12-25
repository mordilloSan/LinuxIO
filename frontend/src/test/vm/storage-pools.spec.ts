import { randomUUID } from "node:crypto";

import {
  expect,
  test,
  type Locator,
  type Page,
  bridgeCall,
  ensurePool,
  MiB,
  POOL_MOUNT,
  scrubRunning,
  signInSettled,
  signOutIfSignedIn,
  throttle,
  vmDistro,
  vmSsh,
} from "./vm";

// docs/btrfs.md: what an administrator does to a pool from its page, each
// through the page's own control and read back on the VM. The pool is this
// file's own, on data disks the shared e2e pool does not hold, and the file
// leaves those disks blank. The tests build on each other.

const NAME = "e2e-store";
const RENAMED = "e2e-kept";
const MOUNT = `/mnt/${NAME}`;
/** Where the pool's docs are replicated to, on the shared pool. */
const REPLICA = `${POOL_MOUNT}/e2e-store-replica`;
const SPARES = "/var/lib/linuxio/btrfs-spares.json";
const KNOWN_HOSTS = "/etc/linuxio/btrfs-replication/known_hosts";
const GiB = 1024 ** 3;
/** A disk rate at which a balance of the pool's data lasts until it is stopped. */
const CRAWL = 2 * MiB;

// The disks are read themselves (blkid -p), as root: udev's record of a disk
// LinuxIO has just written can be a moment behind, and lsblk and findmnt
// answer from it.

/** The data disks that hold nothing, the last first: vdb and vdc are the shared pool's on a fresh VM. */
const blankDisks = async () =>
  (
    await vmSsh(
      `for d in vde vdd vdc vdb; do [ -z "$(sudo blkid -p -o export /dev/$d)" ] && echo $d; done; true`,
    )
  )
    .split("\n")
    .filter(Boolean);

// What a run cut short left: the pool mounted or not, its line in fstab, and
// its superblocks, found by its two labels.
const CLEAN = String.raw`
umount ${MOUNT} 2>/dev/null
sed -i '\#[[:space:]]${MOUNT}[[:space:]]#d' /etc/fstab
systemctl daemon-reload
for d in vdb vdc vdd vde; do
  case "$(blkid -p -s LABEL -o value /dev/$d)" in ${NAME}|${RENAMED}) wipefs -aq /dev/$d ;; esac
done
rmdir ${MOUNT} 2>/dev/null
true
`;

// btrfsmaintenance is what the schedule in a pool's Settings writes for. It
// is installed for this file and taken away again, since its timers would
// otherwise balance and scrub in the middle of the specs after this one.
const MAINTENANCE_MARK = "/var/tmp/e2e-store-btrfsmaintenance";
const MAINTENANCE_INSTALL =
  vmDistro === "fedora"
    ? `rpm -q btrfsmaintenance >/dev/null || { dnf install -y -q btrfsmaintenance && touch ${MAINTENANCE_MARK}; }`
    : `dpkg -s btrfsmaintenance >/dev/null 2>&1 || { env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 btrfsmaintenance >/dev/null && touch ${MAINTENANCE_MARK}; }`;
const MAINTENANCE_REMOVE =
  vmDistro === "fedora"
    ? `[ ! -e ${MAINTENANCE_MARK} ] || { dnf remove -y -q btrfsmaintenance; rm -f ${MAINTENANCE_MARK}; }`
    : `[ ! -e ${MAINTENANCE_MARK} ] || { env DEBIAN_FRONTEND=noninteractive apt-get purge -y -qq -o DPkg::Lock::Timeout=600 btrfsmaintenance >/dev/null; rm -f ${MAINTENANCE_MARK}; }`;
const MAINTENANCE_CONFIG =
  vmDistro === "fedora"
    ? "/etc/sysconfig/btrfsmaintenance"
    : "/etc/default/btrfsmaintenance";

const root = (script: string) => vmSsh("sudo bash -s", script);
/** The UUID of the pool mounted at MOUNT, empty while none is. */
const poolUuid = async () =>
  (
    await vmSsh(
      `sudo btrfs filesystem show ${MOUNT} 2>/dev/null | sed -n 's/.*uuid: //p'`,
    )
  ).trim();

// The copies on the shared pool, and the trust in this VM's own host key.
const CLEAN_REPLICA = String.raw`
if [ -d ${REPLICA} ]; then
  for s in ${REPLICA}/*/; do [ -d "$s" ] && btrfs subvolume delete "$s" >/dev/null; done
  btrfs subvolume delete ${REPLICA} >/dev/null
fi
[ ! -e ${KNOWN_HOSTS} ] || sed -i '/^127\.0\.0\.1 /d' ${KNOWN_HOSTS}
true
`;

test.beforeAll(async () => {
  test.setTimeout(300_000);
  await root(
    `${CLEAN}\n${CLEAN_REPLICA}\n${MAINTENANCE_REMOVE}\n${MAINTENANCE_INSTALL}`,
  );
});
test.afterAll(async () => {
  test.setTimeout(300_000);
  await root(`${CLEAN}\n${CLEAN_REPLICA}\n${MAINTENANCE_REMOVE}`);
});
test.afterEach(({ page }) => signOutIfSignedIn(page));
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

/** The row of the subvolume at path in the Subvolumes table, which shows where it is on the host. */
const subvolumeRow = (page: Page, path: string) =>
  page
    .getByRole("table", { name: "Btrfs subvolumes" })
    .getByRole("row")
    .filter({ hasText: `${MOUNT}/${path}` });

test("a pool on a blank disk is renamed, and its quotas, compression and scrub schedule are set", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const [disk] = await blankDisks();
  expect(disk, "a blank data disk").toBeTruthy();
  await signInSettled(page);

  await page.goto("/storage");
  await page.getByRole("button", { name: "Create pool" }).click();
  const create = page.getByRole("dialog", { name: "Create pool" });
  await create.getByLabel("Name", { exact: true }).fill(NAME);
  await create
    .getByRole("checkbox", { name: new RegExp(`^/dev/${disk} · `) })
    .check();
  await create.getByRole("button", { name: "Create pool" }).click();
  // The dialog closes at once and the job goes on in the tray.
  await expect
    .poll(poolUuid, { message: `${MOUNT} is mounted`, timeout: 60_000 })
    .not.toBe("");
  const uuid = await poolUuid();

  await page.goto(`/storage/pools/${uuid}`);
  await page.getByRole("button", { name: "More pool actions" }).click();
  await page.getByRole("menuitem", { name: "Rename…" }).click();
  const rename = page.getByRole("dialog", { name: "Rename pool" });
  await rename.getByLabel("Name").fill(RENAMED);
  await rename.getByRole("button", { name: "Rename" }).click();
  // 5 s passed with the dialog still open in a full run (2026-12-13).
  await expect(rename).toBeHidden({ timeout: 20_000 });
  expect(await vmSsh(`sudo btrfs filesystem label ${MOUNT}`)).toBe(
    `${RENAMED}\n`,
  );
  // A new name moves nothing: the mount and its fstab line are the UUID's.
  expect(await poolUuid()).toBe(uuid);
  await expect(page.getByRole("heading", { name: RENAMED })).toBeVisible();

  await page.getByRole("tab", { name: "Settings" }).click();
  expect(
    await vmSsh(`sudo btrfs qgroup show ${MOUNT} >/dev/null 2>&1; echo $?`),
    "quotas are off on a new pool",
  ).not.toBe("0\n");
  // The switch shows the pool's state, so it moves when the route has answered.
  await page.getByRole("checkbox", { name: "Quotas" }).click();
  await expect(page.getByRole("checkbox", { name: "Quotas" })).toBeChecked();
  expect(
    await vmSsh(`sudo btrfs qgroup show ${MOUNT} >/dev/null 2>&1; echo $?`),
  ).toBe("0\n");

  await pick(page.locator("body"), "Compression", "zstd");
  await page.getByLabel("Level").fill("5");
  await page.getByRole("button", { name: "Apply" }).click();
  await said(page, "Compression updated");
  expect(await vmSsh(`findmnt -no OPTIONS ${MOUNT}`)).toMatch(
    /(^|,)compress=zstd:5(,|$)/m,
  );
  expect(
    await vmSsh(`awk '$2 == "${MOUNT}" {print $4}' /etc/fstab`),
    "the option is in fstab for the next boot",
  ).toMatch(/(^|,)compress=zstd:5(,|$)/m);
  await expect(page.getByText("Kept after a restart")).toBeVisible();

  const scrubTimer = () =>
    vmSsh(
      `grep -E '^BTRFS_SCRUB_(PERIOD|MOUNTPOINTS)=' ${MAINTENANCE_CONFIG} | sort; systemctl is-enabled btrfs-scrub.timer || true`,
    );
  await pick(page.locator("body"), "Scrub period", "Weekly");
  await said(page, "Btrfs maintenance schedule updated");
  const weekly = await scrubTimer();
  expect(weekly).toContain('BTRFS_SCRUB_PERIOD="weekly"');
  expect(weekly).toMatch(
    new RegExp(`BTRFS_SCRUB_MOUNTPOINTS="([^"]*:)?${MOUNT}(:[^"]*)?"`),
  );
  expect(weekly).toMatch(/^enabled$/m);
  await pick(page.locator("body"), "Scrub period", "Off");
  await expect
    .poll(scrubTimer, {
      message: "the pool leaves the scrub's list",
      timeout: 30_000,
    })
    .not.toContain(MOUNT);
});

test("subvolumes are created, limited, compressed, made read-only and the default, and deleted", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const uuid = await poolUuid();
  expect(uuid, "the pool of the test before").not.toBe("");
  await signInSettled(page);
  await page.goto(`/storage/snapshots?fs=${uuid}&view=subvolumes`);

  // In a folder of the pool, picked: the route a share's and Docker's pickers use.
  await page.getByRole("button", { name: "Create subvolume" }).click();
  const create = page.getByRole("dialog", { name: "Create subvolume" });
  await expect(create.getByRole("textbox", { name: "Folder" })).toHaveValue(
    MOUNT,
  );
  await create.getByLabel("Name").fill("docs");
  await create.getByRole("button", { name: "Create", exact: true }).click();
  await expect(create).toBeHidden();
  // By its path from the top level.
  await page.getByRole("button", { name: "Create subvolume" }).click();
  await create
    .getByRole("button", { name: "Type a path inside the pool instead" })
    .click();
  await create.getByLabel("Subvolume path").fill("media");
  await create.getByRole("button", { name: "Create", exact: true }).click();
  await expect(create).toBeHidden();
  const paths = () =>
    vmSsh(`sudo btrfs subvolume list ${MOUNT} | awk '{print $NF}' | sort`);
  expect(await paths()).toBe("docs\nmedia\n");

  const docs = subvolumeRow(page, "docs");
  await docs.getByRole("button", { name: "Limit" }).click();
  const limit = page.getByRole("dialog", { name: "Size limit for docs" });
  await limit.getByLabel("Max referenced (GiB)").fill("1");
  await limit.getByRole("button", { name: "Save" }).click();
  await expect(limit).toBeHidden();
  expect(
    await vmSsh(
      `id=$(sudo btrfs subvolume show ${MOUNT}/docs | awk '/Subvolume ID:/{print $3}'); ` +
        `sudo btrfs qgroup show -r --raw ${MOUNT} | awk -v q="0/$id" '$1 == q {print $4}'`,
    ),
  ).toBe(`${GiB}\n`);

  await docs.getByRole("button", { name: "Compression" }).click();
  const compression = page.getByRole("dialog", {
    name: "Compression for docs",
  });
  await pick(compression, "Compression", "zlib");
  await compression.getByRole("button", { name: "Save" }).click();
  await expect(compression).toBeHidden();
  expect(await vmSsh(`sudo btrfs property get ${MOUNT}/docs compression`)).toBe(
    "compression=zlib\n",
  );

  // The host first, so a failure says whether the change or the page lagged
  // (the chip stayed after "Make writable" with no error, 2026-12-12).
  const readOnly = () => vmSsh(`sudo btrfs property get ${MOUNT}/docs ro`);
  const onHost = { message: "the subvolume's ro on the host", timeout: 20_000 };
  await docs.getByRole("button", { name: "Make read-only" }).click();
  await expect.poll(readOnly, onHost).toBe("ro=true\n");
  await expect(docs.getByText("Read-only")).toBeVisible({ timeout: 20_000 });
  await docs.getByRole("button", { name: "Make writable" }).click();
  await expect.poll(readOnly, onHost).toBe("ro=false\n");
  await expect(docs.getByText("Read-only")).toBeHidden({ timeout: 20_000 });

  await docs.getByRole("button", { name: "Set default" }).click();
  await said(page, "Default subvolume updated");
  expect(await vmSsh(`sudo btrfs subvolume get-default ${MOUNT}`)).toMatch(
    / path docs$/m,
  );
  // The top level again, or the next mount of the pool shows docs alone.
  await vmSsh(`sudo btrfs subvolume set-default 5 ${MOUNT}`);

  await subvolumeRow(page, "media")
    .getByRole("button", { name: "Delete" })
    .click();
  const remove = page.getByRole("dialog", { name: "Delete subvolume" });
  await remove.getByRole("button", { name: "Delete" }).click();
  await expect(remove).toBeHidden();
  expect(await paths()).toBe("docs\n");
});

// The snapshots LinuxIO keeps of docs. A rollback leaves docs itself a
// snapshot too, so the kernel's own count of snapshots is one more.
const snapshotCount = async () =>
  Number(
    await vmSsh(
      `sudo btrfs subvolume list ${MOUNT} | grep -c ' path linuxio-snapshots/docs/' || true`,
    ),
  );

/** Selects the newest snapshot in the Snapshots card and returns its panel. */
async function selectNewestSnapshot(page: Page) {
  await page
    .getByRole("region", { name: "Btrfs snapshots" })
    .getByRole("listitem")
    .first()
    .getByRole("button")
    .click();
  return page.getByRole("region", { name: "Selected snapshot" });
}

test("a snapshot is taken, rolled back to and deleted, and a rule's Run now takes one", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const uuid = await poolUuid();
  const file = `${MOUNT}/docs/kept.txt`;
  await vmSsh(`echo before | sudo tee ${file} >/dev/null`);
  await signInSettled(page);
  await page.goto(`/storage/pools/${uuid}?tab=snapshots`);

  await page.getByRole("button", { name: "Take snapshot" }).click();
  const take = page.getByRole("dialog", { name: "Take snapshot" });
  await take.getByRole("button", { name: "Take snapshot" }).click();
  await expect(take).toBeHidden();
  expect(await snapshotCount()).toBe(1);

  await vmSsh(`echo after | sudo tee ${file} >/dev/null`);
  await (
    await selectNewestSnapshot(page)
  )
    .getByRole("button", { name: "Roll back…" })
    .click();
  const rollback = page.getByRole("dialog", { name: "Roll back docs?" });
  await rollback.getByRole("button", { name: "Roll back" }).click();
  await rollback.getByRole("button", { name: "Close" }).click({
    timeout: 60_000,
  });
  expect(await vmSsh(`sudo cat ${file}`)).toBe("before\n");
  // The state it left is kept too, as a snapshot taken before the rollback.
  expect(await snapshotCount()).toBe(2);

  const rules = () =>
    vmSsh(
      `sudo jq -c '[.rules[]? | select(.uuid == "${uuid}") | {path, enabled}]' /etc/linuxio/btrfs-snapshots.json 2>/dev/null || echo '[]'`,
    );
  // A rule left behind would have the hourly run look for a pool that is gone.
  try {
    await page
      .getByRole("checkbox", { name: "Automatic snapshots of docs" })
      .click();
    await said(page, "Snapshot rule saved");
    expect(await rules()).toBe('[{"path":"docs","enabled":true}]\n');
    await page.getByRole("button", { name: "Run now" }).click();
    await expect(page.getByText(/^Snapshots run: \d+ taken, /)).toBeVisible({
      timeout: 30_000,
    });
    expect(await snapshotCount()).toBe(3);
    await page.getByRole("button", { name: "Edit docs" }).click();
    await page
      .getByRole("dialog", { name: "Automatic snapshots for docs" })
      .getByRole("button", { name: "Remove rule" })
      .click();
    await said(page, "Snapshot rule removed");
    expect(await rules()).toBe("[]\n");
  } finally {
    if ((await rules()) !== "[]\n") {
      await bridgeCall(
        page,
        "storage.btrfs_snapshot_rule_delete",
        { uuid, path: "docs" },
        randomUUID(),
      );
    }
  }

  await (
    await selectNewestSnapshot(page)
  )
    .getByRole("button", { name: "Delete…" })
    .click();
  const remove = page.getByRole("dialog", { name: "Delete snapshot" });
  await remove.getByRole("button", { name: "Delete" }).click();
  await expect(remove).toBeHidden();
  expect(await snapshotCount()).toBe(2);
});

/** The pool's member disks, such as /dev/vdd, in device ID order. */
const members = async () =>
  (
    await vmSsh(
      `sudo btrfs filesystem show ${MOUNT} | awk '/ path /{print $NF}'`,
    )
  )
    .split("\n")
    .filter(Boolean);

test("a disk is added, grown and removed, and a balance and a scrub started outside LinuxIO are stopped from the page", async ({
  page,
}) => {
  test.setTimeout(420_000);
  const uuid = await poolUuid();
  const [first] = await members();
  const [other] = await blankDisks();
  expect(other, "a second blank data disk").toBeTruthy();
  const added = `/dev/${other}`;
  await signInSettled(page);
  await page.goto(`/storage/pools/${uuid}?tab=disks`);
  const row = (disk: string) =>
    page
      .getByRole("table", { name: "Btrfs disks" })
      .getByRole("row")
      .filter({ hasText: disk });

  await page.getByRole("button", { name: "Add device" }).click();
  const add = page.getByRole("dialog", { name: "Add device" });
  await pick(add, "Device", new RegExp(`^${added} `));
  await add.getByRole("button", { name: "Add", exact: true }).click();
  await expect(add).toBeHidden({ timeout: 30_000 });
  expect(await members()).toEqual([first, added]);

  // A device the filesystem uses less of than the disk has, as after a
  // replace onto a larger disk.
  const sizes = () =>
    vmSsh(
      `sudo btrfs filesystem show --raw ${MOUNT} | awk '$NF == "${added}" {print $4}'; sudo blockdev --getsize64 ${added}`,
    ).then((out) => out.trim().split("\n").map(Number));
  await vmSsh(`sudo btrfs filesystem resize 2:-1G ${MOUNT}`);
  expect((await sizes())[0]).toBeLessThan((await sizes())[1]);
  await row(added).getByRole("button", { name: "Grow to disk size" }).click();
  await said(page, "Device grown to its disk size");
  const [used, whole] = await sizes();
  expect(used).toBe(whole);

  // What btrfsmaintenance's timers or a shell start has no job: the page
  // stops those through the kernel.
  await vmSsh(
    `head -c 512M /dev/urandom | sudo tee ${MOUNT}/fill.bin >/dev/null && sync`,
  );
  const disks = [first, added].map((d) => d.slice("/dev/".length));
  const operation = async () =>
    (await vmSsh(`cat /sys/fs/btrfs/${uuid}/exclusive_operation`)).trim();
  // The disks crawl for both, so each is still going when the page stops it.
  await throttle(CRAWL, disks);
  try {
    await vmSsh(`sudo btrfs balance start --full-balance --bg ${MOUNT}`);
    await expect(page.getByText(/^Balancing: /)).toBeVisible({
      timeout: 30_000,
    });
    await page.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect
      .poll(operation, { message: "the balance stops", timeout: 120_000 })
      .toBe("none");

    // Detached from the SSH session, which would wait for the scrub to end.
    await vmSsh(`sudo btrfs scrub start ${MOUNT} >/dev/null 2>&1 </dev/null`);
    await expect
      .poll(() => scrubRunning(MOUNT), {
        message: "the scrub starts",
        timeout: 30_000,
      })
      .toBe(true);
    await page.getByRole("button", { name: "Stop check" }).click({
      timeout: 30_000,
    });
    await expect
      .poll(() => scrubRunning(MOUNT), {
        message: "the scrub stops",
        timeout: 120_000,
      })
      .toBe(false);
  } finally {
    await vmSsh(
      `sudo btrfs balance cancel ${MOUNT} >/dev/null 2>&1; sudo btrfs scrub cancel ${MOUNT} >/dev/null 2>&1; true`,
    );
    await throttle(0, disks);
  }

  await vmSsh(`sudo rm -f ${MOUNT}/fill.bin && sync`);
  await row(added).getByRole("button", { name: "Remove" }).click();
  await page
    .getByRole("dialog", { name: "Remove device" })
    .getByRole("button", { name: "Remove" })
    .click();
  await expect
    .poll(members, { message: `${added} leaves the pool`, timeout: 120_000 })
    .toEqual([first]);
  await vmSsh("sudo udevadm settle");
  expect(await blankDisks(), `${added} is blank again`).toContain(other);
});

test("the shared pool is given a hot spare, a new delay and no automatic rebuild, and loses the spare again", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await signInSettled(page);
  const shared = await ensurePool(page);
  const [disk] = await blankDisks();
  expect(disk, "a blank data disk for the spare").toBeTruthy();
  const spare = () =>
    vmSsh(`sudo jq -c '.["${shared}"] // empty' ${SPARES} 2>/dev/null; true`);
  // A spare a run cut short left would keep its disk from every later spec.
  const clear = async () => {
    if ((await spare()).trim() === "") return;
    await bridgeCall(
      page,
      "storage.btrfs_spare_clear",
      { uuid: shared },
      randomUUID(),
    );
  };
  await clear();
  await page.goto(`/storage/pools/${shared}?tab=disks`);
  try {
    await page.getByRole("button", { name: "Set hot spare" }).click();
    const set = page.getByRole("dialog", { name: "Set hot spare" });
    await pick(set, "Disk", new RegExp(`^/dev/${disk} `));
    await set.getByRole("button", { name: "Set hot spare" }).click();
    await said(page, "Hot spare set");
    // The disk is named by what a reboot keeps, never by its kernel name.
    expect(await spare()).toContain(`"serial":"linuxio-${disk}"`);
    await expect(page.getByText("Ready", { exact: true })).toBeVisible();
    // Reserved: it is no longer a disk a new pool may take.
    await page.getByRole("button", { name: "Add device" }).click();
    const add = page.getByRole("dialog", { name: "Add device" });
    await add.getByRole("combobox", { name: "Device" }).click();
    await expect(
      page.getByRole("option", { name: new RegExp(`^/dev/${disk} `) }),
    ).toBeDisabled();
    await page.keyboard.press("Escape");
    await add.getByRole("button", { name: "Cancel" }).click();

    await page.getByRole("button", { name: "Change delay" }).click();
    const delay = page.getByRole("dialog", { name: "Hot spare delay" });
    await delay.getByLabel("Delay (minutes)").fill("30");
    await delay.getByRole("button", { name: "Save" }).click();
    await said(page, "Hot spare delay changed");
    expect(await spare()).toContain('"delayMinutes":30');

    const rebuild = page.getByRole("checkbox", {
      name: "Rebuild automatically onto a disk that returns",
    });
    const off = () =>
      vmSsh(
        `sudo jq -c '.["${shared}"].noAutoRebuild // false' /var/lib/linuxio/btrfs-pools.json`,
      );
    await expect(rebuild).toBeChecked();
    await rebuild.click();
    await expect(rebuild).not.toBeChecked();
    expect(await off()).toBe("true\n");
    await rebuild.click();
    await expect(rebuild).toBeChecked();
    expect(await off()).toBe("false\n");

    await page.getByRole("button", { name: "Remove hot spare" }).click();
    await page
      .getByRole("dialog", { name: "Remove hot spare" })
      .getByRole("button", { name: "Remove" })
      .click();
    await said(page, "Hot spare removed");
    expect(await spare()).toBe("");
    // Nothing was written to it while it waited.
    expect(await blankDisks()).toContain(disk);
  } finally {
    // The shared pool is every other spec's: its rebuild is on again and its
    // spare gone, wherever the test stopped.
    await bridgeCall(
      page,
      "storage.btrfs_auto_rebuild",
      { uuid: shared, enabled: true },
      randomUUID(),
    );
    await clear();
  }
});

test("docs are replicated to the shared pool, and a host's key is checked and trusted", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const uuid = await poolUuid();
  await signInSettled(page);
  await ensurePool(page);
  await page.goto(`/storage/snapshots?fs=${uuid}&view=replication`);
  const jobs = () =>
    vmSsh(
      `sudo jq -c '[.. | objects | select(.uuid? == "${uuid}") | {path, target: .target.path}]' /etc/linuxio/btrfs-replication.json 2>/dev/null || echo '[]'`,
    );

  await page.getByRole("button", { name: "Add job" }).click();
  const job = page.getByRole("dialog", { name: "Replication job" });
  await pick(job, "Source subvolume", "docs");

  // The key LinuxIO sends with, and this VM's own host key: shown, then trusted.
  await pick(job, "Target kind", "SSH");
  await job.getByLabel("Host").fill("127.0.0.1");
  await expect(job.getByLabel("Public key")).toHaveValue(/^ssh-ed25519 /);
  await job.getByRole("button", { name: "Check host key" }).click();
  await expect(
    job.getByText("Host key fingerprints of 127.0.0.1:"),
  ).toBeVisible({ timeout: 30_000 });
  expect(
    await vmSsh(`sudo grep -c '^127.0.0.1 ' ${KNOWN_HOSTS} 2>/dev/null; true`),
    "a check alone trusts nothing",
  ).not.toMatch(/^[1-9]/);
  await job.getByRole("button", { name: "Trust" }).click();
  await expect(job.getByText("Host key trusted")).toBeVisible({
    timeout: 30_000,
  });
  expect(
    Number(await vmSsh(`sudo grep -c '^127.0.0.1 ' ${KNOWN_HOSTS}`)),
  ).toBeGreaterThan(0);

  await pick(job, "Target kind", "Local path");
  await job.getByLabel("Target path").fill(REPLICA);
  // A job left behind would have every hourly run try a pool that is gone.
  try {
    await job.getByRole("button", { name: "Save" }).click();
    await said(page, "Replication job saved");
    expect(await jobs()).toBe(`[{"path":"docs","target":"${REPLICA}"}]\n`);

    const row = page.getByRole("row").filter({ hasText: REPLICA });
    await row.getByRole("button", { name: "Run now" }).click();
    await expect(page.getByText(/^Replicated .+ \(.+\)$/)).toBeVisible({
      timeout: 120_000,
    });
    // The copy is a read-only snapshot under the target, with the file in it.
    expect(
      await vmSsh(`sudo sh -c 'cat ${REPLICA}/*/kept.txt' | sort -u`),
    ).toBe("before\n");

    await row.getByRole("button", { name: "Delete" }).click();
    await page
      .getByRole("dialog", { name: "Delete replication job" })
      .getByRole("button", { name: "Delete" })
      .click();
    await said(page, "Replication job deleted");
    expect(await jobs()).toBe("[]\n");
  } finally {
    const left = (
      await vmSsh(
        `sudo jq -r '.. | objects | select(.uuid? == "${uuid}") | .id // empty' /etc/linuxio/btrfs-replication.json 2>/dev/null; true`,
      )
    )
      .split("\n")
      .filter(Boolean);
    for (const id of left) {
      await bridgeCall(
        page,
        "storage.btrfs_replication_job_delete",
        { id },
        randomUUID(),
      );
    }
  }
});

test("the pool is unmounted and mounted again from Disks, then destroyed", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const uuid = await poolUuid();
  const [disk] = await members();
  const options = () => vmSsh(`findmnt -no OPTIONS ${MOUNT} || true`);
  await signInSettled(page);
  await page.goto("/storage/disks");

  await page.getByRole("button", { name: `Volume ${MOUNT}` }).click();
  await page.getByRole("button", { name: "Unmount", exact: true }).click();
  await page
    .getByRole("dialog", { name: "Unmount filesystem" })
    .getByRole("button", { name: "Unmount" })
    .click();
  await said(page, "Filesystem unmounted");
  expect(await options()).toBe("");

  // Its line in fstab stayed, so it comes back where it was, compressed as before.
  await page.getByRole("button", { name: "Mount", exact: true }).click();
  await said(page, "Pool mounted");
  expect(await poolUuid()).toBe(uuid);
  expect(await options()).toMatch(/(^|,)compress=zstd:5(,|$)/m);

  await page.goto(`/storage/pools/${uuid}`);
  await page.getByRole("button", { name: "More pool actions" }).click();
  await page.getByRole("menuitem", { name: "Destroy…" }).click();
  const destroy = page.getByRole("dialog", { name: "Destroy pool" });
  await expect(destroy).toContainText(`erased from ${disk}`);
  await destroy.getByRole("button", { name: "Destroy" }).click();
  await said(page, "Pool destroyed");
  await expect(page).toHaveURL(/\/storage\/pools$/);
  expect(await options()).toBe("");
  expect(
    await vmSsh(`awk '$2 == "${MOUNT}"' /etc/fstab`),
    "its line in fstab is gone",
  ).toBe("");
  expect(await blankDisks()).toContain(disk.slice("/dev/".length));
});
