import { randomUUID } from "node:crypto";

import { expect, type Page, test } from "@playwright/test";

import {
  type BridgeResult,
  bridgeCall,
  rig,
  signIn,
  signOutIfSignedIn,
  vmDistro,
  vmSsh,
} from "./vm";

// LinuxIO's NetworkManager bridge flows on a real NetworkManager
// (docs/vm-bridge-networking.md, "NetworkManager"): the handoff of a card's
// address to a bridge, confirmed, reverted and left to NetworkManager's own
// rollback, a bridge on an unused card, and the handoff of the card the
// browser reaches the VM on. Each case reads what the host holds with ip and
// nmcli, not only the route's answer. Ubuntu's VM renders through Netplan,
// whose handoff docker-host-ip-wait.spec.ts runs.
test.skip(vmDistro !== "fedora", "NetworkManager owns the network on Fedora");

// TEST-NET-1: no DHCP is involved. Not docker-host-ip-wait.spec.ts's
// 192.0.2.10: the two run at once on two VMs of one network, and
// NetworkManager refuses a bridge an address another host answers for.
const ADDRESS = "192.0.2.20";
// The profile's gateway and a route (TEST-NET-2), which must move with the
// address: GetSettings returns each twice, and LinuxIO sends one form back.
const GATEWAY = "192.0.2.1";
const ROUTE = "198.51.100.0/24";
const STATIC_ROUTES = [`${ROUTE} via ${GATEWAY}`, `default via ${GATEWAY}`];
const CARD = "e2e-lan";
const BRIDGE = "e2e-br";
const PORT = `${BRIDGE}-${CARD}`;
const MGMT_BRIDGE = "e2e-mgmt";
// Fedora names a card by its slot; a .link file gives the second card a name.
const LINK_FILE = "/etc/systemd/network/10-e2e-lan.link";
const PROFILE_FILE =
  "/etc/NetworkManager/system-connections/e2e-lan.nmconnection";
// Both cards are on one network: only the card that holds an address answers
// ARP for it (docker-host-ip-wait.spec.ts says why).
const ARP_FILE = "/etc/sysctl.d/60-e2e-arp.conf";
// hostbridge.BridgeHandoffConfirmationTimeout, NetworkManager's checkpoint.
const ROLLBACK_SECONDS = 90;

const profileFile = (mac: string) => `[connection]
id=${CARD}
type=ethernet
[ethernet]
mac-address=${mac}
[ipv4]
method=manual
address1=${ADDRESS}/24,${GATEWAY}
route1=${ROUTE},${GATEWAY}
route-metric=2000
[ipv6]
method=disabled
`;

const writeRootFile = (file: string, text: string) =>
  vmSsh(`sudo sh -c 'umask 077 && cat > ${file}'`, text);

const out = async (command: string) => (await vmSsh(command)).trim();

/** The interface that holds address, "" when none does. */
const holderOf = (address: string) =>
  out(`ip -o addr show to ${address} | awk '{ print $2 }'`);

/** The profile's gateway and route as the kernel holds them on dev. */
const staticRoutes = async (dev: string) =>
  (await out(`ip -4 route show dev ${dev}`))
    .split("\n")
    .filter((line) => line.startsWith("default ") || line.startsWith(ROUTE))
    .map((line) => line.split(" ").slice(0, 3).join(" "))
    .sort();

/** The bridge a card is a port of, "" when none. */
const masterOf = (card: string) =>
  out(`readlink /sys/class/net/${card}/master | sed 's,.*/,,'`);

const linkExists = async (name: string) =>
  (await out(`test -e /sys/class/net/${name} && echo yes || echo no`)) ===
  "yes";

const profiles = async () =>
  (await out("nmcli -g NAME connection show")).split("\n");

/** The profile active on a device, "" when none. */
const activeProfile = (device: string) =>
  out(`nmcli -g GENERAL.CONNECTION device show ${device}`);

/** NetworkManager's checkpoints, as busctl prints them ("ao 0": none). */
const checkpoints = () =>
  out(
    "busctl get-property org.freedesktop.NetworkManager /org/freedesktop/NetworkManager org.freedesktop.NetworkManager Checkpoints",
  );

/** What the host holds for the bridge flows, logged and returned. */
async function hostState(card: string, bridge: string, address: string) {
  const state = {
    holder: await holderOf(address),
    master: await masterOf(card),
    bridgeLink: await linkExists(bridge),
    profiles: (await profiles()).filter((name) => name.startsWith(bridge)),
    cardProfile: await activeProfile(card),
    checkpoints: await checkpoints(),
  };
  console.log(JSON.stringify(state));
  return state;
}

