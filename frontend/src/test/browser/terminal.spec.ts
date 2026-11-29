import { expect, test } from "@playwright/test";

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

test("finds the shell's terminal as it was left, with what it printed since", async ({
  page,
}) => {
  let shells = 0;
  let typed = "";
  let shellPrints: (text: string) => void = () => {};
  await page.routeWebSocket("**/ws", (socket) => {
    let shellId: number | undefined;
    socket.onMessage((message) => {
      if (typeof message === "string") return;
      if (message[4] === 0x01) {
        const { route } = JSON.parse(message.subarray(14).toString()) as {
          route?: string;
        };
        if (route !== "terminal.open") return;
        shells += 1;
        const id = message.readUInt32BE(0);
        shellId = id;
        shellPrints = (text) => socket.send(dataFrame(id, text));
        shellPrints("first line\r\n$ ");
      } else if (
        message.readUInt32BE(0) === shellId &&
        message[5] === BRIDGE_DATA
      ) {
        typed += message.subarray(14).toString();
      }
    });
  });

  await page.goto("/terminal");
  const rows = page.locator(".xterm-rows");
  await expect(rows).toContainText("first line");

  await page.getByRole("button", { name: "Leave terminal" }).click();
  await expect(page.locator(".xterm")).toHaveCount(0);
  shellPrints("printed while away\r\n$ ");

  await page.getByRole("button", { name: "Back to terminal" }).click();
  await expect(rows).toContainText("printed while away");
  // The terminal that was left, not a new one the output is replayed into:
  // every line is there once, and no second shell was asked for.
  expect((await rows.innerText()).match(/first line/g)).toHaveLength(1);
  expect(shells).toBe(1);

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
  expect(shells).toBe(1);

  // It is the page's terminal again: keys reach the shell.
  await expect(page.locator(".xterm-helper-textarea")).toBeFocused();
  await page.keyboard.type("ls");
  await expect.poll(() => typed).toBe("ls");
});
