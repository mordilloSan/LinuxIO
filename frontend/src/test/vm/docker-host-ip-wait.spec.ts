import { randomUUID } from "node:crypto";

import { expect, type Page, test } from "@playwright/test";

import {
  bridgeCall,
  rig,
  signIn,
  signOut,
  signOutIfSignedIn,
  vmDistro,
  vmSsh,
} from "./vm";

// Docker's wait for published host IPs at a real boot (docs/config-storage.md,
// "Wait for published host IPs"). A second network card (the rig's
// nic-attach) holds the address a container publishes a port on. Netplan on
// Ubuntu, a NetworkManager profile on Fedora, gives it a static address and
// matches it by its MAC, so the card can come at any time: the boots run
// without it, and it is attached while Docker's unit waits in ExecStartPre,
// so the order is not a matter of timing. The last boot is of a host whose
// address LinuxIO's own bridge handoff moved from the card to a bridge (on
// Ubuntu: the NetworkManager handoff fails on Fedora).
const CONTAINER = "e2e-host-ip-wait";
// TEST-NET-1: nothing on the VMs' network uses it, and no DHCP is involved.
const ADDRESS = "192.0.2.10";
const CARD = "e2e-lan";
const BRIDGE = "e2e-br";
const DROP_IN = "linuxio-wait-host-ips.conf";
const fedora = vmDistro === "fedora";

const NETPLAN_FILE = "/etc/netplan/60-e2e-lan.yaml";
const HANDOFF_FILE = `/etc/netplan/90-linuxio-handoff-${BRIDGE}.yaml`;
// Fedora names a card by its slot; a .link file names it as Netplan's
// set-name does on Ubuntu.
const LINK_FILE = "/etc/systemd/network/10-e2e-lan.link";
const PROFILE_FILE =
  "/etc/NetworkManager/system-connections/e2e-lan.nmconnection";

const netplanFile = (mac: string) => `network:
  version: 2
  ethernets:
    ${CARD}:
      match:
        macaddress: "${mac}"
      set-name: ${CARD}
      addresses: [${ADDRESS}/24]
`;

const linkFile = (mac: string) => `[Match]
MACAddress=${mac}
[Link]
Name=${CARD}
`;

const profileFile = (mac: string) => `[connection]
id=${CARD}
type=ethernet
[ethernet]
mac-address=${mac}
[ipv4]
method=manual
address1=${ADDRESS}/24
[ipv6]
method=disabled
`;

// The card is on the first card's network. With Linux's default the VM
// answers ARP for its SSH address on both cards, the host may send its
// traffic to this one, and loses the VM, through a whole boot, once the card
// is gone. So only the card that holds an address answers for it.
const ARP_FILE = "/etc/sysctl.d/60-e2e-arp.conf";
const ARP_SETTINGS = `net.ipv4.conf.all.arp_ignore = 1
net.ipv4.conf.all.arp_announce = 2
`;

/** Writes a root-only file in the VM. */
const writeRootFile = (file: string, text: string) =>
  vmSsh(`sudo sh -c 'umask 077 && cat > ${file}'`, text);

// Loads the card's configuration without touching the first card, which
// carries the VM's SSH connection: no netplan apply, no NetworkManager restart.
const reloadNetwork = () =>
  vmSsh(
    fedora
      ? "sudo udevadm control --reload && sudo nmcli connection reload"
      : "sudo netplan generate && sudo udevadm control --reload && sudo networkctl reload",
  );

// What this spec leaves on the VM is undone here, including a handoff's
// bridge and profiles and a card a failed test left attached.
async function cleanUp() {
  await rig(["nic-detach"]);
  await vmSsh(
    `sudo docker rm -f ${CONTAINER} >/dev/null 2>&1; ` +
      (fedora
        ? `sudo nmcli connection delete ${BRIDGE} ${BRIDGE}-${CARD} ${CARD} >/dev/null 2>&1; sudo rm -f ${PROFILE_FILE} ${LINK_FILE}; `
        : `sudo rm -f ${NETPLAN_FILE} ${HANDOFF_FILE}; `) +
      `sudo ip link del ${BRIDGE} 2>/dev/null; sudo rm -f ${ARP_FILE}; ` +
      "sudo sysctl -q -w net.ipv4.conf.all.arp_ignore=0 net.ipv4.conf.all.arp_announce=0",
  );
  await reloadNetwork();
}

