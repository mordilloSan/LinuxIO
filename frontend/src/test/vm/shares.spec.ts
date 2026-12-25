// The plain shares of the Shares page (docs/shared-folders.md): an NFS export
// and an SMB section for a folder that is already there, each made, changed
// and removed with the page's own dialogs and read on the VM itself with
// exportfs, showmount, testparm and smbclient. Then the two buttons beside
// them: Allow Samba of the SELinux notice, and the Accounts page's "Turn off
// without changing the password". The folders, the user and Fedora's boolean
// go back as they were; the server packages stay until the VM is reverted.
import { randomBytes } from "node:crypto";
import path from "node:path";

import {
  expect,
  test,
  type Locator,
  type Page,
  signInSettled,
  signOutIfSignedIn,
  vmDistro,
  vmSsh,
} from "./vm";

const NFS_DIR = "/srv/e2e-shares-nfs";
const SMB_DIR = "/srv/e2e-shares-smb";
const SHARE = "e2e-shares";
const RENAMED = "e2e-shares-renamed";
const USER = "e2e-shares";
const PASSWORD = `E2e-shares-${randomBytes(6).toString("hex")}`;
const fedora = vmDistro === "fedora";
const SMBD = fedora ? "smb.service" : "smbd.service";
const WAIT = { timeout: 30_000 };

const root = (script: string) => vmSsh("sudo bash -s", script);

// LinuxIO never turns the boolean off, so on Fedora the file does, before
// its test and after it: off is how Fedora ships it.
const CLEAN = String.raw`
if [ -e /etc/exports ]; then
  sed -i '\#^${NFS_DIR}[[:space:]]#d' /etc/exports
  exportfs -ra 2>/dev/null
fi
if [ -e /etc/samba/smb.conf ]; then
  kept=$(awk '/^\[/ { skip = ($0 == "[${SHARE}]" || $0 == "[${RENAMED}]") } !skip' /etc/samba/smb.conf)
  [ -z "$kept" ] || printf '%s\n' "$kept" > /etc/samba/smb.conf
  smbcontrol all reload-config 2>/dev/null
fi
smbpasswd -x ${USER} >/dev/null 2>&1
userdel -r ${USER} >/dev/null 2>&1
rm -rf ${NFS_DIR} ${SMB_DIR}
${fedora ? "setsebool -P samba_export_all_rw off" : ""}
true
`;

const SETUP = String.raw`
set -e
${
  fedora
    ? "rpm -q nfs-utils samba samba-client samba-common-tools >/dev/null || dnf install -y -q nfs-utils samba samba-client samba-common-tools >/dev/null"
    : "dpkg -s nfs-kernel-server samba smbclient >/dev/null 2>&1 || env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 nfs-kernel-server samba smbclient >/dev/null"
}
mkdir -p ${NFS_DIR} ${SMB_DIR}
# The table of exports first, as in storage-mounts.spec.ts: without it
# Fedora's mount daemon ends at the server's first start.
exportfs -ra
systemctl enable --now -q rpcbind.socket nfs-server.service
systemctl enable --now -q ${SMBD}
useradd -m -s /bin/bash ${USER}
printf '%s\n%s\n' '${PASSWORD}' '${PASSWORD}' | smbpasswd -s -a ${USER} >/dev/null
`;

test.beforeAll(async () => {
  test.setTimeout(600_000);
  await root(`${CLEAN}\n${SETUP}`);
});
test.afterAll(() => root(CLEAN));
test.afterEach(({ page }) => signOutIfSignedIn(page));

/** Add Share, "Share an existing folder", with folder picked in the tree. */
async function shareDialog(page: Page, folder: string) {
  await page.goto("/storage/shares");
  await page.getByRole("button", { name: "Add Share" }).click();
  await page
    .getByRole("menuitem", { name: "Share an existing folder" })
    .click();
  const dialog = page.getByRole("dialog", { name: "Share an existing folder" });
  const field = dialog.getByRole("combobox", { name: "Folder Path" });
  await field.click();
  await page.getByRole("button", { name: "Expand srv" }).click();
  await page
    .getByRole("treeitem", { name: path.basename(folder), exact: true })
    .click();
  await expect(field).toHaveValue(new RegExp(`^${folder}/?$`));
  return dialog;
}

