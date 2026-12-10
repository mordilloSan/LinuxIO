import { randomBytes, randomUUID } from "node:crypto";

import {
  expect,
  type Page,
  test,
  bridgeCall,
  jobIds,
  signInSettled,
  signOutIfSignedIn,
  vmSsh,
  waitForJob,
} from "./vm";

// The Docker routes the other specs leave out. Where the page has a control
// it is pressed: a container edited from its details and updated from its
// card, Start All and Prune All on the dashboard, a stack deleted from the
// Stacks tab. Six routes no page calls (the page stops containers one by one,
// and runs a stack's actions through docker.compose) are called as routes:
// stop_all_running, the four compose_* and clear_icon_cache. Every step is
// read back from Docker on the VM.
//
// Start All, the stop-all route and Prune All act on every container of the
// VM, so the file counts on the other specs leaving none behind, as they do;
// its prune takes stopped containers and unused networks only, never images.
const IMAGE = "busybox:1.37";
// For the update: the older image's content under the newer one's tag.
const OLD_IMAGE = "busybox:1.35";
const NEW_IMAGE = "busybox:1.36";
const RUN = randomBytes(3).toString("hex");
const EDITED = `linuxio-e2e-edit-${RUN}`;
const UPDATED = `linuxio-e2e-update-${RUN}`;
const IDLE = [`linuxio-e2e-idle1-${RUN}`, `linuxio-e2e-idle2-${RUN}`];
const NEVER_STARTED = `linuxio-e2e-idle0-${RUN}`;
const NETWORK = `linuxio-e2e-prune-${RUN}`;
const STACK = `e2e-actions-${RUN}`;
const WAIT = { timeout: 30_000 };

const root = (script: string) => vmSsh("sudo bash -s", script);
const pull = (image: string) =>
  `timeout 120 docker pull -q ${image} >/dev/null || { s=$?; [ $s -ne 124 ] || echo "docker pull ${image} took more than 120 s" >&2; exit $s; }`;
const home = async () => (await vmSsh("echo $HOME")).trim();

const CLEAN = `
docker rm -f $(docker ps -aq --filter name=linuxio-e2e-edit- --filter name=linuxio-e2e-update- --filter name=linuxio-e2e-idle --filter name=linuxio-update-backup-) >/dev/null 2>&1
for project in $(docker compose ls -aq 2>/dev/null | grep '^e2e-actions-'); do docker compose -p "$project" down -t 0 >/dev/null 2>&1; done
docker network rm $(docker network ls -q --filter name=linuxio-e2e-prune-) >/dev/null 2>&1
docker rmi ${NEW_IMAGE} ${OLD_IMAGE} >/dev/null 2>&1
rm -rf /home/*/docker/e2e-actions-*
true
`;

test.beforeAll(async () => {
  test.setTimeout(420_000);
  await root(
    `${CLEAN}\nset -e\n` +
      `docker compose version >/dev/null || { echo "the VM has no Compose plugin, which its seed installs" >&2; exit 1; }` +
      `\n${pull(IMAGE)}\n${pull(OLD_IMAGE)}`,
  );
  // Create Stack offers a folder under ~/docker and refuses while that
  // folder does not exist, as on a clean VM.
  await vmSsh("mkdir -p ~/docker");
});
test.afterAll(() => root(CLEAN));
test.afterEach(({ page }) => signOutIfSignedIn(page));
// The tests share the VM's containers: one that failed leaves the next a
// state it does not expect.
test.describe.configure({ mode: "serial" });

const toastOf = (page: Page, text: string | RegExp) =>
  page.locator("[data-sonner-toast]").filter({ hasText: text });

/** A docker inspect template of a container, as text. */
const inspect = async (name: string, template: string) =>
  (
    await vmSsh(`sudo docker container inspect -f '${template}' ${name}`)
  ).trim();
const state = (name: string) => inspect(name, "{{.State.Status}}");

/**
 * The containers an update or an edit parked: the original stays, stopped
 * and renamed, until its replacement has run ten seconds, and is then removed.
 */
