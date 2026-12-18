import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";

import {
  expect,
  test,
  type Page,
  signIn,
  signOutIfSignedIn,
  vmSsh,
} from "./vm";

// The file browser's file operations, driven the way a person does and
// checked on the VM: Download of one file, which the bridge streams as it is
// (filebrowser.download_stream; a folder's archive is in jobs-phase2),
// Compress (filebrowser.compress) as ZIP and as TAR.GZ,
// "Extract to new folder" (filebrowser.extract), Cut and Paste into another
// folder (filebrowser.move_batch), Delete permanently
// (filebrowser.delete_batch; the plain Delete is filebrowser.trash_batch,
// which the Trash test below also uses) and Restore in the Trash
// (filebrowser.trash_restore).
//
// The spec works in a folder of its own under the test user's home, so its
// deletes go to the home trash. The folder is removed afterwards, and so are
// the entries of the home trash that carry this run's id. What stays behind
// is the trash's own `directorysizes` file, which this spec never makes
// entries in (it holds files only).

const ID = Math.random().toString(36).slice(2, 8);
const FOLDER = `/home/linuxio-e2e/e2e-files-${ID}`;
const TRASH = "~/.local/share/Trash";
const ALPHA = `alpha-${ID}.txt`;
const BETA = `beta-${ID}.txt`;
const GAMMA = `gamma-${ID}.txt`;
const INNER = `inner-${ID}.txt`;
// Larger than one frame of the download stream, so its frames must arrive
// whole and in order.
const BIG = `big-${ID}.bin`;

const hashes: Record<string, string> = {};

/** The sha256 of a file on the VM, or "" when it is not there. */
const sha256 = async (file: string) =>
  (await vmSsh(`sha256sum ${file} 2>/dev/null | cut -d' ' -f1 || true`)).trim();

/** Whether a shell test (test -f, test -e, ...) holds on the VM. */
const holds = async (condition: string) =>
  (await vmSsh(`${condition} && echo yes || echo no`)).trim() === "yes";

/** A name in the listing: the one the spec's folder shows once. */
const entry = (page: Page, name: string) =>
  page.getByText(name, { exact: true }).first();

const openFolder = async (page: Page) => {
  await page.goto(`/filebrowser${FOLDER}`);
  await expect(entry(page, "sub")).toBeVisible({ timeout: 30_000 });
};

test.describe.configure({ mode: "serial" });

test.beforeAll(async () => {
  await vmSsh(
    `mkdir -p ${FOLDER}/sub && ` +
      `printf 'alpha %s\\n' ${ID} > ${FOLDER}/${ALPHA} && ` +
      `printf 'beta %s\\n' ${ID} > ${FOLDER}/${BETA} && ` +
      `printf 'gamma %s\\n' ${ID} > ${FOLDER}/${GAMMA} && ` +
      `printf 'inner %s\\n' ${ID} > ${FOLDER}/sub/${INNER} && ` +
      `head -c 5000000 /dev/urandom > ${FOLDER}/${BIG}`,
  );
  for (const [name, file] of [
    [BIG, `${FOLDER}/${BIG}`],
    [ALPHA, `${FOLDER}/${ALPHA}`],
    [BETA, `${FOLDER}/${BETA}`],
    [GAMMA, `${FOLDER}/${GAMMA}`],
  ]) {
    hashes[name] = await sha256(file);
    expect(hashes[name]).toHaveLength(64);
  }
});

test.afterAll(async () => {
  await vmSsh(
    `rm -rf ${FOLDER}; ` +
      `rm -f ${TRASH}/files/*-${ID}.txt ${TRASH}/info/*-${ID}.txt.trashinfo`,
  );
});

test.afterEach(async ({ page }) => {
  await signOutIfSignedIn(page);
});

test("one file is downloaded with the content it has on the VM", async ({
  page,
}) => {
  await signIn(page);
  await openFolder(page);

  await entry(page, BIG).click({ button: "right" });
  const downloading = page.waitForEvent("download");
  await page.getByRole("menuitem", { name: "Download", exact: true }).click();
  const download = await downloading;
  expect(download.suggestedFilename()).toBe(BIG);
  const content = await readFile(await download.path());
  expect(content).toHaveLength(5_000_000);
  expect(createHash("sha256").update(content).digest("hex")).toBe(hashes[BIG]);
});

test("two selected files are compressed into a ZIP that lists both", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await signIn(page);
  await openFolder(page);

  await entry(page, ALPHA).click();
  await entry(page, BETA).click({ modifiers: ["Control"] });
  await entry(page, BETA).click({ button: "right" });
  await page.getByRole("menuitem", { name: "Compress", exact: true }).click();

  // ZIP is the format the dialog starts on.
  const dialog = page.getByRole("dialog").filter({ hasText: "Compress" });
  await expect(dialog.getByRole("button", { name: /^ZIP/ })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await dialog.getByRole("button", { name: "Compress", exact: true }).click();

  const archive = `${FOLDER}/archive.zip`;
  await expect
    .poll(() => holds(`test -s ${archive}`), { timeout: 60_000 })
    .toBe(true);
  await expect(entry(page, "archive.zip")).toBeVisible({ timeout: 30_000 });
  const listing = await vmSsh(`python3 -m zipfile -l ${archive}`);
  expect(listing).toContain(ALPHA);
  expect(listing).toContain(BETA);
  expect(listing).not.toContain(GAMMA);
  // The originals stay where they were.
  expect(await sha256(`${FOLDER}/${ALPHA}`)).toBe(hashes[ALPHA]);
  expect(await sha256(`${FOLDER}/${BETA}`)).toBe(hashes[BETA]);
});

