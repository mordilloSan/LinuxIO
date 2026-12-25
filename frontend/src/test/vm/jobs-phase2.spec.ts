import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";

import {
  expect,
  test,
  type Locator,
  type Page,
  bridgeCall,
  fixture,
  jobIds,
  jobRecord,
  jobRecords,
  loggedJobs,
  MiB,
  openTray,
  packageKitVersion,
  rig,
  SCRUB,
  SCRUB_LABEL,
  signIn,
  signOut,
  signOutIfSignedIn,
  startScrub,
  trayJob,
  vmDistro,
  vmSsh,
  waitForJob,
} from "./vm";

// docs/jobs.md: every mutation runs as a job in the root job
// host (the test user can sudo, so its login is privileged). Each job here is
// started in the browser; the VM's job store and journal are the evidence.

const HOME = "/home/linuxio-e2e";

// Each login holds one of linuxio-auth.socket's 16 connections until it signs
// out; a closed browser does not sign out.
test.afterEach(({ page }) => signOutIfSignedIn(page));

// The first two tests' apt source fails every PackageKit refresh on the VM,
// so it goes with this file: package-repository.spec.ts may run next.
test.afterAll(async () => {
  await vmSsh(
    "sudo bash -s remove",
    await readFile(fixture("slow-package.sh")),
  );
});

// The slow package of fixtures/slow-package.sh, a DEB or an RPM.
const rpm = vmDistro === "fedora";
/** Its installed version. */
const slowVersion = () =>
  vmSsh(
    rpm
      ? "rpm -q --qf '%{VERSION}' linuxio-e2e-slow"
      : "dpkg-query -W -f '${Version}' linuxio-e2e-slow",
  );
/** How many times it was upgraded: dpkg's log, or the lines its %post adds. */
const slowUpgrades = () =>
  vmSsh(
    rpm
      ? "cat /var/tmp/linuxio-e2e-slow.upgrades 2>/dev/null | wc -l"
      : "grep -c ' upgrade linuxio-e2e-slow:all 1.0 2.0$' /var/log/dpkg.log || true",
  ).then(Number);

test("a reload mid package update picks the same job up and completes it", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await vmSsh("sudo bash -s", await readFile(fixture("slow-package.sh")));
  const before = await jobIds();

  await signIn(page);
  await page.goto("/updates");
  // Opening the card shows it with its Update action beside the changelog.
  await page
    .getByLabel("Open update linuxio-e2e-slow details", { exact: true })
    .click();
  // The card names the version on offer at its foot.
  const card = page
    .locator("div")
    .filter({ has: page.getByText("linuxio-e2e-slow", { exact: true }) })
    .filter({ has: page.getByText(packageKitVersion("2.0"), { exact: true }) })
    .filter({ has: page.getByRole("button", { name: "Update", exact: true }) })
    .last();
  // docs/packaging.md (Changelog): its source publishes no changelog, so the
  // details say there is none and link to the package's Homepage.
  await expect(
    page.getByText("No changelog is available for this update"),
  ).toBeVisible({ timeout: 30_000 });
  await expect(
    page.getByRole("link", { name: "Project page" }),
  ).toHaveAttribute("href", "https://linuxio-e2e.invalid/slow");
  await card.getByRole("button", { name: "Update", exact: true }).click();
  const job = await waitForJob("packages.update", before, "running");

  // The postinst sleeps 20 s, so the job is still running after the reload.
  // PackageKit answers the page's update list only after the transaction, so
  // the tray is what shows the job picked up again. The page stays behind
  // its loader until PackageKit answers or the request gives up, which in
  // some runs is the transaction's end (docs/TODO/backlog.md, Visible bugs):
  // the tray then has no running job left to show.
  await page.reload();
  const tray = await openTray(page);
  const item = trayJob(tray, /linuxio-e2e-slow|Updating packages/);
  await expect
    .poll(
      async () =>
        (await item.isVisible()) ||
        (await jobRecord(job.id))?.state === "completed",
      { message: "the job in the tray, or already completed", timeout: 30_000 },
    )
    .toBe(true);

  await waitForJob("packages.update", before, "completed");
  await expect(item).toBeHidden({ timeout: 15_000 });
  await page.keyboard.press("Escape");
  await expect(card).toBeHidden({ timeout: 30_000 });
  expect(await slowVersion()).toBe("2.0");
});

