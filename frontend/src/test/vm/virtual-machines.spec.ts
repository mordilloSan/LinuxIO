import {
  expect,
  test,
  signIn,
  signOutIfSignedIn,
  stopAptRuns,
  vmSsh,
} from "./vm";

// The Virtual Machines pages against a real libvirt and QEMU, with a guest that
// needs no download: an empty 64 MiB qcow2 disk made on the VM and created
// through the Create VM dialog's "Import disk" source (docs/vm-templates.md).
// The guest has no operating system and sits in the BIOS, which is enough for
// every power action the page offers except Shutdown and Reboot: nothing in
// the guest answers an ACPI request, so those two are left out. The template
// download and delete routes are left out too, since they fetch a large image.
//
// libvirt is not in the test VM. The first test installs it the way an
// administrator does, from Settings > Capabilities ("Virtual machines", which
// puts in libvirt, QEMU, qemu-img and OVMF through PackageKit), and checks
// that the daemon the distribution uses (libvirtd, or virtqemud on Fedora)
// answers. The empty disk is made after that, in the create test, since
// qemu-img comes with the install. The import is converted by the bridge into
// LinuxIO's own folder under /var/lib/libvirt/images/linuxio, which libvirt
// labels for QEMU, so the source under /var/tmp is only ever read by the
// bridge and SELinux on Fedora does not come into it; the source is left
// untouched.
//
// The tests build on each other: create (left shut off), start, suspend,
// resume and force off, the console of the VM started again
// (virt.console_open), autostart and edit, then delete keeping the disk and
// delete the disk from the Disks tab. After each step the spec asks libvirt on
// the VM (virsh domstate, dominfo, list) and not only the page.
//
// It leaves the VM signed out and libvirt installed, with its default network
// started; the guest, its disks and the source image are removed.

// Fedora: virtqemud looks its client up in /proc, which its policy does not
// give for a service's process; the domain is permissive, so the line is
// logged and nothing is refused.
test.use({
  allowedJournal: /avc:\s+denied .* scontext=\S+:virtqemud_t:.* permissive=1/,
});

const INSTALL_TIMEOUT = 600_000;
const IMAGE = "/var/tmp/linuxio-e2e-guest.qcow2";
const NAME = `linuxio-e2e-${Date.now().toString(36)}`;
const WAIT = { timeout: 60_000 };

// The disk LinuxIO made for the guest, read from libvirt in the create test.
let guestDisk = "";

const virsh = (args: string) => vmSsh(`sudo virsh ${args}`);
const domainState = async () => (await virsh(`domstate ${NAME}`)).trim();
const domainInfo = async (field: string) =>
  (
    await vmSsh(
      `sudo virsh dominfo ${NAME} | awk -F':[[:space:]]+' '$1 == "${field}" {print $2}'`,
    )
  ).trim();
const domainNames = async () =>
  (await virsh("list --all --name")).split("\n").filter(Boolean);
const fileExists = async (path: string) =>
  (await vmSsh(`test -e '${path}' && echo yes || echo no`)).trim() === "yes";

const stateIs = (state: string) =>
  expect
    .poll(domainState, {
      intervals: [1_000],
      message: `${NAME}'s state in libvirt`,
      timeout: WAIT.timeout,
    })
    .toBe(state);

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

test.afterAll(async () => {
  test.setTimeout(120_000);
  await vmSsh(`sudo virsh destroy ${NAME} || true`);
  await vmSsh(
    `sudo virsh undefine ${NAME} --nvram --remove-all-storage || sudo virsh undefine ${NAME} --nvram || true`,
  );
  await vmSsh(
    `sudo find /var/lib/libvirt/images -name 'linuxio-${NAME}.qcow2' -delete || true`,
  );
  await vmSsh(`sudo rm -f ${IMAGE} || true`);
});