/** The host as it was before a handoff of the second card. */
const restoredCard = {
  holder: CARD,
  master: "",
  bridgeLink: false,
  profiles: [],
  cardProfile: CARD,
  checkpoints: "ao 0",
};

// Removes what a case left: the bridge's profiles (whose deletion takes the
// bridge NetworkManager made with them) and a bridge that outlived them.
const removeBridge = () =>
  vmSsh(
    `sudo nmcli connection delete ${BRIDGE} ${PORT} >/dev/null 2>&1; sudo ip link del ${BRIDGE} 2>/dev/null; true`,
  );

/**
 * Deletes the management card's bridge profiles and connects the card again,
 * which picks the profile cloud-init wrote, from a unit of its own, since the
 * change cuts this SSH connection for a moment.
 */
const restoreManagement = (card: string) =>
  vmSsh(
    `sudo systemd-run --collect --unit e2e-mgmt-restore sh -c "nmcli connection delete ${MGMT_BRIDGE} ${MGMT_BRIDGE}-${card}; nmcli device connect ${card}"`,
  );

async function cleanUp() {
  // A run that stopped after the last case's confirm left the management
  // card on its bridge.
  const mgmtPort = (await profiles()).find((name) =>
    name.startsWith(`${MGMT_BRIDGE}-`),
  );
  if (mgmtPort) {
    const card = mgmtPort.slice(MGMT_BRIDGE.length + 1);
    await restoreManagement(card);
    await expect
      .poll(async () => masterOf(card).catch(() => "?"), {
        intervals: [2_000],
        message: `${card} off ${MGMT_BRIDGE}`,
        timeout: 120_000,
      })
      .toBe("");
  }
  await rig(["nic-detach"]);
  await removeBridge();
  await vmSsh(
    `sudo nmcli connection delete ${CARD} >/dev/null 2>&1; sudo rm -f ${PROFILE_FILE} ${LINK_FILE} ${ARP_FILE}; ` +
      "sudo sysctl -q -w net.ipv4.conf.all.arp_ignore=0 net.ipv4.conf.all.arp_announce=0; " +
      "sudo udevadm control --reload && sudo nmcli connection reload",
  );
}

/** The second card with its own profile up and holding the address. */
async function cardWithAddress() {
  await removeBridge();
  const mac = (await rig(["nic-mac"])).trim();
  await writeRootFile(PROFILE_FILE, profileFile(mac));
  await vmSsh("sudo nmcli connection reload");
  await rig(["nic-attach"]);
  await expect
    .poll(
      async () => {
        await vmSsh(`sudo nmcli connection up ${CARD} >/dev/null 2>&1 || true`);
        return holderOf(ADDRESS);
      },
      { intervals: [1_000], message: `${ADDRESS} on ${CARD}`, timeout: 60_000 },
    )
    .toBe(CARD);
  expect(await hostState(CARD, BRIDGE, ADDRESS)).toEqual(restoredCard);
}

test.beforeAll(async () => {
  test.setTimeout(180_000);
  await cleanUp();
  await writeRootFile(
    ARP_FILE,
    "net.ipv4.conf.all.arp_ignore = 1\nnet.ipv4.conf.all.arp_announce = 2\n",
  );
  await vmSsh(`sudo sysctl -q -p ${ARP_FILE}`);
  const mac = (await rig(["nic-mac"])).trim();
  await writeRootFile(
    LINK_FILE,
    `[Match]\nMACAddress=${mac}\n[Link]\nName=${CARD}\n`,
  );
  await vmSsh("sudo udevadm control --reload");
});

test.afterAll(async () => {
  test.setTimeout(120_000);
  await cleanUp();
});

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

/**
 * Signs in, again until it works: attaching or detaching the card adds or
 * removes a tap device on this host, which makes the browser fail the
 * requests in flight with ERR_NETWORK_CHANGED, and LinuxIO may still be
 * starting after a boot.
 */
async function signInWhenReady(page: Page) {
  page.setDefaultTimeout(15_000);
  await expect(async () => {
    await signIn(page);
  }).toPass({ timeout: 90_000 });
  page.setDefaultTimeout(0);
}

const handoffData = (result: BridgeResult) =>
  result.data as { state?: string; backend?: string; deadline?: string };

