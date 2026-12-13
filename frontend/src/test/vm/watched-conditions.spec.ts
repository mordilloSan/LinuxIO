import {
  expect,
  type Page,
  test,
  bridgeCall,
  signIn,
  signOutIfSignedIn,
  vmSsh,
} from "./vm";

// docs/watched-conditions.md: linuxio-worker check, run by the unit the
// package installs, raises an alert for a filesystem that is full and for a
// unit that failed, clears each when the condition is gone, and neither runs
// a check that is switched off nor keeps its alerts.

const IMAGE = "/var/tmp/e2e-check.img";
const MOUNT = "/mnt/e2e-check";
const UNIT = "e2e-check-fail.service";
const STATE = "/var/lib/linuxio/checks.json";
const FULL = `${MOUNT} is 95% full`;
// A btrfs pool is watched as one filesystem under its UUID.
const POOL_IMAGE = "/var/tmp/e2e-check-pool.img";
const POOL_MOUNT = "/mnt/e2e-check-pool";
const POOL_FULL = `${POOL_MOUNT} is 95% full`;
const FAILED = `${UNIT} failed`;

interface Alert {
  id: string;
  link?: string;
  severity: string;
  title: string;
}

/**
 * Runs every check now, as the timer would once each is due: the state file
 * holds when each last ran, and the service waits for the run to end. A run
 * the timer started is stopped first, since it read the host as it was.
 */
const runChecks = () =>
  vmSsh(
    `sudo systemctl stop linuxio-check.service; sudo rm -f ${STATE} && sudo systemctl start linuxio-check.service`,
  );

/** The host alerts the signed-in session's bell lists, by title. */
async function hostAlerts(page: Page): Promise<Map<string, Alert>> {
  const answer = await bridgeCall(page, "alerts.list", {});
  expect(answer.status, answer.error).toBe("ok");
  const { alerts } = answer.data as { alerts: Alert[] };
  return new Map(
    alerts
      .filter((alert) => alert.id.startsWith("host/"))
      .map((alert) => [alert.title, alert]),
  );
}

const cleanUp = () =>
  vmSsh(
    `sudo umount ${MOUNT} ${POOL_MOUNT} 2>/dev/null; sudo rm -rf ${IMAGE} ${MOUNT} ${POOL_IMAGE} ${POOL_MOUNT}; sudo systemctl reset-failed ${UNIT} 2>/dev/null; true`,
  );

/**
 * Switches a watched condition on the Notifications tab and saves. One that
 * is already as wanted is left: Save is held while nothing changed.
 */
async function setWatched(page: Page, name: string, on: boolean) {
  await page.goto("/settings?tab=notifications");
  const card = page.getByRole("region", { name: "Watched conditions" });
  const condition = card.getByRole("checkbox", { name });
  if ((await condition.isChecked()) === on) return;
  await condition.setChecked(on, { force: true });
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Notification settings saved")).toBeVisible({
    timeout: 20_000,
  });
}

test.beforeAll(cleanUp);
test.afterAll(cleanUp);
test.afterEach(({ page }) => signOutIfSignedIn(page));

test("the package runs the checks on a timer", async () => {
  expect(
    await vmSsh(
      "systemctl is-enabled linuxio-check.timer; systemctl is-active linuxio-check.timer",
    ),
  ).toBe("enabled\nactive\n");
  // A run as the unit starts it ends well on a host with nothing wrong.
  await runChecks();
  expect(
    await vmSsh("systemctl show -p Result --value linuxio-check.service"),
  ).toBe("success\n");
  expect(await vmSsh(`sudo stat -c '%U:%G %a' ${STATE}`)).toBe(
    "root:root 600\n",
  );
});

test("a full filesystem and a failed unit are raised, switched off and cleared", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await vmSsh(
    `sudo truncate -s 64M ${IMAGE} && sudo mkfs.ext4 -q -F ${IMAGE} && sudo mkdir -p ${MOUNT} && sudo mount -o loop ${IMAGE} ${MOUNT}`,
  );
  await vmSsh(
    `sudo truncate -s 300M ${POOL_IMAGE} && sudo mkfs.btrfs -q -f ${POOL_IMAGE} && sudo mkdir -p ${POOL_MOUNT} && sudo mount -o loop ${POOL_IMAGE} ${POOL_MOUNT}`,
  );
  // dd ends with "No space left on device", which is the point.
  await vmSsh(
    `sudo dd if=/dev/zero of=${MOUNT}/fill bs=1M status=none 2>/dev/null; sudo dd if=/dev/zero of=${POOL_MOUNT}/fill bs=1M status=none 2>/dev/null; sync; sudo systemd-run --quiet --unit=${UNIT} /bin/false; true`,
  );
  await signIn(page);

  try {
    await runChecks();
    let alerts = await hostAlerts(page);
    expect(alerts.get(FULL), [...alerts.keys()].join(", ")).toMatchObject({
      severity: "error",
    });
    expect(alerts.get(FAILED), [...alerts.keys()].join(", ")).toMatchObject({
      severity: "warning",
    });
    expect(alerts.get(POOL_FULL), [...alerts.keys()].join(", ")).toMatchObject({
      severity: "error",
      id: expect.stringMatching(/^host\/filesystem\.[0-9a-f-]{36}$/),
      link: expect.stringMatching(/^\/storage\?pool=[0-9a-f-]{36}$/),
    });

    // Switched off, the check is not run and its alert goes; the other stays.
    await setWatched(page, "Filesystem nearly full", false);
    await runChecks();
    alerts = await hostAlerts(page);
    expect(alerts.has(FULL), "the alert of a check switched off").toBe(false);
    expect(alerts.has(FAILED)).toBe(true);

    // Switched on again it is raised again, and both clear with their cause.
    await setWatched(page, "Filesystem nearly full", true);
    await runChecks();
    expect((await hostAlerts(page)).has(FULL)).toBe(true);
    await cleanUp();
    await runChecks();
    alerts = await hostAlerts(page);
    expect(alerts.has(FULL), "after the filesystem was unmounted").toBe(false);
    expect(alerts.has(POOL_FULL), "after the pool was unmounted").toBe(false);
    expect(alerts.has(FAILED), "after the unit was reset").toBe(false);
  } finally {
    await setWatched(page, "Filesystem nearly full", true);
  }
});

test("a session whose bridge was killed leaves no failed unit and no alert", async ({
  page,
}) => {
  await signIn(page);
  const sessions = () =>
    vmSsh(
      "systemctl list-units --all --plain --no-legend 'linuxio-auth@*' | wc -l",
    );
  expect(Number(await sessions())).toBeGreaterThan(0);
  const since = (await vmSsh("date +%s")).trim();
  // The bridge is the child of its sign-in unit's main process; killed, the
  // unit ends with its status, which systemd counts as a failure. A unit
  // with no main process answers 0.
  await vmSsh(
    "for pid in $(systemctl show -p MainPID --value 'linuxio-auth@*'); do [ $pid -gt 0 ] && sudo pkill -KILL -P $pid; done; true",
  );
  await expect.poll(sessions).toBe("0\n");
  expect(
    Number(
      await vmSsh(
        `sudo journalctl --since @${since} --no-pager -u 'linuxio-auth@*' | grep -c 'Failed with result' || true`,
      ),
    ),
    "the unit of the killed bridge failed",
  ).toBeGreaterThan(0);

  await runChecks();
  await signIn(page);
  const titles = [...(await hostAlerts(page)).keys()];
  expect(titles.filter((title) => title.includes("linuxio-auth@"))).toEqual([]);
});
