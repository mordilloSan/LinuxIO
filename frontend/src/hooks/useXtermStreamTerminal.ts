import { FitAddon } from "@xterm/addon-fit";
import { Terminal } from "@xterm/xterm";
import {
  type RefObject,
  useCallback,
  useEffect,
  useEffectEvent,
  useRef,
} from "react";

import { encodeString, type Stream } from "@/api";
import { copyToClipboard } from "@/utils/clipboard";

type TerminalOptions = NonNullable<ConstructorParameters<typeof Terminal>[0]>;
type ReadyCleanup = (() => void) | void;
type ReadyMode = "animationFrame" | "timeout";

interface UseXtermStreamTerminalOptions {
  background: string;
  enabled: boolean;
  focusDelayMs?: number;
  foreground: string;
  onReady?: (terminal: Terminal) => ReadyCleanup;
  readyMode?: ReadyMode;
  sessionKey?: number | string;
  streamRef: RefObject<Stream | null>;
  terminalOptions?: TerminalOptions;
}

interface UseXtermStreamTerminalResult {
  containerRef: RefObject<HTMLDivElement | null>;
  terminalRef: RefObject<Terminal | null>;
  writeData: (data: Uint8Array) => void;
}

function isCopyShortcut(event: KeyboardEvent) {
  return (
    event.ctrlKey &&
    event.shiftKey &&
    event.key === "C" &&
    !event.altKey &&
    !event.metaKey
  );
}

export function useXtermStreamTerminal({
  background,
  enabled,
  focusDelayMs = 0,
  foreground,
  onReady,
  readyMode = "animationFrame",
  sessionKey,
  streamRef,
  terminalOptions,
}: UseXtermStreamTerminalOptions): UseXtermStreamTerminalResult {
  const containerRef = useRef<HTMLDivElement>(null);
  const fitAddonRef = useRef<FitAddon | null>(null);
  const terminalRef = useRef<Terminal | null>(null);

  // The bytes as they came: xterm decodes UTF-8 across writes, so a character
  // cut in two by a frame boundary still arrives whole. It also follows the
  // output only while the view is at the bottom, so scrollback stays readable.
  const writeData = useCallback((data: Uint8Array) => {
    terminalRef.current?.write(data);
  }, []);

  const getTerminalOptions = useEffectEvent((): TerminalOptions => {
    const baseOptions = terminalOptions ?? {};
    return {
      cursorBlink: true,
      disableStdin: false,
      scrollback: 2000,
      ...baseOptions,
      theme: {
        ...baseOptions.theme,
        background,
        foreground,
      },
    };
  });

  const handleInput = useEffectEvent((data: string) => {
    streamRef.current?.write(encodeString(data));
  });

  const handleKeyDown = useEffectEvent(
    (event: KeyboardEvent, terminal: Terminal) => {
      if (isCopyShortcut(event)) {
        event.preventDefault();
        event.stopPropagation();
        void copyToClipboard(terminal.getSelection());
        return false;
      }

      return true;
    },
  );

  const handleReady = useEffectEvent((terminal: Terminal) =>
    onReady?.(terminal),
  );

  useEffect(() => {
    const terminal = terminalRef.current;
    const fontSize = terminalOptions?.fontSize;
    if (!terminal || fontSize == null) return;

    terminal.options.fontSize = fontSize;
    terminal.refresh(0, terminal.rows - 1);
    fitAddonRef.current?.fit();
  }, [terminalOptions?.fontSize]);

  useEffect(() => {
    const terminal = terminalRef.current;
    if (terminal) {
      terminal.options.theme = {
        ...terminal.options.theme,
        ...terminalOptions?.theme,
        background,
        foreground,
      };
      terminal.refresh(0, terminal.rows - 1);
    }

    if (containerRef.current) {
      containerRef.current.style.background = background;
    }
  }, [background, foreground, terminalOptions?.theme]);

  useEffect(() => {
    if (!enabled || !containerRef.current) return;

    terminalRef.current?.dispose();

    const terminal = new Terminal(getTerminalOptions());
    const fitAddon = new FitAddon();
    let disposed = false;
    let focusTimeoutId: number | null = null;
    let readyCleanup: (() => void) | undefined;
    let readyRafId: number | null = null;
    let readyTimeoutId: number | null = null;

    terminalRef.current = terminal;
    fitAddonRef.current = fitAddon;
    terminal.loadAddon(fitAddon);
    terminal.open(containerRef.current);

    const inputDisposable = terminal.onData((data) => {
      handleInput(data);
    });
    // Only a grid that changed reaches the shell: a container that settles
    // over several frames would otherwise send it a signal for each one.
    const resizeDisposable = terminal.onResize(({ cols, rows }) => {
      streamRef.current?.resize(cols, rows);
    });

    terminal.attachCustomKeyEventHandler((event) => {
      if (event.type !== "keydown") return true;
      return handleKeyDown(event, terminal);
    });

    // Refit whenever the container itself changes size (dialog transitions,
    // sidebar toggles, font loads), not only on window resize.
    const resizeObserver = new ResizeObserver(() => {
      fitAddon.fit();
    });
    resizeObserver.observe(containerRef.current);

    const focusTerminal = () => {
      if (!disposed) {
        terminalRef.current?.focus();
      }
    };

    const runReady = () => {
      if (disposed) return;

      fitAddon.fit();
      const cleanup = handleReady(terminal);
      if (typeof cleanup === "function") {
        readyCleanup = cleanup;
      }

      if (focusDelayMs > 0) {
        focusTimeoutId = window.setTimeout(focusTerminal, focusDelayMs);
      } else {
        focusTerminal();
      }
    };

    if (readyMode === "animationFrame") {
      readyRafId = requestAnimationFrame(runReady);
    } else {
      readyTimeoutId = window.setTimeout(runReady, 0);
    }

    return () => {
      disposed = true;
      if (readyRafId !== null) {
        cancelAnimationFrame(readyRafId);
      }
      if (readyTimeoutId !== null) {
        window.clearTimeout(readyTimeoutId);
      }
      if (focusTimeoutId !== null) {
        window.clearTimeout(focusTimeoutId);
      }

      inputDisposable.dispose();
      resizeDisposable.dispose();
      readyCleanup?.();
      resizeObserver.disconnect();
      terminal.dispose();

      if (terminalRef.current === terminal) {
        terminalRef.current = null;
      }
      if (fitAddonRef.current === fitAddon) {
        fitAddonRef.current = null;
      }
    };
    // `sessionKey` is intentionally trigger-only: callers use it to tear down
    // and recreate the terminal when the backing shell/session changes.
    // oxlint-disable-next-line react/exhaustive-effect-dependencies
  }, [enabled, focusDelayMs, readyMode, sessionKey, streamRef]);

  return {
    containerRef,
    terminalRef,
    writeData,
  };
}
