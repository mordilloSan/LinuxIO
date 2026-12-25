import type * as acp from "@agentclientprotocol/sdk/unstable";
import { useSyncExternalStore } from "react";

import type { AssistantChatDefaults } from "@/api";
import {
  type AssistantAgentId,
  type AssistantConnection,
  type AssistantExit,
  type AuthStatus,
  connectAssistant,
  createPaneClient,
  isAuthRequiredError,
  type PaneClient,
  type PaneView,
  type SessionOpenResult,
  textBlock,
} from "@/api/acp";

import type { Attachment } from "./attachments";
import { currentName, withoutDefault } from "./composer/selectOption";
import {
  applySubagentUpdate,
  disconnected,
  type Subagent,
  withMessage,
} from "./subagents";
import {
  appendTurnEnd,
  appendUserMessage,
  applySessionUpdate,
  type TranscriptBlock,
} from "./transcript/transcript";

type AssistantStatus =
  | "idle"
  | "connecting"
  | "ready"
  | "running"
  | "auth_required"
  | "stopped"
  | "error";

interface PendingPermission {
  request: acp.RequestPermissionRequest;
  resolve(response: acp.RequestPermissionResponse): void;
}

/** A forked chat for asking something without touching the main one. */
export interface SideSession {
  sessionId: string;
  blocks: TranscriptBlock[];
  status: "ready" | "running";
  pending: PendingPermission | null;
  open: boolean;
  error: string | null;
}

export interface AssistantState {
  agent: AssistantAgentId | null;
  status: AssistantStatus;
  blocks: TranscriptBlock[];
  sessions: acp.SessionInfo[];
  sessionId: string | null;
  /**
   * The request the chat shows: its own, or one of a subagent's, whichever
   * came first.
   */
  pending: PendingPermission | null;
  /** The requests that came while another was open, oldest first. */
  waiting: PendingPermission[];
  /** The open chat's subagents, in the order they were announced. */
  subagents: Subagent[];
  error: string | null;
  exit: AssistantExit | null;
  authStatus: AuthStatus | null;
  authMethods: acp.AuthMethod[];
  canListSessions: boolean;
  canLoadSession: boolean;
  canSteer: boolean;
  canDeleteSession: boolean;
  canRenameSession: boolean;
  canFork: boolean;
  /** A side question is being forked; the panel shows "Opening…" meanwhile. */
  sideOpening: boolean;
  promptCapabilities: { image: boolean; embeddedContext: boolean };
  configOptions: acp.SessionConfigOption[];
  modes: acp.SessionModeState | null;
  commands: acp.AvailableCommand[];
  /**
   * The prompt the agent predicts the user sends next, offered in an empty
   * composer; null when there is none.
   */
  suggestion: string | null;
  usage: {
    used: number;
    size: number;
    cost: { amount: number; currency: string } | null;
  } | null;
  /** A steering message the agent could not inject; sent as a normal prompt once the running turn ends. */
  queuedPrompt: acp.ContentBlock[] | null;
  /** When the running main turn started (ms since epoch); null while idle. */
  turnStartedAt: number | null;
  side: SideSession | null;
  /**
   * Plugin panes of every Claude Code process behind this connection, one per
   * process; `chatPane` picks the open chat's.
   */
  panes: PaneView[];
}

/** The name of the model a chat is set to, when its agent offers a choice. */
export function modelName(
  options: readonly acp.SessionConfigOption[],
): string | undefined {
  const model = options.find((option) => option.category === "model");
  return model?.type === "select"
    ? (currentName(withoutDefault(model)) ?? undefined)
    : undefined;
}

/** What the user's message looks like in the transcript. */
export interface MessageDisplay {
  text: string;
  attachments: Attachment[];
}

// Per-chat agent state, cleared whenever the open chat changes.
const sessionReset = (): Partial<AssistantState> => ({
  blocks: [],
  configOptions: [],
  modes: null,
  commands: [],
  suggestion: null,
  usage: null,
  queuedPrompt: null,
  side: null,
  subagents: [],
});

const initialState = (): AssistantState => ({
  agent: null,
  status: "idle",
  blocks: [],
  sessions: [],
  sessionId: null,
  pending: null,
  waiting: [],
  subagents: [],
  error: null,
  exit: null,
  authStatus: null,
  authMethods: [],
  canListSessions: false,
  canLoadSession: false,
  canSteer: false,
  canDeleteSession: false,
  canRenameSession: false,
  canFork: false,
  sideOpening: false,
  promptCapabilities: { image: false, embeddedContext: false },
  configOptions: [],
  modes: null,
  commands: [],
  suggestion: null,
  usage: null,
  queuedPrompt: null,
  turnStartedAt: null,
  side: null,
  panes: [],
});

