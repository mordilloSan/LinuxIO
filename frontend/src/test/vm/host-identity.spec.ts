import { expect, test, signIn, signOutIfSignedIn, vmSsh } from "./vm";
import type { Locator, Page } from "./vm";

// The dashboard's Hostname and Date / Time rows, used the way a person does:
// hostname.set_hostname, datetime.set_timezone, datetime.set_ntp,
// datetime.set_ntp_servers and datetime.set_server_time, each checked on the
// VM itself. The hostname, time zone, NTP state and NTP server files are
// remembered in beforeAll and put back over SSH in afterAll. The manual time
// is a few minutes ahead and never behind; afterAll sets the clock to where
// it would be had nothing moved it, whatever the time service does.

const HOSTNAME = `e2e-host-${Date.now().toString(36)}`;
const NTP_SERVER = "ntp.e2e.example";
const MODE_AUTO = "Automatically (NTP)";
const MODE_CUSTOM = "Automatically using specific NTP servers";
const MODE_MANUAL = "Manually";
// What SetHostnameDialog accepts; a fully qualified original is put back by
// afterAll alone.
const PAGE_HOSTNAME = /^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/;
// Where LinuxIO writes the servers: timesyncd.conf.d on timesyncd; on chrony
// the main file (inline block), sources.d or chrony.d, by what its main file
// includes. Searched all together, so the test does not name the service.
const NTP_FILES =
  "/etc/systemd/timesyncd.conf.d /etc/chrony.conf /etc/chrony /etc/chrony.d";
const NTP_BACKUP = "/tmp/e2e-host-identity-ntp.tar";

let originalHostname = "";
let originalTimezone = "";
let originalNtp = "";
let canNtp = false;
let hasServerBackend = false;
// The VM's clock and the runner's, read together, to put the clock back.
let vmEpochAtStart = 0;
let runnerAtStart = 0;
let clockMoved = false;

const timedate = async (property: string) =>
  (await vmSsh(`timedatectl show -p ${property} --value`)).trim();
const staticHostname = async () => (await vmSsh("hostnamectl --static")).trim();
const vmEpoch = async () => Number((await vmSsh("date +%s")).trim());
/** The files holding server, which no file does when the answer is empty. */
const filesWithServer = async (server: string) =>
  (await vmSsh(`sudo grep -rIsl -- '${server}' ${NTP_FILES}; true`)).trim();

test.beforeAll(async () => {
  originalHostname = await staticHostname();
  originalTimezone = await timedate("Timezone");
  originalNtp = await timedate("NTP");
  canNtp = (await timedate("CanNTP")) === "yes";
  // The same files the handler looks for to pick timesyncd or chrony.
  hasServerBackend =
    (
      await vmSsh(
        "ls /etc/chrony.conf /etc/chrony/chrony.conf /etc/systemd/timesyncd.conf 2>/dev/null; true",
      )
    ).trim() !== "";
  await vmSsh(
    `sudo rm -f ${NTP_BACKUP}; sudo tar -C / -cf ${NTP_BACKUP} --ignore-failed-read etc/chrony.conf etc/chrony etc/chrony.d etc/systemd/timesyncd.conf.d etc/systemd/timesyncd.conf 2>/dev/null; true`,
  );
  vmEpochAtStart = await vmEpoch();
  runnerAtStart = Date.now();
});

test.afterAll(async () => {
  const elapsed = Math.floor((Date.now() - runnerAtStart) / 1000);
  // The clock first, so what follows is stamped right; a step that fails
  // must not keep the next from running, hence the semicolons.
  const clock = clockMoved ? `sudo date -s @${vmEpochAtStart + elapsed}; ` : "";
  await vmSsh(
    [
      clock,
      `sudo rm -f /etc/systemd/timesyncd.conf.d/linuxio.conf /etc/chrony/sources.d/linuxio.sources /etc/chrony.d/linuxio.conf; `,
      `[ ! -f ${NTP_BACKUP} ] || sudo tar -C / -xf ${NTP_BACKUP}; sudo rm -f ${NTP_BACKUP}; `,
      // Whichever time service the VM has; a unit it lacks is no failure.
      `sudo systemctl try-restart systemd-timesyncd.service chronyd.service chrony.service; `,
      canNtp
        ? `sudo timedatectl set-ntp ${originalNtp === "yes" ? "true" : "false"}; `
        : "",
      `sudo timedatectl set-timezone '${originalTimezone}'; `,
      `sudo hostnamectl --static set-hostname '${originalHostname}'; `,
      "true",
    ].join(""),
  );
});
test.afterEach(({ page }) => signOutIfSignedIn(page));

async function openDialog(page: Page, row: string, title: string) {
  await page.goto("/");
  await page.getByRole("button", { name: `Edit ${row}`, exact: true }).click();
  const dialog = page.getByRole("dialog", { name: title });
  await expect(dialog).toBeVisible();
  return dialog;
}