/** Starts a handoff of member to bridge and expects it awaiting confirmation. */
async function startHandoff(page: Page, bridge: string, member: string) {
  const operationId = randomUUID();
  const started = await bridgeCall(page, "network.start_bridge_handoff", {
    operationId,
    name: bridge,
    member,
    consoleAcknowledged: true,
  });
  expect(started.error ?? "", "network.start_bridge_handoff").toBe("");
  expect(started.data).toMatchObject({
    backend: "nmconnection",
    state: "awaiting_confirmation",
  });
  return operationId;
}

async function decide(
  page: Page,
  route: "network.confirm_bridge_handoff" | "network.revert_bridge_handoff",
  operationId: string,
) {
  const result = await bridgeCall(page, route, { operationId });
  expect(result.error ?? "", route).toBe("");
  return handoffData(result).state;
}

test("a handoff of the second card, confirmed, keeps the address on the bridge through a reboot", async ({
  page,
}) => {
  test.setTimeout(400_000);
  await cardWithAddress();
  expect(await staticRoutes(CARD)).toEqual(STATIC_ROUTES);
  await signInWhenReady(page);
  const operationId = await startHandoff(page, BRIDGE, CARD);
  expect(
    await decide(page, "network.confirm_bridge_handoff", operationId),
  ).toBe("confirmed");
  const moved = {
    holder: BRIDGE,
    master: BRIDGE,
    bridgeLink: true,
    profiles: expect.arrayContaining([BRIDGE, PORT]),
    cardProfile: PORT,
    checkpoints: "ao 0",
  };
  expect(await hostState(CARD, BRIDGE, ADDRESS)).toEqual(moved);
  expect(await staticRoutes(BRIDGE)).toEqual(STATIC_ROUTES);
  await page.close();

  // A reboot keeps the card: the QEMU process stays.
  await rig(["reboot"]);
  await expect
    .poll(async () => holderOf(ADDRESS), {
      intervals: [1_000],
      message: `${ADDRESS} after the reboot`,
      timeout: 120_000,
    })
    .toBe(BRIDGE);
  expect(await hostState(CARD, BRIDGE, ADDRESS)).toEqual(moved);
  expect(await staticRoutes(BRIDGE)).toEqual(STATIC_ROUTES);
});

test("a handoff reverted puts the address back on the card and leaves no bridge", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await cardWithAddress();
  await signInWhenReady(page);
  const operationId = await startHandoff(page, BRIDGE, CARD);
  expect(await holderOf(ADDRESS)).toBe(BRIDGE);
  expect(await decide(page, "network.revert_bridge_handoff", operationId)).toBe(
    "reverted",
  );
  // NetworkManager deletes the bridge it made once its profile is gone, on
  // its next turn.
  await expect
    .poll(async () => hostState(CARD, BRIDGE, ADDRESS), {
      intervals: [500],
      message: "the host as before the handoff",
      timeout: 30_000,
    })
    .toEqual(restoredCard);
  expect(await staticRoutes(CARD)).toEqual(STATIC_ROUTES);
});

test("a handoff not confirmed is rolled back by NetworkManager, and LinuxIO says so", async ({
  page,
}) => {
  test.setTimeout(420_000);
  await cardWithAddress();
  await signInWhenReady(page);
  const began = Date.now();
  const operationId = await startHandoff(page, BRIDGE, CARD);
  expect(await holderOf(ADDRESS)).toBe(BRIDGE);

  await expect
    .poll(async () => hostState(CARD, BRIDGE, ADDRESS), {
      intervals: [2_000],
      message: "NetworkManager's rollback",
      timeout: (ROLLBACK_SECONDS + 60) * 1_000,
    })
    .toEqual(restoredCard);
  const restoredAfter = (Date.now() - began) / 1000;

  let status: ReturnType<typeof handoffData> = {};
  await expect
    .poll(
      async () => {
        const answer = await bridgeCall(page, "network.get_bridge_handoff", {
          operationId,
        });
        expect(answer.error ?? "", "network.get_bridge_handoff").toBe("");
        status = handoffData(answer);
        return status.state;
      },
      {
        intervals: [5_000],
        message: "LinuxIO's status of the handoff",
        timeout: 240_000,
      },
    )
    .toBe("reverted");
  console.log(
    JSON.stringify({
      restoredAfter,
      revertedInLinuxIOAfter: (Date.now() - began) / 1000,
      status,
    }),
  );
  expect(restoredAfter).toBeGreaterThanOrEqual(ROLLBACK_SECONDS - 5);
});

