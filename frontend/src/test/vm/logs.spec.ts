// The Logs page against the VM's own journal: a line written with logger(1)
// after the page has its backlog reaches it through the follower
// (logs.general.follow), and the Live switch ends the journalctl the bridge
// follows with.
import { expect, test, signIn, signOutIfSignedIn, vmSsh } from "./vm";

const ID = Math.random().toString(36).slice(2, 8);
const TAG = "linuxio-e2e-follow";
const LINE = `followed line ${ID}`;
const WAIT = { timeout: 30_000 };

/** How many `journalctl --follow` run on the VM: the bridge's, or none. */
const followers = async () =>
  Number(await vmSsh("pgrep -fc '[j]ournalctl .*--follow' || true"));

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

test("a line written to the journal reaches the Logs page while it follows", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/logs");
  // The backlog is in: what comes now comes from the follower.
  await expect(page.getByText(/^[1-9]\d* (of \d+ )?shown/)).toBeVisible(WAIT);
  await expect.poll(followers, WAIT).toBe(1);
  await page.getByLabel("Search logs").fill(ID);
  await expect(page.getByText(/^0 shown/)).toBeVisible(WAIT);

  await vmSsh(`logger -t ${TAG} '${LINE}'`);
  const table = page.getByRole("table", { name: "General logs" });
  await expect(table.getByText(LINE)).toBeVisible(WAIT);
  await expect(table.getByText(TAG, { exact: true })).toBeVisible();

  // Live off closes the stream, and the bridge stops following.
  await page.getByLabel("Live").uncheck();
  await expect.poll(followers, WAIT).toBe(0);
});
