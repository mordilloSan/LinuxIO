import type * as acp from "@agentclientprotocol/sdk/unstable";
import { useNavigate } from "@tanstack/react-router";
import { useEffect, useState } from "react";
import { toast } from "sonner";

import type { AssistantChatDefaults } from "@/api";
import { ASSISTANT_AGENTS, isAssistantAgentId } from "@/api/acp/agents";
import {
  type AssistantProbe,
  authenticateAssistant,
  logoutAssistant,
  probeAssistant,
} from "@/api/acp/probe";
import { SettingsSectionShell } from "@/components/settings/SettingsSectionForm";
import {
  SectionCard,
  SettingsNote,
  StatusMetric,
} from "@/components/settings/SettingsSectionPrimitives";
import AppAlert from "@/components/ui/AppAlert";
import AppButton from "@/components/ui/AppButton";
import AppSelect from "@/components/ui/AppSelect";
import { useAssistantRequirements } from "@/hooks/useAssistantRequirements";
import useAuth from "@/hooks/useAuth";
import { useAssistantSettings, useConfig } from "@/hooks/useConfig";

interface Choice {
  value: string;
  name: string;
}

/** The values of the agent's select option in one category, groups flattened. */
function selectChoices(
  options: acp.SessionConfigOption[],
  category: string,
): Choice[] | null {
  const option = options.find((entry) => entry.category === category);
  if (option?.type !== "select") return null;
  return option.options
    .flatMap((entry) => ("group" in entry ? entry.options : [entry]))
    .map(({ value, name }) => ({ value, name }));
}

// The agent's own "Default" entry is what "Agent default" already means.
const withoutAgentDefault = (choices: Choice[] | null) =>
  choices?.filter((choice) => choice.value !== "default") ?? null;

function DefaultSelect({
  choices,
  label,
  onChange,
  value,
}: {
  choices: Choice[] | null;
  label: string;
  onChange: (value: string) => void;
  value: string;
}) {
  if (!choices) return null;
  const listed = choices.some((choice) => choice.value === value);
  return (
    <AppSelect
      fullWidth
      label={label}
      onChange={(event) => onChange(event.target.value)}
      value={value}
    >
      <option value="">Agent default</option>
      {/* A saved value the agent no longer lists stays visible. */}
      {value && !listed ? <option value={value}>{value}</option> : null}
      {choices.map((choice) => (
        <option key={choice.value} value={choice.value}>
          {choice.name}
        </option>
      ))}
    </AppSelect>
  );
}

const NO_DEFAULTS: AssistantChatDefaults = { model: "", effort: "", mode: "" };