/** Attaches the card and waits until it holds the address. */
async function attachCard() {
  await rig(["nic-attach"]);
  await expect
    .poll(async () => addressHolder(), {
      intervals: [500],
      message: `${ADDRESS} on ${CARD}`,
      timeout: 30_000,
    })
    .not.toBe("");
}

/** The interface that holds the address, "" when none does. */
const addressHolder = async () =>
  (await vmSsh(`ip -o addr show to ${ADDRESS} | awk '{ print $2 }'`)).trim();

/** Makes the container afresh; the card must hold the address. */
const runContainer = () =>
  vmSsh(
    `sudo docker rm -f ${CONTAINER} >/dev/null 2>&1; ` +
      `sudo docker run -d --name ${CONTAINER} --restart always ` +
      `-p ${ADDRESS}:8080:80 busybox:1.37 sleep infinity >/dev/null`,
  );

test.beforeAll(async () => {
  test.setTimeout(120_000);
  await cleanUp();
  await writeRootFile(ARP_FILE, ARP_SETTINGS);
  await vmSsh(`sudo sysctl -q -p ${ARP_FILE}`);
  const mac = (await rig(["nic-mac"])).trim();
  if (fedora) {
    await writeRootFile(LINK_FILE, linkFile(mac));
    await writeRootFile(PROFILE_FILE, profileFile(mac));
  } else {
    await writeRootFile(NETPLAN_FILE, netplanFile(mac));
  }
  await reloadNetwork();
  // The address is on the host from here, so the container can be made.
  await attachCard();
  expect(await addressHolder()).toBe(CARD);
  await runContainer();
});

test.afterAll(cleanUp);

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

const dockerShow = async (property: string) =>
  (await vmSsh(`systemctl show -P ${property} docker.service`)).trim();

/** Reboots without the card and waits until Docker is active. */
async function rebootWithoutCard() {
  await rig(["nic-detach"]);
  await rig(["reboot"]);
  await waitForDocker();
}

const waitForDocker = () =>
  expect
    .poll(async () => dockerShow("ActiveState"), {
      intervals: [1_000],
      message: "docker.service active",
      timeout: 180_000,
    })
    .toBe("active");

const containerState = async () =>
  (
    await vmSsh(
      `sudo docker inspect -f '{{.State.Running}} {{.State.Error}}' ${CONTAINER}`,
    )
  ).trim();

/** Whether the container's port listens on the address, Docker's word aside. */
const published = async () =>
  (await vmSsh(`ss -Htln src ${ADDRESS}:8080 | wc -l`)).trim() !== "0";

/** The container runs, and its port is published on the address. */
async function expectRunning() {
  expect(await containerState()).toBe("true");
  expect(await published(), `${ADDRESS}:8080 listening`).toBe(true);
}

const cannotAssign = new RegExp(
  `^false .*${ADDRESS.replaceAll(".", "\\.")}:8080.*cannot assign requested address`,
);

interface HostIPWait {
  address: string;
  seconds: number;
  status: number;
}

/** Each wait line of Docker's unit, as systemd ran it at this boot. */
async function hostIPWaits(): Promise<HostIPWait[]> {
  const out = await vmSsh("systemctl show docker.service -p ExecStartPre");
  const line =
    /show to (\S+) -tentative.*?start_time=\[\w+ (\S+) (\S+) \w+\] ; stop_time=\[\w+ (\S+) (\S+) \w+\].*?status=(\d+)/g;
  return [...out.matchAll(line)].map((match) => ({
    address: match[1],
    seconds:
      (Date.parse(`${match[4]}T${match[5]}Z`) -
        Date.parse(`${match[2]}T${match[3]}Z`)) /
      1000,
    status: Number(match[6]),
  }));
}

/** The one wait line for the card's address at this boot. */
async function cardWait() {
  const waits = await hostIPWaits();
  console.log(JSON.stringify(waits));
  expect(waits.map((wait) => wait.address)).toEqual([ADDRESS]);
  return waits[0];
}

/**
 * Seconds since boot of docker.service's last start (leaving inactive, into
 * ExecStartPre) and of it becoming active.
 */
