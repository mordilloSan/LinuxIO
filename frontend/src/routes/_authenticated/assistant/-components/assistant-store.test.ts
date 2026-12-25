import type * as acp from "@agentclientprotocol/sdk/unstable";
import { beforeEach, describe, expect, it, vi } from "vitest";

import {
  type AssistantConnection,
  type AssistantHandlers,
  type SessionOpenResult,
  textBlock,
} from "@/api/acp";
import {
  paneAttachAnswer,
  paneCapabilities,
  panePanesAnswer,
  panePushedRoster,
  paneRenderAnswer,
} from "@/test/assistantPaneFixture";
import {
  announce,
  call,
  FINISHED,
  message,
  says,
  stateOf,
} from "@/test/assistantSubagentFixture";

import { assistantStore, chatPane } from "./assistant-store";

function fakeConnection(overrides: Partial<AssistantConnection> = {}) {
  let handlers!: AssistantHandlers;
  const conn: AssistantConnection = {
    agent: "claude",
    cwd: "/home/alice",
    init: { protocolVersion: 1, authMethods: [] },
    canListSessions: true,
    canLoadSession: true,
    canLogout: false,
    canSteer: false,
    canDeleteSession: false,
    canRenameSession: false,
    canFork: false,
    canClose: false,
    canResume: false,
    promptCapabilities: { image: false, embeddedContext: false },
    listSessions: vi.fn(async () => [
      { sessionId: "s-old", cwd: "/home/alice", title: "Old chat" },
    ]),
    loadSession: vi.fn(async (sessionId: string) => ({
      sessionId,
      modes: null,
      configOptions: [],
    })),
    newSession: vi.fn(async () => ({
      sessionId: "s-new",
      modes: null,
      configOptions: [],
    })),
    prompt: vi.fn(async () => ({ stopReason: "end_turn" as const })),
    steer: vi.fn(async () => "injected" as const),
    setConfigOption: vi.fn(async () => []),
    setMode: vi.fn(async () => {}),
    deleteSession: vi.fn(async () => {}),
    renameSession: vi.fn(async (_id: string, title: string) => title),
    forkSession: vi.fn(async () => ({
      sessionId: "s-side",
      modes: null,
      configOptions: [],
    })),
    closeSession: vi.fn(async () => {}),
    cancel: vi.fn(async () => {}),
    authenticate: vi.fn(async () => {}),
    logout: vi.fn(async () => {}),
    close: vi.fn(),
    ...overrides,
  };
  const connector = vi.fn(async (_agent, h: AssistantHandlers) => {
    handlers = h;
    return conn;
  });
  return { conn, connector, handlers: () => handlers };
}

const send = (text: string) =>
  assistantStore.send([textBlock(text)], { text, attachments: [] });

const selectOption = (value: string) => ({
  id: "model",
  name: "Model",
  type: "select" as const,
  currentValue: value,
  options: [
    { value: "a", name: "A" },
    { value: "b", name: "B" },
  ],
});

beforeEach(() => {
  assistantStore.disconnect();
  assistantStore.setChatDefaults(undefined);
  assistantStore.setRequestedChat(undefined);
});

