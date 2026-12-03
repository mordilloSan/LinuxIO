import { useNavigate } from "@tanstack/react-router";
import { type CSSProperties, useEffect, useRef, useState } from "react";
import { toast } from "sonner";

import { type AssistantChatDefaults, useStreamMux } from "@/api";
import { ASSISTANT_AGENTS, type AssistantAgentId } from "@/api/acp/agents";
import WidgetLoader from "@/components/loaders/WidgetLoader";
import AppActionIconButton from "@/components/ui/AppActionIconButton";
import AppAlert from "@/components/ui/AppAlert";
import AppButton from "@/components/ui/AppButton";
import ConfirmDialog from "@/components/ui/AppConfirmDialog";
import AppTypography from "@/components/ui/AppTypography";
import HeaderActions from "@/components/ui/HeaderActions";
import { OVERLAY_ROOT_SELECTOR } from "@/components/ui/overlay";
import { useAssistantRequirements } from "@/hooks/useAssistantRequirements";
import { useConfigValue } from "@/hooks/useConfig";
import { useAlerts } from "@/routes/_authenticated/-components/footer/useAlerts";
import { openTerminalTab, typeInTerminalTab } from "@/utils/terminalTab";

import {
  assistantStore,
  chatPane,
  modelName,
  useAssistantState,
} from "./assistant-store";
import { buildPrompt } from "./attachments";
import Composer from "./composer/Composer";
import AssistantDock, { type AssistantDockHandle } from "./dock/AssistantDock";
import PluginsDialog from "./plugins/PluginsDialog";
import SidePanel, { SidePanelOpening } from "./session/SidePanel";
import StatusLine from "./session/StatusLine";
import { OpenInTerminalContext } from "./transcript/MarkdownBlock";
import PermissionCard from "./transcript/PermissionCard";
import Transcript from "./transcript/Transcript";
import Welcome from "./welcome/Welcome";

import "./assistant-tokens.css";
import "./assistant.css";

// Escape inside an overlay belongs to that overlay, not to the running turn.
const OVERLAY_SELECTOR = `${OVERLAY_ROOT_SELECTOR}, .app-popover-root, [role="menu"], [role="listbox"]`;

// The same bounds the backend enforces for assistantFontSize.
const MIN_FONT = 10;
const MAX_FONT = 28;

