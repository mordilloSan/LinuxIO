// Two tabs of the Settings page, read on the VM itself. General: the Theme
// mode control, whose choice is in the user's ui.yaml
// (docs/config-storage.md). Monitoring (docs/monitoring.md): a collector
// setting, which the daemon writes to its config file and applies as it
// runs, and a listener, which serves only after Restart agent restarted the
// daemon. Everything goes back as it was through the same controls, and the
// daemon's file at the end, since a save writes its lists in another style.
import {
  expect,
  test,
  type Page,
  activeSince,
  bridgeCall,
  signIn,
  signOutIfSignedIn,
  vmSsh,
} from "./vm";

const UNIT = "linuxio-monitoring.service";
const CONFIG = "/etc/linuxio/monitoring/config.yaml";
const KEPT = "/var/tmp/e2e-settings-monitoring.yaml";
// What Add listener fills in by itself: the name "monitor" on this port.
const PORT = 45876;
const NO_LISTENER = /^listeners: \[\]$/m;
const WAIT = { timeout: 30_000 };
// The daemon answers again only after a first full collection.
const RESTART = { timeout: 90_000 };

const configFile = () => vmSsh(`sudo cat ${CONFIG}`);

/** The user's saved theme. The file holds only what differs from the defaults. */
const savedTheme = async () =>
  /^theme: "?(\w+)"?$/m.exec(
    await vmSsh("cat ~/.config/linuxio/ui.yaml"),
  )?.[1] ?? "DARK";

/** What the running daemon says of itself, over its control socket. */
async function daemonStatus(page: Page) {
  const answer = await bridgeCall(page, "monitoring.get_status", {});
  expect(answer.status, answer.error).toBe("ok");
  return answer.data as { collector_interval: string };
}

const listening = async () =>
  (await vmSsh(`ss -ltnH 'sport = :${PORT}' | wc -l`)).trim() !== "0";

const save = (page: Page) =>
  page.getByRole("button", { name: "Save", exact: true }).click();

// The file as the tests found it, kept once (a worker started again after a
// failure runs beforeAll again), and put back if a test left it changed.
test.beforeAll(async () => {
  await vmSsh(`sudo sh -c '[ -e ${KEPT} ] || cp -a ${CONFIG} ${KEPT}'`);
});
test.afterAll(async () => {
  await vmSsh(
    `sudo sh -c 'cmp -s ${KEPT} ${CONFIG} || { cp -a ${KEPT} ${CONFIG} && systemctl restart ${UNIT}; }; rm -f ${KEPT}'`,
  );
});
test.afterEach(({ page }) => signOutIfSignedIn(page));

test("Theme mode is saved in the user's ui.yaml and read from it", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/settings");
  const light = page.getByRole("tab", { name: "Light", exact: true });
  const dark = page.getByRole("tab", { name: "Dark", exact: true });
  await expect(dark).toBeVisible(WAIT);
  const wasDark = (await dark.getAttribute("aria-selected")) === "true";
  const [own, ownValue, other, otherValue] = wasDark
    ? [dark, "DARK", light, "LIGHT"]
    : [light, "LIGHT", dark, "DARK"];

  await other.click();
  await expect
    .poll(savedTheme, { message: "theme in ui.yaml" })
    .toBe(otherValue);
  await page.reload();
  await expect(other).toHaveAttribute("aria-selected", "true", WAIT);

  await own.click();
  await expect.poll(savedTheme, { message: "theme in ui.yaml" }).toBe(ownValue);
});

test("a collector setting is written to the daemon's file and applied without a restart", async ({
  page,
}) => {
  const since = await activeSince(UNIT);
  await signIn(page);
  await page.goto("/settings?tab=monitoring");
  const interval = page.getByRole("textbox", { name: "Collector interval" });
  await expect(interval).toHaveValue("1m", WAIT);
  expect(await configFile()).toMatch(/^ +interval: 1m0s$/m);

  await interval.fill("2m");
  await save(page);
  await expect(page.getByText("Monitoring settings saved")).toBeVisible(WAIT);
  expect(await configFile()).toMatch(/^ +interval: 2m0s$/m);
  expect((await daemonStatus(page)).collector_interval).toBe("2m0s");

  await interval.fill("1m");
  await save(page);
  await expect
    .poll(configFile, { message: "the interval as it was", ...WAIT })
    .toMatch(/^ +interval: 1m0s$/m);
  expect((await daemonStatus(page)).collector_interval).toBe("1m0s");
  expect(await activeSince(UNIT), "the daemon was not restarted").toBe(since);
});

test("a listener serves once Restart agent restarted the daemon, and is gone the same way", async ({
  page,
}) => {
  test.setTimeout(300_000);
  expect(await configFile()).toMatch(NO_LISTENER);
  expect(await listening()).toBe(false);
  await signIn(page);
  await page.goto("/settings?tab=monitoring");
  const restart = page.getByRole("button", { name: "Restart agent" });

  await page.getByRole("button", { name: "Add listener" }).click();
  await save(page);
  await expect(page.getByText("Monitoring settings saved")).toBeVisible(WAIT);
  expect(await configFile()).toMatch(
    new RegExp(`^\\s*-? *address: ["']?:${PORT}["']?$`, "m"),
  );
  // Saved is not served: a listener is opened at the daemon's start.
  expect(await listening()).toBe(false);
  let since = await activeSince(UNIT);
  await restart.click();
  // The page reports the restart once the new daemon answers. On a busy VM
  // it has said the restart failed although the unit had started again: the
  // wait for the daemon gives up on a connection that closes without an
  // answer (docs/TODO/backlog.md, Visible bugs). So either report ends the
  // wait, and the restart itself is read on the VM.
  await expect(
    page.getByText(
      /^(linuxio-monitoring restarted|Failed to restart linuxio-monitoring)/,
    ),
  ).toBeVisible(RESTART);
  expect(await activeSince(UNIT)).toBeGreaterThan(since);
  await expect
    .poll(listening, { message: `port ${PORT} is open`, ...RESTART })
    .toBe(true);
  const meta = await vmSsh(
    `python3 -I -c 'import urllib.request; print(urllib.request.urlopen("http://127.0.0.1:${PORT}/api/v1/meta", timeout=10).read().decode())'`,
  );
  expect(JSON.parse(meta)).toHaveProperty("version");

  // The toasts of the first round may still show, and the notice stays
  // after a restart reported as failed, so this one is followed on the VM.
  await page.getByRole("button", { name: "Remove listener" }).click();
  await save(page);
  await expect
    .poll(configFile, { message: "the listener is gone", ...WAIT })
    .toMatch(NO_LISTENER);
  since = await activeSince(UNIT);
  await restart.click();
  await expect
    .poll(() => activeSince(UNIT), {
      message: `${UNIT} started again`,
      ...RESTART,
    })
    .toBeGreaterThan(since);
  expect(await listening()).toBe(false);
  // The daemon answers again before the file's clean-up looks at it.
  await expect
    .poll(
      async () => (await bridgeCall(page, "monitoring.get_status", {})).status,
      { message: "the restarted daemon answers", ...RESTART },
    )
    .toBe("ok");
});
