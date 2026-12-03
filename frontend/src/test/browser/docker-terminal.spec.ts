import { expect, test } from "@playwright/test";

test("types spaces in a container shell without dragging its card", async ({
  page,
}) => {
  let input = "";
  let endShell = () => {};
  await page.routeWebSocket("**/ws", (socket) => {
    let terminalId: number | undefined;
    endShell = () => {
      const fin = Buffer.alloc(5);
      fin.writeUInt32BE(terminalId ?? 0, 0);
      fin[4] = 0x08;
      socket.send(fin);
    };
    socket.onMessage((message) => {
      if (typeof message === "string") return;
      if (message[4] === 0x01) {
        const { route } = JSON.parse(message.subarray(14).toString());
        if (route === "container.open") terminalId = message.readUInt32BE(0);
      } else if (
        message.readUInt32BE(0) === terminalId &&
        message[5] === 0x81
      ) {
        input += message.subarray(14).toString();
        const echo = Buffer.from(message);
        echo[4] = 0x04;
        socket.send(echo);
      }
    });
  });

  await page.goto("/docker/container-actions");
  await page
    .getByRole("button", { name: "Terminal example", exact: true })
    .click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.locator(".xterm-helper-textarea")).toBeFocused();
  await page.keyboard.type("echo hello  world ");
  await page.keyboard.press("Enter");
  await expect.poll(() => input).toBe("echo hello  world \r");
  await expect(page.locator(".sc-drag-overlay")).toHaveCount(0);

  // Escape is the shell's (vi cannot do without it): it reaches the
  // container and the dialog stays.
  await page.keyboard.press("Escape");
  await expect.poll(() => input).toBe("echo hello  world \r\u001b");
  await expect(dialog).toBeVisible();
  // Once the shell has ended the keyboard closes the dialog: exit, Escape.
  endShell();
  // The fake shell echoed the Escape, which takes the notice's first two
  // characters as the rest of its sequence.
  await expect(dialog.locator(".xterm-rows")).toContainText("shell has ended");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await page.locator(".sortable-card").focus();
  await page.keyboard.press("Space");
  await expect(page.locator(".sc-drag-overlay")).toBeVisible();
  // dnd-kit listens for the drop key from a setTimeout queued at drag start,
  // and Chromium runs input before timers: run that timer before Space.
  await page.evaluate(() => new Promise((resolve) => setTimeout(resolve)));
  await page.keyboard.press("Space");
  await expect(page.locator(".sc-drag-overlay")).toHaveCount(0);
});
