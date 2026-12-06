import { beforeEach, describe, expect, it, vi } from "vitest";

import { linuxio } from "@/api";
import type { VersionResponse } from "@/api/generated/linuxio-types";
import {
  createTestQueryClient,
  renderWithTanStackRouter,
  screen,
  waitFor,
} from "@/test/render";

import AppUpdateBanner from "./AppUpdateBanner";

const mocks = vi.hoisted(() => ({
  listTasks: vi.fn(),
  refreshSources: vi.fn(),
}));

vi.mock("@/api", async () => {
  const actual = await vi.importActual<typeof import("@/api")>("@/api");
  return {
    ...actual,
    call: (route: string, ...rest: unknown[]) =>
      route === "tasks.list"
        ? mocks.listTasks()
        : (actual.call as (...args: unknown[]) => unknown)(route, ...rest),
    linuxio: {
      ...actual.linuxio,
      updates: {
        ...actual.linuxio.updates,
        refresh_cache: {
          useMutation: () => ({ mutate: mocks.refreshSources }),
        },
      },
    },
  };
});

beforeEach(() => {
  localStorage.clear();
  mocks.refreshSources.mockClear();
  mocks.listTasks.mockReset().mockResolvedValue([]);
});

const renderBanner = (
  version: VersionResponse,
  privileged = true,
  packageKitAvailable = true,
) => {
  const queryClient = createTestQueryClient();
  queryClient.setQueryData(linuxio.control.version.queryKey, version);
  // The marker shows that the router has rendered the tree.
  return renderWithTanStackRouter(
    <>
      <span>Page</span>
      <AppUpdateBanner />
    </>,
    {
      auth: { isAuthenticated: true, privileged },
      capabilities: { packageKitAvailable },
      queryClient,
    },
  );
};

describe("AppUpdateBanner", () => {
  it("names the version PackageKit gives and opens the Updates page", async () => {
    renderBanner({ current_version: "v0.55.0", update_version: "0.56.0-1" });

    expect(
      await screen.findByText("LinuxIO 0.56.0-1 is available."),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open Updates" })).toHaveAttribute(
      "href",
      "/updates",
    );
    expect(mocks.refreshSources).not.toHaveBeenCalled();
  });

  it("renders nothing without a pending update", async () => {
    renderBanner({ current_version: "v0.55.0" });

    expect(await screen.findByText("Page")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("refreshes the update sources once an hour while no update is listed", async () => {
    const first = renderBanner({ current_version: "v0.55.0" });
    expect(await screen.findByText("Page")).toBeInTheDocument();
    await waitFor(() => expect(mocks.refreshSources).toHaveBeenCalledTimes(1));
    // As a background refresh, whose failure raises no alert.
    expect(mocks.refreshSources).toHaveBeenCalledWith({ background: true });
    first.unmount();

    // A sign-in again within the hour asks nothing more.
    renderBanner({ current_version: "v0.55.0" });
    expect(await screen.findByText("Page")).toBeInTheDocument();
    expect(mocks.refreshSources).toHaveBeenCalledTimes(1);
    expect(mocks.listTasks).toHaveBeenCalledTimes(1);
  });

  it("leaves the sources alone, and the hour unspent, while a package update runs", async () => {
    mocks.listTasks.mockResolvedValue([
      { id: "t1", state: "running", type: "packages.update" },
    ]);
    renderBanner({ current_version: "v0.55.0" });

    expect(await screen.findByText("Page")).toBeInTheDocument();
    await waitFor(() => expect(mocks.listTasks).toHaveBeenCalled());
    await mocks.listTasks.mock.results[0].value;
    expect(mocks.refreshSources).not.toHaveBeenCalled();
    expect(localStorage.length).toBe(0);
  });

  it("renders nothing to a session that cannot install the update", async () => {
    renderBanner(
      { current_version: "v0.55.0", update_version: "0.56.0" },
      false,
    );

    expect(await screen.findByText("Page")).toBeInTheDocument();
    expect(screen.queryByText(/is available/)).not.toBeInTheDocument();
  });

  it("leaves the sources alone in a session without sudo", async () => {
    renderBanner({ current_version: "v0.55.0" }, false);

    expect(await screen.findByText("Page")).toBeInTheDocument();
    expect(mocks.refreshSources).not.toHaveBeenCalled();
  });

  it("leaves the sources alone on a host without PackageKit", async () => {
    renderBanner({ current_version: "v0.55.0" }, true, false);

    expect(await screen.findByText("Page")).toBeInTheDocument();
    expect(mocks.refreshSources).not.toHaveBeenCalled();
  });

  it("stays closed for the version it was closed on", async () => {
    const { user } = renderBanner({
      current_version: "v0.55.0",
      update_version: "0.56.0",
    });

    await user.click(await screen.findByRole("button", { name: "Close" }));

    expect(screen.queryByText(/is available/)).not.toBeInTheDocument();
  });
});
