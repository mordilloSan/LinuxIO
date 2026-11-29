// The Terminal page against a real bridge: who the shell runs as, and that the
// bridge keeps it through a reload of the page.
import { expect, type Page, test } from "@playwright/test";

import { signIn, signOutIfSignedIn, vmSsh } from "./vm";

const WAIT = { timeout: 20_000 };

/**
 * Types a line into the terminal and returns what `answer` captures in the
 * output. The line as typed must not match: for `echo name=$VALUE` ask for
 * what a value starts with, /name=(\/\S+)/, and not for /name=(\S+)/.
 */
async function run(page: Page, command: string, answer: RegExp) {
  await page.keyboard.type(command);
  await page.keyboard.press("Enter");
  const rows = page.locator(".xterm-rows");
  let found = "";
  await expect
    .poll(async () => {
      found = (await rows.innerText()).match(answer)?.[1] ?? "";
      return found;
    }, WAIT)
    .not.toBe("");
  return found;
}

const alive = (pid: string) =>
  vmSsh(`test -d /proc/${pid} && echo alive || echo gone`);

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

test("runs the user's login shell with their groups, and keeps it through a reload", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/terminal");
  const rows = page.locator(".xterm-rows");
  const keys = page.locator(".xterm-helper-textarea");
  await expect(keys).toBeFocused(WAIT);

  // The test user signs in as an administrator, so the bridge is root: the
  // shell still has the user's groups and runtime folder, as over SSH.
  const overSsh = (await vmSsh("id -G | wc -w")).trim();
  expect(Number(overSsh)).toBeGreaterThan(1);
  expect(await run(page, "echo groups=$(id -G | wc -w)", /groups=(\d+)/)).toBe(
    overSsh,
  );
  const uid = await run(page, "echo uid=$(id -u)", /uid=(\d+)/);
  expect(await run(page, "echo xdg=$XDG_RUNTIME_DIR", /xdg=(\/\S+)/)).toBe(
    `/run/user/${uid}`,
  );
  // A login shell, by the name its account has in /etc/passwd.
  const shell = (await vmSsh('getent passwd "$USER" | cut -d: -f7')).trim();
  expect(await run(page, "echo shell=$SHELL", /shell=(\/\S+)/)).toBe(shell);
  expect(await run(page, "echo zero=$0", /zero=(-\S+)/)).toBe(
    `-${shell.split("/").pop()}`,
  );

  // A reload: the same shell, with what it printed before.
  const pid = await run(page, "echo before=$$", /before=(\d+)/);
  await page.reload();
  await expect(rows).toContainText(`before=${pid}`, WAIT);
  await expect(keys).toBeFocused(WAIT);
  expect(await run(page, "echo after=$$", /after=(\d+)/)).toBe(pid);

  // A full-screen program draws itself again for the page that comes back,
  // on its own screen, and gives the shell's screen back when it is left.
  await page.keyboard.type("less /etc/passwd");
  await page.keyboard.press("Enter");
  await expect(rows).toContainText("root:x:0:0", WAIT);
  await page.reload();
  await expect(rows).toContainText("root:x:0:0", WAIT);
  await expect(rows).not.toContainText(`after=${pid}`);
  await expect(keys).toBeFocused(WAIT);
  await page.keyboard.press("q");
  await expect(rows).toContainText(`after=${pid}`, WAIT);
  expect(await run(page, "echo again=$$", /again=(\d+)/)).toBe(pid);

  // Reset terminal ends that shell and starts another.
  await page.getByRole("button", { name: "Reset terminal" }).click();
  expect(await run(page, "echo reset=$$", /reset=(\d+)/)).not.toBe(pid);
  await expect.poll(() => alive(pid), WAIT).toContain("gone");
});