// docs/jobs.md, Host start and boot: PackageKit runs a transaction on when the
// job host dies, so the next root host picks the job up from PackageKit
// instead of reporting it interrupted, and never updates the package again.
test("a package update whose job host is killed is picked up from PackageKit and completes", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await vmSsh("sudo bash -s", await readFile(fixture("slow-package.sh")));
  const before = await jobIds();
  const upgradesBefore = await slowUpgrades();

  await signIn(page);
  await page.goto("/updates");
  await page
    .getByLabel("Open update linuxio-e2e-slow details", { exact: true })
    .click();
  const card = page
    .locator("div")
    .filter({ has: page.getByText("linuxio-e2e-slow", { exact: true }) })
    .filter({ has: page.getByText(packageKitVersion("2.0"), { exact: true }) })
    .filter({ has: page.getByRole("button", { name: "Update", exact: true }) })
    .last();
  await card.getByRole("button", { name: "Update", exact: true }).click();
  const job = await waitForJob("packages.update", before, "running");

  // Killed while the package's 20 s postinst runs: the transaction PackageKit
  // runs is the one the job saved before it asked for the update.
  await expect
    // [.] keeps pgrep from matching the shell that runs it.
    .poll(
      () =>
        vmSsh("pgrep -fc 'linuxio-e2e-slow[.]postinst' || true").then(Number),
      {
        intervals: [500],
        message: "the slow postinst running",
        timeout: 60_000,
      },
    )
    .toBeGreaterThan(0);
  const saved = (await jobRecord(job.id))?.checkpoint as
    | { index: number; transaction: string }
    | undefined;
  expect(saved?.index).toBe(0);
  expect(saved?.transaction).toMatch(/^\//);
  await vmSsh(
    'sudo kill -9 "$(systemctl show -P MainPID linuxio-jobs@0.service)"',
  );

  // The bridge's reconnect starts the next host, which marks the job
  // interrupted/crash and picks it up before it serves.
  const done = await waitForJob("packages.update", before, "completed", {
    timeout: 120_000,
  });
  expect(done.id).toBe(job.id);
  expect(await loggedJobs("job marked interrupted")).toContainEqual({
    id: job.id,
    reason: "crash",
  });
  expect((await loggedJobs("job resumed")).map((j) => j.id)).toContain(job.id);
  expect(await slowVersion()).toBe("2.0");
  // One upgrade of the package: the pick-up did not update it again.
  expect(await slowUpgrades()).toBe(upgradesBefore + 1);
});

// PackageKit answers the update list with one signal per package and then
// Finished. The bridge once kept only as many as the list's signal buffer
// (20) while its reader was behind: a long list lost packages, or lost
// Finished and failed after 15 s with "collect updates: context deadline
// exceeded".
test("the update list holds every update when many are waiting", async ({
  page,
}) => {
  // A busy Debian VM took 159 s to install the 150 packages and was still
  // removing them at 240 s (2026-12-12).
  test.setTimeout(480_000);
  const script = await readFile(fixture("many-updates.sh"));
  await vmSsh("sudo bash -s", script);
  try {
    await signIn(page);
    // Several times: a lost signal depended on how far behind the reader was.
    for (let round = 0; round < 5; round++) {
      const answer = await bridgeCall(page, "updates.get_updates_basic", {});
      expect(answer.status, answer.error).toBe("ok");
      const many = (answer.data as { package_id: string }[]).filter((update) =>
        update.package_id.startsWith("linuxio-e2e-many-"),
      );
      expect(many, `round ${round}`).toHaveLength(150);
    }
  } finally {
    await vmSsh("sudo bash -s remove", script);
  }
});

const DOCKER_DIR = `${HOME}/docker`;

