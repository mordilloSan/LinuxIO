import { randomBytes } from "node:crypto";

import {
  expect,
  type Page,
  test,
  signIn,
  signOutIfSignedIn,
  vmSsh,
} from "./vm";

// The Docker pages' object routes, driven the way a person does: a network, a
// volume and a container made in their create dialogs, the container started,
// attached to the network and detached, restarted, paused, resumed, stopped,
// started again, killed and removed from its card, then the network, the
// volume and a throwaway image deleted from theirs. Every step is checked on
// the VM with docker inspect, not only on the page.
//
// The container is made in the Create container form (it exists), from the
// busybox image the other specs pull, left stopped (the "Start container after
// creation" box stays off) so that Start is the page's own action. The
// throwaway image is committed from an unstarted container of that image over
// SSH, so it has an ID and a tag of its own: deleting it from the page cannot
// untag busybox, which a plain `docker tag` would let it do (the page removes
// every tag of an image).
//
// Leaves nothing behind: afterAll removes whatever a failed run left. It never
// prunes and never touches an object it did not make.
const IMAGE = "busybox:1.37";
const RUN = randomBytes(3).toString("hex");
const NETWORK = `linuxio-e2e-net-${RUN}`;
const VOLUME = `linuxio-e2e-vol-${RUN}`;
const CONTAINER = `linuxio-e2e-ctr-${RUN}`;
const PROBE_REPO = `linuxio-e2e-probe-${RUN}`;
const PROBE_IMAGE = `${PROBE_REPO}:latest`;
const PROBE_CONTAINER = `linuxio-e2e-probe-ctr-${RUN}`;
const ALIAS = `linuxio-e2e-alias-${RUN}`;

const WAIT = { timeout: 30_000 };

test.beforeAll(async () => {
  test.setTimeout(180_000);
  // A pull stalled on the registry would otherwise use up the test's timeout
  // with no step to blame; timeout(1) exits 124 when it cuts one.
  await vmSsh(
    `sudo timeout 120 docker pull -q ${IMAGE} >/dev/null || { s=$?; [ $s -ne 124 ] || echo "docker pull ${IMAGE} took more than 120 s" >&2; exit $s; }`,
  );
});

test.afterAll(async () => {
  await vmSsh(
    `sudo docker rm -f ${CONTAINER} ${PROBE_CONTAINER} >/dev/null 2>&1 || true; ` +
      `sudo docker network rm ${NETWORK} >/dev/null 2>&1 || true; ` +
      `sudo docker volume rm ${VOLUME} >/dev/null 2>&1 || true; ` +
      `sudo docker rmi ${PROBE_IMAGE} >/dev/null 2>&1 || true`,
  );
});

test.afterEach(async ({ page }) => signOutIfSignedIn(page));

const toastOf = (page: Page, text: string | RegExp) =>
  page.locator("[data-sonner-toast]").filter({ hasText: text });

type Tab = "containers" | "networks" | "volumes" | "images";

/** A Docker tab in its card view, narrowed by the page's own search field. */
async function openTab(page: Page, tab: Tab, filter: string) {
  await page.goto(`/docker/${tab}`);
  const toCards = page.getByRole("button", { name: "Switch to card view" });
  const toTable = page.getByRole("button", { name: "Switch to table view" });
  await expect(toCards.or(toTable)).toBeVisible(WAIT);
  if (await toCards.isVisible()) await toCards.click();
  await page.getByPlaceholder(`Search ${tab}…`).fill(filter);
}

type Kind = "network" | "volume" | "container" | "image";

/** Whether docker still knows the object, as the VM sees it. */
const presence = async (kind: Kind, ref: string) =>
  (
    await vmSsh(
      `sudo docker ${kind} inspect ${ref} >/dev/null 2>&1 && echo present || echo gone`,
    )
  ).trim();

/** A docker inspect template of an object, as text. */
const inspect = async (kind: Kind, ref: string, template: string) =>
  (await vmSsh(`sudo docker ${kind} inspect -f '${template}' ${ref}`)).trim();

const containerState = (template: string) =>
  inspect("container", CONTAINER, `{{.State.${template}}}`);

/** A button on the container's card, whose name carries the container's. */
const cardAction = (page: Page, label: string) =>
  page.getByRole("button", { name: `${label} ${CONTAINER}`, exact: true });

