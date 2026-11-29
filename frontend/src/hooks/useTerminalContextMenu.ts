import { type Terminal } from "@xterm/xterm";
import {
  type MouseEvent,
  type RefObject,
  useCallback,
  useEffect,
  useRef,
  useState,
} from "react";

import { copyToClipboard } from "@/utils/clipboard";

export interface TerminalContextMenuPosition {
  mouseX: number;
  mouseY: number;
}

interface UseTerminalContextMenuOptions {
  terminalRef: RefObject<Terminal | null>;
}

interface UseTerminalContextMenuResult {
  contextMenu: TerminalContextMenuPosition | null;
  handleCloseContextMenu: () => void;
  handleContextMenu: (event: MouseEvent) => void;
  handleCopy: () => void;
  handlePaste: () => Promise<void>;
}

export function useTerminalContextMenu({
  terminalRef,
}: UseTerminalContextMenuOptions): UseTerminalContextMenuResult {
  const [contextMenu, setContextMenu] =
    useState<TerminalContextMenuPosition | null>(null);
  const openTimerRef = useRef<number | null>(null);

  const clearOpenTimer = useCallback(() => {
    if (openTimerRef.current !== null) {
      window.clearTimeout(openTimerRef.current);
      openTimerRef.current = null;
    }
  }, []);

  const handleCloseContextMenu = useCallback(() => {
    clearOpenTimer();
    setContextMenu(null);
  }, [clearOpenTimer]);

  const handleContextMenu = useCallback(
    (event: MouseEvent) => {
      event.preventDefault();
      event.stopPropagation();

      const wasOpen = contextMenu !== null;
      const mouseX = event.clientX;
      const mouseY = event.clientY;

      clearOpenTimer();
      setContextMenu(null);

      if (!wasOpen) {
        openTimerRef.current = window.setTimeout(() => {
          setContextMenu({ mouseX, mouseY });
          openTimerRef.current = null;
        }, 0);
      }
    },
    [clearOpenTimer, contextMenu],
  );

  const handleCopy = useCallback(() => {
    void copyToClipboard(terminalRef.current?.getSelection() ?? "");
    handleCloseContextMenu();
  }, [handleCloseContextMenu, terminalRef]);

  const handlePaste = useCallback(async () => {
    try {
      const text = await navigator.clipboard.readText();
      // Through xterm, like a keyboard paste: it marks the text as a paste
      // for a shell that asked for that, which then does not run its lines.
      terminalRef.current?.paste(text);
    } catch {
      // Clipboard read denied or unavailable; ignore.
    }
    handleCloseContextMenu();
  }, [handleCloseContextMenu, terminalRef]);

  useEffect(() => {
    const handleBlur = () => {
      handleCloseContextMenu();
    };
    window.addEventListener("blur", handleBlur);
    return () => {
      window.removeEventListener("blur", handleBlur);
    };
  }, [handleCloseContextMenu]);

  useEffect(() => clearOpenTimer, [clearOpenTimer]);

  return {
    contextMenu,
    handleCloseContextMenu,
    handleContextMenu,
    handleCopy,
    handlePaste,
  };
}