/**
 * Removes the stack's containers and folder. Saving names the fixture's
 * containers after its services, so the containers of every earlier stack go
 * too. The VM's clean snapshot has no Docker folder, and one made before its
 * seed installed the Compose plugin (an Ubuntu VM still on docker.io) lacks
 * it, so this adds them, and pulls the fixture's image.
 */
async function resetStack(name: string) {
  await vmSsh(
    `{ sudo docker compose version >/dev/null 2>&1 || sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker-compose-v2 >/dev/null; } && ` +
      `mkdir -p ${DOCKER_DIR} && sudo docker pull -q busybox:1.37 >/dev/null && ` +
      `{ sudo docker compose -p ${name} down -t 0 >/dev/null 2>&1 || true; } && ` +
      `{ sudo docker rm -f app slow >/dev/null 2>&1 || true; } && ` +
      `sudo rm -rf ${DOCKER_DIR}/${name}`,
  );
}

/** Creates a stack from the slow Compose fixture through Create Stack; stops at Save. */
async function saveStack(page: Page, name: string) {
  await page.goto("/docker/compose");
  await page.getByRole("button", { name: "Create Stack" }).click();
  const setup = page.getByRole("dialog", {
    name: "Create New Docker Compose Stack",
  });
  await setup.getByLabel("Stack Name").fill(name);
  await setup.getByRole("button", { name: "Next" }).click();
  const editor = page.getByRole("dialog", { name: "Docker Compose editor" });
  await editor.getByRole("textbox", { name: "Code editor" }).first().click();
  await page.keyboard.insertText(
    await readFile(fixture("compose-slow.yml"), "utf8"),
  );
  await editor.getByRole("button", { name: "Save", exact: true }).click();
}

/** Saves the stack and starts it from the post-save dialog. */
async function startStack(page: Page, name: string) {
  await saveStack(page, name);
  await page
    .getByRole("dialog", { name: "Stack Saved Successfully" })
    .getByRole("button", { name: "Start Stack" })
    .click();
  await expect(page.getByText(`Starting Stack: ${name}`)).toBeVisible();
}

// The tray labels a Compose job with its latest progress line.
const COMPOSE_ITEM = /compose|Container (app|slow)/i;

/** Both fixture services run, "slow" healthy. */
async function expectStackUp(name: string) {
  const ps = await vmSsh(
    `sudo docker ps --filter label=com.docker.compose.project=${name} --format '{{.Label "com.docker.compose.service"}} {{.Status}}'`,
  );
  expect(ps).toMatch(/^app Up/m);
  expect(ps).toMatch(/^slow Up .*\(healthy\)/m);
}

test("a reload mid Compose up picks the job up and completes it", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const name = "e2e-reload";
  await resetStack(name);
  const before = await jobIds();

  await signIn(page);
  await startStack(page, name);
  await waitForJob("docker.compose", before, "running");

  await page.reload();
  const tray = await openTray(page);
  const item = trayJob(tray, COMPOSE_ITEM);
  await expect(item).toBeVisible({ timeout: 15_000 });

  await waitForJob("docker.compose", before, "completed");
  await expect(item).toBeHidden({ timeout: 15_000 });
  await expectStackUp(name);
});

test("closing the Compose dialog mid-run leaves the job running to completion", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const name = "e2e-close";
  await resetStack(name);
  const before = await jobIds();

  await signIn(page);
  await startStack(page, name);
  await waitForJob("docker.compose", before, "running");

  await page
    .getByRole("button", { name: "Close compose operation dialog" })
    .click();
  await expect(
    page.getByText("Compose operation is still running in the background"),
  ).toBeVisible();
  await expect(page.getByText(`Starting Stack: ${name}`)).toBeHidden();
  const tray = await openTray(page);
  const item = trayJob(tray, COMPOSE_ITEM);
  await expect(item).toBeVisible({ timeout: 15_000 });

  await waitForJob("docker.compose", before, "completed");
  await expect(item).toBeHidden({ timeout: 15_000 });
  await expectStackUp(name);
});