let state = initialState();
let connection: AssistantConnection | null = null;
// Lives as long as the stream of the current connect(); reset with it.
let paneClient: PaneClient | null = null;
let connector: typeof connectAssistant = connectAssistant;
// Bumped by every connect() and disconnect(); handlers of a superseded
// connection compare against it and go quiet (a closed transport still emits
// onExit(null) from a microtask).
let currentAttempt = 0;
// Bumped whenever the side session is dropped; a fork still in flight compares
// against it so it never resurrects a side for a chat that is gone.
let sideEpoch = 0;
let forking = false;
// A /btw question typed while a fork is in flight; sent when the fork resolves.
let queuedSideText: string | null = null;
const SIDE_BUSY = "Side question is busy; try again when it finishes";
// Bumped by stop(); a steer still in flight compares against it so a
// stopped turn is not restarted by its late "promptRequired" answer.
let stopEpoch = 0;
const listeners = new Set<() => void>();

// Session updates arrive per token. Rendering the transcript for each one is
// what makes streaming look jerky, so they queue here and are applied in one
// state update per animation frame. Turn boundaries (prompt settled, session
// loaded, agent exited) flush synchronously so the state is complete when the
// status changes.
// Each carries its session so a late replay for another chat is dropped.
let pendingUpdates: acp.SessionNotification[] = [];
let flushHandle: number | ReturnType<typeof setTimeout> | null = null;
// While a chat loads, its replayed history waits here and is drawn in one go
// when the load answers, so the chat opens at its newest message instead of
// being drawn, and scrolled, a frame at a time as the history arrives.
// The newest load holds it, so a load a reconnect left behind, which ends
// later or never, does not let it go.
let replayHold: object | null = null;
// The tokens of the running turn's model calls, from `token_usage` updates.
let turnUsage: acp.Usage | null = null;

const addCount = (a?: number | null, b?: number | null) =>
  a == null && b == null ? null : (a ?? 0) + (b ?? 0);

function addUsage(total: acp.Usage | null, call: acp.Usage): acp.Usage {
  if (!total) return call;
  return {
    totalTokens: total.totalTokens + call.totalTokens,
    inputTokens: addCount(total.inputTokens, call.inputTokens),
    outputTokens: addCount(total.outputTokens, call.outputTokens),
    thoughtTokens: addCount(total.thoughtTokens, call.thoughtTokens),
    cachedReadTokens: addCount(total.cachedReadTokens, call.cachedReadTokens),
    cachedWriteTokens: addCount(
      total.cachedWriteTokens,
      call.cachedWriteTokens,
    ),
  };
}

function flushUpdates() {
  if (flushHandle !== null) {
    if (
      typeof cancelAnimationFrame === "function" &&
      typeof flushHandle === "number"
    ) {
      cancelAnimationFrame(flushHandle);
    } else {
      clearTimeout(flushHandle as ReturnType<typeof setTimeout>);
    }
    flushHandle = null;
  }
  // The load that holds the history draws it when it ends (loadChat).
  if (replayHold || pendingUpdates.length === 0) return;
  const batch = pendingUpdates;
  pendingUpdates = [];
  // Only what arrives while a turn runs is timed; loaded history is not.
  const now = state.status === "running" ? Date.now() : undefined;
  const side = state.side;
  let patch: Partial<AssistantState> = {};
  let blocks = state.blocks;
  let sideBlocks = side?.blocks ?? [];
  let subagents = state.subagents;
  // In the order they came: a subagent is announced on the session that
  // started it, which can be another subagent of the same batch.
  for (const { sessionId, update } of batch) {
    if (side && sessionId === side.sessionId) {
      // A side question's subagents are left out, with all they send.
      sideBlocks = applySessionUpdate(sideBlocks, update);
      continue;
    }
    const own = sessionId === state.sessionId;
    // A late replay for another chat is dropped.
    if (!own && !subagents.some((child) => child.sessionId === sessionId)) {
      continue;
    }
    if (!own || update.sessionUpdate === "subagent_update") {
      subagents = applySubagentUpdate(subagents, sessionId, update, now);
      continue;
    }
    if (update.sessionUpdate === "token_usage") {
      // Counted for a running turn only; a subagent's calls come on its own
      // session and are not part of this one's.
      if (now !== undefined) turnUsage = addUsage(turnUsage, update.usage);
      continue;
    }
    patch = { ...patch, ...statePatch(update, { ...state, ...patch }) };
    blocks = withMessage(
      blocks,
      applySessionUpdate(blocks, update, now, sessionId),
      subagents,
    );
  }
  if (blocks !== state.blocks) patch.blocks = blocks;
  if (subagents !== state.subagents) patch.subagents = subagents;
  if (side && sideBlocks !== side.blocks) {
    patch.side = { ...side, blocks: sideBlocks };
  }
  if (Object.keys(patch).length > 0) setState(patch);
}

