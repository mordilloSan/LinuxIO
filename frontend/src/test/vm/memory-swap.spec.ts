import {
  expect,
  type Page,
  test,
  FEDORA_ZRAM_RESTORE,
  fstabSwapLines,
  openOverflowDialog,
  overflowDialog,
  procSwaps,
  signOutIfSignedIn,
  swapFiles,
  vmDistro,
  vmSsh,
} from "./vm";

// The three changes of the Memory overflow dialog that swap-files.spec.ts
// leaves (docs/memory.md, "Swappiness", "Draining", "Move"): the eagerness
// slider under Advanced, Bring back to memory, and Move on a swap file that
// blocks snapshots. Each is made with the dialog's own control and read on
// the VM: /proc/sys/vm/swappiness and LinuxIO's sysctl file, /proc/swaps,
// /etc/fstab and the files.
//
// Move is offered only for a swap file on btrfs, on the filesystem LinuxIO's
// folder is on. Fedora's root is btrfs, so the file is /swap.img, as the
// memory root suite has it, and Fedora's default zram is turned off for the
// tests, since with it the dialog offers to choose between the two and not
// to drain. Ubuntu's and Debian's root is ext4: there the first data disk is
// a btrfs filesystem with one subvolume mounted on LinuxIO's swap folder,
// which is where LinuxIO then makes its file, and its top level beside it,
// which holds the old file. The drain is of that same file.

const fedora = vmDistro === "fedora";
const OWN_DIR = "/var/lib/linuxio/swap";
const OWN = `${OWN_DIR}/swapfile`;
const DISK = "/dev/vdb";
const DISK_LABEL = "e2e-memory-swap";
const DISK_MOUNT = "/srv/e2e-memory-swap";
/** The swap file the tests drain and move. */
const OLD = fedora ? "/swap.img" : `${DISK_MOUNT}/swap.img`;
const SIZE_MIB = 256;
const MiB = 1024 * 1024;
// A swap file's area in /proc/swaps is its length less the header page, in KiB.
const SWAP_KIB = SIZE_MIB * 1024 - 4;
const fstabLine = (path: string) => `${path} none swap sw,nofail 0 0`;
const SYSCTL_FILE = "/etc/sysctl.d/90-linuxio-memory.conf";
/** The unit whose data the tests park in swap. */
const HOLDER = "linuxio-e2e-parked.service";
const HOLDER_CGROUP = `/sys/fs/cgroup/system.slice/${HOLDER}`;
const HELD_MIB = 64;
// What a test needs in swap, of the 40 MiB or more the limits leave there.
const PARKED_MIB = 16;

// Takes away what the tests make, also after a cut run: the holder stopped,
// both swap files off, out of /etc/fstab and deleted, LinuxIO's folder gone,
// and on Ubuntu and Debian the data disk unmounted and blank again, only
// while it carries this spec's label.
const CLEAN_UP = String.raw`set -euo pipefail
systemctl stop ${HOLDER} 2>/dev/null || true
for file in ${OWN} ${OLD}; do
	if awk -v f="$file" '$1 == f {found = 1} END {exit !found}' /proc/swaps; then swapoff "$file"; fi
done
if awk '$1 == "${OWN}" || $1 == "${OLD}" {found = 1} END {exit !found}' /etc/fstab; then
	awk '$1 != "${OWN}" && $1 != "${OLD}"' /etc/fstab >/etc/fstab.e2e
	cat /etc/fstab.e2e >/etc/fstab
	rm -f /etc/fstab.e2e
	systemctl daemon-reload
fi
if [[ ${vmDistro} != fedora ]]; then
	for mount in ${OWN_DIR} ${DISK_MOUNT}; do
		if mountpoint -q "$mount"; then umount "$mount"; fi
	done
	if [[ $(blkid -o value -s LABEL ${DISK} 2>/dev/null) == ${DISK_LABEL} ]]; then wipefs -q -a ${DISK}; fi
	rmdir ${DISK_MOUNT} 2>/dev/null || true
fi
rm -f ${OWN} ${OLD}
rmdir --ignore-fail-on-non-empty ${OWN_DIR} 2>/dev/null || true
`;