/** Opens Date & Time Settings once its five reads are in. */
async function openDateTime(page: Page) {
  const dialog = await openDialog(page, "Date / Time", "Date & Time Settings");
  await expect(
    dialog.getByRole("combobox", { name: "Set time" }),
  ).toBeVisible();
  return dialog;
}

/** Types into a list field and picks the option of that exact name. */
async function pick(page: Page, field: Locator, text: string) {
  await field.fill(text);
  await page.getByRole("option", { name: text, exact: true }).click();
  await expect(field).toHaveValue(text);
}

async function save(dialog: Locator) {
  await dialog.getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog).toBeHidden({ timeout: 20_000 });
}

test("a new hostname set from the dashboard is the host's, and the old one can be set back", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await signIn(page);

  const dialog = await openDialog(page, "Hostname", "Set Hostname");
  await dialog.getByLabel("Hostname", { exact: true }).fill(HOSTNAME);
  await save(dialog);
  await expect.poll(staticHostname, { timeout: 30_000 }).toBe(HOSTNAME);

  await page.reload();
  await expect(
    page.getByRole("button", { name: "Edit Hostname", exact: true }),
  ).toContainText(HOSTNAME);

  if (PAGE_HOSTNAME.test(originalHostname)) {
    const back = await openDialog(page, "Hostname", "Set Hostname");
    await back.getByLabel("Hostname", { exact: true }).fill(originalHostname);
    await save(back);
    await expect
      .poll(staticHostname, { timeout: 30_000 })
      .toBe(originalHostname);
  }
});

test("a time zone chosen on the dashboard is the host's time zone", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await signIn(page);
  const zone =
    originalTimezone === "Pacific/Auckland"
      ? "Europe/Lisbon"
      : "Pacific/Auckland";

  const dialog = await openDateTime(page);
  await pick(page, dialog.getByRole("combobox", { name: "Time zone" }), zone);
  await save(dialog);
  await expect.poll(() => timedate("Timezone")).toBe(zone);

  // The dialog reads it back from the host.
  const again = await openDateTime(page);
  await expect(again.getByRole("combobox", { name: "Time zone" })).toHaveValue(
    zone,
  );
});

test("specific NTP servers chosen on the dashboard reach the time service's file, and automatic removes them", async ({
  page,
}) => {
  test.setTimeout(180_000);
  test.skip(!canNtp, "the VM's time service cannot do NTP (CanNTP=no)");
  test.skip(
    !hasServerBackend,
    "no timesyncd or chrony configuration: the page has no server list to write",
  );
  await signIn(page);

  const dialog = await openDateTime(page);
  await pick(
    page,
    dialog.getByRole("combobox", { name: "Set time" }),
    MODE_CUSTOM,
  );
  await dialog
    .getByRole("textbox", { name: "NTP server", exact: true })
    .fill(NTP_SERVER);
  await save(dialog);
  await expect.poll(() => timedate("NTP"), { timeout: 30_000 }).toBe("yes");
  await expect
    .poll(() => filesWithServer(NTP_SERVER), { timeout: 30_000 })
    .not.toBe("");

  const again = await openDateTime(page);
  await expect(again.getByRole("combobox", { name: "Set time" })).toHaveValue(
    MODE_CUSTOM,
  );
  await expect(
    again.getByRole("textbox", { name: "NTP server", exact: true }),
  ).toHaveValue(NTP_SERVER);

  await pick(
    page,
    again.getByRole("combobox", { name: "Set time" }),
    MODE_AUTO,
  );
  await save(again);
  await expect
    .poll(() => filesWithServer(NTP_SERVER), { timeout: 30_000 })
    .toBe("");
  expect(await timedate("NTP")).toBe("yes");
});

test("turning NTP off and entering a time a few minutes ahead sets the clock, and automatic turns NTP back on", async ({
  page,
}) => {
  test.setTimeout(240_000);
  test.skip(!canNtp, "the VM's time service cannot do NTP (CanNTP=no)");
  await signIn(page);

  // Three minutes ahead, to the minute the field takes; never behind.
  const asked = Math.floor(((await vmEpoch()) + 180) / 60) * 60;
  // The field takes the browser's local time.
  const local = await page.evaluate((epoch) => {
    const d = new Date(epoch * 1000);
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }, asked);

  const dialog = await openDateTime(page);
  await pick(
    page,
    dialog.getByRole("combobox", { name: "Set time" }),
    MODE_MANUAL,
  );
  await dialog.getByLabel("Date & Time", { exact: true }).fill(local);
  clockMoved = true; // afterAll puts the clock back from here on
  await save(dialog);

  await expect.poll(() => timedate("NTP"), { timeout: 30_000 }).toBe("no");
  await expect
    .poll(async () => Math.abs((await vmEpoch()) - asked), { timeout: 30_000 })
    .toBeLessThan(60);

  const back = await openDateTime(page);
  await pick(page, back.getByRole("combobox", { name: "Set time" }), MODE_AUTO);
  await save(back);
  await expect.poll(() => timedate("NTP"), { timeout: 30_000 }).toBe("yes");
});