export default function AssistantSettingsSection() {
  const { agent, defaults } = useAssistantSettings();
  const { updateConfig } = useConfig();
  const navigate = useNavigate();
  const [attempt, setAttempt] = useState(0);
  const [result, setResult] = useState<{
    key: string;
    probe: AssistantProbe;
  } | null>(null);
  // The agent is only started once everything it needs is installed: starting
  // it never installs anything, so there is nothing to wait for otherwise.
  const { ready, missing } = useAssistantRequirements(agent);
  const { refreshCapabilities } = useAuth();
  const probeKey = `${agent}:${attempt}`;
  // A result belongs to the agent/attempt it was fetched for; anything else is
  // stale and the probe counts as still running.
  const probe = result?.key === probeKey ? result.probe : null;
  const probing = ready && probe === null;
  const runProbe = () => setAttempt((count) => count + 1);

  useEffect(() => {
    if (!agent || !ready) return;
    const controller = new AbortController();
    void probeAssistant(agent, undefined, controller.signal).then((next) => {
      if (!controller.signal.aborted) setResult({ key: probeKey, probe: next });
    });
    return () => controller.abort();
  }, [agent, ready, probeKey]);

  const openLogin = (args: readonly string[] | undefined) => {
    if (!agent) return;
    void navigate({
      to: "/terminal",
      state: { terminalLogin: { agent, args: [...(args ?? [])] } },
    });
  };

  const authenticate = (methodId: string) => {
    if (!agent) return;
    void authenticateAssistant(agent, methodId)
      .then(runProbe)
      .catch((error: unknown) =>
        toast.error(error instanceof Error ? error.message : "Login failed"),
      );
  };

  const logOut = () => {
    if (!agent) return;
    void logoutAssistant(agent)
      .then(() => {
        toast.success("Logged out.");
        runProbe();
      })
      .catch((error: unknown) =>
        toast.error(error instanceof Error ? error.message : "Log out failed"),
      );
  };

  const chatDefaults = (agent && defaults[agent]) || NO_DEFAULTS;
  const saveDefault = (field: keyof AssistantChatDefaults, value: string) => {
    if (!agent) return;
    updateConfig({
      assistant: {
        defaults: { ...defaults, [agent]: { ...chatDefaults, [field]: value } },
      },
    });
  };
  const chatOptions = probe?.chatOptions;

  const loggedIn = probe?.status === "logged_in";
  const statusLabel = !ready
    ? "Checking what is installed…"
    : probing
      ? "Checking login…"
      : loggedIn
        ? "Logged in"
        : probe?.status === "auth_required"
          ? "Not logged in"
          : "Unreachable";
  const statusColor = loggedIn
    ? "var(--app-palette-success-main)"
    : probe?.status === "auth_required"
      ? "var(--app-palette-warning-main)"
      : probe?.status === "unknown"
        ? "var(--app-palette-error-main)"
        : undefined;

  return (
    <SettingsSectionShell
      onRefresh={ready ? runProbe : () => void refreshCapabilities()}
      refreshAriaLabel={
        ready ? "Check login again" : "Check what is installed again"
      }
      refreshDisabled={!agent}
      refreshing={probing}
      subtitle="Coding agent used by the assistant"
      title="Assistant"
    >
      <SectionCard
        icon="mdi:robot-outline"
        subtitle="Agent CLI the assistant talks to"
        title="Agent"
      >
        <AppSelect
          fullWidth
          label="Agent"
          onChange={(event) => {
            const value = event.target.value;
            updateConfig({
              assistant: { agent: isAssistantAgentId(value) ? value : "" },
            });
          }}
          value={agent}
        >
          <option value="">Not chosen</option>
          {ASSISTANT_AGENTS.map((entry) => (
            <option key={entry.id} value={entry.id}>
              {entry.label}
            </option>
          ))}
        </AppSelect>
      </SectionCard>

      {agent && missing.length > 0 ? (
        <SectionCard
          icon="mdi:package-variant-closed"
          subtitle="Install these before the agent can start"
          title="Not installed yet"
        >
          <AppAlert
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
            severity="warning"
          >
            {missing.map((item) => (
              <div key={item.key}>
                <strong>{item.label}:</strong> {item.reason}
              </div>
            ))}
          </AppAlert>
        </SectionCard>
      ) : null}

      {agent && missing.length === 0 ? (
        <SectionCard
          icon="mdi:account-key-outline"
          subtitle="Login state reported by the agent"
          title="Login"
        >
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              gap: "var(--app-space-6)",
            }}
          >
            <StatusMetric
              detail={
                probe?.status === "logged_in"
                  ? probe.authStatus?.account?.email
                  : undefined
              }
              label="Status"
              statusColor={statusColor}
              value={
                probe?.status === "logged_in" && probe.authStatus
                  ? `${statusLabel}: ${probe.authStatus.label}`
                  : statusLabel
              }
            />
            {probe?.status === "logged_in" && probe.canLogout ? (
              <div>
                <AppButton onClick={logOut} size="small" variant="outlined">
                  Log out
                </AppButton>
              </div>
            ) : null}
            {probe?.status === "auth_required" ? (
              <>
                {probe.authMethods.length > 0 ? (
                  <div
                    style={{
                      display: "flex",
                      flexWrap: "wrap",
                      gap: "var(--app-space-6)",
                    }}
                  >
                    {probe.authMethods.map((method) =>
                      "type" in method && method.type === "terminal" ? (
                        <AppButton
                          key={method.id}
                          onClick={() => openLogin(method.args)}
                          size="small"
                          variant="contained"
                        >
                          {method.name}
                        </AppButton>
                      ) : (
                        <AppButton
                          key={method.id}
                          onClick={() => authenticate(method.id)}
                          size="small"
                          variant="outlined"
                        >
                          {method.name}
                        </AppButton>
                      ),
                    )}
                  </div>
                ) : (
                  <SettingsNote title="No login method advertised">
                    Log in from the Terminal page using the agent&apos;s own
                    CLI.
                  </SettingsNote>
                )}
              </>
            ) : null}
            {probe?.status === "unknown" ? (
              <AppAlert severity="error">
                Could not reach the agent
                {probe.error ? `: ${probe.error}` : ""}.
              </AppAlert>
            ) : null}
          </div>
        </SectionCard>
      ) : null}

      {chatOptions ? (
        <SectionCard
          icon="mdi:tune-variant"
          subtitle="What a new chat starts with, from the agent's own choices"
          title="Chat defaults"
        >
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              gap: "var(--app-space-12)",
            }}
          >
            <DefaultSelect
              choices={withoutAgentDefault(
                selectChoices(chatOptions.configOptions, "model"),
              )}
              label="Model"
              onChange={(value) => saveDefault("model", value)}
              value={chatDefaults.model}
            />
            <DefaultSelect
              choices={withoutAgentDefault(
                selectChoices(chatOptions.configOptions, "thought_level"),
              )}
              label="Effort"
              onChange={(value) => saveDefault("effort", value)}
              value={chatDefaults.effort}
            />
            <DefaultSelect
              choices={
                chatOptions.modes?.availableModes
                  .filter(({ id }) => id !== "bypassPermissions")
                  .map(({ id, name }) => ({ value: id, name })) ??
                selectChoices(chatOptions.configOptions, "mode")
              }
              label="Permissions"
              onChange={(value) => saveDefault("mode", value)}
              value={chatDefaults.mode}
            />
          </div>
        </SectionCard>
      ) : null}
    </SettingsSectionShell>
  );
}
