// The WireGuard page's own controls for an interface's devices and for the
// interface once it exists (docs/wireguard.md): Add peer, a peer's Edit, its
// switch, Download Config and Delete, then the interface's Edit dialog and
// its start at boot. Each result is read on the VM itself: the [Peer]
// sections of the interface's config, the peers of the running device, the
// link and wg-quick@<name>.service. What is compared is public keys and
// addresses, and the download by its digest: a private or preshared key is
// never printed.
// wireguard.spec.ts has the create, up, down, the connection check and the
// removal.
import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";

import {
  expect,
  type Page,
  test,
  bridgeCall,
  installWireguardTools,
  signInSettled,
  signOutIfSignedIn,
  vmSsh,
} from "./vm";

// Ubuntu's wg-quick profile refuses its own reads of /etc/passwd,
// /etc/nsswitch.conf and /proc/N/cgroup at every start of the unit: at the
// create and at the restart an edit of the interface makes.
test.use({ allowedJournal: /apparmor="DENIED".* profile="wg-quick" / });

const IFACE = "wgpeers";
const UNIT = `wg-quick@${IFACE}.service`;
const CONFIG = `/etc/wireguard/${IFACE}.conf`;
const PEER_DIR = `/etc/wireguard/${IFACE}`;
const FORWARD_FILE = "/etc/sysctl.d/90-linuxio-wireguard.conf";
// Not the ports and subnets of wireguard.spec.ts, which a rerun may have left.
const PORT = "51997";
const NEW_PORT = "51996";
const ADDRESS = "10.96.0.1/24";
const NEW_ADDRESS = "10.95.0.1/24";
const NEW_MTU = "1380";
const NEW_DNS = "192.0.2.53";
const PEER = "e2e-phone";
const BEHIND_PEER = "192.168.50.0/24";
const WAIT = { timeout: 30_000 };

const sh = async (command: string) => (await vmSsh(command)).trim();
/** A script as root: the config and the peer files are root's alone. */
const root = async (script: string) =>
  (await vmSsh("sudo bash -s", script)).trim();

/** "<public key> <ip>[,<ip>]" lines as allowed IPs, sorted, by public key. */
const byKey = (lines: string): Record<string, string> =>
  Object.fromEntries(
    lines
      .split("\n")
      .filter(Boolean)
      .map((line) => {
        const [key = "", ips = ""] = line.split(" ");
        return [key, ips.split(",").sort().join(",")];
      }),
  );

/** The [Peer] sections of the interface's config: public key and allowed IPs. */
const configPeers = async () =>
  byKey(
    await root(String.raw`awk '
/^\[/ { peer = ($0 == "[Peer]") }
peer && $1 == "PublicKey" { key = $3 }
peer && $1 == "AllowedIPs" { sub(/^[^=]*= */, ""); gsub(/ /, ""); print key, $0 }
' ${CONFIG}`),
  );

/** The peers of the running device, in the same form. */
const devicePeers = async () =>
  byKey(
    await root(
      `wg show ${IFACE} allowed-ips | awk '{ key = $1; $1 = ""; sub(/^ +/, ""); gsub(/ +/, ","); print key, $0 }'`,
    ),
  );

/** The exported file of the peer the page shows under name. */
const peerFile = (name: string) =>
  `$(grep -lx '# linuxio-name: ${name}' ${PEER_DIR}/*.conf)`;

/** A peer's public key, worked out in the VM from its exported file. */
const peerKey = (name: string) =>
  root(
    `file=${peerFile(name)} && awk '$1 == "PrivateKey" { print $3 }' "$file" | wg pubkey`,
  );

/** A peer's keepalive in the config's section and on the running device. */
const keepalive = async (key: string) => ({
  config: await root(
    `awk -v key='${key}' '$1 == "PublicKey" { mine = ($3 == key) } mine && $1 == "PersistentKeepalive" { print $3 }' ${CONFIG}`,
  ),
  device: await root(
    `wg show ${IFACE} persistent-keepalive | awk -v key='${key}' '$1 == key { print $2 }'`,
  ),
});