test("saving a Compose stack over an existing file asks to overwrite it", async ({
  page,
}) => {
  const name = "e2e-overwrite";
  const file = `${DOCKER_DIR}/${name}/docker-compose.yml`;
  await resetStack(name);
  await vmSsh(
    `mkdir -p ${DOCKER_DIR}/${name} && printf '# the file to overwrite\\nservices: {}\\n' > ${file}`,
  );

  await signIn(page);
  await saveStack(page, name);
  const prompt = page.getByRole("dialog", { name: "File Already Exists" });
  await expect(prompt).toContainText(file);
  await prompt.getByRole("button", { name: "Overwrite" }).click();
  await page
    .getByRole("dialog", { name: "Stack Saved Successfully" })
    .getByRole("button", { name: "Do Nothing" })
    .click();

  const saved = await vmSsh(`cat ${file}`);
  expect(saved).not.toContain("# the file to overwrite");
  expect(saved).toContain("service_healthy");
});

test("a reload mid file copy picks the job up and completes it", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const dir = `${HOME}/e2e-copy`;
  // The job host's reads are capped at 100 MB/s, so the 2 GiB copy takes
  // about 20 s. The data is random: Fedora's btrfs compresses, zeros take no
  // room on the disk, and reading them back is over before the reload.
  await vmSsh(
    `sudo rm -rf ${dir} && mkdir -p ${dir}/dst && ` +
      `dd if=/dev/urandom of=${dir}/big.bin bs=1M count=2048 status=none && sync && ` +
      `echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null && ` +
      `sudo systemctl set-property --runtime linuxio-jobs@0.service 'IOReadBandwidthMax=/dev/vda 100M'`,
  );
  try {
    const before = await jobIds();
    await signIn(page);
    await page.goto(`/filebrowser${dir}`);
    await page.getByText("big.bin", { exact: true }).click();
    await page.keyboard.press("Control+c");
    await page.getByText("dst", { exact: true }).dblclick();
    await expect(page.getByText("This folder is empty.")).toBeVisible();
    await page.keyboard.press("Control+v");
    await waitForJob("filebrowser.copy_batch", before, "running");

    await page.reload();
    const tray = await openTray(page);
    const item = trayJob(tray, "Copying");
    await expect(item).toBeVisible({ timeout: 15_000 });

    await waitForJob("filebrowser.copy_batch", before, "completed", {
      timeout: 120_000,
    });
    await expect(item).toBeHidden({ timeout: 15_000 });
    expect(
      await vmSsh(
        `cmp ${dir}/big.bin ${dir}/dst/big.bin && stat -c %s ${dir}/dst/big.bin`,
      ),
    ).toBe("2147483648\n");
  } finally {
    await vmSsh(
      `sudo systemctl set-property --runtime linuxio-jobs@0.service IOReadBandwidthMax= && sudo rm -rf ${dir}`,
    );
  }
});

const sha256 = async (file: string) =>
  createHash("sha256")
    .update(await readFile(file))
    .digest("hex");

/** Uploads files through the context menu's Upload dialog. */
async function upload(page: Page, rightClick: Locator, files: string[]) {
  await rightClick.click({ button: "right" });
  await page.getByRole("menuitem", { name: "Upload" }).click();
  const dialog = page.getByRole("dialog", { name: "Upload files or folders" });
  const chooser = page.waitForEvent("filechooser");
  await dialog.getByRole("button", { name: "Select files" }).click();
  await (await chooser).setFiles(files);
  await dialog.getByRole("button", { name: "Upload", exact: true }).click();
  await expect(dialog).toBeHidden();
}

