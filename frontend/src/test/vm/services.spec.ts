import {
  expect,
  type Page,
  test,
  signIn,
  signOutIfSignedIn,
  vmSsh,
} from "./vm";

// The Services page drives the systemd.* unit routes: start, stop, restart,
// reload, enable, disable, mask, unmask and reset-failed, each by the button a
// person presses, with the result read from systemd on the VM.
//
// The units are two of the spec's own, linuxio-e2e-probe.service (sleeps, and
// writes a line to a file when it is reloaded) and linuxio-e2e-fail.service
// (exits at once). They live in /usr/local/lib/systemd/system and not in
// /etc/systemd/system, since systemd refuses to mask a unit whose file is
// there: the mask is a link of that name in the same folder. Both begin with
// "linuxio-", so the page asks before Stop, Restart, Disable and Mask, as it
// does for LinuxIO's own units. afterAll removes both, so a failed run leaves
// nothing behind.

const PROBE = "linuxio-e2e-probe.service";
const FAIL = "linuxio-e2e-fail.service";
const UNIT_DIR = "/usr/local/lib/systemd/system";
const RELOADS = "/run/linuxio-e2e-probe.reload";
const WAIT = { timeout: 20_000 };

const PROBE_UNIT = `[Unit]
Description=LinuxIO e2e probe

[Service]
Type=simple
ExecStart=/bin/sleep infinity
ExecReload=/bin/sh -c 'echo reloaded >> ${RELOADS}'

[Install]
WantedBy=multi-user.target
`;

const FAIL_UNIT = `[Unit]
Description=LinuxIO e2e failing probe

[Service]
Type=simple
ExecStart=/bin/false
`;

const GUARDED = new Set(["Stop", "Restart", "Disable", "Mask"]);

/** What systemctl prints for the unit; a non-zero exit is not an error here. */
const systemctl = async (args: string) =>
  (await vmSsh(`systemctl ${args} 2>&1; true`)).trim();
const active = (unit: string) => systemctl(`is-active ${unit}`);
const enabled = (unit: string) => systemctl(`is-enabled ${unit}`);
const loadState = (unit: string) =>
  systemctl(`show -p LoadState --value ${unit}`);
const mainPid = (unit: string) => systemctl(`show -p MainPID --value ${unit}`);
const reloads = async () =>
  Number((await vmSsh(`cat ${RELOADS} 2>/dev/null | wc -l`)).trim());

const install = (unit: string, text: string) =>
  vmSsh(`sudo tee ${UNIT_DIR}/${unit} >/dev/null`, text);

/** Finds the unit with the page's search and opens its card. */
async function openUnit(page: Page, unit: string) {
  await page.goto("/services");
  await page.getByRole("textbox", { name: "Search services…" }).fill(unit);
  // The card view lists a button for each unit, the table view a cell.
  await page
    .getByLabel(`Expand ${unit}`, { exact: true })
    .or(page.getByRole("cell", { name: unit, exact: true }))
    .click();
  await expect(
    page.getByRole("button", { name: `Collapse ${unit}`, exact: true }),
  ).toBeVisible(WAIT);
}

const action = (page: Page, verb: string, unit: string) =>
  page.getByRole("button", { name: `${verb} ${unit}`, exact: true });

/** Presses a verb's button, and answers the question a LinuxIO unit asks first. */
async function press(page: Page, verb: string, unit: string) {
  await action(page, verb, unit).click();
  if (!GUARDED.has(verb)) return;
  const dialog = page.getByRole("dialog", { name: `${verb} ${unit}?` });
  await dialog.getByRole("button", { name: verb, exact: true }).click();
  await expect(dialog).toBeHidden(WAIT);
}

test.beforeAll(async () => {
  await vmSsh(`sudo mkdir -p ${UNIT_DIR} && sudo rm -f ${RELOADS}`);
  await install(PROBE, PROBE_UNIT);
  await install(FAIL, FAIL_UNIT);
  await vmSsh(
    `command -v restorecon >/dev/null && sudo restorecon -R ${UNIT_DIR}; sudo systemctl daemon-reload`,
  );
  expect(await loadState(PROBE), "the probe unit is loaded").toBe("loaded");
  expect(await loadState(FAIL), "the failing unit is loaded").toBe("loaded");
});

