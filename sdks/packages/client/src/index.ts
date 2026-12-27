import {
  QueryClient,
  QueryObserver,
  MutationObserver,
  dehydrate,
  hydrate,
  hashKey,
  isServer,
} from "@tanstack/query-core";
import type {
  QueryFunctionContext,
  QueryKey,
  QueryObserverOptions,
  QueryObserverResult,
  Query,
} from "@tanstack/query-core";
import type {
  ClientOptions,
  Schema,
  Forest,
  ID,
  WatchArgs,
  Page,
  Snapshot,
  Change,
  WriteOptions,
  Watch,
} from "./types.js";
import { ForestError, transport } from "./transport.js";
import type { Op, Params, IncludeTree } from "./transport.js";

export * from "./types.js";
export { ForestError };
export {
  QueryClient,
  QueryObserver,
  InfiniteQueryObserver,
  QueriesObserver,
  MutationObserver,
  onlineManager,
  focusManager,
  keepPreviousData,
  experimental_streamedQuery as streamedQuery,
} from "@tanstack/query-core";

function abortError() {
  return new Error("Forest session changed or client was disposed");
}
// Bind a transfer to the account and the caller. Release fallback listeners
// when the operation settles on runtimes without AbortSignal.any.
export function mergeSignal(a: AbortSignal, b?: AbortSignal | null) {
  if (!b) return { signal: a, close() {} };
  if (typeof AbortSignal.any === "function")
    return { signal: AbortSignal.any([a, b]), close() {} };
  const controller = new AbortController();
  const stop = () => controller.abort();
  if (a.aborted || b.aborted) stop();
  else {
    a.addEventListener("abort", stop);
    b.addEventListener("abort", stop);
  }
  return {
    signal: controller.signal,
    close() {
      a.removeEventListener("abort", stop);
      b.removeEventListener("abort", stop);
    },
  };
}

export function observe<T>(
  client: QueryClient,
  options: () => QueryObserverOptions<T, Error>,
  onReset?: (reset: () => void) => () => void,
  scope?: () => AbortSignal,
): Watch<T> {
  const observer = new QueryObserver(client, options());
  let remove: (() => void) | undefined;
  let subscribers = 0;
  let bound = scope?.();
  function reset() {
    bound = scope?.();
    observer.setOptions(options());
  }
  function sync() {
    if (bound?.aborted && bound !== scope?.()) reset();
  }
  return {
    snapshot: () => {
      sync();
      return observer.getCurrentResult();
    },
    refetch: () => {
      sync();
      return observer.refetch();
    },
    subscribe(fn) {
      if (!subscribers++) {
        reset();
        remove = onReset?.(reset);
      }
      let last: QueryObserverResult<T, Error> | undefined;
      const send = (next: QueryObserverResult<T, Error>) => {
        if (next !== last) {
          last = next;
          fn(next);
        }
      };
      const stop = observer.subscribe(send);
      send(observer.getCurrentResult());
      let done = false;
      return () => {
        if (done) return;
        done = true;
        stop();
        if (!--subscribers) remove?.();
      };
    },
  };
}

type Read = Params & WatchArgs;
type Raw = Record<string, unknown>;
function queryParams({
  include,
  orderBy,
  where,
  limit,
  offset,
  cursor,
}: Read): Params {
  return { include, orderBy, where, limit, offset, cursor };
}