const parked = async () =>
  Number(
    await vmSsh(
      "sudo docker ps -aq --filter name=linuxio-update-backup- | wc -l",
    ),
  );

/** The Containers tab in its card view, narrowed to name by the page's search. */
async function openContainers(page: Page, name: string) {
  await page.goto("/docker/containers");
  const toCards = page.getByRole("button", { name: "Switch to card view" });
  const toTable = page.getByRole("button", { name: "Switch to table view" });
  await expect(toCards.or(toTable)).toBeVisible(WAIT);
  if (await toCards.isVisible()) await toCards.click();
  await page.getByPlaceholder("Search containers…").fill(name);
}

/** Calls a mutation route of the signed-in bridge and expects it to succeed. */
async function mutate(page: Page, route: string, request: unknown) {
  const result = await bridgeCall(page, route, request, randomUUID());
  expect(result, `${route}: ${result.error ?? ""}`).toMatchObject({
    status: "ok",
  });
  return result.data;
}

test("a container edited from its details is recreated with the change", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await root(`docker run -d --name ${EDITED} ${IMAGE} sleep 3600 >/dev/null`);
  const id = await inspect(EDITED, "{{.Id}}");
  await signInSettled(page);
  await openContainers(page, EDITED);
  await page
    .getByRole("button", { name: `Select ${EDITED}`, exact: true })
    .click();
  await page
    .getByRole("button", { name: `Edit ${EDITED}`, exact: true })
    .click();
  const edit = page.getByRole("dialog", { name: `Edit ${EDITED}` });
  await edit.getByRole("textbox", { name: "Command" }).fill("sleep\n7200");
  await edit.getByRole("button", { name: "Review changes" }).click();
  const review = page.getByRole("dialog", {
    name: `Review changes to ${EDITED}`,
  });
  await expect(review).toContainText(`Recreate ${EDITED}?`);
  await review.getByRole("button", { name: "Recreate container" }).click();
  await expect(review).toBeHidden({ timeout: 60_000 });

  // A new container under the old name, running what was typed.
  expect(await inspect(EDITED, "{{.Id}}")).not.toBe(id);
  expect(await inspect(EDITED, "{{json .Config.Cmd}}")).toBe(
    '["sleep","7200"]',
  );
  expect(await state(EDITED)).toBe("running");
  expect(await parked(), "the container it replaced is gone").toBe(0);
});

test("a container whose tag has a newer image is updated from its card", async ({
  page,
}) => {
  test.setTimeout(300_000);
  // The older image under the newer tag: the registry's digest for the tag
  // is then not this image's, which is what an update is.
  await root(
    `set -e\ndocker rmi ${NEW_IMAGE} >/dev/null 2>&1 || true\ndocker tag ${OLD_IMAGE} ${NEW_IMAGE}\n` +
      `docker run -d --name ${UPDATED} ${NEW_IMAGE} sleep 3600 >/dev/null`,
  );
  const oldImage = await inspect(UPDATED, "{{.Image}}");
  const before = await jobIds();
  await signInSettled(page);
  await openContainers(page, UPDATED);
  await page.getByRole("button", { name: "Check container updates" }).click();
  await page
    .getByRole("button", {
      name: `Update available for ${UPDATED}`,
      exact: true,
    })
    .click({ timeout: 120_000 });
  await page.getByRole("menuitem", { name: /^Update/ }).click();
  // The job ends once the replacement has run ten seconds and the original,
  // parked until then, is removed.
  await waitForJob("docker.update_container", before, "completed", {
    timeout: 180_000,
  });
  expect(await parked(), "the container it replaced is gone").toBe(0);
  expect(await inspect(UPDATED, "{{.Image}}")).not.toBe(oldImage);
  expect(await inspect(UPDATED, "{{.Image}}")).toBe(
    (await vmSsh(`sudo docker image inspect -f '{{.Id}}' ${NEW_IMAGE}`)).trim(),
  );
  // The same reference, which the update writes with its registry.
  expect(await inspect(UPDATED, "{{.Config.Image}}")).toMatch(
    new RegExp(`^(docker\\.io/library/)?${NEW_IMAGE.replace(".", "\\.")}$`),
  );
  await expect.poll(() => state(UPDATED), WAIT).toBe("running");
  await root(`docker rm -f ${UPDATED} >/dev/null`);
});