// The first suggestion the composer can fill in: one made of text alone.
function suggestionText(suggestions: acp.PromptSuggestion[]): string | null {
  for (const { prompt } of suggestions) {
    if (!prompt.every((block) => block.type === "text")) continue;
    const text = prompt
      .map((block) => block.text)
      .join("")
      .trim();
    if (text) return text;
  }
  return null;
}

// Updates that describe the chat rather than add to the transcript.
function statePatch(
  update: acp.SessionUpdate,
  current: AssistantState,
): Partial<AssistantState> {
  switch (update.sessionUpdate) {
    case "available_commands_update":
      return { commands: update.availableCommands };
    case "current_mode_update":
      return current.modes
        ? { modes: { ...current.modes, currentModeId: update.currentModeId } }
        : {};
    case "config_option_update":
      return { configOptions: update.configOptions };
    case "prompt_suggestions_update":
      return { suggestion: suggestionText(update.suggestions) };
    case "usage_update":
      return {
        usage: {
          used: update.used,
          size: update.size,
          cost: update.cost
            ? { amount: update.cost.amount, currency: update.cost.currency }
            : null,
        },
      };
    case "session_info_update": {
      const { sessionId } = current;
      if (!sessionId || typeof update.title !== "string") return {};
      const title = update.title;
      const known = current.sessions.some((s) => s.sessionId === sessionId);
      return {
        sessions: withoutSide(
          known
            ? current.sessions.map((s) =>
                s.sessionId === sessionId ? { ...s, title } : s,
              )
            : [
                { sessionId, cwd: connection?.cwd ?? "", title },
                ...current.sessions,
              ],
          current.side,
        ),
      };
    }
    default:
      return {};
  }
}

// A live side session is a throwaway fork; it never shows in the chat list.
const withoutSide = (sessions: acp.SessionInfo[], side: SideSession | null) =>
  side ? sessions.filter((s) => s.sessionId !== side.sessionId) : sessions;

// The Claude adapter titles forks "<title> (fork)".
const isFork = (session: acp.SessionInfo) =>
  session.title?.endsWith(" (fork)") === true;

function queueUpdate(notification: acp.SessionNotification) {
  pendingUpdates.push(notification);
  if (replayHold || flushHandle !== null) return;
  flushHandle =
    typeof requestAnimationFrame === "function"
      ? requestAnimationFrame(flushUpdates)
      : setTimeout(flushUpdates, 0);
}

/** Loads a chat, holding its replay until the load answers or fails. */
async function loadChat(conn: AssistantConnection, sessionId: string) {
  const hold = {};
  replayHold = hold;
  try {
    return await conn.loadSession(sessionId);
  } finally {
    if (replayHold === hold) {
      replayHold = null;
      flushUpdates();
    }
  }
}

function setState(patch: Partial<AssistantState>) {
  state = { ...state, ...patch };
  listeners.forEach((listener) => listener());
}

const errorMessage = (error: unknown) =>
  error instanceof Error
    ? error.message
    : typeof error === "object" && error && "message" in error
      ? String(error.message)
      : String(error);

// What a new chat starts with (Settings → Assistant); the page keeps it in
// step with the config.
let chatDefaults: AssistantChatDefaults | undefined;

// The chat the page's address names (`?chat=`), which a connect opens in place
// of the newest while the agent still lists it; the page keeps it in step.
let requestedChat: string | undefined;

