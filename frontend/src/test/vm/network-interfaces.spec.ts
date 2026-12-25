import {
  expect,
  type Page,
  test,
  ARP_AS_BEFORE,
  SECOND_CARD as CARD,
  SECOND_CARD_LINK_FILE,
  answerArpPerCard,
  rig,
  secondCardLinkFile,
  signInWhenReady,
  signOutIfSignedIn,
  vmDistro,
  vmSsh,
  writeRootFile,
} from "./vm";

// The Network page's own controls on a second network card (the rig's
// nic-attach), never on the card the browser reaches the VM through: the
// interface card's Automatic and Manual, its MTU, "Optional at boot" and the
// connection switch, then Create bridge and the Restore of the libvirt hook
// in its dialog. Each case reads what the VM holds with ip and what its
// configuration says with netplan or nmcli. Ubuntu and Debian render the
// card through Netplan and systemd-networkd, Fedora through NetworkManager.
const fedora = vmDistro === "fedora";

// TEST-NET-1, and not the addresses of docker-host-ip-wait.spec.ts and
// network-bridge-nm.spec.ts: the three run at once on VMs of one network.
const FIRST_ADDRESS = "192.0.2.30/24";
const ADDRESS = "192.0.2.31/24";
const GATEWAY = "192.0.2.1";
const DNS = "192.0.2.53";
const MTU = "1400";
const BRIDGE = "e2e-br";

const NETPLAN_FILE = "/etc/netplan/60-e2e-lan.yaml";
// hostbridge's createNetplanBridge names the bridge's file.
const BRIDGE_FILE = `/etc/netplan/90-linuxio-${BRIDGE}.yaml`;
const PROFILE_FILE =
  "/etc/NetworkManager/system-connections/e2e-lan.nmconnection";
const HOOK = "/etc/libvirt/hooks/qemu.d/linuxio-bridge-netfilter";
const HOOK_SOURCE = "/usr/share/linuxio/libvirt/linuxio-bridge-netfilter";

/** The card in Netplan, with a static address or with none (a spare card). */
const netplanFile = (mac: string, address?: string) => `network:
  version: 2
  ethernets:
    ${CARD}:
      match:
        macaddress: "${mac}"
      set-name: ${CARD}
${address ? `      addresses: [${address}]\n` : ""}`;

// LinuxIO finds a card's profile by its interface-name, which the .link file
// gives the card.
const profileFile = (mac: string) => `[connection]
id=${CARD}
type=ethernet
interface-name=${CARD}
[ethernet]
mac-address=${mac}
[ipv4]
method=manual
address1=${FIRST_ADDRESS}
[ipv6]
method=disabled
`;

// On DHCP the card holds an address of the first card's network, which the
// rig would take for the VM's when the first one misses an answer, and lose
// with the card. So the VM takes no SSH on this card.
const SSH_RULE = `INPUT -i ${CARD} -p tcp --dport 22 -j DROP`;

const out = async (command: string) => (await vmSsh(command)).trim();

// Loads the card's configuration without touching the first card, which
// carries the VM's SSH connection: no netplan apply, no NetworkManager restart.
const reloadNetwork = () =>
  vmSsh(
    fedora
      ? "sudo udevadm control --reload && sudo nmcli connection reload"
      : "sudo netplan generate && sudo udevadm control --reload && sudo networkctl reload",
  );

// Whether the hook's test loaded br_netfilter and has not unloaded it yet.
let netfilterLoaded = false;

// What this spec leaves on the VM is undone here: the card, its files, a
// bridge and its profiles, and what a failed test of the hook left.
async function cleanUp() {
  await rig(["nic-detach"]);
  if (netfilterLoaded) await vmSsh("sudo modprobe -r br_netfilter || true");
  netfilterLoaded = false;
  await vmSsh(
    (fedora
      ? `sudo nmcli connection delete ${BRIDGE} ${BRIDGE}-${CARD} ${CARD} >/dev/null 2>&1; sudo rm -f ${PROFILE_FILE} ${SECOND_CARD_LINK_FILE}; `
      : `sudo rm -f ${NETPLAN_FILE} ${BRIDGE_FILE}; `) +
      `sudo ip link del ${BRIDGE} 2>/dev/null; ` +
      `sudo iptables -D ${SSH_RULE} 2>/dev/null; ` +
      `sudo test -e ${HOOK} || sudo install -m 0755 ${HOOK_SOURCE} ${HOOK}; ` +
      ARP_AS_BEFORE,
  );
  await reloadNetwork();
}