async function dockerStart() {
  const micro = async (property: string) =>
    Number(await dockerShow(property)) / 1e6;
  return {
    began: await micro("InactiveExitTimestampMonotonic"),
    active: await micro("ActiveEnterTimestampMonotonic"),
  };
}

const blame = () =>
  vmSsh("systemd-analyze blame | grep -E ' docker.service$' || true");

/**
 * Signs in, again until it works: LinuxIO may still be starting after a boot,
 * and attaching or detaching the card adds or removes a tap device on this
 * host, which makes the browser fail the requests in flight about a second
 * later with ERR_NETWORK_CHANGED. Each try is bounded, since one whose page
 * never loaded would wait for ever.
 */
async function signInWhenReady(page: Page) {
  page.setDefaultTimeout(15_000);
  await expect(async () => {
    await signIn(page);
  }).toPass({ timeout: 90_000 });
  page.setDefaultTimeout(0);
}

/** The "Wait for published host IPs" block of the Docker settings. */
async function openSetting(page: Page) {
  await signInWhenReady(page);
  await page.goto("/settings?tab=docker");
  const toggle = page.getByRole("checkbox", {
    name: "Wait for published host IPs",
  });
  await expect(toggle).toBeVisible({ timeout: 15_000 });
  const block = toggle.locator(
    "xpath=ancestor::div[.//button[normalize-space()='Save']][1]",
  );
  return { block, toggle };
}

const toastOf = (page: Page, text: string) =>
  page.locator("[data-sonner-toast]").filter({ hasText: text });

/** Switches the setting off on its page and checks the drop-in went. */
async function switchOff(
  page: Page,
  { block, toggle }: Awaited<ReturnType<typeof openSetting>>,
) {
  if (await toggle.isChecked()) {
    await toggle.uncheck();
    await block.getByRole("button", { name: "Save", exact: true }).click();
    await expect(
      toastOf(page, "Docker no longer waits for host IPs."),
    ).toBeVisible({ timeout: 15_000 });
  }
  expect(await vmSsh("systemctl cat docker.service")).not.toContain(DROP_IN);
}

test("without the wait, a container publishing on a card that comes late stays down after a boot", async ({
  page,
}) => {
  test.setTimeout(300_000);
  // A run that stopped after its save left the setting on.
  await switchOff(page, await openSetting(page));
  await signOut(page);

  await rebootWithoutCard();
  await attachCard();

  expect(await containerState()).toMatch(cannotAssign);
});

test("with the wait, Docker starts once the card comes and the container runs", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await attachCard();
  // Fedora's Docker starts a container whose port failed to bind once (in
  // the boot above) without that port from then on, a restart included,
  // until it is made again (docs/config-storage.md, known limits). Docker's
  // own packages on Ubuntu publish it again, so there the same container
  // shows that a boot with the wait brings it back.
  if (fedora) await runContainer();
  const { block, toggle } = await openSetting(page);
  await expect(toggle).not.toBeChecked();
  await toggle.check();
  // The list starts from the published addresses the host holds now.
  await expect
    .poll(async () =>
      block
        .getByRole("textbox")
        .evaluateAll((fields) =>
          fields.map((field) => (field as HTMLInputElement).value),
        ),
    )
    .toEqual([ADDRESS]);
  await block.getByRole("button", { name: "Save", exact: true }).click();
  await expect(
    toastOf(page, "Docker will wait for the listed host IPs."),
  ).toBeVisible({ timeout: 15_000 });

  const unit = await vmSsh("systemctl cat docker.service");
  expect(unit).toContain(DROP_IN);
  expect(unit).toMatch(
    new RegExp(
      `^ExecStartPre=-\\S+/timeout 30 \\S+/sh -c 'until \\S+/ip -o addr show to ${ADDRESS.replaceAll(".", "\\.")} -tentative \\| grep -q \\.; do sleep 0\\.5; done'$`,
      "m",
    ),
  );
  // verify exits non-zero on a line systemd cannot read.
  await vmSsh("sudo systemd-analyze verify docker.service 2>&1");
  await page.close();

  await rig(["nic-detach"]);
  await rig(["reboot"]);
  // The card comes only once Docker waits for its address.
  let state = "";
  await expect
    .poll(
      async () => {
        state = await dockerShow("SubState");
        return state;
      },
      {
        intervals: [250],
        message: "docker.service started",
        timeout: 180_000,
      },
    )
    .not.toBe("dead");
  expect(state, "docker.service waiting in ExecStartPre").toBe("start-pre");
  expect(await addressHolder()).toBe("");
  const attached = Number((await vmSsh("cut -d' ' -f1 /proc/uptime")).trim());
  await rig(["nic-attach"]);
  await waitForDocker();

  const wait = await cardWait();
  const start = await dockerStart();
  console.log(
    JSON.stringify({
      waitedBeforeCard: attached - start.began,
      activeAfterCard: start.active - attached,
    }),
  );
  console.log(await blame());
  expect(start.began).toBeLessThan(attached);
  // 0: the address was found; timeout exits 124 when its 30 s ran out.
  expect(wait).toMatchObject({ status: 0 });
  expect(wait.seconds).toBeLessThan(30);
  expect(start.active - attached).toBeLessThan(15);
  await expectRunning();
});

