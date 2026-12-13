// The Accounts pages against a real host: a group and a user made, edited,
// given a new password, locked and unlocked, put in and out of a group, signed
// in and ended, and deleted, with the passwd, shadow and group databases and
// logind read over SSH after each step. It leaves nothing behind: the user,
// its home and the group are deleted by the last test, and again by afterAll
// when a run stops half-way.
import { randomBytes } from "node:crypto";

import {
  expect,
  type Page,
  test,
  PASSWD_NNP_DENIAL,
  reloadOnNetworkChange,
  signIn,
  signOutIfSignedIn,
  vmSsh,
} from "./vm";

const WAIT = { timeout: 20_000 };

test.use({ allowedJournal: PASSWD_NNP_DENIAL });

const id = randomBytes(3).toString("hex");
const GROUP = `e2egrp${id}`;
const USER = `e2eusr${id}`;
const PASSWORD = `E2e-first-${randomBytes(6).toString("hex")}`;
const NEW_PASSWORD = `E2e-second-${randomBytes(6).toString("hex")}`;

const passwdEntry = async () =>
  (await vmSsh(`getent passwd ${USER} || true`)).trim();
const groupEntry = async () =>
  (await vmSsh(`getent group ${GROUP} || true`)).trim();
/** The password field of /etc/shadow: "!" in front of a hash means locked. */
const shadowHash = async () =>
  (await vmSsh(`sudo getent shadow ${USER} | cut -d: -f2`)).trim();
const secondaryGroups = async () =>
  (await vmSsh(`id -nG ${USER} 2>/dev/null || true`)).trim().split(/\s+/);
const sessionCount = async () =>
  Number(
    (
      await vmSsh(
        `loginctl list-sessions --no-legend | awk '$3 == "${USER}"' | wc -l`,
      )
    ).trim(),
  );

/** The page of one user: its card, with the Edit, Change Password and Lock buttons. */
async function openUser(page: Page) {
  await page.goto(`/accounts?user=${USER}`);
  await expect(
    page.getByRole("button", { name: "Edit", exact: true }),
  ).toBeVisible(WAIT);
}

/** The Groups page with the list narrowed to the one group of this run. */
async function openGroup(page: Page) {
  await page.goto("/accounts/groups");
  await page.getByPlaceholder("Search groups…").fill(GROUP);
}

test.afterAll(async () => {
  await vmSsh(
    `sudo loginctl terminate-user ${USER} >/dev/null 2>&1; ` +
      `sudo userdel -r -f ${USER} >/dev/null 2>&1; ` +
      `sudo groupdel ${GROUP} >/dev/null 2>&1; true`,
  );
});
test.afterEach(({ page }) => signOutIfSignedIn(page));

test("a group made on the Groups page and a user in it made on the Users page exist on the host", async ({
  page,
}) => {
  await signIn(page);

  await page.goto("/accounts/groups");
  await page.getByRole("button", { name: "Add Group" }).click();
  const newGroup = page.getByRole("dialog", { name: "Create Group" });
  await newGroup.getByLabel(/^Group Name/).fill(GROUP);
  await newGroup.getByRole("button", { name: "Create", exact: true }).click();
  await expect(newGroup).toBeHidden(WAIT);
  await expect.poll(groupEntry, WAIT).toMatch(new RegExp(`^${GROUP}:x:\\d+:`));

  await page.goto("/accounts");
  await page.getByRole("button", { name: "Add User" }).click();
  const newUser = page.getByRole("dialog", { name: "Create User" });
  await newUser.getByLabel(/^Username/).fill(USER);
  await newUser.getByLabel("Full Name", { exact: true }).fill("E2E Account");
  await newUser.getByLabel(/^Password/).fill(PASSWORD);
  await newUser.getByLabel(/^Confirm Password/).fill(PASSWORD);
  await newUser.getByRole("combobox", { name: "Secondary Groups" }).click();
  await page.getByRole("option", { name: GROUP, exact: true }).click();
  // The list stays open over the buttons until a click lands outside it.
  await newUser.getByRole("heading", { name: "Create User" }).click();
  await newUser.getByRole("button", { name: "Create", exact: true }).click();
  await expect(newUser).toBeHidden(WAIT);

  await expect.poll(passwdEntry, WAIT).not.toBe("");
  const fields = (await passwdEntry()).split(":");
  const [name, , uid, , fullName, home, shell] = fields;
  expect(name).toBe(USER);
  expect(Number(uid)).toBeGreaterThanOrEqual(1000);
  expect(fullName).toBe("E2E Account");
  expect(home).toBe(`/home/${USER}`);
  expect(shell).toBe("/bin/bash");
  expect(
    (await vmSsh(`sudo test -d ${home} && echo yes || echo no`)).trim(),
    "the home directory exists",
  ).toBe("yes");
  expect(await secondaryGroups()).toContain(GROUP);
  expect(await groupEntry()).toMatch(new RegExp(`:${USER}$`));
  expect(await shadowHash(), "the account has a password").toMatch(/^[^!*]/);
});