test("upload, batch upload and archive download complete with matching files", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const dir = `${HOME}/e2e-upload`;
  const names = ["single.txt", "batch-a.txt", "batch-b.txt"];
  const sums = Object.fromEntries(
    await Promise.all(
      names.map(async (name) => [
        name,
        await sha256(fixture(`upload/${name}`)),
      ]),
    ),
  );
  await vmSsh(`sudo rm -rf ${dir} && mkdir -p ${dir}/batch`);
  const before = await jobIds();

  await signIn(page);
  await page.goto(`/filebrowser${dir}`);
  await upload(page, page.getByText("batch", { exact: true }), [
    fixture("upload/single.txt"),
  ]);
  await expect(page.getByText(`Uploaded 1 item to ${dir}`)).toBeVisible();

  await page.getByText("batch", { exact: true }).dblclick();
  await upload(page, page.getByText("This folder is empty."), [
    fixture("upload/batch-a.txt"),
    fixture("upload/batch-b.txt"),
  ]);
  await expect(
    page.getByText(`Uploaded 2 items to ${dir}/batch`),
  ).toBeVisible();

  const onVm = await vmSsh(
    `cd ${dir} && sha256sum single.txt batch/batch-a.txt batch/batch-b.txt`,
  );
  expect(onVm).toBe(
    `${sums["single.txt"]}  single.txt\n` +
      `${sums["batch-a.txt"]}  batch/batch-a.txt\n` +
      `${sums["batch-b.txt"]}  batch/batch-b.txt\n`,
  );

  // A folder downloads as a zip the archive job builds.
  await page.goto(`/filebrowser${dir}`);
  await page.getByText("batch", { exact: true }).click({ button: "right" });
  const downloading = page.waitForEvent("download");
  await page.getByRole("menuitem", { name: "Download" }).click();
  const download = await downloading;
  // Another name is the server's error answer (Ubuntu, 2026-12-25): the
  // message says how the download ended and what it held.
  const failure = await download.failure();
  const zip = failure ? Buffer.alloc(0) : await readFile(await download.path());
  expect(
    download.suggestedFilename(),
    `download failure: ${failure ?? "none"}; first bytes: ${zip.subarray(0, 200).toString()}`,
  ).toBe("batch.zip");
  const unpacked = await vmSsh(
    "rm -rf /tmp/e2e-zip && mkdir /tmp/e2e-zip && cd /tmp/e2e-zip && cat > batch.zip && " +
      "python3 -m zipfile -e batch.zip out && cd out && find . -type f -printf '%f ' -exec sha256sum {} \\; | awk '{print $1, $2}' | sort",
    zip,
  );
  expect(unpacked).toBe(
    `batch-a.txt ${sums["batch-a.txt"]}\nbatch-b.txt ${sums["batch-b.txt"]}\n`,
  );

  // Jobs under a second leave no record (docs/jobs.md, Store and records);
  // none may fail.
  const records = (await jobRecords()).filter(
    (r) =>
      !before.has(r.id) &&
      ["filebrowser.upload_batch", "filebrowser.archive"].includes(r.route),
  );
  expect(records.filter((r) => r.state !== "completed")).toEqual([]);
});

test("a btrfs scrub keeps running across logout and login", async ({
  page,
}) => {
  test.setTimeout(360_000);
  const before = await jobIds();
  const { uuid } = await startScrub(page, before, 8 * MiB);
  await expect(page.getByText(/Checking for errors/)).toBeVisible({
    timeout: 20_000,
  });

  await signOut(page);
  await signIn(page);
  await page.goto(`/storage?pool=${uuid}`);
  // The banner prints the kernel's percentage unrounded (18.98...%).
  await expect(page.getByText(/Checking for errors · [\d.]+%/)).toBeVisible({
    timeout: 20_000,
  });
  await waitForJob(SCRUB, before, "running");

  await waitForJob(SCRUB, before, "completed", { timeout: 240_000 });
  await expect(page.getByText(/Last check: .*, 0 errors/)).toBeVisible({
    timeout: 20_000,
  });
});

// Host events (docs/jobs.md, What each event does). Each acts on the VM only.

test("stopping the root job host marks the job interrupted/shutdown with an alert", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const before = await jobIds();
  await startScrub(page, before, 8 * MiB);

  await vmSsh("sudo systemctl stop linuxio-jobs@0.service");
  await waitForJob(SCRUB, before, "interrupted", { reason: "shutdown" });
  // The tray polls alerts once a minute; a reload reads them now.
  await page.reload();
  const tray = await openTray(page);
  await expect(
    tray
      .getByRole("listitem")
      .filter({ hasText: `${SCRUB_LABEL} was interrupted` })
      .filter({ hasText: "(shutdown)" })
      .first(),
  ).toBeVisible({ timeout: 30_000 });
});