test("a bridge on the unused second card takes it as its port, and deleting its profiles leaves the host clean", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await cardWithAddress();
  // An unused card: no profile, no address.
  await vmSsh(`sudo nmcli connection delete ${CARD} >/dev/null`);
  await vmSsh(`sudo rm -f ${PROFILE_FILE}`);
  expect(
    await out(`nmcli -g CONNECTIONS.AVAILABLE-CONNECTIONS device show ${CARD}`),
  ).toBe("");
  expect(await holderOf(ADDRESS)).toBe("");

  await signInWhenReady(page);
  const created = await bridgeCall(
    page,
    "network.create_bridge",
    { name: BRIDGE, member: CARD },
    randomUUID(),
  );
  expect(created.error ?? "", "network.create_bridge").toBe("");
  expect(created.data).toMatchObject({
    name: BRIDGE,
    member: CARD,
    backend: "nmconnection",
  });
  await expect
    .poll(async () => hostState(CARD, BRIDGE, ADDRESS), {
      intervals: [500],
      message: "the new bridge",
      timeout: 30_000,
    })
    .toEqual({
      holder: "",
      master: BRIDGE,
      bridgeLink: true,
      profiles: expect.arrayContaining([BRIDGE, PORT]),
      cardProfile: PORT,
      checkpoints: "ao 0",
    });
  // The bridge keeps NetworkManager's default STP, whose forward delay holds
  // the port for about 30 s before the bridge has a carrier.
  await expect
    .poll(async () => out(`cat /sys/class/net/${BRIDGE}/operstate`), {
      intervals: [1_000],
      message: `${BRIDGE} forwarding`,
      timeout: 60_000,
    })
    .toBe("up");

  // LinuxIO has no route that removes a bridge: deleting its two profiles is
  // the administrator's way, and takes the bridge NetworkManager made.
  await vmSsh(`sudo nmcli connection delete ${BRIDGE} ${PORT} >/dev/null`);
  await expect
    .poll(async () => hostState(CARD, BRIDGE, ADDRESS), {
      intervals: [500],
      message: "the host without the bridge",
      timeout: 30_000,
    })
    .toEqual({
      holder: "",
      master: "",
      bridgeLink: false,
      profiles: [],
      cardProfile: "",
      checkpoints: "ao 0",
    });
});

test("a handoff of the card the browser reaches the VM on is started and confirmed over the moved address", async ({
  page,
}) => {
  test.setTimeout(400_000);
  await rig(["nic-detach"]);
  const card = await out(
    "ip -o -4 route show default | awk '{ print $5; exit }'",
  );
  const profile = await activeProfile(card);
  // The profile cloud-init wrote, which carries its origin in a user setting.
  const file = await out(
    `sudo grep -lx 'id=${profile}' /etc/NetworkManager/system-connections/*`,
  );
  expect(await out(`sudo grep -c '^\\[user\\]' '${file}'`)).toBe("1");
  await signInWhenReady(page);
  const address = new URL(page.url()).hostname;
  expect(await holderOf(address)).toBe(card);
  const port = `${MGMT_BRIDGE}-${card}`;
  const methods = await out(
    `nmcli -g ipv4.method,ipv6.method connection show '${profile}'`,
  );
  console.log(JSON.stringify({ card, profile, file, address, methods }));
  const fileSum = () => out(`sudo sha256sum '${file}'`);
  const sumBefore = await fileSum();

  const operationId = await startHandoff(page, MGMT_BRIDGE, card);
  expect(
    await decide(page, "network.confirm_bridge_handoff", operationId),
  ).toBe("confirmed");
  expect(await hostState(card, MGMT_BRIDGE, address)).toEqual({
    holder: MGMT_BRIDGE,
    master: MGMT_BRIDGE,
    bridgeLink: true,
    profiles: expect.arrayContaining([MGMT_BRIDGE, port]),
    cardProfile: port,
    checkpoints: "ao 0",
  });
  // The original profile is left as it was, its user setting included.
  expect(await fileSum()).toBe(sumBefore);
  await page.close();

  await restoreManagement(card);
  await expect
    .poll(
      async () => {
        try {
          return await hostState(card, MGMT_BRIDGE, address);
        } catch {
          return {};
        }
      },
      {
        intervals: [2_000],
        message: `${address} back on ${card}`,
        timeout: 120_000,
      },
    )
    .toEqual({
      holder: card,
      master: "",
      bridgeLink: false,
      profiles: [],
      cardProfile: profile,
      checkpoints: "ao 0",
    });
});