/** The card's IPv4 addresses as the kernel holds them, with their prefix. */
const addresses = async (filter = "") =>
  (await out(`ip -o -4 addr show dev ${CARD} ${filter} | awk '{ print $4 }'`))
    .split("\n")
    .filter(Boolean);

/** A key of the card's configuration: of its Netplan entry, or of its profile. */
const configured = (key: string) =>
  out(
    fedora
      ? `sudo nmcli -g ${key} connection show ${CARD}`
      : `sudo netplan get ethernets.${CARD}.${key}`,
  );

test.beforeAll(async () => {
  test.setTimeout(180_000);
  await cleanUp();
  await answerArpPerCard();
  await vmSsh(`sudo iptables -I ${SSH_RULE}`);
  const mac = (await rig(["nic-mac"])).trim();
  if (fedora) {
    await writeRootFile(SECOND_CARD_LINK_FILE, secondCardLinkFile(mac));
    await writeRootFile(PROFILE_FILE, profileFile(mac));
  } else {
    await writeRootFile(NETPLAN_FILE, netplanFile(mac, FIRST_ADDRESS));
  }
  await reloadNetwork();
  await rig(["nic-attach"]);
  await expect
    .poll(async () => addresses(), {
      intervals: [500],
      message: `${FIRST_ADDRESS} on ${CARD}`,
      timeout: 60_000,
    })
    .toEqual([FIRST_ADDRESS]);
});

test.afterAll(async () => {
  test.setTimeout(120_000);
  await cleanUp();
});

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

const toastOf = (page: Page, text: string) =>
  page.locator("[data-sonner-toast]").filter({ hasText: text });

/** Signs in and opens the card's own page from the interface list. */
async function openCard(page: Page) {
  await signInWhenReady(page);
  await page.goto("/network");
  // The card's own button, inside the grid's draggable one.
  await page.locator("button").filter({ hasText: CARD }).click();
  await expect(
    page.getByRole("button", { name: "Apply Configuration" }),
  ).toBeVisible({ timeout: 15_000 });
}

const apply = (page: Page) =>
  page.getByRole("button", { name: "Apply Configuration" }).click();

test("Automatic gives the card an address from DHCP", async ({ page }) => {
  test.setTimeout(180_000);
  await openCard(page);
  await page.getByRole("button", { name: "Automatic", exact: true }).click();
  await apply(page);
  await expect(toastOf(page, "Switched to DHCP mode")).toBeVisible({
    timeout: 60_000,
  });

  // A lease of the network both cards are on, and the static address gone.
  const network = new URL(page.url()).hostname.replace(/\d+$/, "");
  await expect
    .poll(async () => addresses("dynamic"), {
      intervals: [1_000],
      message: `a DHCP lease on ${CARD}`,
      timeout: 60_000,
    })
    .toEqual([expect.stringMatching(`^${network.replaceAll(".", "\\.")}`)]);
  expect(await addresses()).toHaveLength(1);
  expect(await configured(fedora ? "ipv4.method" : "dhcp4")).toBe(
    fedora ? "auto" : "true",
  );
});

test("Manual gives the card its address, gateway, DNS server and MTU", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await openCard(page);
  await page.getByRole("button", { name: "Manual", exact: true }).click();
  await page.getByLabel("IPv4 Address (CIDR)").fill(ADDRESS);
  await page.getByLabel("Gateway").fill(GATEWAY);
  await page.getByLabel("DNS Servers").fill(DNS);
  await page.getByLabel("MTU").fill(MTU);
  // One press saves the address and the MTU, each through its own route.
  await apply(page);
  await Promise.all(
    ["Manual configuration saved", "MTU saved"].map((text) =>
      expect(toastOf(page, text)).toBeVisible({ timeout: 60_000 }),
    ),
  );

  await expect
    .poll(async () => addresses(), {
      intervals: [1_000],
      message: `${ADDRESS} on ${CARD}`,
      timeout: 60_000,
    })
    .toEqual([ADDRESS]);
  expect(await out(`ip -4 route show default dev ${CARD}`)).toContain(
    `via ${GATEWAY}`,
  );
  expect(await out(`cat /sys/class/net/${CARD}/mtu`)).toBe(MTU);
  if (fedora) {
    expect(
      await configured(
        "ipv4.method,ipv4.addresses,ipv4.gateway,ipv4.dns,802-3-ethernet.mtu",
      ),
    ).toBe(["manual", ADDRESS, GATEWAY, DNS, MTU].join("\n"));
  } else {
    expect(await configured("dhcp4")).toBe("false");
    expect(await configured("addresses")).toContain(ADDRESS);
    expect(await configured("routes")).toContain(GATEWAY);
    expect(await configured("nameservers.addresses")).toContain(DNS);
    expect(await configured("mtu")).toBe(MTU);
  }
});