// Applies chatDefaults to a chat that was just created. The model goes first:
// switching it rebuilds the effort levels. Best effort: anything the agent
// does not offer or refuses stays at the agent's own choice.
async function withChatDefaults(
  conn: AssistantConnection,
  opened: SessionOpenResult,
): Promise<Pick<SessionOpenResult, "configOptions" | "modes">> {
  let { configOptions, modes } = opened;
  const defaults = chatDefaults;
  if (!defaults) return { configOptions, modes };
  // An agent without session modes may offer the mode as a config option.
  const wanted: Array<[category: string, value: string]> = [
    ["model", defaults.model],
    ["thought_level", defaults.effort],
  ];
  if (!modes) wanted.push(["mode", defaults.mode]);
  try {
    for (const [category, value] of wanted) {
      const option = configOptions.find((entry) => entry.category === category);
      if (!value || option?.type !== "select" || option.currentValue === value)
        continue;
      const values = option.options.flatMap((entry) =>
        "group" in entry ? entry.options : [entry],
      );
      if (!values.some((entry) => entry.value === value)) continue;
      configOptions = await conn.setConfigOption(
        opened.sessionId,
        option.id,
        value,
      );
    }
    const mode = defaults.mode;
    if (
      modes &&
      mode &&
      modes.currentModeId !== mode &&
      modes.availableModes.some((entry) => entry.id === mode)
    ) {
      await conn.setMode(opened.sessionId, mode);
      modes = { ...modes, currentModeId: mode };
    }
  } catch {
    // What the agent last answered still describes the chat.
  }
  return { configOptions, modes };
}

async function openSession(
  conn: AssistantConnection,
  isCurrent: () => boolean,
) {
  const sessions = await conn.listSessions();
  if (!isCurrent()) return;
  setState({
    sessions: withoutSide(sessions, state.side),
    canListSessions: conn.canListSessions,
    canLoadSession: conn.canLoadSession,
    canSteer: conn.canSteer,
    canDeleteSession: conn.canDeleteSession,
    canRenameSession: conn.canRenameSession,
    canFork: conn.canFork,
    promptCapabilities: conn.promptCapabilities,
  });
  try {
    let opened: SessionOpenResult;
    if (sessions.length > 0 && conn.canLoadSession) {
      // The chat the address names, only when the agent lists it; otherwise
      // the newest, skipping forks orphaned by a page reload unless they are
      // all there is.
      const chosen =
        sessions.find((s) => s.sessionId === requestedChat) ??
        sessions.find((s) => !isFork(s)) ??
        sessions[0];
      setState({ ...sessionReset(), sessionId: chosen.sessionId });
      opened = await loadChat(conn, chosen.sessionId);
    } else {
      opened = await conn.newSession();
      if (!isCurrent()) return;
      setState({ ...sessionReset(), sessionId: opened.sessionId });
      opened = { ...opened, ...(await withChatDefaults(conn, opened)) };
    }
    flushUpdates();
    // The open response is authoritative; replayed history may be older.
    if (isCurrent()) {
      setState({
        modes: opened.modes,
        configOptions: opened.configOptions,
        status: "ready",
      });
    }
  } catch (error) {
    // An exit already reported itself as "stopped"; don't turn it into "error".
    if (!isCurrent() || state.status === "stopped") return;
    if (isAuthRequiredError(error)) {
      setState({ status: "auth_required" });
      return;
    }
    // Restart then opens the newest chat instead of failing on this one again.
    requestedChat = undefined;
    throw error;
  }
}

// Runs one prompt to completion. A steering message the agent could not inject
// (queuedPrompt) goes out as the next turn once this one has settled; it is
// already in the transcript, so nothing is appended for it.
async function runTurn(
  conn: AssistantConnection,
  sessionId: string,
  blocks: acp.ContentBlock[],
) {
  const attempt = currentAttempt;
  const isCurrent = () => attempt === currentAttempt;
  // Callers set turnStartedAt before the turn; it is cleared when it ends.
  const startedAt = state.turnStartedAt ?? Date.now();
  let response: Awaited<ReturnType<AssistantConnection["prompt"]>> | null =
    null;
  // What still waits came before this turn, and is not counted in it.
  flushUpdates();
  turnUsage = null;
  try {
    response = await conn.prompt(sessionId, blocks);
  } catch (error) {
    if (!isCurrent()) return;
    if (isAuthRequiredError(error)) {
      setState({
        status: "auth_required",
        queuedPrompt: null,
        turnStartedAt: null,
      });
      return;
    }
    setState({ error: errorMessage(error) });
  } finally {
    if (isCurrent()) {
      flushUpdates();
      if (response) {
        // The footer under the answer: how long the turn took and its tokens.
        const endedAt = Date.now();
        setState({
          blocks: appendTurnEnd(
            state.blocks,
            endedAt - startedAt,
            turnUsage ?? response.usage ?? null,
            endedAt,
          ),
        });
      }
      const queued = state.queuedPrompt;
      // getState(): TS narrows `state.status` after the guards in the callers.
      if (assistantStore.getState().status === "running") {
        setState({
          status: queued ? "running" : "ready",
          queuedPrompt: null,
          turnStartedAt: queued ? Date.now() : null,
        });
        if (queued) await runTurn(conn, sessionId, queued);
      } else {
        setState({ queuedPrompt: null, turnStartedAt: null });
      }
    }
  }
}