test("killing the root job host marks the job interrupted/crash", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const before = await jobIds();
  await startScrub(page, before, 8 * MiB);

  await vmSsh(
    'sudo kill -9 "$(systemctl show -P MainPID linuxio-jobs@0.service)"',
  );
  // The next host, started by the bridge's reconnect, marks it.
  await waitForJob(SCRUB, before, "interrupted", {
    reason: "crash",
    timeout: 90_000,
  });
});

test("after an orderly reboot the root job host is started at boot and resumes the scrub", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const before = await jobIds();
  const { job } = await startScrub(page, before, 8 * MiB);
  // No browser reconnects after the reboot, so only the boot can start the host.
  await page.close();

  await rig(["reboot"]);
  // It exits after a minute idle, so this asks whether it started, not
  // whether it still runs. The reboot returns once the new boot answers SSH,
  // and the host starts only after the btrfs boot check, 12 s in some boots
  // of a VM with a pool: asked once, it had not started yet (2026-12-14).
  await expect
    .poll(
      async () =>
        Number(
          await vmSsh(
            "systemctl show -P ActiveEnterTimestampMonotonic linuxio-jobs@0.service",
          ),
        ),
      { message: "the root job host started at boot", timeout: 60_000 },
    )
    .toBeGreaterThan(0);
  // Phase 3: a scrub is resumable. The shutdown marked it interrupted/shutdown
  // with each device's offset, and the host the boot started resumed it.
  const done = await waitForJob(SCRUB, before, "completed", {
    timeout: 180_000,
  });
  expect(done.id).toBe(job.id);
  expect(done.checkpoint).toMatchObject({ remaining: expect.any(Object) });
  expect(
    Object.keys((done.checkpoint as { remaining: object }).remaining),
  ).not.toHaveLength(0);
  expect((await loggedJobs("job resumed")).map((j) => j.id)).toContain(job.id);
});

test("after a power loss the root job host marks the job interrupted/reboot", async ({
  page,
}) => {
  test.setTimeout(300_000);
  // A copy is not resumable, so the record stays interrupted/reboot. The job
  // host's reads are capped at 20 MB/s, so the 2 GiB copy of random data (see
  // the reload test above) takes about 100 s; the cap lives in /run and goes
  // with the power.
  const dir = `${HOME}/e2e-power`;
  await vmSsh(
    `sudo rm -rf ${dir} && mkdir -p ${dir}/dst && ` +
      `dd if=/dev/urandom of=${dir}/big.bin bs=1M count=2048 status=none && sync && ` +
      `echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null && ` +
      `sudo systemctl set-property --runtime linuxio-jobs@0.service 'IOReadBandwidthMax=/dev/vda 20M'`,
  );
  try {
    const before = await jobIds();
    await signIn(page);
    await page.goto(`/filebrowser${dir}`);
    await page.getByText("big.bin", { exact: true }).click();
    await page.keyboard.press("Control+c");
    await page.getByText("dst", { exact: true }).dblclick();
    await expect(page.getByText("This folder is empty.")).toBeVisible();
    await page.keyboard.press("Control+v");
    await waitForJob("filebrowser.copy_batch", before, "running");
    await page.close();
    // A job's first record write is not fsynced (docs/jobs.md, Store and
    // records).
    await vmSsh("sync");
    expect(
      (await jobRecords("filebrowser.copy_batch")).filter(
        (r) => !before.has(r.id) && r.state === "running",
      ),
      "the copy ended before the power cut: raise the file size",
    ).toHaveLength(1);

    await rig(["power-cut"]);
    const job = await waitForJob(
      "filebrowser.copy_batch",
      before,
      "interrupted",
      {
        reason: "reboot",
      },
    );
    expect(await loggedJobs("job marked interrupted")).toContainEqual({
      id: job.id,
      reason: "reboot",
    });
    expect((await loggedJobs("job resumed")).map((j) => j.id)).not.toContain(
      job.id,
    );
  } finally {
    await vmSsh(
      `sudo systemctl set-property --runtime linuxio-jobs@0.service IOReadBandwidthMax= && sudo rm -rf ${dir}`,
    );
  }
});