test("Optional at boot is written for the card and taken back", async ({
  page,
}) => {
  test.skip(
    fedora,
    "a NetworkManager profile has no such setting, and the page shows no switch for one",
  );
  test.setTimeout(120_000);
  // What a boot waits for: Netplan names the cards that are not optional in
  // its drop-in of systemd-networkd-wait-online.service, which Ubuntu's and
  // Debian's keep in different folders.
  const waitedFor = async () =>
    (await out(
      `systemctl cat systemd-networkd-wait-online.service 2>/dev/null | grep -c -- '-i ${CARD}:' || true`,
    )) === "1";
  await openCard(page);
  const optional = page.getByRole("checkbox", { name: "Optional at boot" });
  await expect(optional).not.toBeChecked();
  expect(await waitedFor()).toBe(true);
  await optional.click();
  await expect(optional).toBeChecked({ timeout: 30_000 });
  expect(await configured("optional")).toBe("true");
  expect(await waitedFor()).toBe(false);

  await optional.click();
  await expect(optional).not.toBeChecked({ timeout: 30_000 });
  expect(await configured("optional")).toBe("null");
  expect(await waitedFor()).toBe(true);
});

// The address the card held before its connection was disabled.
let held: string[] = [];

test("the connection switch takes the card down", async ({ page }) => {
  test.setTimeout(120_000);
  held = await addresses();
  expect(held).toHaveLength(1);
  await openCard(page);
  const connection = page.getByRole("checkbox", { name: /^Connection: / });
  await expect(connection).toBeChecked();
  // The card does not carry this browser, so the page asks nothing first.
  await connection.click();
  await expect(toastOf(page, "Connection disabled")).toBeVisible({
    timeout: 60_000,
  });
  await expect
    .poll(async () => addresses(), {
      intervals: [1_000],
      message: `no address on ${CARD}`,
      timeout: 30_000,
    })
    .toEqual([]);
  if (fedora) {
    expect(await out(`nmcli -g GENERAL.STATE device show ${CARD}`)).toMatch(
      /^30 /,
    );
    // The page has no way back on NetworkManager (the next test says why),
    // so the card is connected again here.
    await vmSsh(`sudo nmcli connection up ${CARD} >/dev/null`);
    expect(await addresses()).toEqual(held);
  } else {
    expect(await out(`cat /sys/class/net/${CARD}/operstate`)).toBe("down");
    // Kept for the next boot.
    expect(await configured("activation-mode")).toMatch(/^"?off"?$/);
  }
});

test("the connection switch brings the card back", async ({ page }) => {
  test.skip(
    fedora,
    "NetworkManager leaves a disconnected card's link up, which the page shows as enabled, so its switch only disables again (docs/TODO/backlog.md, Visible bugs)",
  );
  test.setTimeout(120_000);
  // The test before left the card down.
  await openCard(page);
  const connection = page.getByRole("checkbox", { name: /^Connection: / });
  await expect(connection).not.toBeChecked();
  await connection.click();
  await expect(toastOf(page, "Connection enabled")).toBeVisible({
    timeout: 60_000,
  });
  await expect
    .poll(async () => addresses(), {
      intervals: [1_000],
      message: `${held[0]} back on ${CARD}`,
      timeout: 60_000,
    })
    .toEqual(held);
  expect(await configured("activation-mode")).toBe("null");
  await expect(connection).toBeChecked({ timeout: 15_000 });
});