export default function AssistantPage({
  agent,
  chatDefaults,
  chat,
}: {
  agent: AssistantAgentId | null;
  chatDefaults?: AssistantChatDefaults;
  /** The chat the address names, opened when the agent connects. */
  chat?: string;
}) {
  const { isOpen } = useStreamMux();
  const state = useAssistantState();
  const navigate = useNavigate();
  const agentEntry = ASSISTANT_AGENTS.find((entry) => entry.id === agent);
  // A terminal already open in another tab takes the command, so the chat
  // stays in view; without one the terminal opens in a new tab when asked
  // for, and in place of the chat otherwise.
  const handingOver = useRef(false);
  const openInTerminal = async (command: string, newTab: boolean) => {
    // A second click while the first still looks for a tab would open two.
    if (handingOver.current) return;
    handingOver.current = true;
    const went = await typeInTerminalTab(command);
    handingOver.current = false;
    if (went === "typed") {
      // A page cannot bring a tab it did not open to the front: say where the
      // command went when this one is still the tab in view.
      window.setTimeout(() => {
        if (document.visibilityState === "visible")
          toast.info("Sent to your terminal tab");
      }, 300);
    }
    if (went !== null) return;
    if (newTab && openTerminalTab(command)) return;
    void navigate({ to: "/terminal", state: { terminalCommand: command } });
  };
  const agentLabel = agentEntry?.label ?? agent;
  const dockRef = useRef<AssistantDockHandle>(null);
  const [pluginsOpen, setPluginsOpen] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<{
    sessionId: string;
    label: string;
  } | null>(null);
  // What the welcome screen of a new chat offers to look at.
  const { alerts } = useAlerts();

  // The chat's text size, kept in the user's config (14px until they pick
  // one).
  const [fontSize, setConfigFontSize] = useConfigValue("assistantFontSize");
  const adjustFontSize = (delta: number) => {
    setConfigFontSize((prev) =>
      Math.min(MAX_FONT, Math.max(MIN_FONT, prev + delta)),
    );
  };

  // Ahead of connect, so the first chat already starts on them.
  useEffect(() => {
    assistantStore.setChatDefaults(chatDefaults);
  }, [chatDefaults]);

  // Ahead of connect too: a reload, a reconnect or a restart opens the chat
  // the address names rather than the newest.
  useEffect(() => {
    assistantStore.setRequestedChat(chat);
  }, [chat]);

  // Starting an agent never installs anything, so it is only started once
  // everything it needs is installed.
  const { ready, missing } = useAssistantRequirements(agent);
  useEffect(() => {
    if (agent && isOpen && ready) void assistantStore.connect(agent);
  }, [agent, isOpen, ready]);

  const { status } = state;
  const sideRunning = state.side?.status === "running";
  const sideShown = state.side?.open || (state.sideOpening && !state.side);
  // A side question takes the space beside the chat while it is open.
  const pane = sideShown ? null : chatPane(state);
  const loadingOrRunning = status === "running" || status === "connecting";
  // Page shortcuts work wherever focus is, e.g. on <body> after the Stop button
  // took it away.
  useEffect(() => {
    const onKeyDown = (event: globalThis.KeyboardEvent) => {
      if (
        (event.ctrlKey || event.metaKey) &&
        event.shiftKey &&
        event.key.toLowerCase() === "o"
      ) {
        event.preventDefault();
        if (!loadingOrRunning) void assistantStore.newSession();
        return;
      }
      // Escape inside the side panel belongs to the side chat, never the main turn.
      if (
        event.key === "Escape" &&
        event.target instanceof Element &&
        event.target.closest(".assistant__side")
      ) {
        if (sideRunning && !event.defaultPrevented) assistantStore.stopSide();
        return;
      }
      if (
        event.key === "Escape" &&
        status === "running" &&
        !event.defaultPrevented &&
        !(
          event.target instanceof Element &&
          event.target.closest(OVERLAY_SELECTOR)
        )
      ) {
        assistantStore.stop();
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [status, loadingOrRunning, sideRunning]);

  if (!agent) {
    return (
      <AppAlert
        severity="info"
        action={
          <AppButton
            onClick={() =>
              void navigate({ to: "/settings", search: { tab: "assistant" } })
            }
            size="small"
          >
            Choose an agent
          </AppButton>
        }
      >
        No agent is set up yet. Choose one to start a conversation.
      </AppAlert>
    );
  }

  if (missing.length > 0) {
    return (
      <AppAlert
        severity="warning"
        action={
          <AppButton
            onClick={() =>
              void navigate({
                to: "/settings",
                search: { tab: "capabilities" },
              })
            }
            size="small"
          >
            Open Capabilities
          </AppButton>
        }
      >
        The agent cannot start until these are installed.
        {missing.map((item) => (
          <div key={item.key}>
            <strong>{item.label}:</strong> {item.reason}
          </div>
        ))}
      </AppAlert>
    );
  }

  // The page's actions, like the terminal's: the text size and a new chat. The
  // previous chats, the activity map and a plugin's pane are tabs on the
  // chat's edge (dock/AssistantDock).
  const actions = (
    <HeaderActions
      create={
        <AppActionIconButton
          ariaLabel="New chat"
          disabled={loadingOrRunning}
          icon="mdi:message-plus-outline"
          iconSize={20}
          label="New chat (Ctrl+Shift+O)"
          onClick={() => void assistantStore.newSession()}
        />
      }
      options={
        <>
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
        </>
      }
    />
  );

  // The plugin manager stays reachable when the composer is disabled: a
  // plugin can be what keeps the agent from starting.
  const managePlugins = agentEntry?.plugins ? (
    <AppButton
      onClick={() => setPluginsOpen(true)}
      size="small"
      variant="outlined"
    >
      Manage plugins
    </AppButton>
  ) : null;

  return (
    <div
      className="assistant"
      style={{ "--app-font-size-body": `${fontSize}px` } as CSSProperties}
    >
      {/* Like the terminal: the chat's icons sit in the page above it, not
          in the shell header. */}
      <div className="assistant__actions">{actions}</div>
      <ConfirmDialog
        confirmText="Delete chat"
        destructive
        message={`Delete "${deleteTarget?.label ?? ""}"? This cannot be undone.`}
        onClose={() => setDeleteTarget(null)}
        onConfirm={() => {
          if (deleteTarget)
            void assistantStore.deleteSession(deleteTarget.sessionId);
          setDeleteTarget(null);
        }}
        open={deleteTarget !== null}
        title="Delete chat"
      />
      {agent && agentEntry?.plugins ? (
        <PluginsDialog
          agent={agent}
          // A running turn cannot be replaced by a new chat.
          onNewChat={
            loadingOrRunning
              ? undefined
              : () => void assistantStore.newSession()
          }
          onClose={() => setPluginsOpen(false)}
          open={pluginsOpen}
        />
      ) : null}

      <div
        className={`assistant__body${sideShown ? " assistant__body--split" : ""}`}
      >
        <section className="assistant__main">
          {state.status === "auth_required" ? (
            <AppAlert severity="warning">
              <div>The agent needs you to log in.</div>
              <div className="assistant__composer">
                {state.authMethods.map((method) =>
                  "type" in method && method.type === "terminal" ? (
                    <AppButton
                      key={method.id}
                      onClick={() =>
                        void navigate({
                          to: "/terminal",
                          state: {
                            terminalLogin: {
                              agent,
                              args: [...(method.args ?? [])],
                            },
                          },
                        })
                      }
                      size="small"
                      variant="outlined"
                    >
                      {method.name}
                    </AppButton>
                  ) : null,
                )}
                <AppButton
                  onClick={() => void assistantStore.restart()}
                  size="small"
                >
                  Reconnect
                </AppButton>
              </div>
            </AppAlert>
          ) : null}
          {state.status === "stopped" ? (
            <AppAlert
              severity="error"
              action={
                <>
                  {managePlugins}
                  <AppButton
                    onClick={() => void assistantStore.restart()}
                    size="small"
                  >
                    Restart
                  </AppButton>
                </>
              }
            >
              <div>
                Agent stopped
                {state.exit ? ` (exit code ${state.exit.code})` : ""}.
              </div>
              {state.exit?.stderr ? <pre>{state.exit.stderr}</pre> : null}
            </AppAlert>
          ) : null}
          {state.error ? (
            <AppAlert
              severity="error"
              action={
                state.status === "error" ? (
                  <>
                    {managePlugins}
                    <AppButton
                      onClick={() => void assistantStore.restart()}
                      size="small"
                    >
                      Restart
                    </AppButton>
                  </>
                ) : undefined
              }
            >
              {state.error}
            </AppAlert>
          ) : null}

          {/* A shell command in an answer can be handed to the terminal,
              which types it and leaves running it to the user. */}
          <OpenInTerminalContext
            value={(command, newTab) => void openInTerminal(command, newTab)}
          >
            <Transcript
              blocks={state.blocks}
              onAgent={(id) => dockRef.current?.showAgent(id)}
              pendingToolCallId={
                state.pending?.request.toolCall.toolCallId ?? null
              }
              sessionId={state.sessionId}
              subagents={state.subagents}
            >
              {!ready ? (
                <WidgetLoader label="Checking what is installed" />
              ) : null}
              {state.status === "connecting" ? (
                <WidgetLoader label={`Starting ${agentLabel ?? "the agent"}`} />
              ) : null}
              {state.status === "ready" ? (
                <Welcome
                  alerts={alerts}
                  onAsk={(prompt) =>
                    void assistantStore.send(buildPrompt(prompt, []), {
                      text: prompt,
                      attachments: [],
                    })
                  }
                />
              ) : null}
            </Transcript>
          </OpenInTerminalContext>

          {state.pending ? (
            <PermissionCard
              // A subagent asks under its own name.
              asker={
                state.subagents.find(
                  (child) =>
                    child.sessionId === state.pending?.request.sessionId,
                )?.title ?? null
              }
              key={state.pending.request.toolCall.toolCallId}
              request={state.pending.request}
              onAnswer={(optionId) => assistantStore.answerPermission(optionId)}
            />
          ) : null}

          {status === "running" ? (
            <StatusLine turnStartedAt={state.turnStartedAt} />
          ) : null}
          <Composer
            canEmbed={state.promptCapabilities.embeddedContext}
            canFork={state.canFork}
            canImages={state.promptCapabilities.image}
            canSteer={state.canSteer}
            commands={state.commands}
            configOptions={state.configOptions}
            connecting={status === "connecting"}
            modes={state.modes}
            disabled={state.status !== "ready" && state.status !== "running"}
            onBtw={(text) => void assistantStore.openSide(text || undefined)}
            onPlugins={
              agentEntry?.plugins ? () => setPluginsOpen(true) : undefined
            }
            onSend={(blocks, display) =>
              void assistantStore.send(blocks, display)
            }
            onSteer={(blocks, display) =>
              void assistantStore.steer(blocks, display)
            }
            onSetConfigOption={(configId, value) =>
              void assistantStore.setConfigOption(configId, value)
            }
            onSetMode={(modeId) => void assistantStore.setMode(modeId)}
            onStop={() => assistantStore.stop()}
            running={state.status === "running"}
            suggestion={state.suggestion}
            usage={state.usage}
          />
          <AssistantDock
            // A side question takes the space beside the chat while it is open.
            activity={
              sideShown
                ? null
                : {
                    sessionId: state.sessionId,
                    blocks: state.blocks,
                    subagents: state.subagents,
                    usage: state.usage,
                    agentLabel: agentLabel ?? "",
                    model: modelName(state.configOptions) ?? null,
                  }
            }
            busy={loadingOrRunning}
            canDelete={state.canDeleteSession}
            canList={state.canListSessions}
            canLoad={state.canLoadSession}
            canRename={state.canRenameSession}
            currentId={state.sessionId}
            onDelete={setDeleteTarget}
            onRename={(sessionId, title) =>
              void assistantStore.renameSession(sessionId, title)
            }
            onSelect={(sessionId) =>
              void assistantStore.selectSession(sessionId)
            }
            onStopAgent={(id) => assistantStore.stopSubagent(id)}
            pane={pane}
            ref={dockRef}
            running={status === "running"}
            sessions={state.sessions}
          />
        </section>
        {state.side?.open ? (
          <SidePanel side={state.side} />
        ) : state.sideOpening && !state.side ? (
          <SidePanelOpening />
        ) : null}
      </div>
    </div>
  );
}