/** The card of the share of a folder, which holds its Edit and Remove. */
const card = (page: Page, folder: string) =>
  page
    .locator(".frosted-card, [class*='card']")
    .filter({ hasText: folder })
    .last();

async function save(dialog: Locator, button: string) {
  await dialog.getByRole("button", { name: button, exact: true }).click();
  await expect(dialog).toBeHidden(WAIT);
}

test("an NFS export is made, changed and removed, and its save starts a mount daemon that was down", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const line = () => vmSsh(`grep '^${NFS_DIR}[[:space:]]' /etc/exports; true`);
  /** What the kernel was told, a line for each client. */
  const exported = () =>
    vmSsh(`sudo exportfs -s | grep '^${NFS_DIR} ' | sort; true`);
  const daemons = () =>
    vmSsh(
      "systemctl is-active nfs-server.service nfs-mountd.service | tr '\\n' ' '; true",
    );

  // The server without its mount daemon, as Fedora's first start leaves it
  // (docs/shared-folders.md, "The NFS service"). The daemon is ended and not
  // stopped: the server's unit requires it, so a stop takes the server too.
  await vmSsh("sudo systemctl kill nfs-mountd.service 2>/dev/null; true");
  await expect
    .poll(daemons, { message: "the mount daemon is down", ...WAIT })
    .toMatch(/^active (inactive|failed) $/);

  await signInSettled(page);
  const create = await shareDialog(page, NFS_DIR);
  await create.getByRole("checkbox", { name: "Enable SMB" }).uncheck();
  await create.getByRole("checkbox", { name: "Enable NFS" }).check();
  await create.getByLabel("Allowed NFS Clients").fill("127.0.0.1");
  await save(create, "Create Share");
  expect(await line(), "the line in /etc/exports").toBe(
    `${NFS_DIR}\t127.0.0.1(rw,sync,no_subtree_check,root_squash)\n`,
  );
  expect(await exported(), "exported read and write").toMatch(
    /^\S+\s+127\.0\.0\.1\(\S*\brw\b\S*\)\n$/,
  );
  expect(await daemons(), "the save started the mount daemon").toBe(
    "active active ",
  );
  // And the daemon answers: nothing lists an export without it.
  await expect
    .poll(() => vmSsh("showmount -e 127.0.0.1 --no-headers 2>&1 || true"), WAIT)
    .toContain(`${NFS_DIR} `);

  await card(page, NFS_DIR).getByRole("button", { name: "Edit Share" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Folder Share" });
  await edit.getByLabel("Allowed NFS Clients").fill("127.0.0.1, 192.0.2.0/24");
  await edit.getByLabel("Options", { exact: true }).click();
  await page.getByRole("button", { name: "Read / Write" }).click();
  // The list of options stays open until a click lands outside it.
  await edit.getByRole("heading", { name: "Edit Folder Share" }).click();
  await save(edit, "Save Share");
  expect(await line(), "both clients, read-only").toBe(
    `${NFS_DIR}\t127.0.0.1(ro,sync,no_subtree_check,root_squash) 192.0.2.0/24(ro,sync,no_subtree_check,root_squash)\n`,
  );
  expect(await exported(), "exported read-only to both").toMatch(
    /^\S+\s+127\.0\.0\.1\(\S*\bro\b\S*\)\n\S+\s+192\.0\.2\.0\/24\(\S*\bro\b\S*\)\n$/,
  );

  await card(page, NFS_DIR)
    .getByRole("button", { name: "Remove Share" })
    .click();
  await page.getByRole("menuitem", { name: "Remove NFS" }).click();
  await save(page.getByRole("dialog", { name: "Remove NFS Export" }), "Remove");
  expect(await line(), "no line left").toBe("");
  expect(await exported(), "no longer exported").toBe("");
  expect(
    await vmSsh(`test -d ${NFS_DIR} && echo kept`),
    "the folder itself stays",
  ).toBe("kept\n");
});

test("an SMB share is made, renamed and opened to guests, and removed", async ({
  page,
}) => {
  test.setTimeout(180_000);
  /** A section as Samba reads it from smb.conf; nothing when it has none. */
  const section = (name: string) =>
    vmSsh(`testparm -s --section-name='${name}' 2>/dev/null || true`);
  /** The shares smbd offers, which follow smb.conf only after a reload. */
  const offered = () =>
    vmSsh("smbclient -L localhost -N -g 2>/dev/null | grep '^Disk|' || true");

  await signInSettled(page);
  const create = await shareDialog(page, SMB_DIR);
  await create.getByLabel("Share Name").fill(SHARE);
  await create.getByLabel("Comment").fill("made by the spec");
  await save(create, "Create Share");
  const made = await section(SHARE);
  expect(made).toContain(`path = ${SMB_DIR}`);
  expect(made).toContain("comment = made by the spec");
  expect(made).toContain("read only = No");
  expect(made, "not open to guests").not.toContain("guest ok");
  await expect
    .poll(offered, WAIT)
    .toContain(`Disk|${SHARE}|made by the spec\n`);

  await card(page, SMB_DIR).getByRole("button", { name: "Edit Share" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Folder Share" });
  await edit.getByLabel("Share Name").fill(RENAMED);
  await edit.getByRole("checkbox", { name: "Public SMB access" }).check();
  await save(edit, "Save Share");
  expect(await section(SHARE), "the old name is gone").toBe("");
  const renamed = await section(RENAMED);
  expect(renamed).toContain(`path = ${SMB_DIR}`);
  expect(renamed).toContain("guest ok = Yes");
  await expect.poll(offered, WAIT).toContain(`Disk|${RENAMED}|`);
  expect(await offered()).not.toContain(`Disk|${SHARE}|`);

  await card(page, SMB_DIR)
    .getByRole("button", { name: "Remove Share" })
    .click();
  await page.getByRole("menuitem", { name: "Remove SMB" }).click();
  await save(
    page.getByRole("dialog", { name: "Remove Samba Share" }),
    "Remove",
  );
  expect(await section(RENAMED), "its section is gone").toBe("");
  expect(await vmSsh("cat /etc/samba/smb.conf")).not.toContain(SMB_DIR);
  await expect.poll(offered, WAIT).not.toContain(`Disk|${RENAMED}|`);
  expect(
    await vmSsh(`test -d ${SMB_DIR} && echo kept`),
    "the folder itself stays",
  ).toBe("kept\n");
});

test("Allow Samba turns the SELinux boolean on, now and for the next boot", async ({
  page,
}) => {
  test.skip(
    !fedora,
    "SELinux is Fedora's: Ubuntu and Debian run AppArmor, so the page has no notice and no button to press",
  );
  test.setTimeout(120_000);
  await signInSettled(page);
  await page.goto("/storage/shares");
  const notice = page
    .getByRole("note")
    .filter({ hasText: "SELinux is blocking Samba" });
  await notice.getByRole("button", { name: "Allow Samba" }).click();
  await expect(notice).toBeHidden({ timeout: 60_000 });
  expect(
    await vmSsh(
      "getsebool samba_export_all_rw; sudo grep -x samba_export_all_rw=1 /var/lib/selinux/targeted/active/booleans.local",
    ),
  ).toBe("samba_export_all_rw --> on\nsamba_export_all_rw=1\n");
});

test("Turn off without changing the password takes a user out of Samba's list and leaves the account", async ({
  page,
}) => {
  const sambaUsers = () => vmSsh("sudo pdbedit -L");
  const shadow = () => vmSsh(`sudo getent shadow ${USER}`);
  expect(await sambaUsers()).toContain(`${USER}:`);
  const before = await shadow();

  await signInSettled(page);
  await page.goto(`/accounts?user=${USER}`);
  await page
    .getByRole("button", { name: "Change Password", exact: true })
    .click();
  const change = page.getByRole("dialog", { name: `Change Password: ${USER}` });
  await change
    .getByRole("button", { name: "Turn off without changing the password" })
    .click();
  await expect(change).toBeHidden(WAIT);
  expect(await sambaUsers(), "out of Samba's list").not.toContain(`${USER}:`);
  expect(await shadow(), "the system password is as it was").toBe(before);
});