test("installs libvirt from Capabilities and the VM page then opens", async ({
  page,
}) => {
  test.setTimeout(INSTALL_TIMEOUT + 720_000);
  // An apt run under the install would hold dpkg's lock; none on Fedora.
  await stopAptRuns();
  await signIn(page);
  await page.goto("/settings?tab=capabilities");

  const row = page.locator(".capability-manager__row").filter({
    has: page.getByRole("heading", { name: "Virtual machines", exact: true }),
  });
  await expect(row.getByText(/^(Available|Unavailable)$/)).toBeVisible({
    timeout: 30_000,
  });
  // A VM that an earlier run of this spec left libvirt on has nothing to install.
  if (await row.getByText("Unavailable", { exact: true }).isVisible()) {
    await row.getByRole("button", { name: "Install Virtual machines" }).click();
    const install = page.getByRole("dialog", {
      name: /^Installing Virtual machines/,
    });
    await expect(install).toBeVisible();
    await expect(install.getByText(/^Capability installation/)).toHaveText(
      "Capability installation completed",
      { timeout: INSTALL_TIMEOUT },
    );
    await expect(
      install.getByText("✓ Virtual machines installed", { exact: true }),
    ).toBeVisible();
    await install.getByRole("button", { name: "Close", exact: true }).click();
    await expect(install).toBeHidden();
  }
  await expect(row.getByText("Available", { exact: true })).toBeVisible({
    timeout: 60_000,
  });

  // The daemon the distribution runs answers: libvirtd on Ubuntu and Debian,
  // virtqemud on Fedora, which also exits when idle and is then only its
  // socket; the capability check has just connected to it.
  await expect
    .poll(
      () =>
        vmSsh(
          "systemctl is-active libvirtd || systemctl is-active virtqemud || systemctl is-active virtqemud.socket || true",
        ),
      { intervals: [2_000], message: "libvirt's daemon", timeout: 60_000 },
    )
    .toMatch(/^active$/m);
  // The create dialog starts the default NAT network, whose 192.168.122.0/24
  // is the test VM's own network on this host: Ubuntu's package moves it
  // aside at install, and Debian's leaves it unable to start ("already in
  // use by interface enp1s0"). It gets a subnet of its own.
  await vmSsh(
    "sudo virsh net-info default | grep -q '^Active:.*yes' || " +
      "{ sudo virsh net-dumpxml --inactive default | sed 's/192\\.168\\.122\\./192.168.250./g' >/tmp/e2e-default-net.xml && " +
      "sudo virsh net-define /tmp/e2e-default-net.xml >/dev/null && sudo virsh net-start default >/dev/null; }",
  );
  expect(await virsh("net-list --name"), "active networks").toMatch(
    /^default$/m,
  );
  expect(await vmSsh("command -v qemu-img")).toContain("qemu-img");

  // Its page opens, which the route refuses while libvirt is unavailable.
  await page.goto("/vm/machines");
  await expect(
    page.getByRole("button", { name: "Create VM", exact: true }),
  ).toBeEnabled({ timeout: 60_000 });
});

test("creates a VM from an imported disk and leaves it shut off", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await vmSsh(`sudo qemu-img create -f qcow2 ${IMAGE} 64M`);
  await signIn(page);
  await page.goto("/vm/machines");
  await page.getByRole("button", { name: "Create VM", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Create VM" });
  await expect(dialog).toBeVisible();

  await dialog.getByRole("tab", { name: "Import disk" }).click();
  await dialog.getByRole("textbox", { name: /^Name/ }).fill(NAME);
  await dialog.getByRole("spinbutton", { name: /^vCPUs/ }).fill("1");
  // The smallest the dialog and the bridge accept (memoryMB of at least 256).
  await dialog.getByRole("spinbutton", { name: /^Memory MB/ }).fill("256");
  await dialog.getByRole("spinbutton", { name: /^Disk GB/ }).fill("1");
  await dialog
    .getByRole("textbox", { name: /^Disk image or OVA path/ })
    .fill(IMAGE);
  // BIOS, so the guest needs no firmware variables file of its own.
  await dialog.getByRole("combobox", { name: "Firmware" }).click();
  await page.getByRole("option", { name: "BIOS (legacy)" }).click();
  await dialog
    .getByRole("checkbox", { name: "Start after creation" })
    .uncheck();

  const create = dialog.getByRole("button", { name: "Create", exact: true });
  await expect(create).toBeEnabled({ timeout: 30_000 });
  await create.click();
  await expect(dialog).toBeHidden({ timeout: 120_000 });
  await expect(page).toHaveURL(new RegExp(`/vm/machines/${NAME}$`));

  expect(await domainNames()).toContain(NAME);
  expect(await domainState()).toBe("shut off");
  expect(await domainInfo("CPU(s)")).toBe("1");
  expect(await domainInfo("Max memory")).toBe("262144 KiB");
  // The disk is LinuxIO's own converted copy, and the source is left alone.
  guestDisk = (
    await vmSsh(
      `sudo virsh domblklist ${NAME} --details | awk '$2 == "disk" {print $4}'`,
    )
  ).trim();
  expect(guestDisk).toMatch(/^\/var\/lib\/libvirt\/images\/.*\.qcow2$/);
  expect(await fileExists(guestDisk)).toBe(true);
  expect(await fileExists(IMAGE)).toBe(true);
  await expect(
    page.getByRole("button", { name: "Start", exact: true }),
  ).toBeEnabled();
});

test("starts the VM, suspends and resumes it, and forces it off", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await signIn(page);
  await page.goto(`/vm/machines/${NAME}`);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });

  await button("Start").click();
  await stateIs("running");
  await expect(button("Suspend")).toBeEnabled(WAIT);

  await button("Suspend").click();
  await stateIs("paused");
  await expect(button("Resume")).toBeVisible(WAIT);

  await button("Resume").click();
  await stateIs("running");
  await expect(button("Suspend")).toBeEnabled(WAIT);

  await button("Force off").click();
  await stateIs("shut off");
  await expect(button("Start")).toBeEnabled(WAIT);
  await expect(button("Edit")).toBeEnabled(WAIT);
});

