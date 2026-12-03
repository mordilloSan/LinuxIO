import { useLocation, useNavigate } from "@tanstack/react-router";
import { useMemo, useRef, useState, useSyncExternalStore } from "react";

import {
  openTerminalLoginStream,
  openTerminalStream,
  useStreamMux,
} from "@/api";
import { type AssistantAgentId, isAssistantAgentId } from "@/api/acp/agents";
import TerminalContextMenu from "@/components/terminal/TerminalContextMenu";
import AppActionIconButton from "@/components/ui/AppActionIconButton";
import AppHeaderSearch from "@/components/ui/AppHeaderSearch";
import AppTypography from "@/components/ui/AppTypography";
import { useConfigValue } from "@/hooks/useConfig";
import { useLiveStream } from "@/hooks/useLiveStream";
import { useTerminalContextMenu } from "@/hooks/useTerminalContextMenu";
import {
  type KeptTerminal,
  useXtermStreamTerminal,
} from "@/hooks/useXtermStreamTerminal";
import { useAppTheme } from "@/theme";
import { alpha } from "@/theme/colorUtils";
import { cardBorderRadius, shadowSm } from "@/theme/constants";
import { listenForTypedCommands } from "@/utils/terminalTab";

import { typedCommandFromState, typedCommandInput } from "./typedCommand";

import "@xterm/xterm/css/xterm.css";
import "@/components/terminal/terminal-tokens.css";
import "@fontsource/jetbrains-mono/400.css";
import "@fontsource/jetbrains-mono/700.css";

interface TerminalLogin {
  agent: AssistantAgentId;
  args: string[];
}

declare module "@tanstack/react-router" {
  // Set by the Assistant when it sends the user to log an agent in. History
  // state, not the URL: a crafted link must not choose the agent's arguments.
  interface HistoryState {
    terminalLogin?: TerminalLogin;
    // Set by the Assistant's "Open in terminal": a command to type, never to
    // run. History state for the same reason: a link must not choose it.
    terminalCommand?: string;
  }
}

// History state is only ever set by in-app navigation, but it is still
// untrusted input to a process spawn: validate before use.
function terminalLoginFromState(value: unknown): TerminalLogin | null {
  if (typeof value !== "object" || value === null) return null;
  const { agent, args } = value as { agent?: unknown; args?: unknown };
  if (!isAssistantAgentId(agent)) return null;
  if (!Array.isArray(args) || !args.every((arg) => typeof arg === "string")) {
    return null;
  }
  return { agent, args };
}

const MIN_FONT = 10;
const MAX_FONT = 28;

// The shell's terminal while the page is away: the shell goes on writing to
// it, so a return finds the screen, the scrollback and the modes (bracketed
// paste, a full-screen program) as they are, not a replay of the last output.
const keptShell: { current: KeptTerminal | null } = { current: null };

// How long a shell gets to show its prompt before a command is typed anyway.
const PROMPT_WAIT_MS = 1500;
// When this page started each shell. A stream that already exists is not
// proof of a prompt: the terminal can be set up again, or the page left and
// opened again, while the shell it started a moment ago is still not reading.
const shellStartedAt = new WeakMap<object, number>();

// Shells seen to turn bracketed paste on or off. Such a shell has it on
// exactly while it sits at its prompt; one that never does (an older bash)
// gives no such sign.
const shellsWithPasteMode = new WeakSet<object>();

function hadTimeForPrompt(stream: object) {
  const startedAt = shellStartedAt.get(stream) ?? -Infinity;
  return Date.now() - startedAt >= PROMPT_WAIT_MS;
}

// The name of this browser tab's shell. The bridge keeps a named shell when
// its stream goes away, so after a reload, or a connection that dropped, the
// tab asks for the same name and gets its shell back. Session storage is what
// a reload keeps and another tab does not share.
const SHELL_ID_KEY = "linuxio-terminal-shell";
// Where the browser gives the page no session storage: until a reload.
let unstoredShellId: string | null = null;

