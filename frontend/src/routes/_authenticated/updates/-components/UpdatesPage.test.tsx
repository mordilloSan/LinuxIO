import { describe, expect, it, vi } from "vitest";

import type { RefreshCacheResult, Update } from "@/api";
import { endpointQueryPrefix } from "@/api/query-keys";

const mocks = vi.hoisted(() => ({
  refreshCache: vi.fn(),
  // What the page's refresh mutation was given.
  refreshConfig: undefined as
    | { success: (result: RefreshCacheResult) => Promise<void> }
    | undefined,
  toastSuccess: vi.fn(),
  toastWarning: vi.fn(),
  updateAll: vi.fn(),
  updates: [] as Update[],
}));

vi.mock("@tanstack/react-query", async () => {
  const actual = await vi.importActual<typeof import("@tanstack/react-query")>(
    "@tanstack/react-query",
  );
  return {
    ...actual,
    useSuspenseQuery: () => ({
      data: mocks.updates,
      refetch: vi.fn(),
    }),
  };
});

vi.mock("@/api", async () => {
  const actual = await vi.importActual<typeof import("@/api")>("@/api");
  return {
    ...actual,
    linuxio: {
      ...actual.linuxio,
      updates: {
        ...actual.linuxio.updates,
        get_updates_basic: {
          queryOptions: () => ({}),
        },
        refresh_cache: {
          useMutation: (config: typeof mocks.refreshConfig) => {
            mocks.refreshConfig = config;
            return { isPending: false, mutate: mocks.refreshCache };
          },
        },
      },
    },
  };
});

vi.mock("@/hooks/useCapabilities", () => ({
  useCapability: () => ({ status: "available" }),
}));

vi.mock("@/hooks/useScopedToast", () => ({
  useScopedToast: () => ({
    success: mocks.toastSuccess,
    warning: mocks.toastWarning,
  }),
}));

vi.mock("./PackageUpdateController", () => ({
  usePackageUpdateController: () => ({
    cancelUpdate: vi.fn(),
    clearError: vi.fn(),
    error: null,
    eventLog: [],
    progress: 0,
    recoveryPending: false,
    status: null,
    updateAll: mocks.updateAll,
    updateOne: vi.fn(),
    updatingPackage: null,
  }),
}));

vi.mock("./UpdateStatus", () => ({ default: () => null }));

const { default: UpdatesPage } = await import("./UpdatesPage");
const { createTestQueryClient, render, screen, waitFor } =
  await import("@/test/render");

const update = (info_enum: number, package_id: string): Update => ({
  changelog: "",
  cve: [],
  info_enum,
  issued: "",
  package_id,
  restart: 0,
  state: 0,
  summary: package_id,
  version: "1.0",
});

// A finished refresh under the route's key, the page's own or the banner's.
const refreshed = async (
  queryClient: ReturnType<typeof createTestQueryClient>,
  result: RefreshCacheResult,
) => {
  await queryClient
    .getMutationCache()
    .build(queryClient, {
      gcTime: Infinity,
      mutationKey: endpointQueryPrefix("updates.refresh_cache"),
      mutationFn: async () => result,
    })
    .execute(undefined);
};

describe("UpdatesPage", () => {
  it("counts and submits only currently actionable updates", async () => {
    mocks.updates = [update(11, "ready"), update(9, "later")];
    const { user } = render(<UpdatesPage />);

    expect(
      screen.getByRole("button", { name: "Update All (1)" }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Update All (1)" }));
    expect(mocks.updateAll).toHaveBeenCalledWith(["ready"]);
  });

  it("holds its actions while the banner refreshes the sources in the background", async () => {
    mocks.updates = [update(11, "ready")];
    // The banner's refresh: another mutation under the route's key.
    const queryClient = createTestQueryClient();
    void queryClient
      .getMutationCache()
      .build(queryClient, {
        mutationKey: endpointQueryPrefix("updates.refresh_cache"),
        mutationFn: () => new Promise(() => {}),
      })
      .execute(undefined);
    render(<UpdatesPage />, { queryClient });

    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Update All (1)" }),
      ).toBeDisabled(),
    );
    expect(
      screen.getByRole("button", { name: "Refresh Sources" }),
    ).toBeDisabled();
  });

  it("does not show Update All when every update is deferred", () => {
    mocks.updates = [update(9, "later"), update(25, "also-later")];
    render(<UpdatesPage />);

    expect(
      screen.queryByRole("button", { name: /Update All/ }),
    ).not.toBeInTheDocument();
  });

  it("says when the last refresh, the banner's included, could not read LinuxIO's repository", async () => {
    mocks.updates = [];
    const queryClient = createTestQueryClient();
    await refreshed(queryClient, {
      own_repository_error:
        'Failed to download metadata for repository "linuxio"',
    });
    render(<UpdatesPage />, { queryClient });

    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent(
      "LinuxIO's package repository could not be read",
    );
    expect(alert).toHaveTextContent(
      'The package manager reported: Failed to download metadata for repository "linuxio"',
    );
  });

  it("says nothing of LinuxIO's repository once a later refresh read it", async () => {
    mocks.updates = [];
    const queryClient = createTestQueryClient();
    await refreshed(queryClient, { own_repository_error: "unreadable" });
    await refreshed(queryClient, {});
    render(<UpdatesPage />, { queryClient });

    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("warns in the refresh's toast instead of reporting success", async () => {
    mocks.updates = [];
    render(<UpdatesPage />);

    await mocks.refreshConfig?.success({ own_repository_error: "unreadable" });
    expect(mocks.toastWarning).toHaveBeenCalledWith(
      "Update sources refreshed, but LinuxIO's repository could not be read",
    );
    expect(mocks.toastSuccess).not.toHaveBeenCalled();

    await mocks.refreshConfig?.success({});
    expect(mocks.toastSuccess).toHaveBeenCalledWith("Update sources refreshed");
  });

  it("keeps automatic update settings in global Settings", () => {
    mocks.updates = [];
    render(<UpdatesPage />);

    expect(
      screen.queryByRole("button", { name: "Open update settings" }),
    ).not.toBeInTheDocument();
  });
});
