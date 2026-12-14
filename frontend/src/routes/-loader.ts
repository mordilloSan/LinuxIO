/**
 * TanStack Router and TanStack Query loader primitives.
 *
 * Route loaders call this after their access checks.
 */

import {
  CancelledError,
  hashKey,
  noop,
  type AnyUseQueryOptions,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import {
  CACHE_TTL_MS,
  ensureLoaderRequestReady,
  linuxio,
  type UIConfig,
} from "@/api";
import { scopedConfigQueryKey } from "@/api/config-query";
import { cacheUserId } from "@/api/user-scope";
import type { LinuxIORouterContext } from "@/routes/-auth";

/** Heterogeneous queryOptions accepted by a route-level batch. */
export type LoaderQueryOptions = AnyUseQueryOptions & { queryKey: QueryKey };

export const LOADER_FRESHNESS = {
  /** Return any cached value; fetch only when the cache entry is absent. */
  PRESENCE: "presence",
  /** Return cached data immediately and refresh stale data in the background. */
  BACKGROUND: "background",
  /** Await data that satisfies the query's staleTime contract. */
  BLOCKING: "blocking",
} as const;

type LoaderFreshness = (typeof LOADER_FRESHNESS)[keyof typeof LOADER_FRESHNESS];

interface RouteLoaderArgs {
  abortController: AbortController;
  context: LinuxIORouterContext;
  preload: boolean;
}

interface RouteQueryLoadOptions {
  context: LinuxIORouterContext;
  freshness: LoaderFreshness;
  preload: boolean;
  signal?: AbortSignal;
}

interface ActiveLoaderQuery {
  consumers: Set<symbol>;
  loaderStartedFetch: boolean;
}

const activeLoaderQueries = new WeakMap<
  QueryClient,
  Map<string, ActiveLoaderQuery>
>();

/**
 * Load the TanStack Query entries consumed by a route.
 *
 * The loader and the mounted query observers share the same cache entries.
 * Request failures propagate to TanStack Router's route error boundary.
 */
export async function loadRouteQueries(
  { abortController, context, preload }: RouteLoaderArgs,
  queryOptions: readonly LoaderQueryOptions[],
  freshness: LoaderFreshness = LOADER_FRESHNESS.PRESENCE,
): Promise<void> {
  const { signal } = abortController;
  await prepareRouteLoading(signal);

  await Promise.all(
    queryOptions.map((options) =>
      loadRouteQuery(context.queryClient, options, {
        freshness,
        preload,
        signal,
      }),
    ),
  );
}

/**
 * Start optional route work without making the route transition atomic.
 *
 * Call this only after loadRouteTransport/loadRouteQueries has completed its
 * readiness check. Query prefetch intentionally swallows failures;
 * the mounted widget observer and its local error boundary own a later retry.
 */
export function startRouteQueryPrefetches(
  {
    context,
    preload,
    signal,
  }: Pick<RouteQueryLoadOptions, "context" | "preload" | "signal">,
  queryOptions: readonly LoaderQueryOptions[],
): void {
  throwIfAborted(signal);

  for (const options of queryOptions) {
    const prepared = {
      ...options,
      retry: options.retry ?? false,
      meta: {
        ...options.meta,
        deferredRoutePrefetch: true,
        routeIntentPrefetch: preload || undefined,
        silent: true,
      },
    };
    const release = registerLoaderQuery(
      context.queryClient,
      options.queryKey,
      signal,
    );
    try {
      throwIfAborted(signal);
      void context.queryClient.query(prepared).catch(noop).finally(release);
    } catch (error) {
      release();
      throw error;
    }
  }
}

/**
 * Read the backend-owned UI snapshot for route decisions. The authenticated
 * provider consumes the same user-scoped cache entry, so the initial load is
 * one request and no frontend defaults are needed in a loader.
 */
export async function loadRouteUIConfig(
  context: LinuxIORouterContext,
  signal?: AbortSignal,
): Promise<UIConfig> {
  throwIfAborted(signal);
  const userId = cacheUserId(context.auth.user);
  const queryKey = scopedConfigQueryKey(linuxio.config.get_ui.queryKey, userId);
  const cached = context.queryClient.getQueryData<UIConfig>(queryKey);
  if (cached) return cached;

  return rejectOnAbort(
    context.queryClient.query({
      ...linuxio.config.get_ui,
      queryKey,
      staleTime: CACHE_TTL_MS.NONE,
    }),
    signal,
  );
}

/** Prepare the RPC transport for stream-only routes such as Terminal. */
export async function loadRouteTransport(
  context: LinuxIORouterContext,
  signal?: AbortSignal,
): Promise<void> {
  await prepareRouteLoading(signal);
}

async function prepareRouteLoading(signal?: AbortSignal): Promise<void> {
  throwIfAborted(signal);
  await ensureLoaderRequestReady(undefined, signal);
}

async function loadRouteQuery(
  queryClient: QueryClient,
  options: LoaderQueryOptions,
  {
    freshness,
    preload,
    signal,
  }: Pick<RouteQueryLoadOptions, "freshness" | "preload" | "signal">,
): Promise<void> {
  throwIfAborted(signal);
  const existing = queryClient.getQueryCache().find({
    exact: true,
    queryKey: options.queryKey,
  });
  const loaderOwnsError =
    existing?.state.data === undefined ||
    freshness === LOADER_FRESHNESS.BLOCKING;
  const prepared = {
    ...options,
    // The transport owns its one bounded reconnect retry. A route transition
    // must not multiply that policy with Query's observer retry defaults.
    retry: options.retry ?? false,
    meta: {
      ...options.meta,
      routeInitialLoad: loaderOwnsError || undefined,
      routeIntentPrefetch: preload || undefined,
      silent: preload || loaderOwnsError || options.meta?.silent,
    },
  };
  const release = registerLoaderQuery(queryClient, options.queryKey, signal);
  let backgroundRetainsConsumer = false;
  try {
    // Close the registration/start gap if a navigation was canceled while
    // this query joined an existing loader batch.
    throwIfAborted(signal);
    if (
      freshness === LOADER_FRESHNESS.BACKGROUND &&
      existing?.state.data !== undefined
    ) {
      // query(...).catch(noop) exposes the lifetime of stale revalidation
      // while preserving the policy's immediate cached-data return. Keep
      // this loader registered so a later navigation abort can still
      // cancel an orphaned refresh.
      void queryClient.query(prepared).catch(noop).finally(release);
      backgroundRetainsConsumer = true;
      throwIfAborted(signal);
      return;
    }
    const request =
      freshness === LOADER_FRESHNESS.PRESENCE
        ? { ...prepared, staleTime: "static" as const }
        : prepared;
    await rejectOnAbort(
      queryUnlessCancelled(() => queryClient.query(request), signal),
      signal,
    );
  } finally {
    if (!backgroundRetainsConsumer) release();
  }
}

/**
 * A query of the loader, asked again when the fetch was cancelled by someone
 * else. A loader that joins a fetch a mounted page started depends on that
 * page: Query ends a fetch whose last observer goes, and the page goes as
 * this navigation replaces it. The dashboard's card watching the update list
 * made the Updates page show "500 CancelledError" that way. Twice at most,
 * and not for a navigation that was itself cancelled.
 */
async function queryUnlessCancelled(
  query: () => Promise<unknown>,
  signal?: AbortSignal,
): Promise<unknown> {
  for (let tries = 1; ; tries++) {
    try {
      return await query();
    } catch (error) {
      if (tries === 3 || signal?.aborted || !(error instanceof CancelledError))
        throw error;
    }
  }
}

function registerLoaderQuery(
  queryClient: QueryClient,
  queryKey: QueryKey,
  signal?: AbortSignal,
): () => void {
  let clientQueries = activeLoaderQueries.get(queryClient);
  if (!clientQueries) {
    clientQueries = new Map();
    activeLoaderQueries.set(queryClient, clientQueries);
  }

  const queryHash = hashKey(queryKey);
  let active = clientQueries.get(queryHash);
  if (!active) {
    const query = queryClient.getQueryCache().find({ exact: true, queryKey });
    active = {
      consumers: new Set(),
      loaderStartedFetch: query?.state.fetchStatus !== "fetching",
    };
    clientQueries.set(queryHash, active);
  }

  const consumer = Symbol(queryHash);
  active.consumers.add(consumer);
  let released = false;

  const release = (aborted = false) => {
    if (released) return;
    released = true;
    signal?.removeEventListener("abort", handleAbort);
    active?.consumers.delete(consumer);
    if (!active || active.consumers.size > 0) return;

    clientQueries?.delete(queryHash);
    if (clientQueries?.size === 0) activeLoaderQueries.delete(queryClient);
    if (!aborted || !active.loaderStartedFetch) return;

    const query = queryClient.getQueryCache().find({ exact: true, queryKey });
    if (query?.getObserversCount() !== 0) return;
    void queryClient.cancelQueries({ exact: true, queryKey });
  };
  const handleAbort = () => release(true);

  if (signal?.aborted) handleAbort();
  else signal?.addEventListener("abort", handleAbort, { once: true });

  return release;
}

function rejectOnAbort<T>(
  request: Promise<T>,
  signal?: AbortSignal,
): Promise<T> {
  if (!signal) return request;
  if (signal.aborted) return Promise.reject(abortSignalError(signal));

  return new Promise<T>((resolve, reject) => {
    const cleanup = () => signal.removeEventListener("abort", handleAbort);
    const handleAbort = () => {
      cleanup();
      reject(abortSignalError(signal));
    };
    signal.addEventListener("abort", handleAbort, { once: true });
    request.then(
      (value) => {
        cleanup();
        resolve(value);
      },
      (error) => {
        cleanup();
        reject(error);
      },
    );
  });
}

function throwIfAborted(signal?: AbortSignal): void {
  if (signal?.aborted) throw abortSignalError(signal);
}

function abortSignalError(signal: AbortSignal): Error {
  if (signal.reason instanceof Error) return signal.reason;
  const error = new Error("Navigation cancelled");
  error.name = "AbortError";
  return error;
}
