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

// docs/storage-disks.md: an NFS export and an SMB share are mounted, given
// new options and removed from the Mounts page. Both are the VM's own, at
// 127.0.0.1, made for this file and taken away by it; the server and client
// packages stay installed until the VM is reverted.

const NFS_DIR = "/srv/e2e-mounts-nfs";
const SMB_DIR = "/srv/e2e-mounts-smb";
const NFS_MOUNT = "/mnt/e2e-nfs";
const SMB_MOUNT = "/mnt/e2e-smb";
const SHARE = "e2e-mounts";
const USER = "e2e-mounts";
const PASSWORD = "e2e-Mounts-1";
const SERVER = "127.0.0.1";
const fedora = vmDistro === "fedora";
const SMBD = fedora ? "smb.service" : "smbd.service";

const root = (script: string) => vmSsh("sudo bash -s", script);

const CLEAN = String.raw`
umount -f ${NFS_MOUNT} ${SMB_MOUNT} 2>/dev/null
sed -i '\#[[:space:]]\(${NFS_MOUNT}\|${SMB_MOUNT}\)[[:space:]]#d' /etc/fstab
systemctl daemon-reload
rm -f /etc/exports.d/e2e-mounts.exports
exportfs -ra 2>/dev/null
if [ -e /etc/samba/smb.conf ]; then
  sed -i '/^# e2e-mounts begin$/,/^# e2e-mounts end$/d' /etc/samba/smb.conf
  smbcontrol smbd reload-config 2>/dev/null
fi
smbpasswd -x ${USER} >/dev/null 2>&1
userdel ${USER} 2>/dev/null
grep -ls '^username=${USER}$' /var/lib/linuxio/cifs-credentials/* 2>/dev/null | xargs -r rm -f
rm -rf ${NFS_DIR} ${SMB_DIR}
rmdir ${NFS_MOUNT} ${SMB_MOUNT} 2>/dev/null
true
`;

// A section of its own between two marks, so the clean-up takes out exactly
// it: LinuxIO writes the sections of its shared folders and leaves others.
const SETUP = String.raw`
set -e
${
  fedora
    ? "rpm -q nfs-utils cifs-utils samba samba-client >/dev/null || dnf install -y -q nfs-utils cifs-utils samba samba-client >/dev/null"
    : "dpkg -s nfs-kernel-server nfs-common cifs-utils samba smbclient >/dev/null 2>&1 || env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 nfs-kernel-server nfs-common cifs-utils samba smbclient >/dev/null"
}
mkdir -p ${NFS_DIR} ${SMB_DIR} /etc/exports.d
echo nfs > ${NFS_DIR}/kept.txt
echo smb > ${SMB_DIR}/kept.txt
echo '${NFS_DIR} ${SERVER}(rw,sync,no_subtree_check,no_root_squash)' > /etc/exports.d/e2e-mounts.exports
# The table of exports first: on Fedora the mount daemon of a server that
# never ran ends at once when the table is not there yet ("couldn't open
# /var/lib/nfs/etab"), and then nothing lists or mounts an export.
exportfs -ra
systemctl enable --now -q rpcbind.socket nfs-server.service
useradd -M -s /usr/sbin/nologin ${USER}
printf '%s\n%s\n' '${PASSWORD}' '${PASSWORD}' | smbpasswd -s -a ${USER} >/dev/null
chown ${USER} ${SMB_DIR}
! command -v selinuxenabled >/dev/null || ! selinuxenabled || chcon -R -t samba_share_t ${SMB_DIR}
cat >> /etc/samba/smb.conf <<'END'
# e2e-mounts begin
[${SHARE}]
   path = ${SMB_DIR}
   valid users = ${USER}
   read only = no
# e2e-mounts end
END
systemctl enable --now -q ${SMBD}
smbcontrol smbd reload-config
# Both servers answer a moment after their start, and the page keeps the
# first list it was given for half a minute.
for i in $(seq 30); do
  showmount -e ${SERVER} --no-headers 2>/dev/null | grep -q '^${NFS_DIR} ' &&
    smbclient -L //${SERVER} -N -g 2>/dev/null | grep -q '^Disk|${SHARE}|' && exit 0
  sleep 1
done
{
  echo "the export or the share is not listed at ${SERVER}:"
  showmount -e ${SERVER} --no-headers 2>&1 | tail -n 3
  smbclient -L //${SERVER} -N -g 2>&1 | tail -n 5
  rpcinfo -p 2>&1 | awk 'NR > 1 {print $5}' | sort -u | tr '
' ' '
  systemctl is-active rpcbind.socket rpcbind.service nfs-server.service nfs-mountd.service ${SMBD} | tr '
' ' '
  journalctl -b --no-pager -o cat -n 12 -u nfs-server -u nfs-mountd -u rpcbind -u ${SMBD}
} >&2
exit 1
`;

test.beforeAll(async () => {
  test.setTimeout(600_000);
  await root(`${CLEAN}\n${SETUP}`);
});
test.afterAll(() => root(CLEAN));
test.afterEach(({ page }) => signOutIfSignedIn(page));

const said = (page: Page, text: string) =>
  expect(page.getByText(text, { exact: true }).first()).toBeVisible({
    timeout: 30_000,
  });

/** Types a server's address and picks what the page then lists on it. */
async function browse(dialog: Locator, field: string, option: string) {
  await dialog.getByRole("combobox", { name: field }).click();
  await dialog
    .page()
    .getByRole("option", { name: option, exact: true })
    .click({ timeout: 30_000 });
}

