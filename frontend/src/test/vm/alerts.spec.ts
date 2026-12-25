// What a person does about an alert (docs/alerts.md): the bell's dismiss, the
// Notifications tab's Send test, and the two notices of the dashboard's
// System Health card that are dismissed for one user, failed sign-ins and an
// unclean shutdown. Each is raised for real (a unit that failed, a listener
// in the VM, wrong passwords on the sign-in page, a power cut) and its result
// is read on the VM: alerts.json, what the listener received, and the user's
// config.yaml. The notification settings and the user's config go back as
// they were; the VM stays booted after a power cut.
import {
  expect,
  test,
  type Page,
  activeSince,
  bridgeCall,
  openTray,
  rig,
  signIn,
  signOutIfSignedIn,
  stopAptRuns,
  vmDistro,
  vmSsh,
} from "./vm";

const USER = process.env.LINUXIO_VM_USER ?? "";
// Made up here, and no account's password.
const WRONG_PASSWORD = "e2e-alerts-not-the-password";
const UNIT = "e2e-alerts-fail.service";
const FAILED = `${UNIT} failed`;
const ALERTS = "/var/lib/linuxio/alerts.json";
const NOTIFICATIONS = "/var/lib/linuxio/notifications.json";
const CHECKS = "/var/lib/linuxio/checks.json";
const USER_CONFIG = ".config/linuxio/config.yaml";
const KEPT = "/var/tmp/e2e-alerts-kept";
const HOOK_UNIT = "e2e-alerts-hook.service";
const HOOK_SCRIPT = "/var/tmp/e2e-alerts-hook.py";
const HOOK_RECORD = "/var/tmp/e2e-alerts-hook.jsonl";
/** The listener runs in the VM and the URL is a loopback one: nothing leaves the VM. */
const HOOK_PORT = 18090;
const HOOK_URL = `http://127.0.0.1:${HOOK_PORT}/hook`;
const WAIT = { timeout: 30_000 };
/** A btmp record, struct utmp, on the three distributions (x86-64). */
const BTMP_RECORD = 384;

const root = (script: string) => vmSsh("sudo bash -s", script);

// The two files the tests change, kept once: a worker started again after a
// failure runs beforeAll again, and would keep the changed ones.
const FILES = String.raw`set -- ${NOTIFICATIONS} "$(getent passwd "$SUDO_USER" | cut -d: -f6)/${USER_CONFIG}"`;

// The listener records the body of each POST as one line.
const SETUP = String.raw`
set -e
${FILES}
if [ ! -d ${KEPT} ]; then
  mkdir ${KEPT}
  for f; do [ ! -e "$f" ] || cp -a "$f" ${KEPT}/; done
fi
cat > ${HOOK_SCRIPT} <<'EOF'
import http.server, sys


class Hook(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        with open(sys.argv[1], "ab") as record:
            record.write(body.replace(b"\n", b" ") + b"\n")
        self.send_response(204)
        self.end_headers()

    def log_message(self, *args):
        pass


http.server.HTTPServer(("127.0.0.1", ${HOOK_PORT}), Hook).serve_forever()
EOF
systemctl stop ${HOOK_UNIT} 2>/dev/null || true
rm -f ${HOOK_RECORD}
systemd-run --quiet --collect --unit=${HOOK_UNIT} python3 -I ${HOOK_SCRIPT} ${HOOK_RECORD}
for _ in $(seq 50); do ss -ltn | grep -q ':${HOOK_PORT} ' && exit 0; sleep 0.2; done
echo "the webhook listener did not start" >&2
exit 1
`;

const CLEAN = String.raw`
${FILES}
systemctl stop ${HOOK_UNIT} 2>/dev/null
systemctl reset-failed ${UNIT} 2>/dev/null
if [ -d ${KEPT} ]; then
  for f; do
    kept=${KEPT}/$(basename "$f")
    if [ -e "$kept" ]; then mv "$kept" "$f"; else rm -f "$f"; fi
  done
fi
[ ! -e ${KEPT}/wtmpdb ] ||
  env DEBIAN_FRONTEND=noninteractive apt-get purge -y -qq -o DPkg::Lock::Timeout=600 wtmpdb >/dev/null
rm -rf ${KEPT} ${HOOK_SCRIPT} ${HOOK_RECORD}
true
`;

