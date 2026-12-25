import {
  expect,
  test,
  alertOf,
  jobIds,
  jobRecord,
  kernelLog,
  loggedJobs,
  MiB,
  mountedAtBoot,
  openTray,
  POOL_MOUNT,
  recordedBytes,
  rig,
  SCRUB,
  SCRUB_LABEL,
  scrubbedBytes,
  scrubRecord,
  type ScrubRecord,
  scrubRunning,
  signIn,
  signOut,
  signOutIfSignedIn,
  startScrub,
  trimPool,
  usedBytes,
  vmSsh,
  waitForJob,
} from "./vm";

// docs/jobs.md (Job lifecycle): a scrub across a power cut, a frozen job
// host, a cancel before a reboot and a host crash. jobs-phase3.spec.ts holds
// the balance and the replace and jobs-phase3c.spec.ts the pool resync, in
// files of their own since a spec file runs whole on one VM. Jobs start in
// the browser; the host events go through packaging/vm/linuxio-vm.sh. Each
// check fails, rather than passing vacuously, when its operation ended before
// the event.

test.afterEach(({ page }) => signOutIfSignedIn(page));
test.afterEach(trimPool);

/**
 * 256 MiB in the test pool, so a scrub paced at 4 MiB/s runs for a minute:
 * the pool is new in each spec file, and holds little else.
 */
const scrubData = () =>
  vmSsh(
    `sudo bash -c 'head -c 256M /dev/urandom >${POOL_MOUNT}/scrub.bin && sync'`,
  );

test("a scrub cut by a power loss continues from its saved progress at boot", async ({
  page,
}) => {
  test.setTimeout(780_000);
  const before = await jobIds();
  try {
    // 2 GiB more in 256 MiB chunks: what the job saved before the cut then
    // outweighs the dev extent per disk the resume reads again (1 GiB at most).
    const { uuid, job } = await startScrub(page, before, 4 * MiB, (pool) =>
      vmSsh(
        `echo ${256 * MiB} | sudo tee /sys/fs/btrfs/${pool}/allocation/data/chunk_size >/dev/null && ` +
          `sudo rm -f ${POOL_MOUNT}/scrub.bin && head -c 2G /dev/urandom | sudo tee ${POOL_MOUNT}/scrub.bin >/dev/null && sync`,
      ),
    );
    await page.close();
    const used = await usedBytes(uuid);
    // A whole scrub then takes about 200 s; the job saves every minute, so its
    // second save holds more than half.
    const rate = Math.max(4 * MiB, Math.ceil(used / 2 / 200));
    await vmSsh(
      `for f in /sys/fs/btrfs/${uuid}/devinfo/*/scrub_speed_max; do echo ${rate} | sudo tee $f >/dev/null; done`,
    );
    const cut: { saved?: ScrubRecord } = {};
    await expect
      .poll(
        async () => {
          const rec = await scrubRecord(uuid);
          if (rec?.run !== job.id || rec.status !== "running") return false;
          cut.saved = rec;
          return recordedBytes(rec) >= 0.55 * used;
        },
        {
          intervals: [2_000],
          message: "the scrub saving more than half of its progress",
          timeout: 420_000,
        },
      )
      .toBe(true);
    // A job's first record write is not fsynced (docs/jobs.md, Store and
    // records); the scrub record's writes are.
    await vmSsh("sync");
    expect(
      await scrubRunning(),
      "the scrub ended before the power cut: lower its rate",
    ).toBe(true);

    await rig(["power-cut"]);
    const done = await waitForJob(SCRUB, before, "completed", {
      timeout: 300_000,
    });
    expect(done.id).toBe(job.id);
    expect(await loggedJobs("job marked interrupted")).toContainEqual({
      id: job.id,
      reason: "reboot",
    });
    expect((await loggedJobs("job resumed")).map((j) => j.id)).toContain(
      job.id,
    );
    // No Suspend ran, so no checkpoint: the job's own scrub record gave each
    // disk's start.
    expect(done.checkpoint).toBeUndefined();
    const saved = cut.saved!;
    const { scrub } = done.result as {
      scrub: { bytesScrubbed: number; errorCount: number; startedAt: string };
    };
    // A save after the last poll only makes this an overestimate.
    const own = scrub.bytesScrubbed - recordedBytes(saved);
    console.log(
      `${used} bytes in use; saved ${recordedBytes(saved)} before the cut, the resumed run read ${own}, ${scrub.bytesScrubbed} in all`,
    );
    expect(Date.parse(scrub.startedAt)).toBe(Date.parse(saved.startedAt));
    expect(scrub.errorCount).toBe(0);
    expect(scrub.bytesScrubbed).toBeGreaterThanOrEqual(0.99 * used);
    expect(own, "the resumed run scrubbed the whole pool again").toBeLessThan(
      used,
    );
  } finally {
    // Later tests were sized for the pool without it.
    await vmSsh(`sudo rm -f ${POOL_MOUNT}/scrub.bin && sync`);
  }
});

/** How many kernel log lines of this boot match pattern. */
const kernelLines = async (pattern: string) =>
  (await kernelLog(pattern)).split("\n").filter(Boolean).length;

/** A scrub call that ended interrupted (EINTR), and any scrub call started. */
const INTERRUPTED = "scrub: not finished on devid [0-9]+ with status: -4";
const STARTED = "scrub: started on devid";

/**
 * The job host's cgroup is frozen (`systemctl freeze`) while it scrubs. Since
 * 6.19 the freeze ends each scrub call with EINTR, and the job issues it
 * again after the thaw and finishes, which the kernel log shows. Before, the
 * kernel does not interrupt the call and the freeze waits until the scrub
 * ends, so there is nothing to check.
 */