const newShellId = () =>
  `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;

function shellId(renew: boolean) {
  try {
    const stored = renew ? null : sessionStorage.getItem(SHELL_ID_KEY);
    if (stored) return stored;
    const id = newShellId();
    sessionStorage.setItem(SHELL_ID_KEY, id);
    return id;
  } catch {
    if (renew || unstoredShellId === null) unstoredShellId = newShellId();
    return unstoredShellId;
  }
}

/**
 * This tab's shell: the one the bridge still has under the tab's name, or a
 * new one. `renew` asks for a shell under a new name, after the old one was
 * ended on purpose and may not be gone yet.
 */
function startShell(cols: number, rows: number, renew = false) {
  const stream = openTerminalStream(cols, rows, shellId(renew));
  if (stream) shellStartedAt.set(stream, Date.now());
  return stream;
}

const TERMINAL_FONT = "JetBrains Mono";
const TERMINAL_FONT_STACK = `"${TERMINAL_FONT}", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`;

let terminalFontsReady = false;
let terminalFontsLoading = false;
const terminalFontListeners = new Set<() => void>();

function markTerminalFontsReady() {
  terminalFontsReady = true;
  terminalFontListeners.forEach((listener) => listener());
}

function loadTerminalFonts() {
  if (terminalFontsReady || terminalFontsLoading) return;

  if (
    typeof document === "undefined" ||
    typeof document.fonts?.load !== "function"
  ) {
    markTerminalFontsReady();
    return;
  }

  terminalFontsLoading = true;
  void Promise.all([
    document.fonts.load(`1em "${TERMINAL_FONT}"`),
    document.fonts.load(`bold 1em "${TERMINAL_FONT}"`),
  ]).then(markTerminalFontsReady, markTerminalFontsReady);
}

function subscribeToTerminalFonts(listener: () => void) {
  terminalFontListeners.add(listener);
  loadTerminalFonts();
  return () => terminalFontListeners.delete(listener);
}

function getTerminalFontsReady() {
  return (
    typeof document !== "undefined" &&
    (typeof document.fonts?.load !== "function" || terminalFontsReady)
  );
}

// One Dark / One Light ANSI palettes: the xterm defaults are the harsh
// pure-RGB primaries, which is most of what makes `ls` output look dated.
const ANSI_DARK = {
  black: "#3B4252",
  red: "#E06C75",
  green: "#98C379",
  yellow: "#E5C07B",
  blue: "#61AFEF",
  magenta: "#C678DD",
  cyan: "#56B6C2",
  white: "#DCDFE4",
  brightBlack: "#5C6370",
  brightRed: "#E06C75",
  brightGreen: "#98C379",
  brightYellow: "#E5C07B",
  brightBlue: "#61AFEF",
  brightMagenta: "#C678DD",
  brightCyan: "#56B6C2",
  brightWhite: "#FFFFFF",
};
const ANSI_LIGHT = {
  black: "#383A42",
  red: "#CA1243",
  green: "#50A14F",
  yellow: "#C18401",
  blue: "#4078F2",
  magenta: "#A626A4",
  cyan: "#0184BC",
  white: "#FAFAFA",
  brightBlack: "#A0A1A7",
  brightRed: "#CA1243",
  brightGreen: "#50A14F",
  brightYellow: "#C18401",
  brightBlue: "#4078F2",
  brightMagenta: "#A626A4",
  brightCyan: "#0184BC",
  brightWhite: "#FFFFFF",
};

const TerminalXTerm = () => {
  const theme = useAppTheme();

  const { isOpen, getStream } = useStreamMux();
  const navigate = useNavigate();
  const locationState = useLocation().state;
  // Set when the Assistant sends the user here to log an agent in.
  const login = terminalLoginFromState(locationState.terminalLogin);
  // A command the Assistant asks to have typed; a login PTY is not a shell.
  const command = login
    ? null
    : typedCommandFromState(locationState.terminalCommand);
  const pendingCommand = useRef<string | null>(null);
  // What the shell's stream is opened with, kept for Reset: the shell it
  // starts is typed into and announced like the first one.
  const shellHandlers = useRef<{
    onClose: () => void;
    onData: (data: Uint8Array) => void;
    onProgress: (mark: unknown) => void;
  } | null>(null);
  // The shell PTY persists server-side across page visits: never close it on
  // unmount, only forget it (a return finds it again via getStream). A login
  // PTY is separate and ends when the user leaves the page.
  const { streamRef, openStream, closeStream, forgetStream } = useLiveStream({
    closeOnUnmount: Boolean(login),
  });
  const [fontSize, setConfigFontSize] = useConfigValue("terminalFontSize");

  // xterm measures its cell grid once on open; opening before the bundled
  // font is available would leave a mismatched grid until the next resize.
  const fontsReady = useSyncExternalStore(
    subscribeToTerminalFonts,
    getTerminalFontsReady,
    () => false,
  );

  const terminalTheme = useMemo(
    () => ({
      ...(theme.palette.mode === "light" ? ANSI_LIGHT : ANSI_DARK),
      cursor: theme.palette.primary.main,
      cursorAccent: theme.palette.background.default,
      selectionBackground: alpha(theme.palette.primary.main, 0.35),
    }),
    [theme],
  );
  const terminalOptions = useMemo(
    () => ({
      fontFamily: TERMINAL_FONT_STACK,
      fontSize,
      theme: terminalTheme,
    }),
    [fontSize, terminalTheme],
  );

  const [search, setSearch] = useState("");
  const [noMatch, setNoMatch] = useState(false);
  const searchBox = useRef<HTMLDivElement>(null);

  const {
    containerRef: termRef,
    find,
    terminalRef: xterm,
    writeData,
  } = useXtermStreamTerminal({
    background: theme.palette.background.default,
    enabled: fontsReady,
    foreground: theme.palette.text.primary,
    // A login runs in a terminal of its own, beside the kept shell's.
    keep: login ? undefined : keptShell,
    onFindShortcut: () => searchBox.current?.querySelector("input")?.focus(),
    onReady: (terminal) => {
      if (!isOpen) return;

      const existing = login ? null : getStream("terminal.open");
      // The kept terminal read the shell's paste mode while the page was away.
      if (existing && terminal.modes.bracketedPasteMode)
        shellsWithPasteMode.add(existing);
      const pasteModeSet = (params: (number | number[])[]) => {
        if (params.includes(2004) && streamRef.current)
          shellsWithPasteMode.add(streamRef.current);
        return false;
      };
      const pasteModeHooks = [
        terminal.parser.registerCsiHandler(
          { prefix: "?", final: "h" },
          pasteModeSet,
        ),
        terminal.parser.registerCsiHandler(
          { prefix: "?", final: "l" },
          pasteModeSet,
        ),
      ];
      // Between the bridge's two replay marks (see onProgress below).
      let replaying = false;
      // A command from another tab arrives with nobody looking at this one.
      // Typed into a program in the foreground it would be that program's
      // keystrokes, so where the shell shows when it is at its prompt, the
      // command waits for that.
      let fromOtherTab = false;
      // Asked each time: a command from another tab can come long after this.
      const atPrompt = () => {
        const stream = streamRef.current;
        return stream !== null && hadTimeForPrompt(stream);
      };
      // Types the Assistant's command once that cannot run it: one line at
      // once, several lines when the shell takes them as a single paste.
      // A shell started just now is not reading yet: the terminal would echo
      // the command above the prompt and the shell would show it again after
      // it. Turning bracketed paste on is the shell saying its prompt is up;
      // `settled` is for the shell that never does.
      const typePending = (settled = atPrompt()) => {
        const pending = pendingCommand.current;
        // During a replay the terminal sends nothing: the command would be
        // taken as typed and never reach the shell.
        if (pending === null || replaying) return;
        const takesPastes = terminal.modes.bracketedPasteMode;
        const stream = streamRef.current;
        const waitsForPrompt =
          fromOtherTab && stream !== null && shellsWithPasteMode.has(stream);
        if (!takesPastes && (waitsForPrompt || !settled)) return;
        const input = typedCommandInput(pending, takesPastes);
        if (input === null) return;
        pendingCommand.current = null;
        // As if typed: xterm passes it on to the PTY like any keystroke.
        terminal.input(input);
        terminal.focus();
      };

      let disposed = false;
      // What the bridge gave as its reason for closing the stream.
      let closedBecause: string | null = null;
      const handlers = {
        // Straight to this terminal, not to whichever the page shows: the
        // shell's handlers stay bound while the page is away.
        onData: (data: Uint8Array) => {
          terminal.write(data);
          // After xterm has parsed the output, which may be the prompt that
          // turns bracketed paste on.
          if (pendingCommand.current !== null)
            terminal.write("", () => typePending());
        },
        // The bridge found this tab's shell again and shows its earlier
        // output between two marks. Until the second the terminal sends
        // nothing: a question in that output (where is the cursor, what are
        // the colours) was answered when it was asked, and a second answer
        // would be typed into the shell.
        // It also says why it closes a stream whose shell has not ended:
        // another tab took the shell, or the sign-in has no room for one.
        onProgress: (mark: unknown) => {
          const { replay, notice } = (mark ?? {}) as {
            notice?: unknown;
            replay?: unknown;
          };
          if (typeof notice === "string") closedBecause = notice;
          if (replay === true) {
            replaying = true;
            terminal.reset();
            terminal.options.disableStdin = true;
          } else if (replay === false) {
            // Once xterm has parsed the output before the mark.
            terminal.write("", () => {
              terminal.options.disableStdin = false;
              replaying = false;
              typePending();
            });
          }
        },
        onClose: () => {
          // A stream can report its end twice (a close frame and the end of
          // its transport), and the terminal is gone after the first.
          if (disposed) return;
          if (keptShell.current?.terminal === terminal) {
            // The shell ended with nobody looking, or the connection went:
            // the next visit starts a new shell in a new terminal.
            keptShell.current = null;
            disposed = true;
            terminal.dispose();
            return;
          }
          terminal.write(
            login
              ? "\r\n[login command finished — go back to the Assistant page]\r\n"
              : `\r\n[${closedBecause ?? "The shell has ended. Reset terminal starts a new one."}]\r\n`,
          );
          closedBecause = null;
        },
      };
      shellHandlers.current = login ? null : handlers;
      // A new shell starts on an empty screen, also in a terminal that was
      // kept past the end of the shell it showed.
      if (!login && existing === null) terminal.reset();
      // Reattach to the persistent PTY stream when one exists (page revisit),
      // otherwise open a fresh one. A login runs beside the shell, never in it.
      const opened = openStream({
        open: () =>
          login
            ? openTerminalLoginStream(terminal.cols, terminal.rows, login)
            : (existing ?? startShell(terminal.cols, terminal.rows)),
        ...handlers,
      });
      let notice: number | undefined;
      const take = (taken: string, otherTab = false) => {
        pendingCommand.current = taken;
        fromOtherTab = otherTab;
        typePending();
        window.clearTimeout(notice);
        notice = window.setTimeout(() => {
          typePending(true);
          if (pendingCommand.current === null) return;
          terminal.write(
            pendingCommand.current.includes("\n")
              ? "\r\n[The command from the Assistant has several lines. It is typed, not run, once the shell shows a prompt that takes a paste.]\r\n"
              : "\r\n[A command from the Assistant is waiting. It is typed, not run, once the shell shows a prompt that takes a paste.]\r\n",
          );
        }, PROMPT_WAIT_MS);
      };
      let stopListening: (() => void) | undefined;
      if (opened) {
        streamRef.current?.resize(terminal.cols, terminal.rows);
        if (command) {
          take(command);
          // Typed once: a reload or the back button must not type it again.
          void navigate({
            to: ".",
            replace: true,
            state: (previous) => ({ ...previous, terminalCommand: undefined }),
          });
        }
        // The Assistant in another tab types here too; never into a login.
        if (!login) {
          stopListening = listenForTypedCommands(
            (sent) => {
              const typed = typedCommandFromState(sent);
              if (typed !== null) take(typed, true);
            },
            // A shell that has ended types nothing.
            () => streamRef.current !== null,
          );
        }
      }

      return () => {
        window.clearTimeout(notice);
        stopListening?.();
        for (const hook of pasteModeHooks) hook.dispose();
        shellHandlers.current = null;
        // The shell persists for the next visit; only a login PTY is closed.
        if (login) closeStream();
        else {
          // The search field is empty on the next visit: no match of this
          // one's stays selected in the kept terminal.
          terminal.clearSelection();
          forgetStream();
        }
      };
    },
    sessionKey: `${isOpen ? "open" : "closed"}:${login ? `${login.agent}:${login.args.join(" ")}` : ""}`,
    streamRef,
    terminalOptions,
  });

  const {
    contextMenu,
    handleCloseContextMenu,
    handleContextMenu,
    handleCopy,
    handlePaste,
  } = useTerminalContextMenu({
    terminalRef: xterm,
  });

  // Handler for reset - closes PTY and creates fresh terminal
  const handleReset = () => {
    const terminal = xterm.current;
    if (!terminal || !isOpen) return;

    // Close existing stream (terminates PTY on bridge)
    closeStream();

    // Clear xterm display, and the search with what it looked through
    terminal.clear();
    terminal.reset();
    // The shell that was ended may have been in the middle of a replay.
    shellHandlers.current?.onProgress({ replay: false });
    setSearch("");
    setNoMatch(false);

    // Open fresh stream (creates new PTY)
    openStream({
      open: () => startShell(terminal.cols, terminal.rows, true),
      onData: writeData,
      ...shellHandlers.current,
    });

    terminal.focus();
  };

  // Backwards by default, as terminals search: the latest output is at the
  // bottom, and the match nearest to it comes first.
  const searchFor = (text: string, forward = false) => {
    setSearch(text);
    if (text === "") {
      xterm.current?.clearSelection();
      setNoMatch(false);
      return;
    }
    setNoMatch(!find(text, forward));
  };

  const adjustFontSize = (delta: number) => {
    setConfigFontSize((prev) =>
      Math.min(MAX_FONT, Math.max(MIN_FONT, prev + delta)),
    );
  };

  return (
    <div
      style={{
        height: "100%",
        width: "100%",
        display: "flex",
        flexDirection: "column",
        minHeight: 0,
      }}
    >
      {/* Route actions: right-aligned icon row, same shape as the tab-strip
          actions on other routes. */}
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "flex-end",
          flexShrink: 0,
          marginBottom: 8,
        }}
      >
        {/* Enter goes to the match before, Shift+Enter to the one after;
            Escape clears the field, and from an empty one returns to the
            terminal. */}
        <div
          onKeyDown={(event) => {
            // In the field only, and not the Enter that ends a composition.
            if (
              !(event.target instanceof HTMLInputElement) ||
              event.nativeEvent.isComposing
            )
              return;
            if (event.key === "Enter") searchFor(search, event.shiftKey);
            else if (event.key === "Escape" && search === "")
              xterm.current?.focus();
          }}
          ref={searchBox}
          style={{
            display: "flex",
            alignItems: "center",
            gap: 8,
            marginRight: "auto",
            minWidth: 0,
          }}
        >
          <div style={{ width: 260, minWidth: 0 }}>
            <AppHeaderSearch
              aria-label="Search the terminal"
              onChange={(text) => {
                // A changed text is looked for from the bottom again.
                xterm.current?.clearSelection();
                searchFor(text);
              }}
              placeholder="Search the output…"
              value={search}
            />
          </div>
          {/* Always there, so a screen reader hears the text arrive. */}
          <AppTypography
            color="text.secondary"
            role="status"
            style={{ whiteSpace: "nowrap" }}
            variant="body2"
          >
            {noMatch ? "No match" : ""}
          </AppTypography>
        </div>
        <AppActionIconButton
          disabled={fontSize <= MIN_FONT}
          icon="mdi:format-font-size-decrease"
          iconSize={20}
          label="Decrease font size"
          onClick={() => adjustFontSize(-1)}
        />
        <AppTypography
          align="center"
          color="text.secondary"
          style={{ minWidth: 24, fontVariantNumeric: "tabular-nums" }}
          variant="body2"
        >
          {fontSize}
        </AppTypography>
        <AppActionIconButton
          disabled={fontSize >= MAX_FONT}
          icon="mdi:format-font-size-increase"
          iconSize={20}
          label="Increase font size"
          onClick={() => adjustFontSize(1)}
        />
        <AppActionIconButton
          icon="mdi:restart"
          iconSize={20}
          label="Reset terminal"
          onClick={handleReset}
        />
      </div>
      {/* TERMINAL */}
      <div
        style={{
          flex: 1,
          minHeight: 0,
          display: "flex",
          padding: 12,
          borderRadius: cardBorderRadius,
          border: `1px solid ${theme.palette.divider}`,
          background: theme.palette.background.default,
          boxShadow: shadowSm,
          overflow: "hidden",
        }}
      >
        <div
          onContextMenu={handleContextMenu}
          ref={termRef}
          style={{ flex: 1, minWidth: 0, overflow: "hidden" }}
        />
      </div>
      <TerminalContextMenu
        contextMenu={contextMenu}
        onClose={handleCloseContextMenu}
        onCopy={handleCopy}
        onPaste={handlePaste}
      />
    </div>
  );
};

export default TerminalXTerm;