const unitState = () => sh(`systemctl is-active ${UNIT} || true`);
const unitEnabled = () =>
  sh(`systemctl is-enabled ${UNIT} 2>/dev/null || true`);
const linkIndex = () =>
  sh(`cat /sys/class/net/${IFACE}/ifindex 2>/dev/null || true`);
/** How many of the host's NAT rules name a source subnet. */
const natRules = (subnet: string) =>
  root(`iptables -t nat -S POSTROUTING | grep -c -- '-s ${subnet} ' || true`);

// The interface, its unit, its files and the boot setting LinuxIO wrote for
// it. The stop runs the config's PostDown; the loop takes what a PostDown
// that did not run left, the rules that name the interface or its subnets.
const cleanUp = () =>
  root(String.raw`
systemctl disable --now ${UNIT} >/dev/null 2>&1
wg-quick down ${IFACE} >/dev/null 2>&1
ip link del ${IFACE} 2>/dev/null
systemctl reset-failed ${UNIT} >/dev/null 2>&1
for table in filter nat; do
  iptables -t $table -S 2>/dev/null |
    grep -E -- '-[io] ${IFACE} |-s 10\.9[56]\.0\.0/24 ' |
    sed 's/^-A/-D/' |
    while read -r rule; do iptables -t $table $rule; done
done
rm -rf ${CONFIG} ${PEER_DIR} ${FORWARD_FILE}
true
`);

test.beforeAll(async () => {
  test.setTimeout(600_000);
  await installWireguardTools();
  await cleanUp();
});

test.afterAll(cleanUp);

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

const toastOf = (page: Page, text: string | RegExp) =>
  page.locator("[data-sonner-toast]").filter({ hasText: text });

/** The row of buttons under a card, the interface's or a peer's. */
const actionsOf = (page: Page, name: string) =>
  page.getByRole("group", { name: `Actions for ${name}` });

/**
 * Signs in and opens the page with the interface selected, so its devices
 * are listed. The first test makes the interface, with one device, through
 * the route; wireguard.spec.ts makes one through the create dialog.
 */
async function openInterface(page: Page) {
  await signInSettled(page);
  if ((await sh(`sudo test -e ${CONFIG} && echo yes || echo no`)) === "no") {
    const egressNic = await sh(
      "ip -o -4 route show default | awk '{ print $5; exit }'",
    );
    const answer = await bridgeCall(
      page,
      "wireguard.add_interface",
      {
        name: IFACE,
        addresses: ADDRESS,
        listenPort: PORT,
        egressNic,
        numPeers: "1",
      },
      randomUUID(),
    );
    expect(answer.error ?? "", "wireguard.add_interface").toBe("");
  }
  await page.goto(`/network/wireguard?iface=${IFACE}`);
  await expect(page.getByText(`Clients for ${IFACE}`)).toBeVisible(WAIT);
}

