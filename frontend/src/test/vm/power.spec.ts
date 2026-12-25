// The Power tab of the Settings page, which works TuneD over its D-Bus
// interface (backend/bridge/handlers/power), read on the VM itself with
// tuned-adm and systemctl. The test VMs have no TuneD, and the tab shows only
// where it is installed, so the file installs the distribution's package and
// stops its service: installed and stopped is where the page offers Start.
// What it presses: Start TuneD on a stopped service, Apply on another
// profile, Turn Off, which ends the tunings and leaves the daemon running,
// and Start TuneD again, which has no profile to start with and takes the
// recommended one. The package goes again when the file ends, with the
// sysctls TuneD set (memory-swap.spec.ts reads vm.swappiness).
import {
  expect,
  test,
  type Page,
  signIn,
  signOutIfSignedIn,
  stopAptRuns,
  vmDistro,
  vmSsh,
} from "./vm";

const UNIT = "tuned.service";
// Left while the package is this file's, so that a run cut short is cleaned
// up by the next one.
const INSTALLED = "/var/tmp/e2e-power-installed";
const WAIT = { timeout: 30_000 };

const INSTALL =
  vmDistro === "fedora"
    ? "dnf install -y -q tuned >/dev/null"
    : "env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 tuned >/dev/null";
const REMOVE =
  vmDistro === "fedora"
    ? "dnf remove -y -q tuned >/dev/null"
    : "env DEBIAN_FRONTEND=noninteractive apt-get purge -y -qq --autoremove -o DPkg::Lock::Timeout=600 tuned >/dev/null";

const unitIs = async (what: "is-active" | "is-enabled") =>
  (await vmSsh(`systemctl ${what} ${UNIT} || true`)).trim();

/** TuneD's active profile as tuned-adm reports it; "" with the tunings off. */
const activeProfile = async () =>
  /^Current active profile: (\S+)$/m.exec(
    await vmSsh("sudo tuned-adm active 2>&1 || true"),
  )?.[1] ?? "";

const powerButton = (page: Page, name: "Start TuneD" | "Turn Off TuneD") =>
  page.getByRole("button", { name, exact: true });

/** The value the status card shows beside label. */
const metric = (page: Page, label: string) =>
  page
    .locator(".power-settings-metric")
    .filter({ hasText: label })
    .locator(".power-settings-metric__value");

async function openPower(page: Page) {
  await signIn(page);
  await page.goto("/settings?tab=power");
  await expect(page.getByRole("heading", { name: "TuneD Status" })).toBeVisible(
    WAIT,
  );
}

test.beforeAll(async () => {
  test.setTimeout(900_000);
  await stopAptRuns();
  await vmSsh(
    "sudo bash -s",
    `set -e
if ! command -v tuned-adm >/dev/null; then
  touch ${INSTALLED}
  ${INSTALL}
fi
systemctl stop ${UNIT}
`,
  );
});
test.afterAll(async () => {
  await vmSsh(
    "sudo bash -s",
    `set -e
[ ! -e ${INSTALLED} ] || ${REMOVE}
rm -f ${INSTALLED}
`,
  );
});
test.afterEach(({ page }) => signOutIfSignedIn(page));

test("Start TuneD starts the stopped service, and Apply switches its profile", async ({
  page,
}) => {
  expect(await unitIs("is-active")).toBe("inactive");
  await openPower(page);
  await expect(page.getByText("Stopped", { exact: true })).toBeVisible();

  await powerButton(page, "Start TuneD").click();
  await expect(page.getByText("TuneD started")).toBeVisible(WAIT);
  expect(await unitIs("is-active")).toBe("active");
  const started = await activeProfile();
  expect(started, "TuneD runs a profile").not.toBe("");
  await expect(page.getByText("Running", { exact: true })).toBeVisible();
  await expect(metric(page, "Active profile")).toHaveText(started);

  const other = started === "balanced" ? "powersave" : "balanced";
  await page.locator(".power-settings").getByRole("combobox").click();
  await page
    .getByRole("option")
    .filter({ has: page.getByText(other, { exact: true }) })
    .click();
  await page.getByRole("button", { name: "Apply", exact: true }).click();
  await expect(page.getByText("Power profile applied")).toBeVisible(WAIT);
  expect(await activeProfile()).toBe(other);
  await expect(metric(page, "Active profile")).toHaveText(other);
  await expect(
    page.getByRole("button", { name: "Applied", exact: true }),
  ).toBeDisabled();
});

test("Turn Off ends the tunings and leaves the daemon, and Start TuneD takes the recommended profile", async ({
  page,
}) => {
  await vmSsh(`sudo systemctl start ${UNIT}`);
  const enabled = await unitIs("is-enabled");
  await openPower(page);
  const recommended = (await metric(page, "Recommended").innerText()).trim();

  await powerButton(page, "Turn Off TuneD").click();
  await expect(page.getByText("TuneD tunings disabled")).toBeVisible(WAIT);
  expect(await activeProfile()).toBe("");
  // Only the tunings are off: the daemon and its unit are as they were.
  expect(await unitIs("is-active")).toBe("active");
  expect(await unitIs("is-enabled")).toBe(enabled);
  await expect(page.getByText("Stopped", { exact: true })).toBeVisible();
  await expect(metric(page, "Active profile")).toHaveText("None");

  await powerButton(page, "Start TuneD").click();
  await expect(page.getByText("TuneD started")).toBeVisible(WAIT);
  expect(await activeProfile()).toBe(recommended);
  await expect(page.getByText("Running", { exact: true })).toBeVisible();
});