test("a network and a volume made in their dialogs exist in Docker with what was typed", async ({
  page,
}) => {
  await signIn(page);

  await openTab(page, "networks", NETWORK);
  await page.getByRole("button", { name: "Add Network", exact: true }).click();
  const networkDialog = page.getByRole("dialog", { name: "Create network" });
  await networkDialog.getByRole("textbox", { name: /^Name/ }).fill(NETWORK);
  await networkDialog.getByLabel("Allow manual container attachment").check();
  await networkDialog
    .getByRole("button", { name: "Create network", exact: true })
    .click();
  await expect(toastOf(page, `Network "${NETWORK}" created`)).toBeVisible(WAIT);
  await expect(networkDialog).toBeHidden();
  await expect
    .poll(() =>
      inspect("network", NETWORK, "{{.Driver}} {{.Attachable}} {{.Internal}}"),
    )
    .toBe("bridge true false");
  await expect(
    page.getByLabel(`Open network ${NETWORK} details`, { exact: true }),
  ).toBeVisible(WAIT);

  await openTab(page, "volumes", VOLUME);
  await page.getByRole("button", { name: "Add Volume", exact: true }).click();
  const volumeDialog = page.getByRole("dialog", { name: "Create volume" });
  await volumeDialog.getByRole("textbox", { name: /^Name/ }).fill(VOLUME);
  await volumeDialog
    .getByRole("textbox", { name: /^Labels/ })
    .fill(`linuxio.e2e=${RUN}`);
  await volumeDialog
    .getByRole("button", { name: "Create volume", exact: true })
    .click();
  await expect(toastOf(page, `Volume "${VOLUME}" created`)).toBeVisible(WAIT);
  await expect(volumeDialog).toBeHidden();
  await expect
    .poll(() =>
      inspect("volume", VOLUME, '{{.Driver}} {{index .Labels "linuxio.e2e"}}'),
    )
    .toBe(`local ${RUN}`);
  await expect(
    page.getByLabel(`Open volume ${VOLUME} details`, { exact: true }),
  ).toBeVisible(WAIT);
});

test("a container made in the Create container form is stopped until Start runs it", async ({
  page,
}) => {
  await signIn(page);
  await openTab(page, "containers", CONTAINER);

  await page
    .getByRole("button", { name: "Create container", exact: true })
    .click();
  const dialog = page.getByRole("dialog", { name: "Create container" });
  await dialog.getByRole("textbox", { name: /^Name/ }).fill(CONTAINER);
  await dialog.getByLabel("Image").fill(IMAGE);
  // busybox's own command exits at once; one argument to a line.
  await dialog
    .getByRole("button", { name: "Command and entrypoint", exact: true })
    .click();
  await dialog
    .getByRole("textbox", { name: /^Command/ })
    .fill("sleep\ninfinity");
  await dialog
    .getByRole("button", { name: "Create container", exact: true })
    .click();
  await expect(toastOf(page, "Container created")).toBeVisible(WAIT);
  await expect(dialog).toBeHidden();

  await expect.poll(() => containerState("Status")).toBe("created");
  expect(await inspect("container", CONTAINER, "{{.Config.Image}}")).toBe(
    IMAGE,
  );
  expect(await inspect("container", CONTAINER, "{{json .Config.Cmd}}")).toBe(
    '["sleep","infinity"]',
  );

  await cardAction(page, "Start").click(WAIT);
  await expect(toastOf(page, `Container ${CONTAINER} started`)).toBeVisible(
    WAIT,
  );
  await expect.poll(() => containerState("Status")).toBe("running");
});

test("the network's page attaches the running container with an alias and detaches it", async ({
  page,
}) => {
  await signIn(page);
  await openTab(page, "networks", NETWORK);
  await page
    .getByLabel(`Open network ${NETWORK} details`, { exact: true })
    .click(WAIT);

  await page
    .getByRole("button", { name: "Connect container", exact: true })
    .click();
  const connect = page.getByRole("dialog", {
    name: `Connect container to ${NETWORK}`,
  });
  await connect.getByRole("combobox", { name: "Container" }).click();
  await page
    .getByRole("option", { name: new RegExp(`^${CONTAINER} \\(`) })
    .click();
  await connect.getByRole("textbox", { name: /^Aliases/ }).fill(ALIAS);
  await connect
    .getByRole("button", { name: "Connect container", exact: true })
    .click();
  await expect(toastOf(page, "Container connected to network")).toBeVisible(
    WAIT,
  );
  await expect
    .poll(() =>
      inspect(
        "container",
        CONTAINER,
        `{{json (index .NetworkSettings.Networks "${NETWORK}").Aliases}}`,
      ).catch(() => ""),
    )
    .toContain(ALIAS);

  await page
    .getByRole("button", { name: `Disconnect container ${CONTAINER}` })
    .click(WAIT);
  const disconnect = page.getByRole("dialog", {
    name: `Disconnect ${CONTAINER} from ${NETWORK}?`,
  });
  await disconnect
    .getByRole("button", { name: "Disconnect container", exact: true })
    .click();
  await expect(
    toastOf(page, "Container disconnected from network"),
  ).toBeVisible(WAIT);
  await expect
    .poll(() =>
      inspect(
        "container",
        CONTAINER,
        "{{range $name, $_ := .NetworkSettings.Networks}}{{$name}} {{end}}",
      ),
    )
    .not.toContain(NETWORK);
  expect(await containerState("Status")).toBe("running");
});

