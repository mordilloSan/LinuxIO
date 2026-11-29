import { FitAddon } from "@xterm/addon-fit";
import { SearchAddon } from "@xterm/addon-search";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebLinksAddon } from "@xterm/addon-web-links";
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

/** A terminal out of the page, with the addons the hook drives. */
export interface KeptTerminal {
  fitAddon: FitAddon;
  searchAddon: SearchAddon;
  terminal: Terminal;
}

interface UseXtermStreamTerminalOptions {
  background: string;
  enabled: boolean;
  focusDelayMs?: number;
  foreground: string;
  /**
   * A holder that outlives the component. A terminal whose stream is still
   * open is put there when the component goes, not disposed of, and taken
   * from there by the next one, with its screen, scrollback and modes. The
   * owner disposes of a terminal it finds there and no longer wants.
   */
  keep?: { current: KeptTerminal | null };
  /** Ctrl+Shift+F, for a host that has a search field to put the focus in. */
  onFindShortcut?: () => void;
  onReady?: (terminal: Terminal) => ReadyCleanup;
  readyMode?: ReadyMode;
  sessionKey?: number | string;
  streamRef: RefObject<Stream | null>;
  terminalOptions?: TerminalOptions;
}

interface UseXtermStreamTerminalResult {
  containerRef: RefObject<HTMLDivElement | null>;
  /**
   * Selects the match before the current one, or after it with `forward`,
   * and scrolls to it. False when the text is nowhere in the terminal.
   */
  find: (text: string, forward?: boolean) => boolean;
  terminalRef: RefObject<Terminal | null>;
  writeData: (data: Uint8Array) => void;
}

function isShortcut(event: KeyboardEvent, key: string) {
  return (
    event.ctrlKey &&
    event.shiftKey &&
    // Caps Lock turns the letter Shift gives into the small one.
    event.key.toUpperCase() === key &&
    !event.altKey &&
    !event.metaKey
  );
}

export function useXtermStreamTerminal({
  background,
  enabled,
  focusDelayMs = 0,
  foreground,
  keep,
  onFindShortcut,
  onReady,
  readyMode = "animationFrame",
  sessionKey,
  streamRef,
  terminalOptions,
}: UseXtermStreamTerminalOptions): UseXtermStreamTerminalResult {
  const containerRef = useRef<HTMLDivElement>(null);
  const fitAddonRef = useRef<FitAddon | null>(null);
  const searchAddonRef = useRef<SearchAddon | null>(null);
  const terminalRef = useRef<Terminal | null>(null);

  // The bytes as they came: xterm decodes UTF-8 across writes, so a character
  // cut in two by a frame boundary still arrives whole. It also follows the
  // output only while the view is at the bottom, so scrollback stays readable.
  const writeData = useCallback((data: Uint8Array) => {
    terminalRef.current?.write(data);
  }, []);

  const find = (text: string, forward = false) => {
    const search = searchAddonRef.current;
    if (!search) return false;
    return forward ? search.findNext(text) : search.findPrevious(text);
  };

  const getTerminalOptions = useEffectEvent((): TerminalOptions => {
    const baseOptions = terminalOptions ?? {};
    return {
      // The Unicode version below is set through a proposed API.
      allowProposedApi: true,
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
      if (isShortcut(event, "C")) {
        event.preventDefault();
        event.stopPropagation();
        void copyToClipboard(terminal.getSelection());
        return false;
      }
      if (onFindShortcut && isShortcut(event, "F")) {
        event.preventDefault();
        event.stopPropagation();
        onFindShortcut();
        return false;
      }

      return true;
    },
  );

  const handleReady = useEffectEvent((terminal: Terminal) =>
    onReady?.(terminal),
  );

  const getKeep = useEffectEvent(() => keep);
  // Asked at cleanup, for the stream as it is then.
  const hasStream = useEffectEvent(() => streamRef.current !== null);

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

    const holder = getKeep();
    const kept = holder?.current ?? null;
    if (holder) holder.current = null;
    const terminal = kept?.terminal ?? new Terminal(getTerminalOptions());
    const fitAddon = kept?.fitAddon ?? new FitAddon();
    const searchAddon = kept?.searchAddon ?? new SearchAddon();
    let disposed = false;
    let readyRan = false;
    let focusTimeoutId: number | null = null;
    let readyCleanup: (() => void) | undefined;
    let readyRafId: number | null = null;
    let readyTimeoutId: number | null = null;

    terminalRef.current = terminal;
    fitAddonRef.current = fitAddon;
    searchAddonRef.current = searchAddon;
    if (kept) {
      // open() is for a terminal's first place only: a kept one moves with
      // its element, and takes what changed while it was away.
      if (terminal.element) containerRef.current.appendChild(terminal.element);
      const { fontSize, theme } = getTerminalOptions();
      if (fontSize != null) terminal.options.fontSize = fontSize;
      terminal.options.theme = theme;
    } else {
      terminal.loadAddon(fitAddon);
      terminal.loadAddon(searchAddon);
      // A URL in the output opens in a new tab on a click. xterm reports
      // every button released over a link, and the end of a drag inside
      // one: a paste with the middle button, the menu or a selection made
      // in a URL must not open it. The page it opens learns nothing of
      // this one.
      terminal.loadAddon(
        new WebLinksAddon((event, uri) => {
          if (event.button !== 0 || terminal.hasSelection()) return;
          window.open(uri, "_blank", "noopener,noreferrer");
        }),
      );
      // Emoji and other wide characters take the two cells a current shell
      // counts for them; xterm's own table is Unicode 6, and the cursor
      // drifts from where the shell thinks it is.
      terminal.loadAddon(new Unicode11Addon());
      terminal.unicode.activeVersion = "11";
      terminal.open(containerRef.current);
    }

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

    // The page is inert while the app starts (`#root` in index.html), and a
    // focus asked for then is dropped without a word: a terminal that is
    // ready first, as after a quick reload, asks again when the page is let
    // go.
    let inertObserver: MutationObserver | undefined;
    const focusTerminal = () => {
      if (disposed) return;
      terminal.focus();
      const inert = terminal.element?.closest("[inert]");
      if (!inert) return;
      inertObserver = new MutationObserver(() => {
        if (inert.hasAttribute("inert")) return;
        inertObserver?.disconnect();
        terminal.focus();
      });
      inertObserver.observe(inert, { attributeFilter: ["inert"] });
    };

    const runReady = () => {
      if (disposed) return;

      fitAddon.fit();
      const cleanup = handleReady(terminal);
      readyRan = true;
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
      // Read before the owner's cleanup, which forgets the stream. A kept
      // terminal that goes again before it was ready (a page left within a
      // frame, a development double mount) has not been given its stream
      // back yet, and is kept as it came.
      const park = holder != null && (readyRan ? hasStream() : kept !== null);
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
      inertObserver?.disconnect();
      if (park) {
        terminal.element?.remove();
        holder.current = { fitAddon, searchAddon, terminal };
      } else {
        terminal.dispose();
      }

      if (terminalRef.current === terminal) {
        terminalRef.current = null;
      }
      if (fitAddonRef.current === fitAddon) {
        fitAddonRef.current = null;
      }
      if (searchAddonRef.current === searchAddon) {
        searchAddonRef.current = null;
      }
    };
    // `sessionKey` is intentionally trigger-only: callers use it to tear down
    // and recreate the terminal when the backing shell/session changes.
    // oxlint-disable-next-line react/exhaustive-effect-dependencies
  }, [enabled, focusDelayMs, readyMode, sessionKey, streamRef]);

  return {
    containerRef,
    find,
    terminalRef,
    writeData,
  };
}