test("Start All starts every stopped container, the stop-all route stops them, and Prune All removes them", async ({
  page,
}) => {
  test.setTimeout(240_000);
  // Two that were stopped, one that was never started (Start All leaves it:
  // it starts what ran before), and a network nothing uses.
  await root(
    `set -e\ndocker rm -f ${EDITED} >/dev/null 2>&1 || true\n` +
      IDLE.map(
        (name) =>
          // KILL as its stop signal: a sleep as PID 1 does not answer TERM,
          // and Docker would wait ten seconds for each.
          `docker run -d --stop-signal KILL --name ${name} ${IMAGE} sleep 3600 >/dev/null && docker kill ${name} >/dev/null`,
      ).join("\n") +
      `\ndocker create --name ${NEVER_STARTED} ${IMAGE} sleep 3600 >/dev/null` +
      `\ndocker network create ${NETWORK} >/dev/null`,
  );
  const states = async () =>
    Promise.all(IDLE.map((name) => state(name))).then((all) => all.join(" "));
  expect(await states()).toBe("exited exited");
  // The three actions below take every container of the VM.
  expect(
    (await vmSsh("sudo docker ps -a --format '{{.Names}}' | sort")).trim(),
    "another spec left a container behind",
  ).toBe([NEVER_STARTED, ...IDLE].join("\n"));
  await signInSettled(page);
  await page.goto("/docker");

  await page.getByRole("button", { name: "Start All", exact: true }).click();
  await expect(toastOf(page, "Started 2 container(s)")).toBeVisible(WAIT);
  expect(await states()).toBe("running running");
  expect(await state(NEVER_STARTED)).toBe("created");

  const stopped = (await mutate(page, "docker.stop_all_running", {})) as {
    stopped: number;
  };
  expect(stopped.stopped).toBe(2);
  expect(await states()).toBe("exited exited");

  await page.getByRole("button", { name: "Prune All", exact: true }).click();
  const prune = page.getByRole("dialog", { name: "Prune System" });
  const options: [RegExp, boolean][] = [
    [/^Stopped Containers/, true],
    [/^Unused Networks/, true],
    [/^Unused Images/, false],
    [/^Build Cache/, false],
    [/^Unused Volumes/, false],
  ];
  for (const [name, wanted] of options) {
    await prune.getByRole("checkbox", { name }).setChecked(wanted);
  }
  await prune.getByRole("button", { name: "Prune Selected (2)" }).click();
  await expect(toastOf(page, "Docker prune completed")).toBeVisible({
    timeout: 60_000,
  });
  expect(
    await vmSsh(
      `sudo docker ps -aq --filter name=linuxio-e2e-idle | wc -l; sudo docker network ls -q --filter name=${NETWORK} | wc -l`,
    ),
    "the stopped containers and the unused network are gone",
  ).toBe("0\n0\n");
  expect(
    await vmSsh(
      `sudo docker image inspect ${IMAGE} >/dev/null 2>&1 && echo kept`,
    ),
    "no image was asked for, and none is taken",
  ).toBe("kept\n");
});

