import { expect, type Page, test } from "@playwright/test";

const DATA = 0x04;
const BRIDGE_DATA = 0x81;

function dataFrame(streamId: number, text: string): Buffer {
  const payload = Buffer.from(text, "utf8");
  const frame = Buffer.alloc(14 + payload.length);
  frame.writeUInt32BE(streamId, 0);
  frame[4] = DATA;
  frame[5] = BRIDGE_DATA;
  frame.writeUInt32BE(streamId, 6);
  frame.writeUInt32BE(payload.length, 10);
  payload.copy(frame, 14);
  return frame;
}

/** A shell behind the page's WebSocket that prints `greeting` when started. */
async function fakeShell(page: Page, greeting: string) {
  const shell = {
    started: 0,
    typed: "",
    prints: (_text: string) => {},
  };
  await page.routeWebSocket("**/ws", (socket) => {
    let shellId: number | undefined;
    socket.onMessage((message) => {
      if (typeof message === "string") return;
      if (message[4] === 0x01) {
        const { route } = JSON.parse(message.subarray(14).toString()) as {
          route?: string;
        };
        if (route !== "terminal.open") return;
        shell.started += 1;
        const id = message.readUInt32BE(0);
        shellId = id;
        shell.prints = (text) => socket.send(dataFrame(id, text));
        shell.prints(greeting);
      } else if (
        message.readUInt32BE(0) === shellId &&
        message[5] === BRIDGE_DATA
      ) {
        shell.typed += message.subarray(14).toString();
      }
    });
  });
  return shell;
}

test("finds the shell's terminal as it was left, with what it printed since", async ({
  page,
}) => {
  const shell = await fakeShell(page, "first line\r\n$ ");

  await page.goto("/terminal");
  const rows = page.locator(".xterm-rows");
  await expect(rows).toContainText("first line");

  await page.getByRole("button", { name: "Leave terminal" }).click();
  await expect(page.locator(".xterm")).toHaveCount(0);
  shell.prints("printed while away\r\n$ ");

  await page.getByRole("button", { name: "Back to terminal" }).click();
  await expect(rows).toContainText("printed while away");
  // The terminal that was left, not a new one the output is replayed into:
  // every line is there once, and no second shell was asked for.
  expect((await rows.innerText()).match(/first line/g)).toHaveLength(1);
  expect(shell.started).toBe(1);

  // Left again before the page had a frame to set the terminal up in, as a
  // quick click through the menu does: it is still kept for the next visit.
  await page.getByRole("button", { name: "Leave terminal" }).click();
  await page.evaluate(async () => {
    const leave = document.querySelector<HTMLButtonElement>("main button");
    leave?.click();
    // React shows the page in a microtask; no frame comes before the second
    // click.
    await Promise.resolve();
    leave?.click();
  });
  await expect(page.locator(".xterm")).toHaveCount(0);
  await page.getByRole("button", { name: "Back to terminal" }).click();
  await expect(rows).toContainText("first line");
  expect(shell.started).toBe(1);

  // It is the page's terminal again: keys reach the shell.
  await expect(page.locator(".xterm-helper-textarea")).toBeFocused();
  await page.keyboard.type("ls");
  await expect.poll(() => shell.typed).toBe("ls");
});

test("searches the output and opens a link in it", async ({
  context,
  page,
}) => {
  await context.route("https://example.com/**", (route) =>
    route.fulfill({ body: "guide", contentType: "text/plain" }),
  );
  await fakeShell(
    page,
    "needle one\r\nread https://example.com/guide\r\nneedle two\r\n$ ",
  );
  await page.goto("/terminal");
  const rows = page.locator(".xterm-rows");
  await expect(rows).toContainText("needle two");

  // Ctrl+Shift+F in the terminal goes to the search field.
  await expect(page.locator(".xterm-helper-textarea")).toBeFocused();
  await page.keyboard.press("Control+Shift+F");
  const field = page.getByLabel("Search the terminal");
  await expect(field).toBeFocused();

  // The match nearest the latest output first, then the one before it.
  const selection = page.locator(".xterm-selection div").first();
  await field.fill("needle");
  await expect(selection).toBeVisible();
  const latest = await selection.boundingBox();
  await field.press("Enter");
  await expect
    .poll(async () => (await selection.boundingBox())?.y)
    .toBeLessThan(latest?.y ?? 0);
  await field.press("Shift+Enter");
  await expect
    .poll(async () => (await selection.boundingBox())?.y)
    .toBe(latest?.y);

  await field.fill("nowhere");
  await expect(page.getByRole("status")).toHaveText("No match");

  // A URL in the output opens in a tab of its own.
  const link = await rows.getByText("https://example.com/guide").boundingBox();
  if (!link) throw new Error("the link is not on the screen");
  const opening = page.waitForEvent("popup");
  await page.mouse.move(link.x + link.width - 40, link.y + link.height / 2);
  await page.mouse.down();
  await page.mouse.up();
  const opened = await opening;
  await opened.waitForURL("https://example.com/guide");
});