test("the console attaches to the running VM's screen and lets go when it is closed", async ({
  page,
}) => {
  test.setTimeout(240_000);
  // The clients of the VNC server QEMU runs for the guest's screen.
  const vncClients = async () =>
    Number(
      await vmSsh(
        `sudo virsh qemu-monitor-command ${NAME} '{"execute":"query-vnc"}' | jq '.return.clients | length'`,
      ),
    );
  await signIn(page);
  await page.goto(`/vm/machines/${NAME}`);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });

  await button("Start").click();
  await stateIs("running");
  expect(await vncClients()).toBe(0);

  await button("Console").click(WAIT);
  const dialog = page.getByRole("dialog").filter({ hasText: NAME });
  // noVNC says Connected once QEMU and it have agreed on a version and a
  // security type and QEMU has sent the screen's size: bytes both ways. The
  // guest sits in its firmware and reads no keys, so none are sent.
  await expect(dialog.getByText("Connected", { exact: true })).toBeVisible(
    WAIT,
  );
  await expect.poll(vncClients, WAIT).toBe(1);
  await expect(dialog.locator("canvas")).toBeVisible();

  // In a window under 1800 px wide, the test's 1280 included, the dialog's
  // right side is off the screen, its Close button with it
  // (docs/TODO/backlog.md, Visible bugs). Escape closes it as long as the
  // guest's screen has not been clicked and taken the keyboard.
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect.poll(vncClients, WAIT).toBe(0);

  await button("Force off").click();
  await stateIs("shut off");
  await expect(button("Start")).toBeEnabled(WAIT);
});

test("turns autostart on and off and edits the shut-off VM", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await signIn(page);
  await page.goto(`/vm/machines/${NAME}`);
  const autostart = page.getByRole("checkbox", { name: "Autostart" });
  await expect(autostart).not.toBeChecked();

  await autostart.click();
  await expect
    .poll(() => domainInfo("Autostart"), {
      intervals: [1_000],
      message: "autostart in libvirt",
      timeout: WAIT.timeout,
    })
    .toBe("enable");
  await expect(autostart).toBeChecked(WAIT);

  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Edit VM" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("spinbutton", { name: /^vCPUs/ }).fill("2");
  await dialog.getByRole("spinbutton", { name: /^Memory MB/ }).fill("384");
  await dialog.getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog).toBeHidden({ timeout: 30_000 });
  expect(await domainInfo("CPU(s)")).toBe("2");
  expect(await domainInfo("Max memory")).toBe("393216 KiB");
  // An edit does not touch the autostart or the state.
  expect(await domainInfo("Autostart")).toBe("enable");
  expect(await domainState()).toBe("shut off");

  await autostart.click();
  await expect
    .poll(() => domainInfo("Autostart"), {
      intervals: [1_000],
      message: "autostart in libvirt",
      timeout: WAIT.timeout,
    })
    .toBe("disable");
});

test("deletes the VM and keeps its disk, then deletes the unused disk from the Disks tab", async ({
  page,
}) => {
  test.setTimeout(240_000);
  expect(guestDisk, "the disk the create test found").not.toBe("");
  const diskName = guestDisk.slice(guestDisk.lastIndexOf("/") + 1);
  await signIn(page);
  await page.goto(`/vm/machines/${NAME}`);

  await page.getByRole("button", { name: "Delete", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Delete VM" });
  await expect(dialog).toBeVisible();
  await dialog
    .getByRole("checkbox", { name: "Delete LinuxIO-managed disks" })
    .uncheck();
  await dialog.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(dialog).toBeHidden({ timeout: 60_000 });
  await expect(page).toHaveURL(/\/vm\/machines$/);

  expect(await domainNames()).not.toContain(NAME);
  expect(await fileExists(guestDisk), "the VM's disk").toBe(true);

  // The disk now belongs to no VM, and the Disks tab offers it.
  await page.goto("/vm/disks");
  await page
    .getByRole("button", { name: `Delete ${diskName}`, exact: true })
    .click();
  const confirm = page.getByRole("dialog", { name: "Delete unused disk" });
  await expect(confirm).toBeVisible();
  await expect(confirm).toContainText(guestDisk);
  await confirm.getByRole("button", { name: "Delete disk" }).click();
  await expect(confirm).toBeHidden({ timeout: 30_000 });
  await expect
    .poll(() => fileExists(guestDisk), {
      intervals: [1_000],
      message: "the unused disk's file",
      timeout: WAIT.timeout,
    })
    .toBe(false);
});