test("a stack is brought up, stopped, restarted and taken down by the compose routes, and deleted with its folder from the page", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const folder = `${await home()}/docker/${STACK}`;
  const services = () =>
    vmSsh(
      `sudo docker ps -a --filter label=com.docker.compose.project=${STACK} --format '{{.Label "com.docker.compose.service"}} {{.State}}'`,
    );
  // The Stacks tab keeps the view it was left in; a stack's card is what
  // carries its Delete here.
  const cardView = async () => {
    const toCards = page.getByRole("button", { name: "Switch to card view" });
    const toTable = page.getByRole("button", { name: "Switch to table view" });
    await expect(toCards.or(toTable)).toBeVisible(WAIT);
    if (await toCards.isVisible()) await toCards.click();
  };
  await signInSettled(page);
  await page.goto("/docker/compose");
  await page.getByRole("button", { name: "Create Stack" }).click();
  const setup = page.getByRole("dialog", {
    name: "Create New Docker Compose Stack",
  });
  await setup.getByLabel("Stack Name").fill(STACK);
  await setup.getByRole("button", { name: "Next" }).click();
  const editor = page.getByRole("dialog", { name: "Docker Compose editor" });
  await editor.getByRole("textbox", { name: "Code editor" }).first().click();
  // stop_grace_period: a sleep as PID 1 does not answer TERM.
  await page.keyboard.insertText(
    `services:\n  app:\n    image: ${IMAGE}\n    command: sleep 3600\n    stop_grace_period: 1s\n`,
  );
  await editor.getByRole("button", { name: "Save", exact: true }).click();
  await page
    .getByRole("dialog", { name: "Stack Saved Successfully" })
    .getByRole("button", { name: "Do Nothing" })
    .click();
  expect(await vmSsh(`ls ${folder}`)).toMatch(/compose\.ya?ml/);

  const project = { projectName: STACK };
  const command = () =>
    inspect(
      `$(sudo docker ps -q --filter label=com.docker.compose.project=${STACK})`,
      "{{json .Config.Cmd}}",
    );
  await mutate(page, "docker.compose_up", project);
  expect(await services()).toBe("app running\n");
  await mutate(page, "docker.compose_stop", project);
  expect(await services()).toBe("app exited\n");
  await mutate(page, "docker.compose_up", project);
  expect(await command()).toBe('["sleep","3600"]');
  // Restart is an up that applies what the file says now: a service whose
  // definition changed is created again, one that did not is left running.
  await vmSsh(`sed -i 's/sleep 3600/sleep 7200/' ${folder}/*compose*.y*ml`);
  await mutate(page, "docker.compose_restart", project);
  expect(await services()).toBe("app running\n");
  expect(await command(), "the restart applied the changed file").toBe(
    '["sleep","7200"]',
  );
  await mutate(page, "docker.compose_down", project);
  expect(await services()).toBe("");

  await page.reload();
  await cardView();
  const card = page
    .getByRole("button")
    .filter({
      has: page.getByRole("button", {
        name: `Open stack ${STACK} details`,
        exact: true,
      }),
    })
    .first();
  await card.getByRole("button", { name: "Delete", exact: true }).click();
  const remove = page.getByRole("dialog", { name: `Delete Stack: ${STACK}` });
  await remove.getByText("Remove containers + delete entire directory").click();
  await expect(remove).toContainText(`Will delete: ${folder}`);
  await remove.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(remove).toBeHidden({ timeout: 60_000 });
  expect(
    await vmSsh(`ls -d ${folder} 2>/dev/null | wc -l`),
    "the stack's folder is gone",
  ).toBe("0\n");
  await expect(
    page.getByRole("button", {
      name: `Open stack ${STACK} details`,
      exact: true,
    }),
  ).toHaveCount(0);
});

test("the icon cache is emptied and what an administrator uploaded is kept", async ({
  page,
}) => {
  const icons = "/var/lib/linuxio/icons";
  // The folders are the package's and the bridge's to make, with their modes.
  await root(
    `touch ${icons}/dashboard-icons/e2e-actions.svg ${icons}/user/e2e-actions.svg`,
  );
  try {
    await signInSettled(page);
    await mutate(page, "docker.clear_icon_cache", {});
    expect(
      await vmSsh(
        `ls ${icons}/dashboard-icons/e2e-actions.svg ${icons}/user/e2e-actions.svg 2>/dev/null; stat -c %a ${icons}/dashboard-icons`,
      ),
    ).toBe(`${icons}/user/e2e-actions.svg\n1777\n`);
  } finally {
    await root(
      `rm -f ${icons}/user/e2e-actions.svg ${icons}/dashboard-icons/e2e-actions.svg`,
    );
  }
});