const cancelled = { outcome: { outcome: "cancelled" } } as const;

/**
 * Drops a request the agent took back: its card goes, and the next one that
 * waits comes up. One that was answered already is not there to drop.
 */
function withdraw(entry: PendingPermission) {
  entry.resolve(cancelled);
  const side = state.side;
  if (side?.pending === entry) {
    setState({ side: { ...side, pending: null } });
  } else if (state.pending === entry) {
    const [next = null, ...waiting] = state.waiting;
    setState({ pending: next, waiting });
  } else if (state.waiting.includes(entry)) {
    setState({ waiting: state.waiting.filter((other) => other !== entry) });
  }
}

/** Answers every open request of the chat and its subagents `cancelled`. */
function cancelPermissions() {
  state.pending?.resolve(cancelled);
  state.waiting.forEach((waiting) => waiting.resolve(cancelled));
}

// The agent keeps a process for every chat it holds open, so the chat the
// page leaves is closed. Best effort: the next chat does not wait for it.
function closeLeft(conn: AssistantConnection, sessionId: string | null) {
  if (sessionId && conn.canClose) {
    void conn.closeSession(sessionId).catch(() => {});
  }
}

// Best effort: the panel does not wait for the agent, and errors are dropped.
async function releaseSide(conn: AssistantConnection, sessionId: string) {
  try {
    if (conn.canClose) await conn.closeSession(sessionId);
    if (conn.canDeleteSession) await conn.deleteSession(sessionId);
  } catch {
    // An orphaned fork is skipped when the next chat is chosen.
  }
}

// Drops the side session: answers its permission, then cancels it when the
// agent cannot close it, and removes the fork's transcript when it can.
function dropSide() {
  sideEpoch++;
  forking = false;
  if (state.sideOpening) setState({ sideOpening: false });
  const side = state.side;
  if (!side) return Promise.resolve();
  side.pending?.resolve(cancelled);
  const conn = connection;
  let released = Promise.resolve();
  if (conn) {
    if (side.status === "running" && !conn.canClose) {
      void conn.cancel(side.sessionId);
    }
    released = releaseSide(conn, side.sessionId);
  }
  setState({ side: null });
  return released;
}