test("the container's card restarts, pauses, resumes, stops, starts, kills and removes it", async ({
  page,
}) => {
  // Docker waits 10 s for a PID 1 sleep to answer TERM before it kills it.
  test.setTimeout(240_000);
  const toast = (text: string) =>
    expect(toastOf(page, `Container ${CONTAINER} ${text}`)).toBeVisible({
      timeout: 60_000,
    });
  await signIn(page);
  await openTab(page, "containers", CONTAINER);

  const startedAt = await containerState("StartedAt");
  await cardAction(page, "Restart").click(WAIT);
  await toast("restarted");
  await expect.poll(() => containerState("StartedAt")).not.toBe(startedAt);
  expect(await containerState("Status")).toBe("running");

  await cardAction(page, "Pause").click(WAIT);
  await toast("paused");
  await expect.poll(() => containerState("Paused")).toBe("true");
  expect(await containerState("Status")).toBe("paused");

  await cardAction(page, "Unpause").click(WAIT);
  await toast("resumed");
  await expect.poll(() => containerState("Paused")).toBe("false");
  expect(await containerState("Status")).toBe("running");

  await cardAction(page, "Stop").click(WAIT);
  await toast("stopped");
  await expect.poll(() => containerState("Status")).toBe("exited");

  await cardAction(page, "Start").click(WAIT);
  await toast("started");
  await expect.poll(() => containerState("Status")).toBe("running");

  await cardAction(page, "Kill").click(WAIT);
  const kill = page.getByRole("dialog", { name: `Kill ${CONTAINER}?` });
  await kill
    .getByRole("button", { name: "Kill container", exact: true })
    .click();
  await toast("killed");
  await expect.poll(() => containerState("Status")).toBe("exited");
  // 128 + SIGKILL: Docker's own stop would have ended it by TERM first.
  expect(await containerState("ExitCode")).toBe("137");

  await cardAction(page, "Remove").click(WAIT);
  const remove = page.getByRole("dialog", { name: `Remove ${CONTAINER}?` });
  await remove
    .getByRole("button", { name: "Remove container", exact: true })
    .click();
  await toast("removed");
  await expect.poll(() => presence("container", CONTAINER)).toBe("gone");
});

test("the network and the volume are deleted from their detail pages", async ({
  page,
}) => {
  await signIn(page);

  await openTab(page, "networks", NETWORK);
  await page
    .getByLabel(`Open network ${NETWORK} details`, { exact: true })
    .click(WAIT);
  await page
    .getByRole("button", { name: `Delete network ${NETWORK}`, exact: true })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Delete", exact: true })
    .click();
  await expect(
    toastOf(page, `Network "${NETWORK}" deleted successfully`),
  ).toBeVisible(WAIT);
  await expect.poll(() => presence("network", NETWORK)).toBe("gone");

  await openTab(page, "volumes", VOLUME);
  await page
    .getByLabel(`Open volume ${VOLUME} details`, { exact: true })
    .click(WAIT);
  // A volume whose folder the page can open keeps Delete in an actions menu.
  const menu = page.getByRole("button", {
    name: `Actions for volume ${VOLUME}`,
    exact: true,
  });
  const direct = page.getByRole("button", {
    name: `Delete volume ${VOLUME}`,
    exact: true,
  });
  await expect(menu.or(direct)).toBeVisible(WAIT);
  if (await menu.isVisible()) {
    await menu.click();
    await page.getByRole("menuitem", { name: "Delete volume" }).click();
  } else {
    await direct.click();
  }
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Delete", exact: true })
    .click();
  await expect(
    toastOf(page, `Volume "${VOLUME}" deleted successfully`),
  ).toBeVisible(WAIT);
  await expect.poll(() => presence("volume", VOLUME)).toBe("gone");
});

test("a throwaway image is deleted from its detail page and busybox is left alone", async ({
  page,
}) => {
  await vmSsh(
    `sudo docker create --name ${PROBE_CONTAINER} ${IMAGE} >/dev/null && ` +
      `sudo docker commit ${PROBE_CONTAINER} ${PROBE_IMAGE} >/dev/null && ` +
      `sudo docker rm ${PROBE_CONTAINER} >/dev/null`,
  );
  // The page removes every tag of the image it deletes: it must have just one.
  expect(await inspect("image", PROBE_IMAGE, "{{json .RepoTags}}")).toBe(
    `["${PROBE_IMAGE}"]`,
  );
  expect(await inspect("image", PROBE_IMAGE, "{{.Id}}")).not.toBe(
    await inspect("image", IMAGE, "{{.Id}}"),
  );

  await signIn(page);
  await openTab(page, "images", PROBE_REPO);
  await page
    .getByLabel(`Open image ${PROBE_REPO} details`, { exact: true })
    .click(WAIT);
  await page
    .getByRole("button", { name: `Delete image ${PROBE_REPO}`, exact: true })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Delete", exact: true })
    .click();
  await expect(
    toastOf(page, `Image "${PROBE_IMAGE}" deleted successfully`),
  ).toBeVisible(WAIT);
  await expect.poll(() => presence("image", PROBE_IMAGE)).toBe("gone");
  expect(await presence("image", IMAGE)).toBe("present");
});