// LinuxIO reads the boot before this one from wtmpdb or, without it, from
// /var/log/wtmp. Fedora's systemd writes boots to wtmp. Ubuntu 26.04's and
// Debian 13's write none, and neither installs wtmpdb, so there the notice
// never shows until wtmpdb is installed (docs/TODO/backlog.md, Visible bugs).
// The install enables the unit that records each boot; starting it records
// this one. wtmpdb goes again in CLEAN, since LinuxIO then reads logins from
// it too.
const RECORD_BOOTS = String.raw`
set -e
if ! command -v wtmpdb >/dev/null; then
  touch ${KEPT}/wtmpdb
  env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 wtmpdb >/dev/null
fi
systemctl start wtmpdb-update-boot.service
`;

/** Runs every check now and waits for the run to end, as in watched-conditions.spec.ts. */
const runChecks = () =>
  vmSsh(
    `sudo systemctl stop linuxio-check.service; sudo rm -f ${CHECKS} && sudo systemctl start linuxio-check.service`,
  );

/** The stored alert with this title, dismissed or not; null when there is none. */
async function storedAlertTitled(title: string) {
  const out = await vmSsh(
    `sudo jq -c --arg t '${title}' '[.alerts[] | select(.title == $t)][0]' ${ALERTS}`,
  );
  return JSON.parse(out) as { severity: string; dismissed_at?: string } | null;
}

interface Health {
  failedLoginAlert?: { id: string; count: number } | null;
  uncleanShutdown?: boolean;
  uncleanShutdownBootId?: string | null;
}

/** What the dashboard's card is given. */
async function health(page: Page) {
  const answer = await bridgeCall(page, "system.get_health_summary", {});
  expect(answer.status, answer.error).toBe("ok");
  return answer.data as Health;
}

/** The dismissals in the user's own config file, as the bridge wrote them. */
async function dismissal(key: string) {
  const text = await vmSsh(`cat ~/${USER_CONFIG}`);
  return new RegExp(`^\\s+${key}: "?([^"\\n]+)"?$`, "m").exec(text)?.[1];
}

async function failToSignIn(page: Page) {
  await page.goto("/sign-in");
  await page.locator('input[autocomplete="username"]').fill(USER);
  await page
    .locator('input[autocomplete="current-password"]')
    .fill(WRONG_PASSWORD);
  const answer = page.waitForResponse((response) =>
    response.url().endsWith("/auth/login"),
  );
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  expect((await answer).status()).toBe(401);
}

test.beforeAll(async () => {
  await root(SETUP);
});
test.afterAll(async () => {
  test.setTimeout(180_000);
  await root(CLEAN);
  // With the unit reset, this run takes its alert away.
  await runChecks();
});
test.afterEach(({ page }) => signOutIfSignedIn(page));

test("an alert dismissed in the bell stays dismissed while its cause lasts", async ({
  page,
}) => {
  test.setTimeout(120_000);
  // The unit is left failed, which linuxio-worker check reports.
  await vmSsh(`sudo systemd-run --quiet --unit=${UNIT} /bin/false; true`);
  await runChecks();
  const raised = await storedAlertTitled(FAILED);
  expect(raised).toMatchObject({ severity: "warning" });
  expect(raised?.dismissed_at ?? null).toBeNull();

  await signIn(page);
  const line = (await openTray(page))
    .getByRole("listitem")
    .filter({ hasText: FAILED });
  await expect(line).toBeVisible(WAIT);
  await line.getByRole("button", { name: "Dismiss alert" }).click();
  await expect(line).toHaveCount(0);
  await expect
    .poll(async () => (await storedAlertTitled(FAILED))?.dismissed_at, {
      message: "the dismissal in alerts.json",
    })
    .toBeTruthy();

  // The unit is still failed: the next run sees the same occurrence, which
  // leaves the dismissal, and the bell of a page loaded anew does not list it.
  await runChecks();
  expect((await storedAlertTitled(FAILED))?.dismissed_at).toBeTruthy();
  await page.reload();
  const tray = await openTray(page);
  await expect(
    tray.getByRole("listitem").filter({ hasText: FAILED }),
  ).toHaveCount(0);

  // Its cause gone, the record goes too.
  await vmSsh(`sudo systemctl reset-failed ${UNIT}`);
  await runChecks();
  expect(await storedAlertTitled(FAILED)).toBeNull();
});

