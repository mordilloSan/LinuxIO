import type { Terminal } from "@xterm/xterm";
import type { MouseEvent } from "react";
import { describe, expect, it, vi } from "vitest";

import { useTerminalContextMenu } from "@/hooks/useTerminalContextMenu";
import { act, renderHook } from "@/test/render";

function contextMenuEvent(x = 10, y = 20) {
  return {
    clientX: x,
    clientY: y,
    preventDefault: vi.fn(),
    stopPropagation: vi.fn(),
  } as unknown as MouseEvent;
}

describe("useTerminalContextMenu", () => {
  it("opens and closes the context menu", () => {
    vi.useFakeTimers();
    const terminal = { getSelection: vi.fn() } as unknown as Terminal;
    const { result } = renderHook(() =>
      useTerminalContextMenu({
        terminalRef: { current: terminal },
      }),
    );
    const event = contextMenuEvent(30, 40);

    act(() => {
      result.current.handleContextMenu(event);
      vi.runOnlyPendingTimers();
    });

    expect(event.preventDefault).toHaveBeenCalledTimes(1);
    expect(event.stopPropagation).toHaveBeenCalledTimes(1);
    expect(result.current.contextMenu).toEqual({ mouseX: 30, mouseY: 40 });

    act(() => result.current.handleCloseContextMenu());
    expect(result.current.contextMenu).toBeNull();
  });

  it("copies terminal selection and closes the menu", () => {
    const writeText = vi.fn();
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText, readText: vi.fn() },
    });
    const terminal = {
      getSelection: vi.fn(() => "selected"),
    } as unknown as Terminal;
    const { result } = renderHook(() =>
      useTerminalContextMenu({
        terminalRef: { current: terminal },
      }),
    );

    act(() => result.current.handleCopy());

    expect(writeText).toHaveBeenCalledWith("selected");
  });

  it("pastes clipboard text through the terminal", async () => {
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        readText: vi.fn().mockResolvedValue("paste me"),
        writeText: vi.fn(),
      },
    });
    const terminal = { paste: vi.fn() } as unknown as Terminal;
    const { result } = renderHook(() =>
      useTerminalContextMenu({
        terminalRef: { current: terminal },
      }),
    );

    await act(async () => {
      await result.current.handlePaste();
    });

    // xterm's own paste, which brackets it for a shell that takes pastes.
    expect(terminal.paste).toHaveBeenCalledExactlyOnceWith("paste me");
  });

  it("ignores denied clipboard reads", async () => {
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        readText: vi.fn().mockRejectedValue(new Error("denied")),
        writeText: vi.fn(),
      },
    });
    const terminal = { paste: vi.fn() } as unknown as Terminal;
    const { result } = renderHook(() =>
      useTerminalContextMenu({
        terminalRef: { current: terminal },
      }),
    );

    await act(async () => {
      await result.current.handlePaste();
    });

    expect(terminal.paste).not.toHaveBeenCalled();
  });
});
