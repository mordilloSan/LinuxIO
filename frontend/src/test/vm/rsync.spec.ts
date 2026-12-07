import { randomUUID } from "node:crypto";

import {
  expect,
  test,
  bridgeCall,
  signIn,
  signOutIfSignedIn,
  vmDistro,
  vmSsh,
} from "./vm";

// docs/rsync-backups.md: the read-only module of LinuxIO's rsync service,
// read by a client on the VM itself, which the module lets in beside the NAS.
// On Fedora SELinux keeps the daemon out of a folder not labelled for it
// until the page's button turns rsync_export_all_ro on
// (docs/shared-folders.md, "SELinux").

// The denial the test is about: rsync kept out of the folder until the
// button is pressed.
test.use({ allowedJournal: /avc:\s+denied .* scontext=\S+:rsync_t:/ });

const FOLDER = "/srv/e2e-rsync";
const PASSWORD = "Rsync-e2e-Pass1";
const fedora = vmDistro === "fedora";

/** Copies the module into /tmp as a NAS would and prints the file it holds. */
const read = () =>
  vmSsh(
    `rm -rf /tmp/e2e-rsync; RSYNC_PASSWORD='${PASSWORD}' rsync -r rsync://tnas@127.0.0.1/e2e/ /tmp/e2e-rsync/ 2>&1; cat /tmp/e2e-rsync/r.txt 2>&1; rm -rf /tmp/e2e-rsync; true`,
  );

test.beforeAll(async () => {
  test.setTimeout(600_000);
  await vmSsh(
    fedora
      ? "command -v rsync >/dev/null || sudo dnf install -y -q rsync; sudo setsebool -P rsync_export_all_ro off"
      : "command -v rsync >/dev/null || sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=600 rsync >/dev/null",
  );
  await vmSsh(
    `sudo mkdir -p ${FOLDER} && echo e2e-data | sudo tee ${FOLDER}/r.txt >/dev/null`,
  );
});

test.afterAll(() => vmSsh(`sudo rm -rf ${FOLDER}`));
test.afterEach(({ page }) => signOutIfSignedIn(page));

test("the module is read, on Fedora once SELinux lets the service in", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await signIn(page);
  // A mutation sent more than 10 s before the new session's bridge reaches
  // the job host is refused (503); a save can be sent again.
  await expect(async () => {
    const saved = await bridgeCall(
      page,
      "shares.save_rsync",
      {
        module: "e2e",
        path: FOLDER,
        username: "tnas",
        password: PASSWORD,
        nas_address: "192.0.2.10",
        port: 873,
      },
      randomUUID(),
    );
    expect(saved, saved.error ?? "").toMatchObject({ status: "ok" });
  }).toPass({ timeout: 30_000 });

  // The service is stopped whether or not the checks pass, so a failed run
  // leaves no module behind.
  try {
    await page.goto("/storage/rsync");
    if (fedora) {
      const notice = page
        .getByRole("note")
        .filter({ hasText: "SELinux is blocking the rsync service" });
      await expect(notice).toBeVisible();
      expect(await read(), "refused before the button").toContain(
        "Permission denied",
      );
      await notice.getByRole("button", { name: "Allow rsync" }).click();
      await expect(notice).toBeHidden({ timeout: 60_000 });
      expect(await vmSsh("getsebool rsync_export_all_ro")).toBe(
        "rsync_export_all_ro --> on\n",
      );
    } else {
      expect((await bridgeCall(page, "shares.get_selinux", {})).data).toEqual({
        sambaBlocked: false,
        rsyncBlocked: false,
      });
    }
    expect(await read(), "the module's file").toContain("e2e-data");
  } finally {
    const stopped = await bridgeCall(
      page,
      "shares.stop_rsync",
      {},
      randomUUID(),
    );
    expect(stopped, stopped.error ?? "").toMatchObject({ status: "ok" });
  }
});