test.afterAll(() =>
  vmSsh(
    [
      `sudo systemctl stop ${PROBE} ${FAIL}`,
      `sudo systemctl disable ${PROBE} ${FAIL}`,
      `sudo systemctl unmask ${PROBE} ${FAIL}`,
      `sudo rm -f ${UNIT_DIR}/${PROBE} ${UNIT_DIR}/${FAIL} /etc/systemd/system/${PROBE} /etc/systemd/system/${FAIL} ${RELOADS}`,
      "sudo systemctl daemon-reload",
      `sudo systemctl reset-failed ${PROBE} ${FAIL}`,
      "true",
    ].join("; "),
  ),
);
test.afterEach(({ page }) => signOutIfSignedIn(page));

test("starts the probe unit, restarts it into a new process and reloads it in place", async ({
  page,
}) => {
  expect(await active(PROBE)).toBe("inactive");
  await signIn(page);
  await openUnit(page, PROBE);

  await press(page, "Start", PROBE);
  await expect.poll(() => active(PROBE), WAIT).toBe("active");
  await expect(action(page, "Stop", PROBE)).toBeVisible(WAIT);
  const first = await mainPid(PROBE);
  expect(Number(first)).toBeGreaterThan(0);

  await press(page, "Restart", PROBE);
  await expect.poll(() => mainPid(PROBE), WAIT).not.toBe(first);
  expect(await active(PROBE)).toBe("active");
  const second = await mainPid(PROBE);
  expect(Number(second)).toBeGreaterThan(0);

  // A reload runs ExecReload and keeps the process.
  expect(await reloads()).toBe(0);
  await press(page, "Reload", PROBE);
  await expect.poll(reloads, WAIT).toBe(1);
  expect(await mainPid(PROBE)).toBe(second);
  expect(await active(PROBE)).toBe("active");
});

test("stops it, then turns its start at boot on and off", async ({ page }) => {
  expect(await active(PROBE)).toBe("active");
  expect(await enabled(PROBE)).toBe("disabled");
  await signIn(page);
  await openUnit(page, PROBE);

  await press(page, "Stop", PROBE);
  await expect.poll(() => active(PROBE), WAIT).toBe("inactive");
  await expect(action(page, "Start", PROBE)).toBeVisible(WAIT);
  await expect(action(page, "Restart", PROBE)).toBeDisabled();
  await expect(action(page, "Reload", PROBE)).toBeDisabled();

  await press(page, "Enable", PROBE);
  await expect.poll(() => enabled(PROBE), WAIT).toBe("enabled");
  await expect(action(page, "Disable", PROBE)).toBeVisible(WAIT);

  await press(page, "Disable", PROBE);
  await expect.poll(() => enabled(PROBE), WAIT).toBe("disabled");
  await expect(action(page, "Enable", PROBE)).toBeVisible(WAIT);
  expect(await active(PROBE)).toBe("inactive");
});

test("masks it, which turns Enable off, and unmasks it again", async ({
  page,
}) => {
  expect(await loadState(PROBE)).toBe("loaded");
  await signIn(page);
  await openUnit(page, PROBE);

  await press(page, "Mask", PROBE);
  await expect.poll(() => loadState(PROBE), WAIT).toBe("masked");
  expect(await enabled(PROBE)).toBe("masked");
  await expect(action(page, "Unmask", PROBE)).toBeVisible(WAIT);
  await expect(action(page, "Enable", PROBE)).toBeDisabled();
  await expect(action(page, "Mask", PROBE)).toHaveCount(0);

  await press(page, "Unmask", PROBE);
  await expect.poll(() => loadState(PROBE), WAIT).toBe("loaded");
  expect(await enabled(PROBE)).toBe("disabled");
  await expect(action(page, "Mask", PROBE)).toBeVisible(WAIT);
  await expect(action(page, "Enable", PROBE)).toBeEnabled();
});

test("clears the failed state of a unit that exited with an error", async ({
  page,
}) => {
  // A start that ends in failure is the point, so its exit status is ignored.
  await vmSsh(`sudo systemctl start ${FAIL}; true`);
  await expect.poll(() => active(FAIL), WAIT).toBe("failed");
  await signIn(page);
  await openUnit(page, FAIL);

  await press(page, "Reset", FAIL);
  await expect.poll(() => active(FAIL), WAIT).toBe("inactive");
  await expect(action(page, "Reset", FAIL)).toHaveCount(0, WAIT);
  await expect(action(page, "Start", FAIL)).toBeVisible();
});
