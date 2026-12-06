import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { CACHE_TTL_MS, call, isTerminalTaskState, linuxio } from "@/api";
import { endpointQueryPrefix } from "@/api/query-keys";
import AppAlert from "@/components/ui/AppAlert";
import AppRouterLinkButton from "@/components/ui/AppRouterLinkButton";
import useAuth from "@/hooks/useAuth";
import { useCapability } from "@/hooks/useCapabilities";
import { TASK_TYPE_PACKAGE_UPDATE } from "@/tasks/taskTypes";

// Refreshing the sources takes seconds and leaves a job in the history, so a
// browser does it at most once an hour.
const SOURCES_REFRESHED_AT = "linuxio:update-sources-refreshed-at";
const SOURCES_REFRESH_EVERY_MS = 60 * 60 * 1000;

/**
 * Names the LinuxIO update PackageKit lists for the linuxio package, to a
 * session that can install it, and opens the Updates page, where it is
 * installed like any other package. Closing it hides that version until the
 * page is loaded again. While none is listed it refreshes the update sources
 * in the background, on a host with PackageKit where no package update is
 * running, so that a release published since the host's last refresh shows
 * without a visit to the Updates page.
 */
const AppUpdateBanner = () => {
  const { privileged } = useAuth();
  const { data } = useQuery({
    ...linuxio.control.version,
    enabled: privileged,
    retry: false,
    staleTime: CACHE_TTL_MS.FIVE_MINUTES,
  });
  const { isEnabled: packageKit } = useCapability("packageKitAvailable");
  // No toast, and no failed job either: a background refresh that fails
  // completes with the reason. The route invalidates control.version and the
  // update list, and the key tells the Updates page a refresh is running.
  const { mutate: refreshSources } = linuxio.updates.refresh_cache.useMutation({
    options: { mutationKey: endpointQueryPrefix("updates.refresh_cache") },
  });
  const [dismissed, setDismissed] = useState<string | null>(null);
  const answered = data !== undefined;
  const version = data?.update_version;

  useEffect(() => {
    if (!privileged || !packageKit || !answered || version) return;
    const last = Number(localStorage.getItem(SOURCES_REFRESHED_AT));
    if (Date.now() - last < SOURCES_REFRESH_EVERY_MS) return;
    let stale = false;
    // A refresh queued behind a running package update would wait for it,
    // time out and spend the hour, so the next load of the page asks again.
    // So does one whose task list could not be read.
    void call("tasks.list", { status: "active" }).then(
      (tasks) => {
        const updating = tasks.some(
          (task) =>
            task.type === TASK_TYPE_PACKAGE_UPDATE &&
            !isTerminalTaskState(task.state),
        );
        if (stale || updating) return;
        localStorage.setItem(SOURCES_REFRESHED_AT, String(Date.now()));
        refreshSources({ background: true });
      },
      () => undefined,
    );
    return () => {
      stale = true;
    };
  }, [privileged, packageKit, answered, version, refreshSources]);

  if (!privileged || !version || version === dismissed) return null;

  return (
    <AppAlert
      action={
        <AppRouterLinkButton
          size="small"
          style={{ whiteSpace: "nowrap" }}
          to="/updates"
          variant="contained"
        >
          Open Updates
        </AppRouterLinkButton>
      }
      className="app-alert--centered"
      onClose={() => setDismissed(version)}
      role="status"
      severity="info"
      style={{
        alignItems: "center",
        backgroundColor: "var(--update-banner-bg)",
        borderRadius: "var(--app-radius-card)",
        color: "var(--update-banner-color)",
        marginBottom: "var(--app-space-4)",
      }}
    >
      LinuxIO {version} is available.
    </AppAlert>
  );
};

export default AppUpdateBanner;