test("Create bridge makes a bridge with the card, left without an address, as its port", async ({
  page,
}) => {
  test.setTimeout(180_000);
  // A spare card, which is all the dialog offers: no address, and on Fedora
  // no profile.
  if (fedora) {
    await vmSsh(
      `sudo nmcli connection delete ${CARD} >/dev/null; sudo rm -f ${PROFILE_FILE}`,
    );
  } else {
    const mac = (await rig(["nic-mac"])).trim();
    await writeRootFile(NETPLAN_FILE, netplanFile(mac));
    await reloadNetwork();
    await vmSsh(`sudo networkctl reconfigure ${CARD}`);
  }
  await expect
    .poll(async () => addresses(), {
      intervals: [500],
      message: `no address on ${CARD}`,
      timeout: 30_000,
    })
    .toEqual([]);

  await signInWhenReady(page);
  await page.goto("/network");
  await page.getByRole("button", { name: "Create bridge" }).click();
  const dialog = page.getByRole("dialog", { name: "Create host bridge" });
  await expect(
    dialog.getByRole("combobox", { name: "Spare wired NIC" }),
  ).toHaveText(CARD, { timeout: 30_000 });
  await dialog.getByLabel("Bridge name").fill(BRIDGE);
  await dialog.getByRole("button", { name: "Create bridge" }).click();
  await expect(toastOf(page, `Bridge "${BRIDGE}" created`)).toBeVisible({
    timeout: 90_000,
  });
  await expect(dialog).toBeHidden();

  expect(
    await out(`readlink /sys/class/net/${CARD}/master | sed 's,.*/,,'`),
  ).toBe(BRIDGE);
  expect(await out(`test -d /sys/class/net/${BRIDGE}/bridge && echo yes`)).toBe(
    "yes",
  );
  // What keeps the bridge for the next boot.
  if (fedora) {
    expect((await out("nmcli -g NAME connection show")).split("\n")).toEqual(
      expect.arrayContaining([BRIDGE, `${BRIDGE}-${CARD}`]),
    );
  } else {
    expect(
      await out(`sudo netplan get bridges.${BRIDGE}.interfaces`),
    ).toContain(CARD);
  }
  // LinuxIO has no route that removes a bridge: the clean-up takes it.
});

test("Restore in the bridge dialog puts a deleted libvirt hook back", async ({
  page,
}) => {
  test.setTimeout(120_000);
  // The dialog speaks of the hook only while the firewall drops bridged
  // traffic: Docker's FORWARD policy, and bridge netfilter, which the VM's
  // Docker does not load by itself.
  expect(await out("sudo iptables -S FORWARD | head -n 1")).toBe(
    "-P FORWARD DROP",
  );
  if ((await out("lsmod | grep -c '^br_netfilter ' || true")) === "0") {
    await vmSsh("sudo modprobe br_netfilter");
    netfilterLoaded = true;
  }
  expect(
    await out("cat /proc/sys/net/bridge/bridge-nf-call-iptables"),
    "bridge netfilter",
  ).toBe("1");
  await vmSsh(`sudo rm ${HOOK}`);

  await signInWhenReady(page);
  await page.goto("/network");
  await page.getByRole("button", { name: "Create bridge" }).click();
  const dialog = page.getByRole("dialog", { name: "Create host bridge" });
  await expect(dialog.getByText(`${HOOK} that allows`)).toBeVisible({
    timeout: 30_000,
  });
  await dialog.getByRole("button", { name: "Restore", exact: true }).click();
  await expect(toastOf(page, "LinuxIO libvirt hook restored")).toBeVisible({
    timeout: 60_000,
  });
  // The warning and its offer go with the hook back in place.
  await expect(
    dialog.getByRole("button", { name: "Restore", exact: true }),
  ).toBeHidden({ timeout: 15_000 });

  expect(await out(`sudo stat -c '%a %U:%G %F' ${HOOK}`)).toBe(
    "755 root:root regular file",
  );
  await vmSsh(`sudo cmp ${HOOK} ${HOOK_SOURCE}`);
  // The VM has no libvirt, so the route's restart of its daemons finds none.
  if (netfilterLoaded) {
    await vmSsh("sudo modprobe -r br_netfilter");
    netfilterLoaded = false;
  }
});