describe("assistantStore", () => {
  it("connects, loads the newest session and becomes ready", async () => {
    const { conn, connector } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(conn.loadSession).toHaveBeenCalledWith("s-old");
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      sessionId: "s-old",
      sessions: [{ sessionId: "s-old" }],
    });
  });

  it("creates a session when there is no history", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => []),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(conn.newSession).toHaveBeenCalled();
    expect(assistantStore.getState().sessionId).toBe("s-new");
  });

  it("starts a new chat on the defaults from Settings", async () => {
    const options = (model: string, effort: string) => [
      {
        id: "model",
        name: "Model",
        type: "select" as const,
        category: "model",
        currentValue: model,
        options: [
          { value: "sonnet", name: "Sonnet" },
          { value: "opus", name: "Opus" },
        ],
      },
      {
        id: "effort",
        name: "Effort",
        type: "select" as const,
        category: "thought_level",
        currentValue: effort,
        options: [
          { value: "high", name: "High" },
          { value: "xhigh", name: "Extra high" },
        ],
      },
    ];
    const modes = (currentModeId: string) => ({
      currentModeId,
      availableModes: [
        { id: "default", name: "Manual" },
        { id: "auto", name: "Auto" },
      ],
    });
    let current = options("sonnet", "xhigh");
    let mode = "default";
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => []),
      newSession: vi.fn(async () => ({
        sessionId: "s-new",
        modes: modes(mode),
        configOptions: current,
      })),
      setConfigOption: vi.fn(async (_sessionId, configId, value) => {
        const [model, effort] = current.map((option) =>
          option.id === configId ? String(value) : option.currentValue,
        );
        current = options(model, effort);
        return current;
      }),
      setMode: vi.fn(async (_sessionId, modeId) => {
        mode = modeId;
      }),
    });
    assistantStore.setChatDefaults({
      model: "opus",
      effort: "high",
      mode: "auto",
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(vi.mocked(conn.setConfigOption).mock.calls).toEqual([
      ["s-new", "model", "opus"],
      ["s-new", "effort", "high"],
    ]);
    expect(conn.setMode).toHaveBeenCalledWith("s-new", "auto");
    expect(assistantStore.getState()).toMatchObject({
      configOptions: [{ currentValue: "opus" }, { currentValue: "high" }],
      modes: { currentModeId: "auto" },
    });

    // A chat that already starts on the defaults is left alone, and an empty
    // default keeps the agent's own choice.
    vi.mocked(conn.setConfigOption).mockClear();
    vi.mocked(conn.setMode).mockClear();
    assistantStore.setChatDefaults({ model: "opus", effort: "", mode: "" });
    current = options("opus", "xhigh");
    await assistantStore.newSession();
    expect(conn.setConfigOption).not.toHaveBeenCalled();
    expect(conn.setMode).not.toHaveBeenCalled();
  });

  it("marks auth_required when session creation needs a login", async () => {
    const { connector } = fakeConnection({
      listSessions: vi.fn(async () => []),
      newSession: vi.fn(async () => {
        throw { code: -32000, message: "Authentication required" };
      }),
      init: {
        protocolVersion: 1,
        authMethods: [
          {
            id: "claude-login",
            name: "Log in",
            type: "terminal",
            args: ["--cli"],
          },
        ],
      },
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(assistantStore.getState()).toMatchObject({
      status: "auth_required",
      authMethods: [{ id: "claude-login" }],
    });
  });

  it("sends a prompt, records blocks and returns to ready", async () => {
    const { conn, connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const sending = send("hello");
    expect(assistantStore.getState().status).toBe("running");
    handlers().onUpdate({
      sessionId: "s-old",
      update: {
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "hi" },
      },
    });
    await sending;
    expect(conn.prompt).toHaveBeenCalledWith("s-old", [textBlock("hello")]);
    expect(assistantStore.getState().blocks.map((b) => b.kind)).toEqual([
      "user",
      "agent",
      "turn",
    ]);
    expect(assistantStore.getState().status).toBe("ready");
  });

  it("ends a turn with its duration and the agent's token usage", async () => {
    const usage = { inputTokens: 3, outputTokens: 40, totalTokens: 43 };
    const { conn, connector } = fakeConnection();
    vi.mocked(conn.prompt).mockResolvedValueOnce({
      stopReason: "end_turn",
      usage,
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await send("hello");
    expect(assistantStore.getState().blocks.at(-1)).toMatchObject({
      kind: "turn",
      durationMs: expect.any(Number),
      usage,
    });
  });

  it("ends a turn with the sum of its token_usage updates", async () => {
    const { conn, connector, handlers } = fakeConnection();
    // What the response says is the older form, used only without updates.
    vi.mocked(conn.prompt).mockResolvedValueOnce({
      stopReason: "end_turn",
      usage: { totalTokens: 1 },
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const call = (sessionId: string, usage: acp.Usage) =>
      handlers().onUpdate({
        sessionId,
        update: { sessionUpdate: "token_usage", usage },
      });
    // Before the turn: not this turn's.
    call("s-old", { totalTokens: 500 });
    const sending = send("hello");
    call("s-old", { totalTokens: 43, inputTokens: 3, outputTokens: 40 });
    call("s-old", { totalTokens: 10, outputTokens: 2, cachedReadTokens: 8 });
    // Another session's calls are its own.
    call("s-other", { totalTokens: 900, outputTokens: 900 });
    await sending;
    expect(assistantStore.getState().blocks.at(-1)).toMatchObject({
      kind: "turn",
      usage: {
        totalTokens: 53,
        inputTokens: 3,
        outputTokens: 42,
        cachedReadTokens: 8,
        cachedWriteTokens: null,
      },
    });
  });

  it("adds no turn end when the prompt fails", async () => {
    const { conn, connector } = fakeConnection();
    vi.mocked(conn.prompt).mockRejectedValueOnce(new Error("boom"));
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await send("hello");
    expect(assistantStore.getState().blocks.map((b) => b.kind)).toEqual([
      "user",
    ]);
  });

  it("applies streamed chunks in one state update per frame, and flushes at turn end", async () => {
    let finishTurn!: () => void;
    const { connector, handlers } = fakeConnection({
      prompt: vi.fn(
        () =>
          new Promise<{ stopReason: "end_turn" }>((resolve) => {
            finishTurn = () => resolve({ stopReason: "end_turn" });
          }),
      ),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const listener = vi.fn();
    const unsubscribe = assistantStore.subscribe(listener);
    const sending = send("hello");
    listener.mockClear();
    for (const text of ["a", "b", "c"]) {
      handlers().onUpdate({
        sessionId: "s-old",
        update: {
          sessionUpdate: "agent_message_chunk",
          content: { type: "text", text },
        },
      });
    }
    // Nothing rendered yet: three chunks, zero notifications.
    expect(listener).not.toHaveBeenCalled();
    expect(assistantStore.getState().blocks.map((b) => b.kind)).toEqual([
      "user",
    ]);
    await vi.waitFor(() => expect(listener).toHaveBeenCalledTimes(1));
    expect(assistantStore.getState().blocks).toEqual([
      expect.objectContaining({ kind: "user" }),
      expect.objectContaining({ kind: "agent", text: "abc" }),
    ]);
    // A chunk that lands right before the prompt settles is in the state
    // when the status flips to ready.
    handlers().onUpdate({
      sessionId: "s-old",
      update: {
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "d" },
      },
    });
    finishTurn();
    await sending;
    expect(assistantStore.getState()).toMatchObject({ status: "ready" });
    expect(assistantStore.getState().blocks[1]).toMatchObject({ text: "abcd" });
    unsubscribe();
  });

  it("holds a permission request until answered, even with no subscriber", async () => {
    const { connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const unsubscribe = assistantStore.subscribe(() => {});
    unsubscribe();
    const answer = handlers().onPermission({
      sessionId: "s-old",
      toolCall: { toolCallId: "t1", title: "Run ls" },
      options: [{ optionId: "yes", name: "Allow", kind: "allow_once" }],
    });
    expect(assistantStore.getState().pending?.request.toolCall.title).toBe(
      "Run ls",
    );
    assistantStore.answerPermission("yes");
    await expect(answer).resolves.toEqual({
      outcome: { outcome: "selected", optionId: "yes" },
    });
    expect(assistantStore.getState().pending).toBeNull();
  });

  it("stop cancels the turn and answers a pending permission with cancelled", async () => {
    const { conn, connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    void send("x");
    const answer = handlers().onPermission({
      sessionId: "s-old",
      toolCall: { toolCallId: "t", title: "rm" },
      options: [],
    });
    assistantStore.stop();
    expect(conn.cancel).toHaveBeenCalledWith("s-old");
    await expect(answer).resolves.toEqual({
      outcome: { outcome: "cancelled" },
    });
  });

  it("records the exit line when the agent stops", async () => {
    const { connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    handlers().onExit({ code: 1, stderr: "npx: not found" });
    expect(assistantStore.getState()).toMatchObject({
      status: "stopped",
      exit: { code: 1, stderr: "npx: not found" },
    });
  });

  it("selectSession replaces the transcript with the loaded one", async () => {
    const { conn, connector, handlers } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "a", cwd: "/home/alice" },
        { sessionId: "b", cwd: "/home/alice" },
      ]),
      loadSession: vi.fn(async (id: string) => {
        handlers().onUpdate({
          sessionId: id,
          update: {
            sessionUpdate: "user_message_chunk",
            content: { type: "text", text: id },
          },
        });
        return { sessionId: id, modes: null, configOptions: [] };
      }),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.selectSession("b");
    expect(conn.loadSession).toHaveBeenLastCalledWith("b");
    expect(assistantStore.getState().blocks).toEqual([
      expect.objectContaining({ kind: "user", text: "b" }),
    ]);
  });

  describe("the replay of a chat being loaded", () => {
    const replay = (text: string): acp.SessionNotification => ({
      sessionId: "s-old",
      update: {
        sessionUpdate: "user_message_chunk",
        content: { type: "text", text },
      },
    });
    // Longer than the frame the store batches updates in.
    const aFrame = () => new Promise((resolve) => setTimeout(resolve, 50));
    const texts = () =>
      assistantStore
        .getState()
        .blocks.map((block) => ("text" in block ? block.text : block.kind));

    function heldLoads() {
      const loads: { answer: () => void; fail: (error: Error) => void }[] = [];
      const fake = fakeConnection({
        loadSession: vi.fn(
          (sessionId: string) =>
            new Promise<SessionOpenResult>((resolve, reject) => {
              loads.push({
                answer: () =>
                  resolve({ sessionId, modes: null, configOptions: [] }),
                fail: reject,
              });
            }),
        ),
      });
      assistantStore._setConnector(fake.connector);
      return { ...fake, loads };
    }

    it("is drawn in one go when the load answers", async () => {
      const { handlers, loads } = heldLoads();
      const connected = assistantStore.connect("claude");
      await vi.waitFor(() => expect(loads).toHaveLength(1));
      handlers().onUpdate(replay("history"));
      await aFrame();
      expect(texts()).toEqual([]);
      loads[0].answer();
      await connected;
      expect(assistantStore.getState().status).toBe("ready");
      expect(texts()).toEqual(["history"]);
    });

    it("is drawn when the load fails", async () => {
      const { handlers, loads } = heldLoads();
      const connected = assistantStore.connect("claude");
      await vi.waitFor(() => expect(loads).toHaveLength(1));
      handlers().onUpdate(replay("history"));
      loads[0].fail(new Error("gone"));
      await connected;
      expect(texts()).toEqual(["history"]);
    });

    it("stays held by the newest load when an older one answers", async () => {
      const { handlers, loads } = heldLoads();
      void assistantStore.connect("claude");
      await vi.waitFor(() => expect(loads).toHaveLength(1));
      assistantStore.disconnect();
      const reconnected = assistantStore.connect("claude");
      await vi.waitFor(() => expect(loads).toHaveLength(2));
      handlers().onUpdate(replay("history"));
      loads[0].answer();
      await aFrame();
      expect(texts()).toEqual([]);
      loads[1].answer();
      await reconnected;
      expect(texts()).toEqual(["history"]);
    });
  });

  it("ignores onExit(null) from a closed connection when restarting", async () => {
    const connector = vi.fn(async (_agent, h: AssistantHandlers) => {
      const { conn } = fakeConnection({
        // The real transport resolves `exit` with null from a microtask on close.
        close: vi.fn(() => {
          queueMicrotask(() => h.onExit(null));
        }),
      });
      return conn;
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const seen: string[] = [];
    const unsubscribe = assistantStore.subscribe(() => {
      seen.push(assistantStore.getState().status);
    });
    await assistantStore.restart();
    await Promise.resolve();
    unsubscribe();
    expect(seen).not.toContain("stopped");
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      exit: null,
    });
  });

  it("does not start a second connection while one is connecting", async () => {
    const { conn, connector } = fakeConnection();
    let release!: () => void;
    const held = vi.fn(async (...args: Parameters<typeof connector>) => {
      await new Promise<void>((resolve) => {
        release = resolve;
      });
      return connector(...args);
    });
    assistantStore._setConnector(held);
    const first = assistantStore.connect("claude");
    const second = assistantStore.connect("claude");
    release();
    await Promise.all([first, second]);
    expect(held).toHaveBeenCalledTimes(1);
    expect(conn.close).not.toHaveBeenCalled();
    expect(assistantStore.getState().status).toBe("ready");
  });

  it("keeps stopped with the stderr tail when the agent exits during initialize", async () => {
    const connector = vi.fn(async (_agent, h: AssistantHandlers) => {
      h.onExit({ code: 127, stderr: "npx: not found" });
      throw new Error("Connection closed");
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(assistantStore.getState()).toMatchObject({
      status: "stopped",
      exit: { code: 127, stderr: "npx: not found" },
      error: null,
    });
  });

  it("does not write a superseded prompt's failure onto a fresh connection", async () => {
    let rejectPrompt!: (error: Error) => void;
    const first = fakeConnection({
      prompt: vi.fn(
        () =>
          new Promise<never>((_resolve, reject) => {
            rejectPrompt = reject;
          }),
      ),
    });
    assistantStore._setConnector(first.connector);
    await assistantStore.connect("claude");
    const sending = send("hello");

    const second = fakeConnection();
    assistantStore._setConnector(second.connector);
    await assistantStore.connect("gemini");
    rejectPrompt(new Error("transport closed"));
    await sending;

    expect(assistantStore.getState()).toMatchObject({
      agent: "gemini",
      status: "ready",
      error: null,
    });
  });

  it("stores modes and config options from session/new", async () => {
    const modes = {
      currentModeId: "default",
      availableModes: [{ id: "default", name: "Default" }],
    };
    const { connector } = fakeConnection({
      listSessions: vi.fn(async () => []),
      newSession: vi.fn(async () => ({
        sessionId: "s-new",
        modes,
        configOptions: [selectOption("a")],
      })),
      canSteer: true,
      canDeleteSession: true,
      promptCapabilities: { image: true, embeddedContext: true },
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(assistantStore.getState()).toMatchObject({
      modes,
      configOptions: [{ id: "model", currentValue: "a" }],
      canSteer: true,
      canDeleteSession: true,
      promptCapabilities: { image: true, embeddedContext: true },
    });
  });

  it("applies chat-state updates to store fields, not the transcript", async () => {
    const { connector, handlers } = fakeConnection({
      listSessions: vi.fn(async () => []),
      newSession: vi.fn(async () => ({
        sessionId: "s-new",
        modes: {
          currentModeId: "default",
          availableModes: [
            { id: "default", name: "Default" },
            { id: "plan", name: "Plan" },
          ],
        },
        configOptions: [selectOption("a")],
      })),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const updates = [
      {
        sessionUpdate: "config_option_update",
        configOptions: [selectOption("b")],
      },
      { sessionUpdate: "current_mode_update", currentModeId: "plan" },
      {
        sessionUpdate: "available_commands_update",
        availableCommands: [{ name: "compact", description: "Compact" }],
      },
      {
        sessionUpdate: "usage_update",
        used: 1200,
        size: 200000,
        cost: { amount: 0.42, currency: "USD" },
      },
      { sessionUpdate: "session_info_update", title: "Renamed" },
    ] as acp.SessionUpdate[];
    for (const update of updates) {
      handlers().onUpdate({ sessionId: "s-new", update });
    }
    assistantStore._flush();
    const state = assistantStore.getState();
    expect(state.configOptions).toMatchObject([
      { id: "model", currentValue: "b" },
    ]);
    expect(state.modes?.currentModeId).toBe("plan");
    expect(state.commands).toEqual([
      { name: "compact", description: "Compact" },
    ]);
    expect(state.usage).toEqual({
      used: 1200,
      size: 200000,
      cost: { amount: 0.42, currency: "USD" },
    });
    expect(state.sessions).toMatchObject([
      { sessionId: "s-new", title: "Renamed" },
    ]);
    expect(state.blocks).toEqual([]);
  });

  it("keeps the agent's next-prompt suggestion until a prompt is sent", async () => {
    const { connector, handlers } = fakeConnection({
      listSessions: vi.fn(async () => []),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const suggest = (suggestions: acp.PromptSuggestion[]) => {
      handlers().onUpdate({
        sessionId: "s-new",
        update: { sessionUpdate: "prompt_suggestions_update", suggestions },
      });
      assistantStore._flush();
      return assistantStore.getState().suggestion;
    };
    // The first one made of text alone, trimmed.
    expect(
      suggest([
        {
          prompt: [{ type: "resource_link", name: "a", uri: "file:///a" }],
        },
        { prompt: [{ type: "text", text: "  Check the disks " }] },
      ]),
    ).toBe("Check the disks");
    expect(assistantStore.getState().blocks).toEqual([]);
    // An empty list withdraws it.
    expect(suggest([])).toBeNull();
    suggest([{ prompt: [{ type: "text", text: "Restart nginx" }] }]);
    await assistantStore.send([{ type: "text", text: "hi" }], {
      text: "hi",
      attachments: [],
    });
    expect(assistantStore.getState().suggestion).toBeNull();
  });

  it("renames the matching session on session_info_update", async () => {
    const { connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    handlers().onUpdate({
      sessionId: "s-old",
      update: { sessionUpdate: "session_info_update", title: "Nice title" },
    });
    assistantStore._flush();
    expect(assistantStore.getState().sessions).toMatchObject([
      { sessionId: "s-old", title: "Nice title" },
    ]);
  });

  it("steer injected appends a user block and keeps the turn running", async () => {
    let finishTurn!: () => void;
    const { conn, connector } = fakeConnection({
      canSteer: true,
      prompt: vi.fn(
        () =>
          new Promise<{ stopReason: "end_turn" }>((resolve) => {
            finishTurn = () => resolve({ stopReason: "end_turn" });
          }),
      ),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const sending = send("first");
    const pasted = { id: "p", kind: "text" as const, text: "a" };
    await assistantStore.steer([textBlock("also")], {
      text: "also",
      attachments: [pasted],
    });
    expect(conn.steer).toHaveBeenCalledWith("s-old", [textBlock("also")]);
    expect(assistantStore.getState().status).toBe("running");
    expect(assistantStore.getState().blocks).toMatchObject([
      { kind: "user", text: "first" },
      { kind: "user", text: "also", attachments: [pasted] },
    ]);
    expect(assistantStore.getState().queuedPrompt).toBeNull();
    finishTurn();
    await sending;
    expect(conn.prompt).toHaveBeenCalledTimes(1);
  });

  it("steer promptRequired queues the message and sends it after the turn", async () => {
    let finishTurn!: () => void;
    const prompt = vi.fn(
      () =>
        new Promise<{ stopReason: "end_turn" }>((resolve) => {
          finishTurn = () => resolve({ stopReason: "end_turn" });
        }),
    );
    const { conn, connector } = fakeConnection({
      canSteer: true,
      prompt,
      steer: vi.fn(async () => "promptRequired" as const),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const sending = send("first");
    await assistantStore.steer([textBlock("then this")], {
      text: "then this",
      attachments: [],
    });
    expect(assistantStore.getState().queuedPrompt).toEqual([
      textBlock("then this"),
    ]);
    finishTurn();
    await vi.waitFor(() => expect(prompt).toHaveBeenCalledTimes(2));
    expect(prompt).toHaveBeenLastCalledWith("s-old", [textBlock("then this")]);
    expect(assistantStore.getState().status).toBe("running");
    finishTurn();
    await sending;
    expect(conn.prompt).toHaveBeenCalledTimes(2);
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      queuedPrompt: null,
    });
    // Shown once, when steered; the fallback prompt adds no second block.
    expect(
      assistantStore.getState().blocks.filter((b) => b.kind === "user"),
    ).toHaveLength(2);
  });

  it("steer promptRequired after the turn already settled runs the prompt immediately", async () => {
    let finishTurn!: () => void;
    let answerSteer!: (outcome: "promptRequired") => void;
    const prompt = vi.fn(
      () =>
        new Promise<{ stopReason: "end_turn" }>((resolve) => {
          finishTurn = () => resolve({ stopReason: "end_turn" });
        }),
    );
    const { connector } = fakeConnection({
      canSteer: true,
      prompt,
      steer: vi.fn(
        () =>
          new Promise<"promptRequired">((resolve) => {
            answerSteer = resolve;
          }),
      ),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const sending = send("first");
    const steering = assistantStore.steer([textBlock("late")], {
      text: "late",
      attachments: [],
    });
    finishTurn();
    await sending;
    expect(assistantStore.getState().status).toBe("ready");
    answerSteer("promptRequired");
    await vi.waitFor(() => expect(prompt).toHaveBeenCalledTimes(2));
    expect(prompt).toHaveBeenLastCalledWith("s-old", [textBlock("late")]);
    expect(assistantStore.getState().status).toBe("running");
    finishTurn();
    await steering;
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      queuedPrompt: null,
    });
    expect(
      assistantStore.getState().blocks.filter((b) => b.kind === "user"),
    ).toHaveLength(2);
  });

  it("stop drops a queued steering prompt", async () => {
    let finishTurn!: () => void;
    const prompt = vi.fn(
      () =>
        new Promise<{ stopReason: "end_turn" }>((resolve) => {
          finishTurn = () => resolve({ stopReason: "end_turn" });
        }),
    );
    const { connector } = fakeConnection({
      canSteer: true,
      prompt,
      steer: vi.fn(async () => "promptRequired" as const),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const sending = send("first");
    await assistantStore.steer([textBlock("x")], {
      text: "x",
      attachments: [],
    });
    assistantStore.stop();
    finishTurn();
    await sending;
    expect(prompt).toHaveBeenCalledTimes(1);
    expect(assistantStore.getState().status).toBe("ready");
  });

  it("stop cancels a steer that settles late with promptRequired", async () => {
    let finishTurn!: () => void;
    let answerSteer!: (outcome: "promptRequired") => void;
    const prompt = vi.fn(
      () =>
        new Promise<{ stopReason: "end_turn" }>((resolve) => {
          finishTurn = () => resolve({ stopReason: "end_turn" });
        }),
    );
    const { connector } = fakeConnection({
      canSteer: true,
      prompt,
      steer: vi.fn(
        () =>
          new Promise<"promptRequired">((resolve) => {
            answerSteer = resolve;
          }),
      ),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const sending = send("first");
    const steering = assistantStore.steer([textBlock("late")], {
      text: "late",
      attachments: [],
    });
    assistantStore.stop();
    finishTurn();
    await sending;
    answerSteer("promptRequired");
    await steering;
    expect(prompt).toHaveBeenCalledTimes(1);
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      queuedPrompt: null,
    });
  });

  it("skips orphaned forks when choosing the newest chat to load", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "s-fork", cwd: "/home/alice", title: "Old chat (fork)" },
        { sessionId: "s-old", cwd: "/home/alice", title: "Old chat" },
      ]),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(conn.loadSession).toHaveBeenCalledWith("s-old");
  });

  it("opens the chat the address names when the agent lists it", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "s-newest", cwd: "/home/alice", title: "Newest" },
        { sessionId: "s-old", cwd: "/home/alice", title: "Old chat" },
      ]),
    });
    assistantStore._setConnector(connector);
    assistantStore.setRequestedChat("s-old");
    await assistantStore.connect("claude");
    expect(conn.loadSession).toHaveBeenCalledTimes(1);
    expect(conn.loadSession).toHaveBeenCalledWith("s-old");
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      sessionId: "s-old",
    });
  });

  it("opens the newest chat when the address names one the agent does not list", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "s-newest", cwd: "/home/alice", title: "Newest" },
      ]),
    });
    assistantStore._setConnector(connector);
    // Another agent's chat, a deleted one, or a made-up id.
    assistantStore.setRequestedChat("s-elsewhere");
    await assistantStore.connect("claude");
    expect(conn.loadSession).toHaveBeenCalledTimes(1);
    expect(conn.loadSession).toHaveBeenCalledWith("s-newest");
    expect(assistantStore.getState().sessionId).toBe("s-newest");
  });

  it("opens the newest chat on a restart after the named one failed to load", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "s-newest", cwd: "/home/alice", title: "Newest" },
        { sessionId: "s-broken", cwd: "/home/alice", title: "Broken" },
      ]),
      loadSession: vi.fn(async (sessionId: string) => {
        if (sessionId === "s-broken") throw new Error("cannot replay");
        return { sessionId, modes: null, configOptions: [] };
      }),
    });
    assistantStore._setConnector(connector);
    assistantStore.setRequestedChat("s-broken");
    await assistantStore.connect("claude");
    expect(assistantStore.getState()).toMatchObject({
      status: "error",
      error: "cannot replay",
    });

    await assistantStore.restart();
    expect(conn.loadSession).toHaveBeenLastCalledWith("s-newest");
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      sessionId: "s-newest",
    });
  });

  it("keeps the named chat for after the sign-in an agent asks for", async () => {
    const authRequired = Object.assign(new Error("Authentication required"), {
      code: -32000,
    });
    let signedIn = false;
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "s-newest", cwd: "/home/alice", title: "Newest" },
        { sessionId: "s-old", cwd: "/home/alice", title: "Old chat" },
      ]),
      loadSession: vi.fn(async (sessionId: string) => {
        if (!signedIn) throw authRequired;
        return { sessionId, modes: null, configOptions: [] };
      }),
    });
    assistantStore._setConnector(connector);
    assistantStore.setRequestedChat("s-old");
    await assistantStore.connect("claude");
    expect(assistantStore.getState().status).toBe("auth_required");

    signedIn = true;
    await assistantStore.restart();
    expect(conn.loadSession).toHaveBeenLastCalledWith("s-old");
  });

  it("loads a fork when nothing else exists", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "s-fork", cwd: "/home/alice", title: "Old chat (fork)" },
      ]),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(conn.loadSession).toHaveBeenCalledWith("s-fork");
  });

  it("setConfigOption keeps the old options while pending, then takes the response", async () => {
    let answer!: (options: ReturnType<typeof selectOption>[]) => void;
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => []),
      newSession: vi.fn(async () => ({
        sessionId: "s-new",
        modes: null,
        configOptions: [selectOption("a")],
      })),
      setConfigOption: vi.fn(
        () =>
          new Promise<ReturnType<typeof selectOption>[]>((resolve) => {
            answer = resolve;
          }),
      ),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const changing = assistantStore.setConfigOption("model", "b");
    expect(conn.setConfigOption).toHaveBeenCalledWith("s-new", "model", "b");
    expect(assistantStore.getState().configOptions).toMatchObject([
      { currentValue: "a" },
    ]);
    answer([selectOption("b")]);
    await changing;
    expect(assistantStore.getState().configOptions).toMatchObject([
      { currentValue: "b" },
    ]);
  });

  it("setConfigOption response wins over a config_option_update still waiting for its frame", async () => {
    let answer!: (options: ReturnType<typeof selectOption>[]) => void;
    const { connector, handlers } = fakeConnection({
      listSessions: vi.fn(async () => []),
      newSession: vi.fn(async () => ({
        sessionId: "s-new",
        modes: null,
        configOptions: [selectOption("a")],
      })),
      setConfigOption: vi.fn(
        () =>
          new Promise<ReturnType<typeof selectOption>[]>((resolve) => {
            answer = resolve;
          }),
      ),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const changing = assistantStore.setConfigOption("model", "b");
    handlers().onUpdate({
      sessionId: "s-new",
      update: {
        sessionUpdate: "config_option_update",
        configOptions: [selectOption("a")],
      },
    });
    answer([selectOption("b")]);
    await changing;
    assistantStore._flush();
    expect(assistantStore.getState().configOptions).toMatchObject([
      { currentValue: "b" },
    ]);
  });

  it("setMode updates the current mode after the agent accepts it", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => []),
      newSession: vi.fn(async () => ({
        sessionId: "s-new",
        modes: {
          currentModeId: "default",
          availableModes: [
            { id: "default", name: "Default" },
            { id: "plan", name: "Plan" },
          ],
        },
        configOptions: [],
      })),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.setMode("plan");
    expect(conn.setMode).toHaveBeenCalledWith("s-new", "plan");
    expect(assistantStore.getState().modes?.currentModeId).toBe("plan");
  });

  it("deleting the current session starts a new one", async () => {
    const listSessions = vi
      .fn()
      .mockResolvedValueOnce([{ sessionId: "s-old", cwd: "/home/alice" }])
      .mockResolvedValue([]);
    const { conn, connector } = fakeConnection({
      canDeleteSession: true,
      listSessions,
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.deleteSession("s-old");
    expect(conn.deleteSession).toHaveBeenCalledWith("s-old");
    expect(conn.newSession).toHaveBeenCalled();
    expect(assistantStore.getState()).toMatchObject({
      sessionId: "s-new",
      sessions: [],
      status: "ready",
    });
  });

  it("deleting another session only drops it from the list", async () => {
    const { conn, connector } = fakeConnection({
      canDeleteSession: true,
      listSessions: vi.fn(async () => [
        { sessionId: "a", cwd: "/home/alice" },
        { sessionId: "b", cwd: "/home/alice" },
      ]),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.deleteSession("b");
    expect(conn.newSession).not.toHaveBeenCalled();
    expect(assistantStore.getState()).toMatchObject({
      sessionId: "a",
      sessions: [{ sessionId: "a" }],
    });
  });

  it("renaming a chat shows the title the agent stored", async () => {
    const { conn, connector } = fakeConnection({
      canRenameSession: true,
      renameSession: vi.fn(async () => "Disk check"),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.renameSession("s-old", "  Disk   check ");
    expect(conn.renameSession).toHaveBeenCalledWith("s-old", "  Disk   check ");
    expect(assistantStore.getState().sessions).toMatchObject([
      { sessionId: "s-old", title: "Disk check" },
    ]);
  });

  it("a refused rename keeps the title and reports the error", async () => {
    const { connector } = fakeConnection({
      canRenameSession: true,
      renameSession: vi.fn(async () => {
        throw new Error("title refused");
      }),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.renameSession("s-old", "New");
    expect(assistantStore.getState()).toMatchObject({
      sessions: [{ sessionId: "s-old", title: "Old chat" }],
      error: "title refused",
    });
  });

  it("steering twice while the agent cannot inject appends to the queue", async () => {
    let finishTurn!: () => void;
    const prompt = vi.fn(
      () =>
        new Promise<{ stopReason: "end_turn" }>((resolve) => {
          finishTurn = () => resolve({ stopReason: "end_turn" });
        }),
    );
    const { connector } = fakeConnection({
      canSteer: true,
      prompt,
      steer: vi.fn(async () => "promptRequired" as const),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const sending = send("first");
    for (const text of ["one", "two"]) {
      await assistantStore.steer([textBlock(text)], { text, attachments: [] });
    }
    finishTurn();
    await vi.waitFor(() => expect(prompt).toHaveBeenCalledTimes(2));
    expect(prompt).toHaveBeenLastCalledWith("s-old", [
      textBlock("one"),
      textBlock("two"),
    ]);
    finishTurn();
    await sending;
  });

  it("refuses to switch chats while a chat is loading", async () => {
    let finishLoad!: () => void;
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "a", cwd: "/home/alice" },
        { sessionId: "b", cwd: "/home/alice" },
      ]),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    conn.loadSession = vi.fn(
      (sessionId: string) =>
        new Promise<SessionOpenResult>((resolve) => {
          finishLoad = () =>
            resolve({ sessionId, modes: null, configOptions: [] });
        }),
    );
    const loading = assistantStore.selectSession("b");
    expect(assistantStore.getState().status).toBe("connecting");
    await assistantStore.newSession();
    await assistantStore.selectSession("a");
    expect(conn.newSession).not.toHaveBeenCalled();
    expect(conn.loadSession).toHaveBeenCalledTimes(1);
    finishLoad();
    await loading;
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      sessionId: "b",
    });
  });

  it("starts one chat when New chat is asked again before the first is there", async () => {
    let finishNew!: () => void;
    const { conn, connector } = fakeConnection({
      newSession: vi.fn(
        () =>
          new Promise<SessionOpenResult>((resolve) => {
            finishNew = () =>
              resolve({ sessionId: "s-new", modes: null, configOptions: [] });
          }),
      ),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const first = assistantStore.newSession();
    expect(assistantStore.getState()).toMatchObject({
      status: "connecting",
      sessionId: null,
      blocks: [],
    });
    await assistantStore.newSession();
    await assistantStore.selectSession("s-old");
    expect(conn.newSession).toHaveBeenCalledTimes(1);
    expect(conn.loadSession).toHaveBeenCalledTimes(1);
    finishNew();
    await first;
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      sessionId: "s-new",
    });
  });

  it("closes the chat it leaves, for another chat and for a new one", async () => {
    const { conn, connector } = fakeConnection({
      canClose: true,
      listSessions: vi.fn(async () => [
        { sessionId: "a", cwd: "/home/alice" },
        { sessionId: "b", cwd: "/home/alice" },
      ]),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    expect(conn.closeSession).not.toHaveBeenCalled();
    await assistantStore.selectSession("b");
    expect(conn.closeSession).toHaveBeenLastCalledWith("a");
    await assistantStore.newSession();
    expect(conn.closeSession).toHaveBeenLastCalledWith("b");
    expect(conn.closeSession).toHaveBeenCalledTimes(2);
  });

  it("keeps the open chat open when it is selected again, and a refused close out of the way", async () => {
    const { conn, connector } = fakeConnection({
      canClose: true,
      listSessions: vi.fn(async () => [
        { sessionId: "a", cwd: "/home/alice" },
        { sessionId: "b", cwd: "/home/alice" },
      ]),
      closeSession: vi.fn(async () => {
        throw new Error("no such session");
      }),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.selectSession("a");
    expect(conn.closeSession).not.toHaveBeenCalled();
    await assistantStore.selectSession("b");
    expect(conn.closeSession).toHaveBeenCalledWith("a");
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      sessionId: "b",
      error: null,
    });
  });

  it("closes no chat when the agent cannot", async () => {
    const { conn, connector } = fakeConnection({
      listSessions: vi.fn(async () => [
        { sessionId: "a", cwd: "/home/alice" },
        { sessionId: "b", cwd: "/home/alice" },
      ]),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    await assistantStore.selectSession("b");
    await assistantStore.newSession();
    expect(conn.closeSession).not.toHaveBeenCalled();
  });

  it("drops a late load for another chat but keeps updates for the new one", async () => {
    let finishLoad!: () => void;
    let finishNew!: () => void;
    const { conn, connector, handlers } = fakeConnection({
      listSessions: vi.fn(async () => [{ sessionId: "a", cwd: "/home/alice" }]),
    });
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const chunk = (text: string) =>
      ({
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text },
      }) as const;
    conn.loadSession = vi.fn(
      (sessionId: string) =>
        new Promise<SessionOpenResult>((resolve) => {
          finishLoad = () => {
            handlers().onUpdate({ sessionId, update: chunk("A history") });
            resolve({
              sessionId,
              modes: { currentModeId: "m", availableModes: [] },
              configOptions: [selectOption("a")],
            });
          };
        }),
    );
    conn.newSession = vi.fn(
      () =>
        new Promise<SessionOpenResult>((resolve) => {
          finishNew = () => {
            handlers().onUpdate({
              sessionId: "s-new",
              update: {
                sessionUpdate: "available_commands_update",
                availableCommands: [{ name: "fresh", description: "" }],
              },
            });
            resolve({ sessionId: "s-new", modes: null, configOptions: [] });
          };
        }),
    );
    const loading = assistantStore.selectSession("a");
    // Simulate the state having moved on while A's load is still in flight.
    assistantStore._patch({ status: "ready" });
    const creating = assistantStore.newSession();
    finishNew();
    await creating;
    finishLoad();
    await loading;
    assistantStore._flush();
    expect(assistantStore.getState()).toMatchObject({
      status: "ready",
      sessionId: "s-new",
      blocks: [],
      modes: null,
      configOptions: [],
      commands: [{ name: "fresh" }],
    });
  });

  describe("side session", () => {
    const chunk = (text: string) =>
      ({
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text },
      }) as const;
    const connectWithFork = async (
      overrides: Partial<AssistantConnection> = {},
    ) => {
      const fake = fakeConnection({ canFork: true, ...overrides });
      assistantStore._setConnector(fake.connector);
      await assistantStore.connect("claude");
      return fake;
    };

    it("exposes canFork and turnStartedAt while a main turn runs", async () => {
      let finishTurn!: () => void;
      await connectWithFork({
        prompt: vi.fn(
          () =>
            new Promise<{ stopReason: "end_turn" }>((resolve) => {
              finishTurn = () => resolve({ stopReason: "end_turn" });
            }),
        ),
      });
      expect(assistantStore.getState()).toMatchObject({
        canFork: true,
        turnStartedAt: null,
        side: null,
      });
      const sending = send("hi");
      expect(assistantStore.getState().turnStartedAt).toEqual(
        expect.any(Number),
      );
      finishTurn();
      await sending;
      expect(assistantStore.getState().turnStartedAt).toBeNull();
    });

    it("forks the open chat once; a second openSide only re-opens", async () => {
      const { conn } = await connectWithFork();
      await assistantStore.openSide();
      expect(conn.forkSession).toHaveBeenCalledWith("s-old");
      expect(assistantStore.getState().side).toMatchObject({
        sessionId: "s-side",
        blocks: [],
        status: "ready",
        pending: null,
        open: true,
        error: null,
      });
      assistantStore.hideSide();
      expect(assistantStore.getState().side?.open).toBe(false);
      await assistantStore.openSide();
      expect(conn.forkSession).toHaveBeenCalledTimes(1);
      expect(assistantStore.getState().side?.open).toBe(true);
    });

    it("flags sideOpening while the fork runs, and clears it either way", async () => {
      let finishFork!: () => void;
      let failFork!: () => void;
      const forkSession = vi.fn(
        () =>
          new Promise<SessionOpenResult>((resolve, reject) => {
            finishFork = () =>
              resolve({ sessionId: "s-side", modes: null, configOptions: [] });
            failFork = () => reject(new Error("fork failed"));
          }),
      );
      await connectWithFork({ forkSession });
      const opening = assistantStore.openSide();
      expect(assistantStore.getState().sideOpening).toBe(true);
      finishFork();
      await opening;
      expect(assistantStore.getState()).toMatchObject({
        sideOpening: false,
        side: { sessionId: "s-side", open: true },
      });

      await assistantStore.discardSide();
      const failing = assistantStore.openSide();
      expect(assistantStore.getState().sideOpening).toBe(true);
      failFork();
      await failing;
      expect(assistantStore.getState()).toMatchObject({
        sideOpening: false,
        side: null,
        error: "fork failed",
      });
    });

    it("does not fork twice when openSide is called while the fork is in flight", async () => {
      let finishFork!: () => void;
      const { conn } = await connectWithFork({
        forkSession: vi.fn(
          () =>
            new Promise<SessionOpenResult>((resolve) => {
              finishFork = () =>
                resolve({
                  sessionId: "s-side",
                  modes: null,
                  configOptions: [],
                });
            }),
        ),
      });
      const first = assistantStore.openSide();
      const second = assistantStore.openSide();
      finishFork();
      await Promise.all([first, second]);
      expect(conn.forkSession).toHaveBeenCalledTimes(1);
    });

    it("does nothing when the agent cannot fork", async () => {
      const { conn } = await connectWithFork({ canFork: false });
      await assistantStore.openSide();
      expect(conn.forkSession).not.toHaveBeenCalled();
      expect(assistantStore.getState().side).toBeNull();
    });

    it("openSide(text) sends the text to the side session once the fork resolves", async () => {
      const { conn } = await connectWithFork();
      await assistantStore.openSide("what is this?");
      expect(conn.prompt).toHaveBeenCalledWith("s-side", [
        textBlock("what is this?"),
      ]);
      expect(assistantStore.getState().side).toMatchObject({
        sessionId: "s-side",
        open: true,
        blocks: [{ kind: "user" }],
      });
    });

    it("openSide(text) with an existing side sends immediately without forking again", async () => {
      const { conn } = await connectWithFork();
      await assistantStore.openSide();
      assistantStore.hideSide();
      await assistantStore.openSide("again");
      expect(conn.forkSession).toHaveBeenCalledTimes(1);
      expect(conn.prompt).toHaveBeenCalledWith("s-side", [textBlock("again")]);
      expect(assistantStore.getState().side?.open).toBe(true);
    });

    it("openSide(text) reports a busy side instead of dropping the question", async () => {
      const { conn } = await connectWithFork({
        prompt: vi.fn(() => new Promise<{ stopReason: "end_turn" }>(() => {})),
      });
      await assistantStore.openSide();
      void assistantStore.sendSide("first");
      await assistantStore.openSide("second");
      expect(conn.prompt).toHaveBeenCalledTimes(1);
      expect(assistantStore.getState().side?.error).toBe(
        "Side question is busy; try again when it finishes",
      );
    });

    it("openSide(text) during a fork in flight sends the queued text once it resolves", async () => {
      let finishFork!: () => void;
      const { conn } = await connectWithFork({
        forkSession: vi.fn(
          () =>
            new Promise<SessionOpenResult>((resolve) => {
              finishFork = () =>
                resolve({
                  sessionId: "s-side",
                  modes: null,
                  configOptions: [],
                });
            }),
        ),
      });
      const first = assistantStore.openSide();
      await assistantStore.openSide("queued");
      finishFork();
      await first;
      expect(conn.forkSession).toHaveBeenCalledTimes(1);
      expect(conn.prompt).toHaveBeenCalledWith("s-side", [textBlock("queued")]);
    });

    it("openSide(text) with a question already queued during a fork keeps the first and reports busy", async () => {
      let finishFork!: () => void;
      const { conn } = await connectWithFork({
        forkSession: vi.fn(
          () =>
            new Promise<SessionOpenResult>((resolve) => {
              finishFork = () =>
                resolve({
                  sessionId: "s-side",
                  modes: null,
                  configOptions: [],
                });
            }),
        ),
      });
      const first = assistantStore.openSide("one");
      await assistantStore.openSide("two");
      expect(assistantStore.getState().error).toBe(
        "Side question is busy; try again when it finishes",
      );
      finishFork();
      await first;
      expect(conn.prompt).toHaveBeenCalledTimes(1);
      expect(conn.prompt).toHaveBeenCalledWith("s-side", [textBlock("one")]);
    });

    it("routes interleaved updates to the transcript of their own session", async () => {
      const { handlers } = await connectWithFork();
      await assistantStore.openSide();
      handlers().onUpdate({ sessionId: "s-old", update: chunk("main-1 ") });
      handlers().onUpdate({ sessionId: "s-side", update: chunk("side-1 ") });
      handlers().onUpdate({ sessionId: "s-other", update: chunk("stray") });
      handlers().onUpdate({ sessionId: "s-old", update: chunk("main-2") });
      handlers().onUpdate({ sessionId: "s-side", update: chunk("side-2") });
      assistantStore._flush();
      const { blocks, side } = assistantStore.getState();
      expect(blocks).toMatchObject([{ kind: "agent", text: "main-1 main-2" }]);
      expect(side?.blocks).toMatchObject([
        { kind: "agent", text: "side-1 side-2" },
      ]);
    });

    it("sendSide prompts the side session and moves running to ready", async () => {
      let finishTurn!: () => void;
      const { conn, handlers } = await connectWithFork({
        prompt: vi.fn(
          () =>
            new Promise<{ stopReason: "end_turn" }>((resolve) => {
              finishTurn = () => resolve({ stopReason: "end_turn" });
            }),
        ),
      });
      await assistantStore.openSide();
      const sending = assistantStore.sendSide("why?");
      expect(assistantStore.getState().side).toMatchObject({
        status: "running",
        blocks: [{ kind: "user" }],
      });
      expect(assistantStore.getState().status).toBe("ready");
      handlers().onUpdate({ sessionId: "s-side", update: chunk("because") });
      finishTurn();
      await sending;
      expect(conn.prompt).toHaveBeenCalledWith("s-side", [textBlock("why?")]);
      expect(assistantStore.getState().side).toMatchObject({
        status: "ready",
        blocks: [{ kind: "user" }, { kind: "agent", text: "because" }],
      });
      expect(assistantStore.getState().blocks).toEqual([]);
    });

    it("records a side prompt failure on the side only", async () => {
      await connectWithFork({
        prompt: vi.fn(async () => {
          throw new Error("boom");
        }),
      });
      await assistantStore.openSide();
      await assistantStore.sendSide("x");
      expect(assistantStore.getState().side).toMatchObject({
        status: "ready",
        error: "boom",
      });
      expect(assistantStore.getState().error).toBeNull();
    });

    it("routes a side permission to side.pending and answers it", async () => {
      const { handlers } = await connectWithFork();
      await assistantStore.openSide();
      const answer = handlers().onPermission({
        sessionId: "s-side",
        toolCall: { toolCallId: "t", title: "side tool" },
        options: [{ optionId: "yes", name: "Allow", kind: "allow_once" }],
      });
      expect(assistantStore.getState().pending).toBeNull();
      expect(
        assistantStore.getState().side?.pending?.request.toolCall.title,
      ).toBe("side tool");
      assistantStore.answerSidePermission("yes");
      await expect(answer).resolves.toEqual({
        outcome: { outcome: "selected", optionId: "yes" },
      });
      expect(assistantStore.getState().side?.pending).toBeNull();
      const mainAnswer = handlers().onPermission({
        sessionId: "s-old",
        toolCall: { toolCallId: "m", title: "main tool" },
        options: [],
      });
      expect(assistantStore.getState().pending?.request.toolCall.title).toBe(
        "main tool",
      );
      expect(assistantStore.getState().side?.pending).toBeNull();
      assistantStore.answerPermission(null);
      await mainAnswer;
    });

    it("cancels permissions from a discarded side or an unknown session", async () => {
      const { handlers } = await connectWithFork();
      await assistantStore.openSide();
      await assistantStore.discardSide();
      const request = (sessionId: string) =>
        handlers().onPermission({
          sessionId,
          toolCall: { toolCallId: "t", title: "x" },
          options: [],
        });
      await expect(request("s-side")).resolves.toEqual({
        outcome: { outcome: "cancelled" },
      });
      await expect(request("s-unknown")).resolves.toEqual({
        outcome: { outcome: "cancelled" },
      });
      expect(assistantStore.getState().pending).toBeNull();
    });

    it("keeps a main permission open when a newer main request comes", async () => {
      const { handlers } = await connectWithFork();
      const request = (id: string) =>
        handlers().onPermission({
          sessionId: "s-old",
          toolCall: { toolCallId: id, title: id },
          options: [],
        });
      const first = request("one");
      const second = request("two");
      // The older one is still the one shown; the newer one waits.
      expect(assistantStore.getState().pending?.request.toolCall.title).toBe(
        "one",
      );
      assistantStore.answerPermission("yes");
      await expect(first).resolves.toEqual({
        outcome: { outcome: "selected", optionId: "yes" },
      });
      expect(assistantStore.getState().pending?.request.toolCall.title).toBe(
        "two",
      );
      assistantStore.answerPermission(null);
      await expect(second).resolves.toEqual({
        outcome: { outcome: "cancelled" },
      });
      expect(assistantStore.getState().pending).toBeNull();
    });

    it("keeps main and side statuses independent, and stop cancels only main", async () => {
      let finishMain!: () => void;
      let finishSide!: () => void;
      const prompt = vi.fn(
        (sessionId: string) =>
          new Promise<{ stopReason: "end_turn" }>((resolve) => {
            if (sessionId === "s-side") {
              finishSide = () => resolve({ stopReason: "end_turn" });
            } else {
              finishMain = () => resolve({ stopReason: "end_turn" });
            }
          }),
      );
      const { conn } = await connectWithFork({ prompt });
      await assistantStore.openSide();
      const main = send("main");
      const side = assistantStore.sendSide("side");
      expect(assistantStore.getState().status).toBe("running");
      expect(assistantStore.getState().side?.status).toBe("running");
      assistantStore.stop();
      expect(conn.cancel).toHaveBeenCalledTimes(1);
      expect(conn.cancel).toHaveBeenCalledWith("s-old");
      finishSide();
      await side;
      expect(assistantStore.getState().status).toBe("running");
      expect(assistantStore.getState().side?.status).toBe("ready");
      finishMain();
      await main;
      expect(assistantStore.getState().status).toBe("ready");
    });

    it("keeps a side usage_update out of the main usage", async () => {
      const { handlers } = await connectWithFork();
      await assistantStore.openSide();
      handlers().onUpdate({
        sessionId: "s-side",
        update: { sessionUpdate: "usage_update", used: 5, size: 10 },
      });
      handlers().onUpdate({
        sessionId: "s-old",
        update: { sessionUpdate: "usage_update", used: 1, size: 10 },
      });
      assistantStore._flush();
      expect(assistantStore.getState().usage).toMatchObject({ used: 1 });
    });

    it("does not fork unless the chat is ready or running", async () => {
      const { conn } = await connectWithFork();
      assistantStore._patch({ status: "stopped" });
      await assistantStore.openSide();
      assistantStore._patch({ status: "connecting" });
      await assistantStore.openSide();
      expect(conn.forkSession).not.toHaveBeenCalled();
      expect(assistantStore.getState().side).toBeNull();
    });

    it("stopSide cancels the side session and its pending permission only", async () => {
      const { conn, handlers } = await connectWithFork();
      await assistantStore.openSide();
      const answer = handlers().onPermission({
        sessionId: "s-side",
        toolCall: { toolCallId: "t", title: "rm" },
        options: [],
      });
      assistantStore.stopSide();
      expect(conn.cancel).toHaveBeenCalledWith("s-side");
      expect(conn.cancel).not.toHaveBeenCalledWith("s-old");
      await expect(answer).resolves.toEqual({
        outcome: { outcome: "cancelled" },
      });
      expect(assistantStore.getState().side?.pending).toBeNull();
    });

    it("discardSide closes the session when the agent can and clears the side", async () => {
      const { conn } = await connectWithFork({ canClose: true });
      await assistantStore.openSide();
      await assistantStore.discardSide();
      expect(conn.closeSession).toHaveBeenCalledWith("s-side");
      expect(assistantStore.getState().side).toBeNull();
    });

    it("discardSide deletes the fork's transcript when the agent can", async () => {
      const { conn } = await connectWithFork({
        canClose: true,
        canDeleteSession: true,
      });
      await assistantStore.openSide();
      await assistantStore.discardSide();
      expect(conn.closeSession).toHaveBeenCalledWith("s-side");
      expect(conn.deleteSession).toHaveBeenCalledWith("s-side");
    });

    it("discardSide ignores a failing delete", async () => {
      const { conn } = await connectWithFork({
        canClose: true,
        canDeleteSession: true,
        deleteSession: vi.fn(async () => {
          throw new Error("nope");
        }),
      });
      await assistantStore.openSide();
      await expect(assistantStore.discardSide()).resolves.toBeUndefined();
      expect(conn.deleteSession).toHaveBeenCalledWith("s-side");
      expect(assistantStore.getState().side).toBeNull();
    });

    it("keeps the live side session out of the chat list", async () => {
      await connectWithFork();
      assistantStore._patch({
        sessions: [
          { sessionId: "s-side", cwd: "/home/alice" },
          { sessionId: "s-old", cwd: "/home/alice" },
        ],
      });
      await assistantStore.openSide();
      expect(
        assistantStore.getState().sessions.map((s) => s.sessionId),
      ).toEqual(["s-old"]);
    });

    it("discarding a running side cancels it when the agent cannot close", async () => {
      const { conn } = await connectWithFork({
        canClose: false,
        prompt: vi.fn(() => new Promise<never>(() => {})),
      });
      await assistantStore.openSide();
      void assistantStore.sendSide("slow");
      await assistantStore.discardSide();
      expect(conn.cancel).toHaveBeenCalledWith("s-side");
    });

    it("a side permission re-opens a hidden panel", async () => {
      const { handlers } = await connectWithFork();
      await assistantStore.openSide();
      assistantStore.hideSide();
      void handlers().onPermission({
        sessionId: "s-side",
        toolCall: { toolCallId: "t", title: "side tool" },
        options: [],
      });
      expect(assistantStore.getState().side?.open).toBe(true);
    });

    it("an agent exit while forking leaves no side behind", async () => {
      let finishFork!: () => void;
      const { handlers } = await connectWithFork({
        forkSession: vi.fn(
          () =>
            new Promise<SessionOpenResult>((resolve) => {
              finishFork = () =>
                resolve({
                  sessionId: "s-side",
                  modes: null,
                  configOptions: [],
                });
            }),
        ),
      });
      const opening = assistantStore.openSide();
      handlers().onExit(null);
      finishFork();
      await opening;
      expect(assistantStore.getState()).toMatchObject({
        status: "stopped",
        side: null,
      });
    });

    it("discardSide skips session/close when the agent cannot", async () => {
      const { conn } = await connectWithFork({ canClose: false });
      await assistantStore.openSide();
      await assistantStore.discardSide();
      expect(conn.closeSession).not.toHaveBeenCalled();
      expect(assistantStore.getState().side).toBeNull();
    });

    it("newSession discards the side", async () => {
      const { conn } = await connectWithFork({ canClose: true });
      await assistantStore.openSide();
      await assistantStore.newSession();
      expect(conn.closeSession).toHaveBeenCalledWith("s-side");
      expect(assistantStore.getState().side).toBeNull();
      expect(assistantStore.getState().sessionId).toBe("s-new");
    });

    it("selectSession and disconnect discard the side", async () => {
      const { conn } = await connectWithFork({
        canClose: true,
        listSessions: vi.fn(async () => [
          { sessionId: "a", cwd: "/home/alice" },
          { sessionId: "b", cwd: "/home/alice" },
        ]),
      });
      await assistantStore.openSide();
      await assistantStore.selectSession("b");
      expect(conn.closeSession).toHaveBeenCalledWith("s-side");
      expect(assistantStore.getState().side).toBeNull();
      await assistantStore.openSide();
      assistantStore.disconnect();
      // Once per side; the third close is the chat the switch left.
      expect(vi.mocked(conn.closeSession).mock.calls).toEqual([
        ["s-side"],
        ["a"],
        ["s-side"],
      ]);
      expect(assistantStore.getState().side).toBeNull();
    });

    it("deleting the open chat discards the side", async () => {
      const { conn } = await connectWithFork({
        canClose: true,
        canDeleteSession: true,
      });
      await assistantStore.openSide();
      await assistantStore.deleteSession("s-old");
      expect(conn.closeSession).toHaveBeenCalledWith("s-side");
      expect(assistantStore.getState().side).toBeNull();
    });

    it("drops a fork that finishes after the chat changed", async () => {
      let finishFork!: () => void;
      const { conn } = await connectWithFork({
        canClose: true,
        forkSession: vi.fn(
          () =>
            new Promise<SessionOpenResult>((resolve) => {
              finishFork = () =>
                resolve({
                  sessionId: "s-side",
                  modes: null,
                  configOptions: [],
                });
            }),
        ),
      });
      const opening = assistantStore.openSide();
      await assistantStore.newSession();
      finishFork();
      await opening;
      expect(assistantStore.getState().side).toBeNull();
      expect(conn.closeSession).toHaveBeenCalledWith("s-side");
    });
  });
});

describe("assistantStore subagents", () => {
  const connect = async (overrides: Partial<AssistantConnection> = {}) => {
    const fake = fakeConnection(overrides);
    assistantStore._setConnector(fake.connector);
    await assistantStore.connect("claude");
    const update = (sessionId: string, value: acp.SessionUpdate) =>
      fake.handlers().onUpdate({ sessionId, update: value });
    const ask = (sessionId: string, id: string) =>
      fake.handlers().onPermission({
        sessionId,
        toolCall: { toolCallId: id, title: id },
        options: [{ optionId: "yes", name: "Allow", kind: "allow_once" }],
      });
    return { ...fake, update, ask };
  };
  const subagents = () => assistantStore.getState().subagents;

  it("keeps each subagent's updates in its own session, in the order they came", async () => {
    const { update } = await connect();
    // One batch: the chat announces a subagent, which announces one of its
    // own before anything else of the chat arrives.
    update("s-old", announce("a"));
    update("s-old", message("p1", "s-old", "a", "Check the disks"));
    update("a", message("p1", "s-old", "a", "Check the disks"));
    update("a", announce("b"));
    update("b", call("c1", "Bash", { command: "lsblk" }));
    update("a", {
      ...says("Looking."),
      _meta: { claudeCode: { parentToolUseId: "p1" } },
    });
    update("s-old", says("Started it."));
    // A session nobody announced is another chat's late replay.
    update("stray", says("Lost"));
    assistantStore._flush();

    expect(assistantStore.getState().blocks).toMatchObject([
      { kind: "message", messageId: "p1", outgoing: true },
      { kind: "agent", text: "Started it." },
    ]);
    expect(subagents()).toMatchObject([
      {
        sessionId: "a",
        parentSessionId: "s-old",
        state: "running",
        canCancel: true,
        blocks: [
          { kind: "message", messageId: "p1", outgoing: false },
          // The tag of its launch stays on its text; it is still its own.
          { kind: "agent", text: "Looking." },
        ],
      },
      {
        sessionId: "b",
        parentSessionId: "a",
        blocks: [{ kind: "tool", toolCallId: "c1" }],
      },
    ]);
  });

  it("keeps a subagent's options and commands off the chat", async () => {
    const options = [selectOption("a")];
    const { update } = await connect({
      loadSession: vi.fn(async (sessionId: string) => ({
        sessionId,
        modes: null,
        configOptions: options,
      })),
    });
    update("s-old", announce("a"));
    const own: acp.SessionConfigOption = {
      id: "model",
      name: "Model",
      category: "model",
      type: "select",
      currentValue: "haiku",
      options: [{ value: "haiku", name: "Haiku 5.5" }],
    };
    update("a", {
      sessionUpdate: "config_option_update",
      configOptions: [own],
    });
    update("a", {
      sessionUpdate: "available_commands_update",
      availableCommands: [{ name: "x", description: "x" }],
    });
    assistantStore._flush();
    expect(assistantStore.getState()).toMatchObject({
      configOptions: options,
      commands: [],
    });
    expect(subagents()[0].configOptions).toEqual([own]);
  });

  it("times a subagent's runs only while a turn runs", async () => {
    let finishTurn!: () => void;
    const { update } = await connect({
      prompt: vi.fn(
        () =>
          new Promise<{ stopReason: "end_turn" }>((resolve) => {
            finishTurn = () => resolve({ stopReason: "end_turn" });
          }),
      ),
    });
    const sending = send("go");
    update("s-old", announce("a"));
    assistantStore._flush();
    update("s-old", stateOf("a", FINISHED));
    finishTurn();
    await sending;
    const [run, ...rest] = subagents()[0].runs;
    expect(rest).toEqual([]);
    expect(run.endedAt).toBeGreaterThanOrEqual(run.startedAt);
  });

  it("takes a loaded chat's subagents as they are replayed, then their end and their stop", async () => {
    const { update, handlers } = await connect({
      listSessions: vi.fn(async () => [
        { sessionId: "s-old", cwd: "/home/alice" },
        { sessionId: "s-two", cwd: "/home/alice" },
      ]),
      loadSession: vi.fn(async (sessionId: string) => {
        if (sessionId === "s-two") {
          const replay = (id: string, value: acp.SessionUpdate) =>
            handlers().onUpdate({ sessionId: id, update: value });
          // During the replay every subagent is announced running, with no
          // capabilities; its real state follows its transcript.
          replay("s-two", announce("a", { capabilities: undefined }));
          replay("a", message("p1", "s-two", "a", "Check the disks"));
          replay("a", call("c1", "Bash", { command: "lsblk" }));
          replay("s-two", stateOf("a", { state: "idle" }));
        }
        return { sessionId, modes: null, configOptions: [] };
      }),
    });
    await assistantStore.selectSession("s-two");
    expect(subagents()).toMatchObject([
      {
        sessionId: "a",
        // An end nobody recorded has no stop reason.
        state: "ended",
        canCancel: false,
        runs: [],
        blocks: [{ kind: "message" }, { kind: "tool", startedAt: undefined }],
      },
    ]);
    // After the load response: what it is now, and whether it can be stopped.
    update("s-two", {
      sessionUpdate: "subagent_update",
      sessionId: "a",
      capabilities: { cancel: {} },
      state: { state: "running" },
    });
    assistantStore._flush();
    expect(subagents()[0]).toMatchObject({
      state: "running",
      canCancel: true,
      runs: [],
    });
  });

  it("clears the subagents with the chat", async () => {
    const { update } = await connect({
      listSessions: vi.fn(async () => [
        { sessionId: "s-old", cwd: "/home/alice" },
        { sessionId: "s-two", cwd: "/home/alice" },
      ]),
    });
    update("s-old", announce("a"));
    assistantStore._flush();
    expect(subagents()).toHaveLength(1);
    await assistantStore.selectSession("s-two");
    expect(subagents()).toEqual([]);

    update("s-two", announce("b"));
    assistantStore._flush();
    expect(subagents()).toHaveLength(1);
    await assistantStore.newSession();
    expect(subagents()).toEqual([]);
    // What the old chat's subagent still sends is nobody's now.
    update("b", says("Late"));
    assistantStore._flush();
    expect(subagents()).toEqual([]);
  });

  it("leaves a side question's subagents out", async () => {
    const { update, ask } = await connect({ canFork: true });
    await assistantStore.openSide();
    update("s-side", announce("x"));
    update("x", says("Side work"));
    assistantStore._flush();
    expect(subagents()).toEqual([]);
    expect(assistantStore.getState().side?.blocks).toEqual([]);
    // Nobody could answer what it asks.
    await expect(ask("x", "t1")).resolves.toEqual({
      outcome: { outcome: "cancelled" },
    });
  });

  it("shows a subagent's permission request and answers it, announced a moment ago or not", async () => {
    const { update, ask } = await connect();
    // The announcement still waits for its frame when the request comes.
    update("s-old", announce("a"));
    const answer = ask("a", "t1");
    expect(assistantStore.getState().pending?.request.sessionId).toBe("a");
    assistantStore.answerPermission("yes");
    await expect(answer).resolves.toEqual({
      outcome: { outcome: "selected", optionId: "yes" },
    });
    expect(assistantStore.getState().pending).toBeNull();
  });

  it("lets two subagents ask at once: each request is answered by the user", async () => {
    const { update, ask } = await connect();
    update("s-old", announce("a"));
    update("s-old", announce("b"));
    const first = ask("a", "t1");
    const second = ask("b", "t2");
    const third = ask("s-old", "t3");
    expect(assistantStore.getState()).toMatchObject({
      pending: { request: { sessionId: "a" } },
      waiting: [
        { request: { sessionId: "b" } },
        { request: { sessionId: "s-old" } },
      ],
    });
    assistantStore.answerPermission("yes");
    await expect(first).resolves.toEqual({
      outcome: { outcome: "selected", optionId: "yes" },
    });
    expect(assistantStore.getState().pending?.request.sessionId).toBe("b");
    assistantStore.answerPermission("yes");
    await expect(second).resolves.toEqual({
      outcome: { outcome: "selected", optionId: "yes" },
    });
    assistantStore.answerPermission("yes");
    await expect(third).resolves.toEqual({
      outcome: { outcome: "selected", optionId: "yes" },
    });
    expect(assistantStore.getState()).toMatchObject({
      pending: null,
      waiting: [],
    });
  });

  it("drops a request the agent withdraws, shown or waiting", async () => {
    const { update, handlers } = await connect();
    update("s-old", announce("a"));
    update("s-old", announce("b"));
    const ask = (sessionId: string, id: string) => {
      const withdrawn = new AbortController();
      const answer = handlers().onPermission(
        {
          sessionId,
          toolCall: { toolCallId: id, title: id },
          options: [{ optionId: "yes", name: "Allow", kind: "allow_once" }],
        },
        withdrawn.signal,
      );
      return { answer, withdraw: () => withdrawn.abort() };
    };
    const first = ask("a", "t1");
    const second = ask("a", "t2");
    const third = ask("b", "t3");
    const shown = () =>
      assistantStore.getState().pending?.request.toolCall.toolCallId;
    const waiting = () =>
      assistantStore
        .getState()
        .waiting.map((entry) => entry.request.toolCall.toolCallId);
    expect([shown(), waiting()]).toEqual(["t1", ["t2", "t3"]]);

    // The user says no to the first; Claude Code stops that subagent and
    // takes back what else it asked. Its card must not come up.
    assistantStore.answerPermission(null);
    second.withdraw();
    await expect(second.answer).resolves.toEqual({
      outcome: { outcome: "cancelled" },
    });
    expect([shown(), waiting()]).toEqual(["t3", []]);

    // Taking back the one that is shown brings up the next, here none.
    third.withdraw();
    await expect(third.answer).resolves.toEqual({
      outcome: { outcome: "cancelled" },
    });
    expect([shown(), waiting()]).toEqual([undefined, []]);
    // One that was answered already is not there to drop.
    first.withdraw();
    expect([shown(), waiting()]).toEqual([undefined, []]);
  });

  it("stop answers every open request cancelled", async () => {
    const { conn, update, ask } = await connect();
    void send("go");
    update("s-old", announce("a"));
    const answers = [ask("a", "t1"), ask("s-old", "t2"), ask("a", "t3")];
    assistantStore.stop();
    for (const answer of answers) {
      await expect(answer).resolves.toEqual({
        outcome: { outcome: "cancelled" },
      });
    }
    expect(assistantStore.getState()).toMatchObject({
      pending: null,
      waiting: [],
    });
    expect(conn.cancel).toHaveBeenCalledWith("s-old");
  });

  it("stops one subagent: its session is cancelled and its requests answered", async () => {
    const { conn, update, ask } = await connect();
    update("s-old", announce("a"));
    update("s-old", announce("b"));
    update("s-old", announce("c", { capabilities: null }));
    const fromA = ask("a", "t1");
    const fromB = ask("b", "t2");
    const alsoA = ask("a", "t3");

    assistantStore.stopSubagent("a");
    expect(conn.cancel).toHaveBeenCalledExactlyOnceWith("a");
    await expect(fromA).resolves.toEqual({ outcome: { outcome: "cancelled" } });
    await expect(alsoA).resolves.toEqual({ outcome: { outcome: "cancelled" } });
    // The other subagent's request is now the one shown.
    expect(assistantStore.getState()).toMatchObject({
      pending: { request: { sessionId: "b" } },
      waiting: [],
    });
    assistantStore.answerPermission("yes");
    await expect(fromB).resolves.toMatchObject({
      outcome: { outcome: "selected" },
    });

    // One the agent takes no stop for, and one it never announced.
    assistantStore.stopSubagent("c");
    assistantStore.stopSubagent("nobody");
    expect(conn.cancel).toHaveBeenCalledOnce();
  });

  it("keeps the subagents to read when the agent exits, none of them running", async () => {
    const { update, ask, handlers } = await connect();
    void send("go");
    update("s-old", announce("a"));
    update("s-old", announce("b"));
    update("s-old", stateOf("b", FINISHED));
    const answer = ask("a", "t1");
    void ask("b", "t2");
    handlers().onExit({ code: 1, stderr: "" });
    await expect(answer).resolves.toEqual({
      outcome: { outcome: "cancelled" },
    });
    expect(assistantStore.getState()).toMatchObject({
      status: "stopped",
      pending: null,
      waiting: [],
      subagents: [
        { sessionId: "a", state: "disconnected", canCancel: false },
        { sessionId: "b", state: "finished", canCancel: false },
      ],
    });
    expect(subagents()[0].runs[0].endedAt).not.toBeNull();
  });
});

describe("assistantStore plugin panes", () => {
  type OnPane = NonNullable<AssistantHandlers["onPane"]>;

  // Walks one Claude Code process through attach, roster and first render.
  function showPane(onPane: OnPane, conn: number, sessionId: string) {
    const send = vi.fn<Parameters<OnPane>[1]>();
    const answer = (response: unknown) =>
      onPane(
        {
          conn,
          message: {
            type: "pane_response",
            id: send.mock.lastCall?.[1],
            ok: true,
            response,
          },
        },
        send,
      );
    onPane({ conn, event: "open" }, send);
    onPane(
      {
        conn,
        message: { type: "relay_ready", capabilities: paneCapabilities },
      },
      send,
    );
    answer(paneAttachAnswer);
    onPane(
      { conn, message: { ...panePushedRoster, session_id: sessionId } },
      send,
    );
    answer(panePanesAnswer);
    answer(paneRenderAnswer);
    return send;
  }

  it("opens with panes and offers the open chat's pane", async () => {
    const { connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const { onPane } = handlers();
    expect(onPane).toEqual(expect.any(Function));
    showPane(onPane!, 1, "s-fork");
    expect(chatPane(assistantStore.getState())).toBeNull();
    showPane(onPane!, 2, "s-old");
    expect(chatPane(assistantStore.getState())).toMatchObject({
      conn: 2,
      sessionId: "s-old",
      id: "lot-map",
      title: "Work map",
      tree: paneRenderAnswer.tree,
    });
  });

  it("never touches the chat when a pane fails", async () => {
    const { connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const before = assistantStore.getState();
    const send = showPane(handlers().onPane!, 1, "s-old");
    handlers().onPane!({ conn: 1, message: "not json" }, send);
    const after = assistantStore.getState();
    expect(after.panes).toEqual([]);
    expect(after).toMatchObject({
      status: before.status,
      error: null,
      sessionId: before.sessionId,
      blocks: before.blocks,
    });
  });

  it("drops the panes when the agent exits", async () => {
    const { connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    showPane(handlers().onPane!, 1, "s-old");
    expect(assistantStore.getState().panes).toHaveLength(1);
    handlers().onExit(null);
    expect(assistantStore.getState().panes).toEqual([]);
  });

  it("drops the panes on disconnect and ignores the old stream", async () => {
    const { connector, handlers } = fakeConnection();
    assistantStore._setConnector(connector);
    await assistantStore.connect("claude");
    const stale = handlers().onPane!;
    showPane(stale, 1, "s-old");
    assistantStore.disconnect();
    expect(assistantStore.getState().panes).toEqual([]);
    showPane(stale, 2, "s-old");
    expect(assistantStore.getState().panes).toEqual([]);
  });
});