test("the Edit dialog changes the full name and the shell, and Change Password gives a new password", async ({
  page,
}) => {
  await signIn(page);
  await openUser(page);

  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const edit = page.getByRole("dialog", { name: `Edit User: ${USER}` });
  await edit.getByLabel("Full Name", { exact: true }).fill("E2E Renamed");
  // The list offers what contains the text, so the field is narrowed first.
  await edit.getByRole("combobox", { name: "Shell" }).fill("/bin/sh");
  await page.getByRole("option", { name: "/bin/sh", exact: true }).click();
  await edit.getByRole("button", { name: "Save", exact: true }).click();
  await expect(edit).toBeHidden(WAIT);
  await expect
    .poll(
      async () => (await passwdEntry()).split(":").filter((_, i) => i > 3),
      WAIT,
    )
    .toEqual(["E2E Renamed", `/home/${USER}`, "/bin/sh"]);

  const before = await shadowHash();
  await page
    .getByRole("button", { name: "Change Password", exact: true })
    .click();
  const change = page.getByRole("dialog", {
    name: `Change Password: ${USER}`,
  });
  await change.getByLabel(/^New Password/).fill(NEW_PASSWORD);
  await change.getByLabel(/^Confirm Password/).fill(NEW_PASSWORD);
  await change
    .getByRole("button", { name: "Change Password", exact: true })
    .click();
  await expect(change).toBeHidden(WAIT);
  await expect.poll(shadowHash, WAIT).not.toBe(before);
  // The new password is proved by the sign-in of the session test below.
});

test("locking an account puts a ! before its password hash, and unlocking takes it away", async ({
  page,
}) => {
  await signIn(page);
  await openUser(page);

  await page.getByRole("button", { name: `Lock ${USER}`, exact: true }).click();
  await expect(
    page.getByRole("button", { name: `Unlock ${USER}`, exact: true }),
  ).toBeVisible(WAIT);
  await expect.poll(shadowHash, WAIT).toMatch(/^!/);

  await page
    .getByRole("button", { name: `Unlock ${USER}`, exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: `Lock ${USER}`, exact: true }),
  ).toBeVisible(WAIT);
  await expect.poll(shadowHash, WAIT).toMatch(/^[^!*]/);
});

test("Edit Members takes the user out of the group and puts it back", async ({
  page,
}) => {
  await signIn(page);

  await openGroup(page);
  await page.getByRole("button", { name: "Edit Members", exact: true }).click();
  const members = page.getByRole("dialog", {
    name: `Edit Group Members: ${GROUP}`,
  });
  // The dialog opens with the Members list dropped over the chips and the
  // buttons; Escape closes the list and leaves the dialog.
  const picker = members.getByRole("combobox", { name: "Members" });
  await picker.press("Escape");
  await members
    .getByRole("button", { name: `Remove ${USER}`, exact: true })
    .click();
  await members.getByRole("button", { name: "Save", exact: true }).click();
  await expect(members).toBeHidden(WAIT);
  await expect.poll(groupEntry, WAIT).toMatch(/:$/);
  expect(await secondaryGroups()).not.toContain(GROUP);

  await openGroup(page);
  await page.getByRole("button", { name: "Edit Members", exact: true }).click();
  await picker.fill(USER);
  await page.getByRole("option", { name: USER, exact: true }).click();
  await picker.press("Escape");
  await members.getByRole("button", { name: "Save", exact: true }).click();
  await expect(members).toBeHidden(WAIT);
  await expect.poll(groupEntry, WAIT).toMatch(new RegExp(`:${USER}$`));
  expect(await secondaryGroups()).toContain(GROUP);
});

test("a session the user signed in with is ended from the user's page", async ({
  page,
  browser,
  baseURL,
}) => {
  test.setTimeout(120_000);
  await signIn(page);

  // The user's own browser: signing in with the new password also shows
  // that Change Password took effect. The web sign-in is a logind session.
  const theirs = await browser.newContext({ baseURL, ignoreHTTPSErrors: true });
  reloadOnNetworkChange(theirs);
  try {
    await signIn(await theirs.newPage(), {
      username: USER,
      password: NEW_PASSWORD,
    });
    await expect.poll(sessionCount, WAIT).toBeGreaterThan(0);

    await openUser(page);
    await page
      .getByRole("button", { name: /^Terminate session/ })
      .first()
      .click();
    const confirm = page.getByRole("dialog", { name: "Terminate session" });
    await confirm
      .getByRole("button", { name: "Terminate", exact: true })
      .click();
    await expect(confirm).toBeHidden(WAIT);
    await expect.poll(sessionCount, WAIT).toBe(0);
  } finally {
    await theirs.close();
  }
});

test("deleting the user removes its account and home, and deleting the group removes the group", async ({
  page,
}) => {
  await signIn(page);
  // No wait for the user's processes: userdel refuses while one runs, and
  // the session the test before ended left the user's job host, for a
  // minute, and systemd's user manager, for 10 s. Delete stops both.
  console.log(
    `still running as the user: ${(await vmSsh(`ps -u ${USER} -o comm= | sort -u | tr '\\n' ' ' || true`)).trim() || "nothing"}`,
  );

  await openUser(page);
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const edit = page.getByRole("dialog", { name: `Edit User: ${USER}` });
  await edit.getByRole("button", { name: "Delete", exact: true }).click();
  const confirmUser = page.getByRole("dialog", { name: "Delete User" });
  await confirmUser
    .getByRole("button", { name: "Delete", exact: true })
    .click();
  await expect(confirmUser).toBeHidden(WAIT);
  await expect.poll(passwdEntry, WAIT).toBe("");
  expect(
    (
      await vmSsh(`sudo test -e /home/${USER} && echo kept || echo removed`)
    ).trim(),
    "the home directory is deleted with the user",
  ).toBe("removed");

  await openGroup(page);
  await page.getByRole("button", { name: "Delete Group", exact: true }).click();
  const confirmGroup = page.getByRole("dialog", { name: "Delete Group" });
  await confirmGroup
    .getByRole("button", { name: "Delete", exact: true })
    .click();
  await expect(confirmGroup).toBeHidden(WAIT);
  await expect.poll(groupEntry, WAIT).toBe("");
});