test("Send test posts a test alert to the saved webhook and records none", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/settings?tab=notifications");
  const delivery = page.getByRole("region", { name: "Delivery" });
  const send = delivery.getByRole("button", { name: "Send test" });
  await delivery.getByRole("textbox", { name: "Webhook URL" }).fill(HOOK_URL);
  // An unsaved URL is not what a test would be sent to.
  await expect(send).toBeDisabled();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Notification settings saved")).toBeVisible(WAIT);
  expect(await vmSsh(`sudo jq -r .webhookUrl ${NOTIFICATIONS}`)).toBe(
    `${HOOK_URL}\n`,
  );

  await send.click();
  await expect(page.getByText("Test notification sent")).toBeVisible(WAIT);
  const host = (await vmSsh("hostname")).trim();
  const posts = (
    JSON.parse(await vmSsh(`jq -cs . ${HOOK_RECORD}`)) as { title: string }[]
  ).filter((post) => post.title === "Test notification");
  expect(posts).toEqual([
    expect.objectContaining({
      host,
      source: "linuxio",
      severity: "info",
      message: `Alert delivery from ${host} works.`,
      text: `[${host}] INFO: Test notification`,
    }),
  ]);
  // It is sent, never raised: the bell has nothing to show for it.
  expect(await storedAlertTitled("Test notification")).toBeNull();
});

test("failed sign-ins are counted on the dashboard, listed and dismissed for the user", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const btmp = async () => Number(await vmSsh("sudo stat -c %s /var/log/btmp"));
  const before = await btmp();
  // Nothing reaches the VM over SSH between the first wrong password and the
  // sign-in: the alert counts the failures since the user's last login, and
  // an SSH login is one.
  await failToSignIn(page);
  await failToSignIn(page);
  await signIn(page);
  expect((await btmp()) - before, "two records in /var/log/btmp").toBe(
    2 * BTMP_RECORD,
  );

  const notice = page.getByText(
    /^2 failed login attempts\s+before this session$/,
  );
  await expect(notice).toBeVisible(WAIT);
  const alert = (await health(page)).failedLoginAlert;
  expect(alert).toMatchObject({ count: 2 });

  await page
    .getByRole("button", { name: "Review failed login alerts", exact: true })
    .click();
  const dialog = page.getByRole("dialog").filter({ hasText: "Failed logins" });
  await expect(dialog.getByText("Failed", { exact: true })).toHaveCount(2);
  await expect(dialog.getByText(USER, { exact: true })).toHaveCount(2);
  await dialog.getByRole("button", { name: "Dismiss alert" }).click();
  await expect(dialog).toBeHidden();
  await expect(notice).toHaveCount(0);

  expect(await dismissal("failedLoginAlertId")).toBe(alert?.id);
  expect(alert?.id).toMatch(/^failed_login_[0-9a-f]{64}$/);
  // The failures are still in btmp, and the dismissal holds for a page
  // loaded anew.
  await page.reload();
  await expect(page.getByText(/ services? running$/)).toBeVisible(WAIT);
  await expect(notice).toHaveCount(0);
  expect((await health(page)).failedLoginAlert ?? null).toBeNull();
});

test("a power cut is shown as an unclean shutdown until the user dismisses it", async ({
  page,
}) => {
  test.setTimeout(300_000);
  if (vmDistro !== "fedora") await root(RECORD_BOOTS);
  const booted = Number(await vmSsh('date -d "$(uptime -s)" +%s'));
  const cut = Number(await vmSsh("date +%s"));
  await vmSsh("sync");
  await rig(["power-cut"]);
  // A fresh boot starts the apt timers again (jobs-phase5a.spec.ts).
  await stopAptRuns();
  // A mutation waits for the root job host, which a boot starts last.
  await expect
    .poll(() => activeSince("linuxio-jobs@0.service"), {
      message: "the root job host started at boot",
      timeout: 60_000,
    })
    .toBeGreaterThan(0);

  await signIn(page);
  const notice = page.getByText("Unclean shutdown", { exact: true });
  await expect(notice).toBeVisible(WAIT);
  // The notice is about the boot that was cut, named by when it started.
  const bootId = Number((await health(page)).uncleanShutdownBootId);
  expect(bootId).toBeGreaterThan(booted - 120);
  expect(bootId).toBeLessThan(cut);

  await page
    .getByRole("button", {
      name: "Dismiss unclean shutdown alert",
      exact: true,
    })
    .click();
  await expect(notice).toHaveCount(0);
  expect(await dismissal("uncleanShutdownBootId")).toBe(String(bootId));
  await page.reload();
  await expect(page.getByText(/ services? running$/)).toBeVisible(WAIT);
  await expect(notice).toHaveCount(0);
  expect((await health(page)).uncleanShutdown).toBeFalsy();
});