export const assistantStore = {
  getState: () => state,
  subscribe: (listener: () => void) => {
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
    };
  },

  setChatDefaults(defaults: AssistantChatDefaults | undefined) {
    chatDefaults = defaults;
  },

  setRequestedChat(sessionId: string | undefined) {
    requestedChat = sessionId;
  },

  async connect(agent: AssistantAgentId) {
    if (
      state.agent === agent &&
      (state.status === "connecting" ||
        (connection && state.status !== "stopped" && state.status !== "error"))
    ) {
      return;
    }
    assistantStore.disconnect();
    const attempt = currentAttempt;
    const isCurrent = () => attempt === currentAttempt;
    setState({ agent, status: "connecting" });
    const panes = createPaneClient({
      onChange: (views) => {
        if (isCurrent()) setState({ panes: views });
      },
    });
    paneClient = panes;
    let conn: AssistantConnection | undefined;
    try {
      conn = await connector(agent, {
        onPane: (line, send) => {
          if (isCurrent()) panes.receive(line, send);
        },
        onUpdate: (notification) => {
          if (isCurrent()) queueUpdate(notification);
        },
        onPermission: (request, withdrawn) =>
          new Promise<acp.RequestPermissionResponse>((resolve) => {
            if (!isCurrent() || withdrawn?.aborted) {
              resolve({ outcome: { outcome: "cancelled" } });
              return;
            }
            // The subagent that asks may have been announced a moment ago.
            flushUpdates();
            const pending = { request, resolve };
            // Declining one request can make Claude Code stop the subagent
            // that asked and take back what else it asked.
            withdrawn?.addEventListener("abort", () => withdraw(pending), {
              once: true,
            });
            if (state.side && request.sessionId === state.side.sessionId) {
              state.side.pending?.resolve(cancelled);
              setState({ side: { ...state.side, pending, open: true } });
            } else if (
              request.sessionId === state.sessionId ||
              state.subagents.some(
                (child) => child.sessionId === request.sessionId,
              )
            ) {
              // Subagents ask at the same time: a new request waits its turn
              // and answers none of the others.
              setState(
                state.pending
                  ? { waiting: [...state.waiting, pending] }
                  : { pending },
              );
            } else {
              // A discarded side, a fork not yet registered, or another chat.
              resolve(cancelled);
            }
          }),
        onAuthStatus: (authStatus) => {
          if (isCurrent()) setState({ authStatus });
        },
        onExit: (exit) => {
          if (!isCurrent()) return;
          flushUpdates();
          connection = null;
          sideEpoch++;
          forking = false;
          panes.reset();
          cancelPermissions();
          state.side?.pending?.resolve(cancelled);
          setState({
            sideOpening: false,
            status: "stopped",
            exit,
            pending: null,
            waiting: [],
            // They stay to be read, like the chat: none of them runs now.
            subagents: disconnected(state.subagents),
            side: null,
            turnStartedAt: null,
            error: null,
            panes: [],
          });
        },
      });
      if (!isCurrent()) {
        conn.close();
        return;
      }
      connection = conn;
      setState({ authMethods: conn.init.authMethods ?? [] });
      await openSession(conn, isCurrent);
    } catch (error) {
      if (!isCurrent()) return;
      conn?.close();
      connection = null;
      panes.reset();
      if (state.status === "stopped") return;
      setState({ status: "error", error: errorMessage(error), panes: [] });
    }
  },

  async send(blocks: acp.ContentBlock[], display: MessageDisplay) {
    const conn = connection;
    const sessionId = state.sessionId;
    if (!conn || !sessionId || state.status !== "ready") return;
    const now = Date.now();
    setState({
      status: "running",
      turnStartedAt: now,
      suggestion: null,
      blocks: appendUserMessage(
        state.blocks,
        display.text,
        display.attachments,
        { at: now, model: modelName(state.configOptions) },
      ),
      error: null,
    });
    await runTurn(conn, sessionId, blocks);
  },

  async steer(blocks: acp.ContentBlock[], display: MessageDisplay) {
    const conn = connection;
    const sessionId = state.sessionId;
    if (!conn?.canSteer || !sessionId || state.status !== "running") return;
    setState({
      blocks: appendUserMessage(
        state.blocks,
        display.text,
        display.attachments,
        { at: Date.now(), model: modelName(state.configOptions) },
      ),
    });
    const attempt = currentAttempt;
    const stopped = stopEpoch;
    try {
      const outcome = await conn.steer(sessionId, blocks);
      if (attempt !== currentAttempt || outcome !== "promptRequired") return;
      if (stopped !== stopEpoch) return;
      const current = assistantStore.getState();
      if (current.status === "ready" && current.sessionId === sessionId) {
        // The turn settled while steering was in flight: nothing will drain
        // the queue, so run it now. It is already in the transcript.
        setState({ status: "running", turnStartedAt: Date.now() });
        await runTurn(conn, sessionId, blocks);
      } else {
        setState({ queuedPrompt: [...(state.queuedPrompt ?? []), ...blocks] });
      }
    } catch (error) {
      if (attempt === currentAttempt) setState({ error: errorMessage(error) });
    }
  },

  async setConfigOption(configId: string, value: string | boolean) {
    const conn = connection;
    const sessionId = state.sessionId;
    if (!conn || !sessionId) return;
    const attempt = currentAttempt;
    try {
      const configOptions = await conn.setConfigOption(
        sessionId,
        configId,
        value,
      );
      if (attempt === currentAttempt && state.sessionId === sessionId) {
        // A queued config_option_update is older than this response.
        flushUpdates();
        setState({ configOptions });
      }
    } catch (error) {
      if (attempt === currentAttempt) setState({ error: errorMessage(error) });
    }
  },

  async setMode(modeId: string) {
    const conn = connection;
    const sessionId = state.sessionId;
    if (!conn || !sessionId) return;
    const attempt = currentAttempt;
    try {
      await conn.setMode(sessionId, modeId);
      if (attempt === currentAttempt && state.sessionId === sessionId) {
        flushUpdates();
        if (state.modes) {
          setState({ modes: { ...state.modes, currentModeId: modeId } });
        }
      }
    } catch (error) {
      if (attempt === currentAttempt) setState({ error: errorMessage(error) });
    }
  },

  async deleteSession(sessionId: string) {
    const conn = connection;
    if (!conn?.canDeleteSession) return;
    const isOpen = sessionId === state.sessionId;
    if (isOpen && state.status === "running") return;
    const attempt = currentAttempt;
    try {
      await conn.deleteSession(sessionId);
      if (attempt !== currentAttempt) return;
      setState({
        sessions: state.sessions.filter((s) => s.sessionId !== sessionId),
      });
      if (isOpen) await assistantStore.newSession();
    } catch (error) {
      if (attempt === currentAttempt) setState({ error: errorMessage(error) });
    }
  },

  /**
   * Names a chat. The list shows the new title at once, then the one the
   * agent stored (it may trim or shorten it), or the old one if it refuses.
   */
  async renameSession(sessionId: string, title: string) {
    const conn = connection;
    if (!conn?.canRenameSession) return;
    const before = state.sessions.find((s) => s.sessionId === sessionId);
    if (!before) return;
    const retitle = (next: string | null | undefined) =>
      setState({
        sessions: state.sessions.map((s) =>
          s.sessionId === sessionId ? { ...s, title: next } : s,
        ),
      });
    const attempt = currentAttempt;
    retitle(title);
    try {
      const stored = await conn.renameSession(sessionId, title);
      if (attempt === currentAttempt) retitle(stored);
    } catch (error) {
      if (attempt !== currentAttempt) return;
      retitle(before.title);
      setState({ error: errorMessage(error) });
    }
  },

  stop() {
    stopEpoch++;
    if (state.pending) {
      cancelPermissions();
      setState({ pending: null, waiting: [] });
    }
    if (state.queuedPrompt) setState({ queuedPrompt: null });
    if (connection && state.sessionId) {
      void connection.cancel(state.sessionId);
    }
  },

  answerPermission(optionId: string | null) {
    const pending = state.pending;
    if (!pending) return;
    pending.resolve(
      optionId === null
        ? { outcome: { outcome: "cancelled" } }
        : { outcome: { outcome: "selected", optionId } },
    );
    const [next = null, ...waiting] = state.waiting;
    setState({ pending: next, waiting });
  },

  /** Stops one subagent's work; its next state says that it stopped. */
  stopSubagent(sessionId: string) {
    const conn = connection;
    const child = state.subagents.find((sub) => sub.sessionId === sessionId);
    if (!conn || !child?.canCancel) return;
    // A cancelled session's open requests are answered `cancelled`.
    const open = [state.pending, ...state.waiting].flatMap((entry) =>
      entry ? [entry] : [],
    );
    const [next = null, ...waiting] = open.filter((entry) => {
      if (entry.request.sessionId !== sessionId) return true;
      entry.resolve(cancelled);
      return false;
    });
    if (open.length > 0) setState({ pending: next, waiting });
    void conn.cancel(sessionId);
  },

  /** Opens the side panel (forking the chat if needed); `initialText` is sent as its first question. */
  async openSide(initialText?: string) {
    const conn = connection;
    const sessionId = state.sessionId;
    if (state.status !== "ready" && state.status !== "running") return;
    if (state.side) {
      const busy = Boolean(initialText) && state.side.status !== "ready";
      setState({
        side: {
          ...state.side,
          open: true,
          error: busy ? SIDE_BUSY : state.side.error,
        },
      });
      if (initialText && !busy) await assistantStore.sendSide(initialText);
      return;
    }
    if (!conn?.canFork || !sessionId) return;
    if (forking) {
      if (!initialText) return;
      // The first queued question wins; there is no side panel to show this in yet.
      if (queuedSideText) setState({ error: SIDE_BUSY });
      else queuedSideText = initialText;
      return;
    }
    forking = true;
    setState({ sideOpening: true });
    queuedSideText = initialText ?? null;
    const epoch = sideEpoch;
    try {
      const forked = await conn.forkSession(sessionId);
      if (epoch !== sideEpoch) {
        // The chat moved on while forking: release the orphan.
        if (conn.canClose) await conn.closeSession(forked.sessionId);
        return;
      }
      const side: SideSession = {
        sessionId: forked.sessionId,
        blocks: [],
        status: "ready",
        pending: null,
        open: true,
        error: null,
      };
      setState({ side, sessions: withoutSide(state.sessions, side) });
    } catch (error) {
      if (epoch === sideEpoch) setState({ error: errorMessage(error) });
      return;
    } finally {
      if (epoch === sideEpoch) {
        forking = false;
        setState({ sideOpening: false });
      }
    }
    const text = queuedSideText;
    queuedSideText = null;
    if (text) await assistantStore.sendSide(text);
  },

  async sendSide(text: string) {
    const conn = connection;
    const side = state.side;
    if (!conn || !side || side.status !== "ready") return;
    const { sessionId } = side;
    setState({
      side: {
        ...side,
        status: "running",
        error: null,
        blocks: appendUserMessage(side.blocks, text, []),
      },
    });
    let error: string | null = null;
    try {
      await conn.prompt(sessionId, [textBlock(text)]);
    } catch (e) {
      error = errorMessage(e);
    }
    flushUpdates();
    const current = state.side;
    if (current?.sessionId === sessionId) {
      setState({ side: { ...current, status: "ready", error } });
    }
  },

  stopSide() {
    const side = state.side;
    if (!side) return;
    if (side.pending) {
      side.pending.resolve(cancelled);
      setState({ side: { ...side, pending: null } });
    }
    void connection?.cancel(side.sessionId);
  },

  answerSidePermission(optionId: string | null) {
    const side = state.side;
    if (!side?.pending) return;
    side.pending.resolve(
      optionId === null
        ? cancelled
        : { outcome: { outcome: "selected", optionId } },
    );
    setState({ side: { ...side, pending: null } });
  },

  hideSide() {
    if (state.side) setState({ side: { ...state.side, open: false } });
  },

  discardSide() {
    return dropSide();
  },

  async selectSession(sessionId: string) {
    const conn = connection;
    if (!conn || state.status === "running" || state.status === "connecting") {
      return;
    }
    const attempt = currentAttempt;
    // A newer chat open supersedes this load, not just a reconnect.
    const isCurrent = () =>
      attempt === currentAttempt && state.sessionId === sessionId;
    const left = state.sessionId;
    pendingUpdates = [];
    void dropSide();
    setState({ ...sessionReset(), sessionId, status: "connecting" });
    if (left !== sessionId) closeLeft(conn, left);
    try {
      const opened = await loadChat(conn, sessionId);
      if (isCurrent()) {
        flushUpdates();
        setState({
          modes: opened.modes,
          configOptions: opened.configOptions,
          status: "ready",
        });
      }
    } catch (error) {
      if (isCurrent()) {
        setState({ status: "error", error: errorMessage(error) });
      }
    }
  },

  async newSession() {
    const conn = connection;
    if (!conn || state.status === "running" || state.status === "connecting") {
      return;
    }
    const attempt = currentAttempt;
    const isCurrent = () => attempt === currentAttempt;
    const left = state.sessionId;
    void dropSide();
    // "connecting" is also what refuses a second New chat while this one starts.
    setState({ ...sessionReset(), sessionId: null, status: "connecting" });
    closeLeft(conn, left);
    try {
      const opened = await conn.newSession();
      const { configOptions, modes } = await withChatDefaults(conn, opened);
      if (!isCurrent()) return;
      setState({
        ...sessionReset(),
        sessionId: opened.sessionId,
        modes,
        configOptions,
        status: "ready",
      });
      const sessions = await conn.listSessions();
      if (isCurrent())
        setState({ sessions: withoutSide(sessions, state.side) });
    } catch (error) {
      if (!isCurrent()) return;
      setState({
        status: isAuthRequiredError(error) ? "auth_required" : "error",
        error: errorMessage(error),
      });
    }
  },

  async restart() {
    const agent = state.agent;
    assistantStore.disconnect();
    if (agent) await assistantStore.connect(agent);
  },

  disconnect() {
    currentAttempt++;
    pendingUpdates = [];
    flushUpdates();
    cancelPermissions();
    void dropSide();
    connection?.close();
    connection = null;
    paneClient?.reset();
    paneClient = null;
    state = initialState();
    listeners.forEach((listener) => listener());
  },

  _setConnector(fn: typeof connectAssistant | null) {
    connector = fn ?? connectAssistant;
  },

  _patch(patch: Partial<AssistantState>) {
    setState(patch);
  },

  _flush() {
    flushUpdates();
  },
};

/**
 * The open chat's plugin pane: Claude Code's session id is the chat's ACP
 * session id. A chat resumed twice has two processes; the newest one wins.
 */
export function chatPane({
  panes,
  sessionId,
}: Pick<AssistantState, "panes" | "sessionId">): PaneView | null {
  if (!sessionId) return null;
  return panes.findLast((pane) => pane.sessionId === sessionId) ?? null;
}

export function useAssistantState(): AssistantState {
  return useSyncExternalStore(
    assistantStore.subscribe,
    assistantStore.getState,
    assistantStore.getState,
  );
}