test("a device is added, edited, turned off and on, downloaded and deleted", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await openInterface(page);
  const before = await configPeers();
  expect(Object.values(before), "the device of the create").toEqual([
    "10.96.0.2/32",
  ]);
  expect(await devicePeers(), "the device's peers").toEqual(before);

  const peer = actionsOf(page, PEER);
  let key = "";

  await test.step("Add peer writes a [Peer] section and adds it to the running device", async () => {
    await actionsOf(page, IFACE)
      .getByRole("button", { name: "Add peer", exact: true })
      .click();
    const dialog = page.getByRole("dialog", { name: `Add peer to ${IFACE}` });
    await dialog.getByLabel("Name").fill(PEER);
    await dialog.getByRole("button", { name: "Add peer" }).click();
    await expect(toastOf(page, `Peer added to '${IFACE}'`)).toBeVisible(WAIT);
    await expect(peer).toBeVisible(WAIT);

    key = await peerKey(PEER);
    expect(key, "the new peer's public key").toMatch(/^[A-Za-z0-9+/]{43}=$/);
    // The next free address of the subnet, beside the first device's.
    const wanted = { ...before, [key]: "10.96.0.3/32" };
    expect(await configPeers(), CONFIG).toEqual(wanted);
    expect(await devicePeers(), "the device's peers").toEqual(wanted);
  });

  await test.step("Edit peer changes its networks and keepalive in both", async () => {
    await peer.getByRole("button", { name: "Edit peer" }).click();
    const dialog = page.getByRole("dialog", { name: `Edit ${PEER}` });
    await dialog.getByLabel("Networks behind the peer").fill(BEHIND_PEER);
    await dialog.getByLabel("Keepalive").fill("15");
    await dialog.getByRole("button", { name: "Save", exact: true }).click();
    await expect(dialog).toBeHidden(WAIT);

    const wanted = { ...before, [key]: `10.96.0.3/32,${BEHIND_PEER}` };
    expect(await configPeers(), CONFIG).toEqual(wanted);
    expect(await devicePeers(), "the device's peers").toEqual(wanted);
    expect(await keepalive(key), "the peer's keepalive").toEqual({
      config: "15",
      device: "15",
    });
  });

  await test.step("the switch takes the peer out of both and puts it back", async () => {
    await peer.getByRole("switch", { name: `Disable peer ${PEER}` }).click();
    await expect(toastOf(page, `Peer '${PEER}' disabled`)).toBeVisible(WAIT);
    expect(await configPeers(), `${CONFIG} without the peer`).toEqual(before);
    expect(await devicePeers(), "the device without the peer").toEqual(before);
    // Its exported file stays, and with it its key and its address.
    expect(await peerKey(PEER), "the disabled peer's key").toBe(key);

    await peer.getByRole("switch", { name: `Enable peer ${PEER}` }).click();
    await expect(toastOf(page, `Peer '${PEER}' enabled`)).toBeVisible(WAIT);
    const wanted = { ...before, [key]: `10.96.0.3/32,${BEHIND_PEER}` };
    expect(await configPeers(), CONFIG).toEqual(wanted);
    expect(await devicePeers(), "the device's peers").toEqual(wanted);
  });

  await test.step("Download Config hands over the peer's file without LinuxIO's lines", async () => {
    const downloaded = page.waitForEvent("download");
    await peer.getByRole("button", { name: "Download Config" }).click();
    const download = await downloaded;
    expect(download.suggestedFilename()).toBe(`${PEER}.conf`);
    // The file holds the peer's private key: compared by digest, never shown.
    const content = await readFile(await download.path());
    expect(content.includes("linuxio-"), "LinuxIO's own lines").toBe(false);
    expect(
      createHash("sha256").update(content).digest("hex"),
      "the digest of the download and of the file on the VM",
    ).toBe(
      await root(
        `grep -v '^[[:space:]]*#[[:space:]]*linuxio-[a-z-]*:' ${peerFile(PEER)} | sha256sum | cut -d' ' -f1`,
      ),
    );
  });

  await test.step("Delete removes the section, the device's peer and the file", async () => {
    await peer.getByRole("button", { name: "Delete", exact: true }).click();
    await expect(toastOf(page, /WireGuard Peer '.*' deleted/)).toBeVisible(
      WAIT,
    );
    await expect(peer).toHaveCount(0);
    expect(await configPeers(), `${CONFIG} without the peer`).toEqual(before);
    expect(await devicePeers(), "the device without the peer").toEqual(before);
    expect(await root(`ls ${PEER_DIR} | wc -l`), "exported peer files").toBe(
      "1",
    );
  });
});