test("a folder is compressed into a TAR.GZ that lists what is in it", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await signIn(page);
  await openFolder(page);

  await entry(page, "sub").click({ button: "right" });
  await page.getByRole("menuitem", { name: "Compress", exact: true }).click();
  const dialog = page.getByRole("dialog").filter({ hasText: "Compress" });
  await dialog.getByRole("button", { name: /^TAR\.GZ/ }).click();
  await expect(
    dialog.getByRole("button", { name: /^TAR\.GZ/ }),
  ).toHaveAttribute("aria-pressed", "true");
  await dialog.getByRole("button", { name: "Compress", exact: true }).click();

  // One folder is named after itself.
  const archive = `${FOLDER}/sub.tar.gz`;
  await expect
    .poll(() => holds(`test -s ${archive}`), { timeout: 60_000 })
    .toBe(true);
  await expect(entry(page, "sub.tar.gz")).toBeVisible({ timeout: 30_000 });
  await expect
    .poll(async () => await vmSsh(`tar -tzf ${archive}`), { timeout: 30_000 })
    .toContain(INNER);
});

test("Extract to new folder unpacks the ZIP next to it with the original content", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await signIn(page);
  await openFolder(page);

  await entry(page, "archive.zip").click({ button: "right" });
  await page
    .getByRole("menuitem", { name: "Extract to new folder", exact: true })
    .click();

  // The new folder is the archive's name without its extension.
  const folder = `${FOLDER}/archive`;
  await expect
    .poll(() => holds(`test -d ${folder}`), { timeout: 60_000 })
    .toBe(true);
  for (const name of [ALPHA, BETA]) {
    await expect
      .poll(
        async () =>
          (
            await vmSsh(
              `find ${folder} -type f -name ${name} -exec sha256sum {} + | cut -d' ' -f1`,
            )
          ).trim(),
        { timeout: 60_000 },
      )
      .toBe(hashes[name]);
  }
  await expect(entry(page, "archive")).toBeVisible({ timeout: 30_000 });
  // The archive itself is untouched.
  expect(await holds(`test -s ${FOLDER}/archive.zip`)).toBe(true);
});

test("a file cut and pasted into a folder is moved with its content", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await signIn(page);
  await openFolder(page);

  await entry(page, GAMMA).click({ button: "right" });
  await page.getByRole("menuitem", { name: /^Cut/ }).click();

  // Navigating by the page keeps the clipboard; a reload would drop it.
  await entry(page, "sub").dblclick();
  await expect(page).toHaveURL(/\/sub$/, { timeout: 15_000 });
  await expect(entry(page, INNER)).toBeVisible({ timeout: 30_000 });
  await page.keyboard.press("Control+V");

  const moved = `${FOLDER}/sub/${GAMMA}`;
  await expect
    .poll(() => holds(`test -f ${moved}`), { timeout: 60_000 })
    .toBe(true);
  await expect(entry(page, GAMMA)).toBeVisible({ timeout: 30_000 });
  expect(await sha256(moved)).toBe(hashes[GAMMA]);
  expect(await holds(`test -e ${FOLDER}/${GAMMA}`)).toBe(false);
});

test("Delete permanently removes a file for good and leaves nothing in the Trash", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await signIn(page);
  await openFolder(page);

  await entry(page, BETA).click({ button: "right" });
  await page.getByRole("menuitem", { name: /^Delete permanently/ }).click();
  const dialog = page.getByRole("dialog", { name: "Delete permanently" });
  await expect(dialog).toContainText(`Permanently delete ${BETA}?`);
  await dialog.getByRole("button", { name: "Delete", exact: true }).click();

  await expect
    .poll(() => holds(`test -e ${FOLDER}/${BETA}`), { timeout: 60_000 })
    .toBe(false);
  await expect(entry(page, BETA)).toBeHidden({ timeout: 30_000 });
  expect(await holds(`test -e ${TRASH}/files/${BETA}`)).toBe(false);
  // The rest of the folder is still there.
  expect(await sha256(`${FOLDER}/${ALPHA}`)).toBe(hashes[ALPHA]);
});

test("a file moved to the Trash is restored from the Trash to where it was", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await signIn(page);
  await openFolder(page);

  await entry(page, ALPHA).click();
  await page.keyboard.press("Delete");
  const question = page.getByRole("dialog", { name: "Move to Trash" });
  await expect(question).toBeVisible({ timeout: 15_000 });
  await question.getByRole("button", { name: "Move to Trash" }).click();

  await expect
    .poll(() => holds(`test -f ${TRASH}/files/${ALPHA}`), { timeout: 60_000 })
    .toBe(true);
  expect(await holds(`test -e ${FOLDER}/${ALPHA}`)).toBe(false);
  expect(await sha256(`${TRASH}/files/${ALPHA}`)).toBe(hashes[ALPHA]);

  // The Trash button opens the Trash in this folder's stead.
  await page.getByRole("button", { name: /^Trash(,|$)/ }).click();
  const list = page.getByRole("listbox", { name: "Trash" });
  const trashed = list.getByRole("option").filter({ hasText: ALPHA });
  await expect(trashed).toBeVisible({ timeout: 30_000 });
  await trashed.click();
  await page.getByRole("button", { name: "Restore", exact: true }).click();

  await expect
    .poll(() => holds(`test -f ${FOLDER}/${ALPHA}`), { timeout: 60_000 })
    .toBe(true);
  expect(await sha256(`${FOLDER}/${ALPHA}`)).toBe(hashes[ALPHA]);
  expect(await holds(`test -e ${TRASH}/files/${ALPHA}`)).toBe(false);
  await expect(trashed).toBeHidden({ timeout: 30_000 });
});