test("a scrub in a frozen job host goes on by itself and finishes", async ({
  page,
}) => {
  test.setTimeout(600_000);
  const release = (await vmSsh("uname -r")).trim();
  const [major, minor] = release.split(".").map(Number);
  test.skip(
    major < 6 || (major === 6 && minor < 19),
    `kernel ${release}: before 6.19 a frozen cgroup does not interrupt a scrub call, and the freeze waits for the scrub to end`,
  );
  const unit = "linuxio-jobs@0.service";
  const before = await jobIds();
  const { uuid, job } = await startScrub(page, before, 16 * MiB);
  await page.close();
  const uncap = () =>
    vmSsh(
      `for f in /sys/fs/btrfs/${uuid}/devinfo/*/scrub_speed_max; do echo 0 | sudo tee $f >/dev/null; done`,
    );
  try {
    await expect
      .poll(scrubbedBytes, {
        intervals: [1_000],
        message: "the scrub reading 256 MiB",
        timeout: 120_000,
      })
      .toBeGreaterThan(256 * MiB);
    const interrupted = await kernelLines(INTERRUPTED);
    const started = await kernelLines(STARTED);
    try {
      await vmSsh(`sudo systemctl freeze ${unit}`);
      expect(
        (await vmSsh(`systemctl show -P FreezerState ${unit}`)).trim(),
      ).toBe("frozen");
      await new Promise((resolve) => setTimeout(resolve, 20_000));
    } finally {
      // A freeze that failed half way must not hold the later tests.
      await vmSsh(
        `sudo systemctl thaw ${unit} || test "$(systemctl show -P FreezerState ${unit})" = running`,
      );
    }
    const interruptedDuring = (await kernelLines(INTERRUPTED)) - interrupted;
    expect(
      interruptedDuring,
      "the freeze interrupted no scrub call",
    ).toBeGreaterThan(0);
    // Each call is issued again after the thaw, behind a save of the record.
    await expect
      .poll(async () => (await kernelLines(STARTED)) - started, {
        intervals: [1_000],
        message: "the interrupted calls issued again",
        timeout: 60_000,
      })
      .toBeGreaterThanOrEqual(interruptedDuring);
    await uncap();
    const done = await waitForJob(SCRUB, before, "completed", {
      timeout: 300_000,
    });
    expect(done.id).toBe(job.id);
    const used = await usedBytes(uuid);
    const { scrub } = done.result as {
      scrub: { status: string; bytesScrubbed: number; errorCount: number };
    };
    console.log(
      `kernel ${release}: ${interruptedDuring} scrub calls ended with EINTR during the freeze; ` +
        `${used} bytes in use, ${scrub.bytesScrubbed} scrubbed`,
    );
    expect(scrub.status).toBe("finished");
    expect(scrub.errorCount).toBe(0);
    expect(scrub.bytesScrubbed).toBeGreaterThanOrEqual(0.99 * used);
  } finally {
    await uncap();
  }
});

test("a scrub canceled before a reboot is not resumed", async ({ page }) => {
  test.setTimeout(300_000);
  const before = await jobIds();
  const { job, uuid } = await startScrub(page, before, 4 * MiB, scrubData);
  // The banner's Stop check cancels the scrub's job, as the tray's cancel does.
  const stop = page.getByRole("button", { name: "Stop check" });
  await expect(stop).toBeVisible({ timeout: 30_000 });
  expect(
    await scrubRunning(),
    "the scrub ended before the cancel: raise the data size",
  ).toBe(true);
  await stop.click();
  await expect
    .poll(async () => (await jobRecord(job.id))?.state, {
      intervals: [1_000],
      message: `${SCRUB} canceled`,
      timeout: 30_000,
    })
    .toBe("canceled");
  await page.close();

  await rig(["reboot"]);
  await mountedAtBoot(uuid);
  expect(await jobRecord(job.id)).toMatchObject({ state: "canceled" });
  expect((await loggedJobs("job resumed")).map((j) => j.id)).not.toContain(
    job.id,
  );
  expect(await scrubRunning()).toBe(false);
});

test("a scrub whose host crashed is not resumed by the next reboot", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const before = await jobIds();
  const { job, uuid } = await startScrub(page, before, 4 * MiB, scrubData);
  expect(
    await scrubRunning(),
    "the scrub ended before the kill: raise the data size",
  ).toBe(true);
  await vmSsh(
    'sudo kill -9 "$(systemctl show -P MainPID linuxio-jobs@0.service)"',
  );
  // The browser's bridge reconnects; the next host marks it crashed.
  await waitForJob(SCRUB, before, "interrupted", {
    reason: "crash",
    timeout: 90_000,
  });
  await page.close();

  await rig(["reboot"]);
  await mountedAtBoot(uuid);
  const after = await jobRecord(job.id);
  expect(after).toMatchObject({ reason: "crash", state: "interrupted" });
  expect(after?.resumable).toBeFalsy();
  expect((await loggedJobs("job resumed")).map((j) => j.id)).not.toContain(
    job.id,
  );
  expect(await scrubRunning()).toBe(false);
  expect(await alertOf(job.id)).toMatchObject({
    message: expect.stringContaining("(crash)"),
    title: `${SCRUB_LABEL} was interrupted`,
  });
  const page2 = await page.context().newPage();
  await signIn(page2);
  const tray = await openTray(page2);
  await expect(
    tray
      .getByRole("listitem")
      .filter({ hasText: `${SCRUB_LABEL} was interrupted` })
      .filter({ hasText: "(crash)" })
      .first(),
  ).toBeVisible({ timeout: 30_000 });
  await signOut(page2);
});