const mounted = (mountpoint: string) =>
  vmSsh(`findmnt -no SOURCE,FSTYPE ${mountpoint} || true`);
const mountOptions = (mountpoint: string) =>
  vmSsh(`findmnt -no OPTIONS ${mountpoint} || true`);
const fstab = (mountpoint: string) =>
  vmSsh(`awk '$2 == "${mountpoint}" {print $1, $3, $4}' /etc/fstab`);
const actions = (page: Page, mountpoint: string) =>
  page.getByLabel(`Actions for ${mountpoint}`);

test("an NFS export is mounted at boot, made read-only and removed", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await signInSettled(page);
  await page.goto("/storage/mounts");

  await page.getByRole("button", { name: "Mount NFS" }).click();
  const mount = page.getByRole("dialog", { name: "Mount NFS Share" });
  await mount.getByLabel("NFS Server").fill(SERVER);
  await browse(mount, "Path on Server", NFS_DIR);
  await mount.getByLabel("Local Mountpoint").fill(NFS_MOUNT);
  await mount
    .getByRole("checkbox", { name: "Mount at boot (add to /etc/fstab)" })
    .check();
  await mount.getByRole("button", { name: "Mount", exact: true }).click();
  await said(page, `NFS share mounted at ${NFS_MOUNT}`);
  expect(await mounted(NFS_MOUNT)).toBe(`${SERVER}:${NFS_DIR} nfs4\n`);
  expect(await vmSsh(`cat ${NFS_MOUNT}/kept.txt`)).toBe("nfs\n");
  expect(await fstab(NFS_MOUNT)).toMatch(
    new RegExp(`^${SERVER}:${NFS_DIR} nfs4? \\S*\\b_netdev\\b`),
  );

  await actions(page, NFS_MOUNT)
    .getByRole("button", { name: "Edit entry" })
    .click();
  const edit = page.getByRole("dialog", { name: "Edit NFS Mount Options" });
  await edit.getByRole("checkbox", { name: "Mount read-only" }).check();
  await edit.getByRole("button", { name: "Save" }).click();
  await said(page, "NFS mount options updated");
  expect(await mountOptions(NFS_MOUNT)).toMatch(/^ro,/);
  expect(await fstab(NFS_MOUNT)).toMatch(/ \S*\bro\b/);

  await actions(page, NFS_MOUNT)
    .getByRole("button", { name: "Remove entry" })
    .click();
  const remove = page.getByRole("dialog", { name: "Remove NFS Entry" });
  await remove.getByRole("button", { name: "Remove" }).click();
  await expect(remove).toBeHidden({ timeout: 30_000 });
  expect(await mounted(NFS_MOUNT)).toBe("");
  expect(await fstab(NFS_MOUNT)).toBe("");
});

test("an SMB share is mounted with a user's password, made read-only and removed", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const credentials = () =>
    vmSsh(
      `sudo sh -c 'grep -ls "^username=${USER}$" /var/lib/linuxio/cifs-credentials/* 2>/dev/null | xargs -r stat -c "%a %U"'; true`,
    );
  await signInSettled(page);
  await page.goto("/storage/mounts");

  await page.getByRole("button", { name: "Mount SMB" }).click();
  const mount = page.getByRole("dialog", { name: "Mount SMB Share" });
  await mount.getByLabel("SMB Server").fill(SERVER);
  await browse(mount, "Share", SHARE);
  await mount.getByLabel("Local Mountpoint").fill(SMB_MOUNT);
  await mount.getByLabel("Username").fill(USER);
  await mount.getByLabel("Password").fill(PASSWORD);
  await mount.getByRole("button", { name: "Mount", exact: true }).click();
  await said(page, `SMB share mounted at ${SMB_MOUNT}`);
  expect(await mounted(SMB_MOUNT)).toBe(`//${SERVER}/${SHARE} cifs\n`);
  expect(await vmSsh(`sudo cat ${SMB_MOUNT}/kept.txt`)).toBe("smb\n");
  // The password is in a file only root reads, which fstab names.
  expect(await credentials()).toBe("600 root\n");
  expect(await fstab(SMB_MOUNT)).toMatch(
    new RegExp(
      `^//${SERVER}/${SHARE} cifs \\S*credentials=/var/lib/linuxio/cifs-credentials/`,
    ),
  );
  expect(await vmSsh(`grep -c '${PASSWORD}' /etc/fstab || true`)).toBe("0\n");

  await actions(page, SMB_MOUNT)
    .getByRole("button", { name: "Edit entry" })
    .click();
  const edit = page.getByRole("dialog", { name: "Edit SMB Mount Options" });
  await edit.getByRole("checkbox", { name: "Mount read-only" }).check();
  await edit.getByRole("button", { name: "Save" }).click();
  await said(page, "SMB mount options updated");
  expect(await mountOptions(SMB_MOUNT)).toMatch(/^ro,/);

  await actions(page, SMB_MOUNT)
    .getByRole("button", { name: "Remove entry" })
    .click();
  const remove = page.getByRole("dialog", { name: "Remove SMB Mount" });
  await remove.getByRole("button", { name: "Remove" }).click();
  await said(page, `Removed ${SMB_MOUNT}`);
  expect(await mounted(SMB_MOUNT)).toBe("");
  expect(await fstab(SMB_MOUNT)).toBe("");
  expect(await credentials(), "its password file goes with it").toBe("");
});