// The old swap file, made the way LinuxIO makes one (NOCOW before the
// length, as btrfs needs), named by its plain path in /etc/fstab and
// swapping. On Ubuntu and Debian the btrfs filesystem first, on a data disk
// that must be blank.
const SET_UP = String.raw`set -euo pipefail
if [[ ${vmDistro} != fedora ]]; then
	if [[ -n $(blkid -o value -s TYPE ${DISK} 2>/dev/null) ]]; then
		echo "${DISK} is not blank:" >&2
		blkid ${DISK} >&2
		exit 1
	fi
	mkfs.btrfs -q -L ${DISK_LABEL} ${DISK}
	mkdir -p ${DISK_MOUNT} ${OWN_DIR}
	mount ${DISK} ${DISK_MOUNT}
	btrfs subvolume create ${DISK_MOUNT}/linuxio >/dev/null
	mount -o subvol=linuxio ${DISK} ${OWN_DIR}
fi
: >${OLD}
chmod 0600 ${OLD}
chattr +C ${OLD}
fallocate -l ${SIZE_MIB}M ${OLD}
mkswap -q ${OLD}
echo '${fstabLine(OLD)}' >>/etc/fstab
systemctl daemon-reload
swapon ${OLD}
`;

const root = async (script: string) =>
  (await vmSsh("sudo bash -s", script)).trim();

const toastOf = (page: Page, text: string) =>
  page.locator("[data-sonner-toast]").filter({ hasText: text });

const rowOf = (page: Page, path: string) =>
  swapFiles(page).getByRole("listitem").filter({ hasText: path });

/** The KiB of path in use as swap, from /proc/swaps; NaN when it does not swap. */
const usedKiB = async (path: string) =>
  Number(
    (await vmSsh(`awk -v f=${path} '$1 == f {print $4}' /proc/swaps`)).trim() ||
      NaN,
  );

const holderBytes = async (file: string) =>
  Number((await vmSsh(`cat ${HOLDER_CGROUP}/${file}`)).trim());

/**
 * Starts the holder again with its data parked in swap: 64 MiB of random
 * data, which zswap cannot compress, under the limits swap-files.spec.ts
 * uses, so the kernel keeps what does not fit in swap. The holder says it
 * has started once it holds all of it, and the limits are lifted then, which
 * brings nothing back: with them the dialog would ask before it takes swap
 * away, and the data would not fit back under them. Lifted while the data
 * was still being made, they left 23 to 68 MiB in swap (2026-12-15).
 */
async function parkData() {
  await vmSsh(
    `sudo systemctl stop ${HOLDER} 2>/dev/null; ` +
      `sudo systemd-run --quiet --collect --unit=${HOLDER} --service-type=notify -p MemoryHigh=24M -p MemoryMax=32M ` +
      `python3 -c 'import os, socket, time; data = os.urandom(${HELD_MIB} << 20); ` +
      `socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM).sendto(b"READY=1", os.environ["NOTIFY_SOCKET"]); time.sleep(3600)'`,
  );
  expect(
    await holderBytes("memory.swap.current"),
    `${HOLDER}'s swap`,
  ).toBeGreaterThan(PARKED_MIB * MiB);
  await vmSsh(
    `sudo systemctl set-property --runtime ${HOLDER} MemoryHigh=infinity MemoryMax=infinity`,
  );
}

/** The holder runs, with all of its data in memory or in swap. */
async function expectHolderKeptItsData() {
  expect((await vmSsh(`systemctl is-active ${HOLDER} || true`)).trim()).toBe(
    "active",
  );
  expect(
    (await holderBytes("memory.current")) +
      (await holderBytes("memory.swap.current")),
    `${HOLDER}'s memory and swap`,
  ).toBeGreaterThan(HELD_MIB * MiB);
}