test("with the wait and no card, Docker starts after 30 s and its unit has not failed", async () => {
  test.setTimeout(300_000);
  await rebootWithoutCard();

  const wait = await cardWait();
  const start = await dockerStart();
  console.log(JSON.stringify({ activeAfter: start.active - start.began }));
  console.log(await blame());
  expect(wait.status).toBe(124);
  expect(wait.seconds).toBeGreaterThanOrEqual(29);
  expect(wait.seconds).toBeLessThanOrEqual(31);
  expect(await dockerShow("Result")).toBe("success");
  expect(await containerState()).toMatch(cannotAssign);
});

/**
 * Moves the address from the card to a bridge with LinuxIO's own handoff, its
 * start and confirm routes, as the page does.
 */
async function handOff(page: Page) {
  const unitBefore = await vmSsh("systemctl cat docker.service");
  await signInWhenReady(page);
  const operationId = randomUUID();
  const started = await bridgeCall(page, "network.start_bridge_handoff", {
    operationId,
    name: BRIDGE,
    member: CARD,
    consoleAcknowledged: true,
  });
  expect(started.error ?? "", "network.start_bridge_handoff").toBe("");
  expect(started.data).toMatchObject({
    backend: "netplan",
    state: "awaiting_confirmation",
  });
  const confirmed = await bridgeCall(page, "network.confirm_bridge_handoff", {
    operationId,
  });
  expect(confirmed.error ?? "", "network.confirm_bridge_handoff").toBe("");
  expect(confirmed.data).toMatchObject({ state: "confirmed" });
  expect(await addressHolder()).toBe(BRIDGE);
  // The handoff leaves the drop-in alone: it names the address, not a card.
  expect(await vmSsh("systemctl cat docker.service")).toBe(unitBefore);
  await signOut(page);
}

test("with the address there at boot, after LinuxIO's bridge handoff moved it to a bridge, the wait costs nothing", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await attachCard();
  if (fedora) {
    // The boot runs with the address on the card, as before a handoff.
    test.info().annotations.push({
      type: "issue",
      description:
        "the handoff: NetworkManager 1.58 refuses its checkpoint (DISCONNECT_NEW_DEVICES with a device list), docs/TODO/backlog.md",
    });
    // The container's port failed in the boot above (see the second test).
    await runContainer();
  } else {
    await handOff(page);
  }
  const holder = fedora ? CARD : BRIDGE;

  // A reboot keeps the card: the QEMU process stays.
  await rig(["reboot"]);
  await waitForDocker();

  expect(await addressHolder()).toBe(holder);
  if (!fedora) {
    expect(
      (
        await vmSsh(`basename "$(readlink /sys/class/net/${CARD}/master)"`)
      ).trim(),
    ).toBe(BRIDGE);
  }
  const wait = await cardWait();
  const start = await dockerStart();
  console.log(JSON.stringify({ activeAfter: start.active - start.began }));
  console.log(await blame());
  expect(wait).toMatchObject({ status: 0 });
  // An address the host holds when Docker starts costs no wait.
  expect(wait.seconds).toBeLessThanOrEqual(2);
  expect(start.active - start.began).toBeLessThan(30);
  await expectRunning();
});

test("switched off, the drop-in is gone", async ({ page }) => {
  test.setTimeout(120_000);
  const setting = await openSetting(page);
  await expect(setting.toggle).toBeChecked();

  await switchOff(page, setting);

  await vmSsh("sudo systemd-analyze verify docker.service 2>&1");
});