test("an edit of the address, DNS, MTU and port restarts the interface on the new config", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await openInterface(page);
  const link = await linkIndex();
  expect(await natRules("10.96.0.0/24"), "NAT rules before the edit").toBe("1");

  await actionsOf(page, IFACE)
    .getByRole("button", { name: "Edit interface" })
    .click();
  const dialog = page.getByRole("dialog", { name: `Edit ${IFACE}` });
  await dialog.getByLabel("Address", { exact: true }).fill(NEW_ADDRESS);
  await dialog.getByLabel("DNS", { exact: true }).fill(NEW_DNS);
  await dialog.getByLabel("MTU", { exact: true }).fill(NEW_MTU);
  await dialog.getByLabel("Port", { exact: true }).fill(NEW_PORT);
  await dialog.getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog).toBeHidden({ timeout: 60_000 });

  // The file: the server's own lines, its DNS for clients and its NAT lines.
  expect(
    await root(
      `awk '$1 ~ /^(Address|ListenPort|MTU)$/ { print $1, $3 }' ${CONFIG}`,
    ),
    CONFIG,
  ).toBe(`Address ${NEW_ADDRESS}\nListenPort ${NEW_PORT}\nMTU ${NEW_MTU}`);
  expect(
    await root(`grep -cx '# linuxio-dns: ${NEW_DNS}' ${CONFIG} || true`),
    "the DNS line of the config",
  ).toBe("1");
  expect(
    await root(
      `for source in ${ADDRESS} ${NEW_ADDRESS}; do grep '^Post' ${CONFIG} | grep -cF -- "-s '$source'"; done; true`,
    ),
    "NAT lines of PostUp and PostDown with the old source, and with the new one",
  ).toBe("0\n2");

  // The running interface: a new link, on the new port, address and MTU.
  expect(await unitState(), UNIT).toBe("active");
  expect(await linkIndex(), "the link's index").not.toBe(link);
  expect(await root(`wg show ${IFACE} listen-port`), "listen port").toBe(
    NEW_PORT,
  );
  expect(
    await sh(`ip -o -4 addr show dev ${IFACE} | awk '{ print $4 }'`),
    "the link's address",
  ).toBe(NEW_ADDRESS);
  expect(await sh(`cat /sys/class/net/${IFACE}/mtu`), "the link's MTU").toBe(
    NEW_MTU,
  );
  // The old PostDown took the old rule with it, and the new PostUp ran.
  expect(await natRules("10.96.0.0/24"), "NAT rules of the old subnet").toBe(
    "0",
  );
  expect(await natRules("10.95.0.0/24"), "NAT rules of the new subnet").toBe(
    "1",
  );

  // The device moved with the subnet, in the config, on the link and in its
  // own file, which also took the new DNS and port.
  const peers = await configPeers();
  expect(Object.values(peers), `the peers of ${CONFIG}`).toEqual([
    "10.95.0.2/32",
  ]);
  expect(await devicePeers(), "the device's peers").toEqual(peers);
  expect(
    await root(
      `awk '$1 ~ /^(Address|DNS)$/ { print $1, $3 }' ${PEER_DIR}/*.conf`,
    ),
    "the device's exported file",
  ).toBe(`Address 10.95.0.2/32\nDNS ${NEW_DNS}`);
  expect(
    await root(
      `awk '$1 == "Endpoint" { print $3 }' ${PEER_DIR}/*.conf | grep -vc ':${NEW_PORT}$' || true`,
    ),
    "exported endpoints on another port",
  ).toBe("0");
});

test("start at boot is turned on and off from the card, and the interface stays up", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await openInterface(page);
  const link = await linkIndex();
  const actions = actionsOf(page, IFACE);

  await actions
    .getByRole("button", { name: "Enable boot persistence" })
    .click();
  await expect(toastOf(page, "enabled for boot persistence")).toBeVisible(WAIT);
  expect(await unitEnabled(), UNIT).toBe("enabled");

  await actions
    .getByRole("button", { name: "Disable boot persistence" })
    .click();
  await expect(toastOf(page, "disabled for boot persistence")).toBeVisible(
    WAIT,
  );
  expect(await unitEnabled(), UNIT).toBe("disabled");
  // Only the boot changes: the unit and its link are as they were.
  expect(await unitState(), UNIT).toBe("active");
  expect(await linkIndex(), "the link's index").toBe(link);
  await expect(
    actions.getByRole("button", { name: "Enable boot persistence" }),
  ).toBeVisible(WAIT);
});