// Saved before the tests, put back after them.
let saved: { swappiness: string; sysctlFile: string } | undefined;

test.describe
  .serial("swappiness, the drain and Move from the Memory overflow dialog", () => {
  test.beforeAll(async () => {
    test.setTimeout(120_000);
    await root(CLEAN_UP);
    if (fedora) {
      await root(
        "if grep -q '^/dev/zram0[[:space:]]' /proc/swaps; then systemctl stop dev-zram0.swap; fi",
      );
    }
    saved = {
      swappiness: (await vmSsh("cat /proc/sys/vm/swappiness")).trim(),
      // "missing" is not a line LinuxIO writes.
      sysctlFile: await vmSsh(`cat ${SYSCTL_FILE} 2>/dev/null || echo missing`),
    };
    await root(SET_UP);
    expect(await procSwaps(), "/proc/swaps").toEqual({ [OLD]: SWAP_KIB });
  });

  test.afterEach(async ({ page }) => signOutIfSignedIn(page));

  test.afterAll(async () => {
    test.setTimeout(180_000);
    try {
      await root(CLEAN_UP);
      if (!saved) return;
      await vmSsh(`sudo sysctl -q -w vm.swappiness=${saved.swappiness}`);
      if (saved.sysctlFile.trim() === "missing") {
        await vmSsh(`sudo rm -f ${SYSCTL_FILE}`);
      } else {
        await vmSsh(`sudo tee ${SYSCTL_FILE} >/dev/null`, saved.sysctlFile);
      }
    } finally {
      // Also after a clean-up that failed: the specs after this one expect
      // Fedora's default zram. A plain start of dev-zram0.swap fails on a
      // device left set up, which this resets first.
      if (fedora) await root(FEDORA_ZRAM_RESTORE);
    }
  });

  test("1. the slider sets vm.swappiness now and for the next start", async ({
    page,
  }) => {
    test.setTimeout(120_000);
    const before = Number(saved!.swappiness);
    const wanted = before + 3;

    await openOverflowDialog(page);
    await overflowDialog(page)
      .getByRole("button", { name: "Advanced", exact: true })
      .click();
    const slider = overflowDialog(page).getByRole("slider", {
      name: "Eagerness to move data out of memory",
    });
    await expect(slider).toHaveValue(String(before));
    // Three keys in a row are one save, half a second after the last.
    for (let i = 0; i < 3; i++) await slider.press("ArrowRight");
    await expect(toastOf(page, "Eagerness updated")).toHaveCount(1, {
      timeout: 30_000,
    });
    await expect(slider).toHaveValue(String(wanted));

    expect((await vmSsh("cat /proc/sys/vm/swappiness")).trim()).toBe(
      String(wanted),
    );
    expect(
      (await vmSsh(`grep '^vm.swappiness' ${SYSCTL_FILE}`)).trim(),
      SYSCTL_FILE,
    ).toBe(`vm.swappiness = ${wanted}`);
    // What a boot does with the file: the value comes back from it.
    expect(
      (
        await vmSsh(
          `sudo sysctl -q -w vm.swappiness=${before} && sudo sysctl -q --system && cat /proc/sys/vm/swappiness`,
        )
      ).trim(),
      "vm.swappiness after sysctl --system",
    ).toBe(String(wanted));
  });

  test("2. Bring back to memory empties the swap file and leaves it swapping", async ({
    page,
  }) => {
    test.setTimeout(120_000);
    await parkData();
    const parked = await usedKiB(OLD);
    console.log(`parked on ${OLD} before the drain: ${parked} KiB`);
    expect(parked, `KiB in use on ${OLD}`).toBeGreaterThan(PARKED_MIB * 1024);
    const fstabBefore = await fstabSwapLines();

    await openOverflowDialog(page);
    await expect(
      overflowDialog(page).getByText(/of memory is parked on the system drive/),
    ).toBeVisible();
    await overflowDialog(page)
      .getByRole("button", { name: "Bring back to memory", exact: true })
      .click();
    await expect(
      toastOf(page, "Parked data brought back to memory"),
    ).toBeVisible({ timeout: 60_000 });
    // Nothing is parked, so the banner goes on to its next condition.
    await expect(rowOf(page, OLD)).toContainText(`${SIZE_MIB} MB, none used`, {
      timeout: 30_000,
    });
    await expect(
      overflowDialog(page).getByText(/of memory is parked on the system drive/),
    ).toHaveCount(0);

    expect(await procSwaps(), "/proc/swaps").toEqual({ [OLD]: SWAP_KIB });
    const left = await usedKiB(OLD);
    console.log(`left on ${OLD} after the drain: ${left} KiB`);
    // The holder's data was all of it; a page of another program may be back.
    expect(left, `KiB in use on ${OLD}`).toBeLessThan(1024);
    expect(await holderBytes("memory.swap.current")).toBe(0);
    await expectHolderKeptItsData();
    expect(await fstabSwapLines()).toEqual(fstabBefore);
  });

  test("3. Move makes LinuxIO's swap file and removes the one that blocks snapshots", async ({
    page,
  }) => {
    test.setTimeout(180_000);
    await parkData();
    expect(await usedKiB(OLD), `KiB in use on ${OLD}`).toBeGreaterThan(
      PARKED_MIB * 1024,
    );

    await openOverflowDialog(page);
    const row = rowOf(page, OLD);
    await expect(row).toContainText(
      `${OLD} blocks snapshots of the subvolume it is in. LinuxIO can make it again in a subvolume of its own, at the same size.`,
    );
    await row.getByRole("button", { name: `Move ${OLD}`, exact: true }).click();
    const step = page.getByRole("dialog", { name: `Move ${OLD}?` });
    await expect(step.getByRole("listitem")).toHaveText([
      `LinuxIO creates the swap file ${OWN}, ${SIZE_MIB} MB, in a subvolume of its own, adds it to /etc/fstab and turns it on.`,
      `Then ${OLD} is turned off, taken out of /etc/fstab and deleted. Data parked in it is brought back to memory first.`,
    ]);
    await step.getByRole("button", { name: "Move", exact: true }).click();
    await expect(step).toBeHidden();
    await expect(
      toastOf(page, `Moved ${OLD} into LinuxIO's folder`),
    ).toBeVisible({ timeout: 120_000 });
    await expect(rowOf(page, OLD)).toHaveCount(0, { timeout: 30_000 });
    await expect(rowOf(page, OWN)).toContainText(`${SIZE_MIB} MB`);
    await expect(
      rowOf(page, OWN).getByRole("button", {
        name: `Move ${OWN}`,
        exact: true,
      }),
    ).toHaveCount(0);

    expect(await procSwaps(), "/proc/swaps").toEqual({ [OWN]: SWAP_KIB });
    expect(await fstabSwapLines()).toEqual([fstabLine(OWN)]);
    expect(
      (
        await vmSsh(
          `sudo stat -c '%a %U %G %s %F' ${OWN}; sudo stat -c %i ${OWN_DIR}; sudo test -e ${OLD} && echo there || echo gone`,
        )
      )
        .trim()
        .split("\n"),
      `${OWN}, the inode of its folder (256 is a subvolume's) and ${OLD}`,
    ).toEqual([`600 root root ${SIZE_MIB * MiB} regular file`, "256", "gone"]);
    // Turning the old file off brought the holder's data back, and the
    // holder was not closed for it.
    console.log(
      `in use on ${OWN} after the move: ${await usedKiB(OWN)} KiB; ${HOLDER}: ${await holderBytes("memory.current")} bytes in memory, ${await holderBytes("memory.swap.current")} in swap`,
    );
    await expectHolderKeptItsData();
  });
});