// Each instance owns one scope. A caller may inject an application's
// QueryClient to share deduplication, devtools and framework hydration.
export function createForest<const D extends Schema>(
  opts: ClientOptions<D>,
): Forest<D> {
  const { schema } = opts;
  if (schema.version !== 1) throw new Error("Unsupported Forest schema");
  if (
    (opts.token || (opts.credentials && opts.credentials !== "omit")) &&
    !opts.scope
  )
    throw new Error(
      "Set a non-secret user and tenant scope for authenticated queries",
    );
  const queryClient = opts.queryClient ?? new QueryClient();
  const run = transport(opts);
  const prefix = [
    "forest",
    opts.url ?? opts.baseURL ?? "",
    schema.revision,
    opts.transport ?? (schema.rest ? "rest" : "graphql"),
  ];
  let scope = opts.scope || "public";
  let controller = new AbortController();
  let disposed = false;
  const listeners = new Set<() => void>();
  const stale = opts.staleTime ?? 30_000;
  const partition = () => [...prefix, scope];
  const namespace = () => hashKey(partition());
  const ours = (key: QueryKey) =>
    key.length >= 5 && hashKey(key.slice(0, 5)) === namespace();
  const epoch = () => controller.signal;
  function assertActive(session: AbortSignal) {
    if (disposed || session.aborted || epoch() !== session) throw abortError();
  }
  async function execute(op: Op, session: AbortSignal, signal?: AbortSignal) {
    assertActive(session);
    const merged = mergeSignal(session, signal);
    try {
      const result = await run(op, merged.signal);
      assertActive(session);
      return result;
    } finally {
      merged.close();
    }
  }
  function dependencies(
    name: string,
    include?: IncludeTree,
    depth = 0,
    seen = new Set<string>(),
  ): string[] {
    if (depth > 8) throw new TypeError("Include graph too deep");
    const model = schema.models[name];
    if (!model) throw new Error("Unknown model " + name);
    seen.add(name);
    for (const dep of (
      opts.dependencies as Record<string, readonly string[]> | undefined
    )?.[name] ?? [])
      seen.add(dep);
    for (const [k, v] of Object.entries(include ?? {})) {
      if (!Object.hasOwn(model.relations, k))
        throw new Error("Unknown relation: " + k);
      dependencies(
        model.relations[k].model,
        v === true ? undefined : v,
        depth + 1,
        seen,
      );
    }
    return [...seen].sort();
  }
  function affected(query: Query, names: string[]) {
    const key = query.queryKey;
    if (!ours(key)) return false;
    return (
      !names.length ||
      (Array.isArray(key[5]) && key[5].some((n: string) => names.includes(n)))
    );
  }
  async function invalidate(...names: string[]) {
    if (!disposed)
      await queryClient.invalidateQueries({
        predicate: (q) => affected(q, names),
      });
  }
  // Mark queries for live invalidation only for the lifetime of an observer.
  let leave: (() => void) | undefined;
  const liveQueries = new Set<Query>();
  const unlisten = queryClient.getQueryCache().subscribe(({ query, type }) => {
    if (
      !opts.realtime ||
      disposed ||
      controller.signal.aborted ||
      type === "updated" ||
      type === "observerResultsUpdated"
    )
      return;
    if (
      type !== "removed" &&
      ours(query.queryKey) &&
      query.observers.some(
        (o) => o.options.meta?.forestLive && o.options.enabled !== false,
      )
    )
      liveQueries.add(query);
    else liveQueries.delete(query);
    if (liveQueries.size && !leave) {
      const current = epoch();
      leave = () => {};
      const stop = opts.realtime.subscribe((e) => {
        if (current.aborted || disposed) return;
        if (e.event === "reset") void invalidate();
        if (e.event === "invalidate" && e.model) void invalidate(e.model);
      });
      if (current.aborted || !liveQueries.size) stop();
      else leave = stop;
    } else if (!liveQueries.size && leave) {
      const close = leave;
      leave = undefined;
      close();
    }
  });
  queryClient.mount();

  function clear() {
    controller.abort();
    const close = leave;
    leave = undefined;
    liveQueries.clear();
    close?.();
    queryClient.removeQueries({ queryKey: partition() });
    const mutations = queryClient.getMutationCache();
    for (const m of mutations.getAll())
      if (m.options.mutationKey && ours(m.options.mutationKey))
        mutations.remove(m);
  }
  function setScope(next: string) {
    if (!next || disposed)
      throw new Error("Active client and nonempty scope required");
    if (scope === next) return;
    clear();
    scope = next;
    controller = new AbortController();
    for (const fn of listeners) fn();
  }
  function snapshot(): Snapshot {
    const state = dehydrate(queryClient, {
      shouldDehydrateMutation: () => false,
      shouldDehydrateQuery: (q) =>
        ours(q.queryKey) &&
        q.state.status === "success" &&
        q.state.fetchStatus === "idle",
    });
    return { version: 1, namespace: namespace(), savedAt: Date.now(), state };
  }
  function restore(data: Snapshot, maxAge = 300_000) {
    if (
      disposed ||
      !data ||
      data.version !== 1 ||
      data.namespace !== namespace() ||
      !Number.isFinite(data.savedAt) ||
      data.savedAt > Date.now() + 60_000 ||
      Date.now() - data.savedAt > maxAge
    )
      return false;
    const state = data.state;
    if (
      !Array.isArray(state?.queries) ||
      state.mutations?.length ||
      state.queries.some(
        (q) =>
          !Array.isArray(q.queryKey) ||
          !ours(q.queryKey) ||
          q.queryHash !== hashKey(q.queryKey) ||
          q.state?.status !== "success" ||
          q.promise,
      )
    )
      return false;
    hydrate(queryClient, { queries: state.queries, mutations: [] });
    return true;
  }
  function makeResource(name: string) {
    const model = schema.models[name];
    function options(
      action: "get" | "list",
      input: Read = {},
      id?: ID,
      relation?: string,
    ) {
      const session = epoch();
      const params = queryParams(input);
      const deps = dependencies(
        name,
        relation ? { [relation]: true } : input.include,
      );
      const queryKey = [
        ...partition(),
        deps,
        name,
        action,
        id ?? null,
        relation ?? null,
        params,
      ];
      const retry =
        input.retry ??
        ((count: number, error: Error) =>
          count < (opts.retries ?? (isServer ? 0 : 2)) &&
          !session.aborted &&
          ((error instanceof ForestError && error.retryable) ||
            error instanceof TypeError));
      return {
        queryKey,
        queryFn: ({ signal }: QueryFunctionContext) =>
          execute({ name, action, id, relation, params }, session, signal),
        staleTime: input.staleTime ?? stale,
        gcTime: input.gcTime ?? opts.gcTime ?? (isServer ? Infinity : 300_000),
        retry,
        enabled: input.enabled ?? true,
        refetchInterval: input.refetchInterval ?? false,
        refetchOnWindowFocus: input.refetchOnWindowFocus ?? true,
        refetchOnReconnect: input.refetchOnReconnect ?? true,
        meta: { forestLive: !!input.realtime },
      };
    }
    function queryOptions(input: Read = {}) {
      return options("list", input);
    }
    function infiniteQueryOptions(input: Read = {}) {
      const session = epoch();
      const params = queryParams(input);
      const opts = queryOptions(input);
      const first =
        input.cursor ?? input.offset ?? (model.keys.length ? "" : 0);
      return {
        ...opts,
        queryKey: [...opts.queryKey, "infinite"],
        initialPageParam: first,
        queryFn: async ({
          pageParam,
          signal,
        }: QueryFunctionContext<readonly unknown[], string | number>) =>
          execute(
            {
              name,
              action: "list",
              params: {
                ...params,
                cursor: typeof pageParam === "string" ? pageParam : undefined,
                offset: typeof pageParam === "number" ? pageParam : undefined,
              },
            },
            session,
            signal,
          ),
        getNextPageParam: (page: Page<unknown>) =>
          page.has_more
            ? (page.next_cursor ?? page.offset + page.limit)
            : undefined,
      };
    }
    function optimistic(change: Change, apply: (row: Raw) => Raw) {
      const undo: Array<() => void> = [];
      if (change.action === "create" || !model.keys.length) return () => {};
      const matches = (row: Raw) =>
        row &&
        model.keys.map((k) => String(row[k])).join(",") === String(change.id);
      const patch = (item: Raw) =>
        change.action === "delete" ? null : apply(item);
      try {
        for (const [key, old] of queryClient.getQueriesData<Raw>({
          queryKey: partition(),
        })) {
          if (key[6] !== name || key[9] || !old || key.at(-1) === "infinite")
            continue;
          let value: unknown;
          if (key[7] === "get" && matches(old)) value = patch(old);
          else if (Array.isArray(old.items) && old.items.some(matches))
            value = {
              ...old,
              items: old.items
                .map((r) => (matches(r) ? patch(r) : r))
                .filter(Boolean),
            };
          else continue;
          const changed = queryClient.setQueryData(key, value);
          undo.push(() => {
            if (queryClient.getQueryData(key) === changed)
              queryClient.setQueryData(key, old);
          });
        }
      } catch (error) {
        for (const revert of undo) revert();
        throw error;
      }
      return () => {
        for (const revert of undo) revert();
      };
    }
    function mutationOptions(write: WriteOptions<Raw> = {}) {
      const session = epoch();
      return {
        mutationKey: [...partition(), name],
        scope: { id: hashKey([...partition(), name]) },
        retry: false as const,
        networkMode: "always" as const,
        mutationFn: async (change: Change) => {
          if (!["create", "update", "delete"].includes(change.action))
            throw new TypeError("Invalid operation");
          assertActive(session);
          let undo: (() => void) | undefined;
          if (write.optimistic) {
            await queryClient.cancelQueries({
              predicate: (q) => affected(q, [name]),
            });
            assertActive(session);
            undo = optimistic(change, write.optimistic);
          }
          try {
            const value = await execute(
              {
                name,
                action: change.action,
                id: change.id,
                input: change.input,
                idempotencyKey: write.idempotencyKey,
              },
              session,
              write.signal,
            );
            await invalidate(name, ...(write.invalidate ?? []));
            return value;
          } catch (e) {
            if (!session.aborted) undo?.();
            throw e;
          }
        },
      };
    }
    function mutate(change: Change, write?: WriteOptions<Raw>) {
      const observer = new MutationObserver(
        queryClient,
        mutationOptions(write),
      );
      return observer.mutate(change).finally(() => observer.reset());
    }
    return {
      queryOptions,
      infiniteQueryOptions,
      findMany: (input?: Read) => queryClient.fetchQuery(queryOptions(input)),
      get: (id: ID, input?: Read) =>
        queryClient.fetchQuery(options("get", input, id)),
      prefetch: (input?: Read) =>
        queryClient.prefetchQuery(queryOptions(input)),
      watch: (input?: Read) =>
        observe(
          queryClient,
          () => queryOptions(input),
          (reset) => {
            listeners.add(reset);
            return () => listeners.delete(reset);
          },
          epoch,
        ),
      relations: Object.fromEntries(
        Object.entries(model.relations).map(([key, r]) => [
          key,
          (id: ID, input?: Read) =>
            queryClient.fetchQuery(
              options(r.many ? "list" : "get", input, id, key),
            ),
        ]),
      ),
      ...(model.canCreate
        ? {
            create: (input: object, opts?: WriteOptions<Raw>) =>
              mutate({ model: name, action: "create", input }, opts),
          }
        : {}),
      ...(model.writable.length
        ? {
            update: (id: ID, input: object, opts?: WriteOptions<Raw>) =>
              mutate({ model: name, action: "update", id, input }, opts),
            delete: (id: ID, opts?: WriteOptions<Raw>) =>
              mutate({ model: name, action: "delete", id }, opts),
            mutationOptions: () => mutationOptions(),
            mutation: () =>
              new MutationObserver(queryClient, mutationOptions()),
          }
        : {}),
    };
  }
  const models = new Map(
    Object.keys(schema.models).map((name) => [name, makeResource(name)]),
  );
  const client: Record<string, unknown> = {
    schema,
    queryClient,
    get scope() {
      return scope;
    },
    get namespace() {
      return namespace();
    },
    get signal() {
      return epoch();
    },
    setScope,
    snapshot,
    hydrate: restore,
    invalidate,
    cancel: () => queryClient.cancelQueries({ queryKey: partition() }),
    model: (name: string) => {
      if (!models.has(name)) throw new Error("Unknown model");
      return models.get(name);
    },
    dispose: () => {
      if (!disposed) {
        disposed = true;
        clear();
        unlisten();
        listeners.clear();
        queryClient.unmount();
      }
    },
  };
  for (const [name, resource] of models) {
    const table = schema.models[name].table;
    if (
      !Object.hasOwn(client, table) &&
      !["auth", "storage", "realtime", "plugin", "then"].includes(table)
    )
      Object.defineProperty(client, table, {
        enumerable: true,
        value: resource,
      });
  }
  return client as Forest<D>;
}
