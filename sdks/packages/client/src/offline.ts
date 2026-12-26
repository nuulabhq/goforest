import type {
  Schema,
  Name,
  Change,
  Store,
  SessionClient,
  Snapshot,
  Mutation,
  ID,
} from "./types.js";
import { ForestError } from "./transport.js";

export interface QueueItem {
  id: string;
  change: Change;
  createdAt: number;
  attempts: number;
}
export type Resolution = "discard" | "pause" | { retry: Change };
export interface QueueOptions {
  store: Store;
  /** The server must retain receipts for at least this period. */
  maxAge: number;
  onConflict?: (
    item: QueueItem,
    error: ForestError,
  ) => Resolution | Promise<Resolution>;
  generateID?: () => string;
  maxEntries?: number;
}

function parseItems(value: string | null) {
  const items: QueueItem[] = JSON.parse(value ?? "[]");
  if (
    !Array.isArray(items) ||
    items.some(
      (i) =>
        !i?.id ||
        typeof i.createdAt !== "number" ||
        !i.change?.model ||
        !["create", "update", "delete"].includes(i.change.action),
    )
  )
    throw new Error("Invalid Forest mutation queue");
  return items;
}

// An explicit durable queue avoids silently replaying unsafe writes. Each
// attempt uses the same idempotency key, even after losing a response.
export function createQueue<D extends Schema>(
  client: SessionClient<D>,
  opts: QueueOptions,
) {
  const { store, maxAge } = opts;
  if (!Number.isFinite(maxAge) || maxAge <= 0)
    throw new TypeError(
      "Choose a positive replay window within the server receipt lifetime",
    );
  const namespace = client.namespace;
  const key = "forest:queue:" + namespace;
  const session = client.signal;
  const nextID = () => opts.generateID?.() ?? globalThis.crypto.randomUUID();
  const check = () => {
    if (session.aborted || namespace !== client.namespace)
      throw new Error("The active account changed");
  };
  let tail = Promise.resolve();
  function serialize<T>(fn: () => Promise<T>) {
    const task = tail.then(async () => {
      check();
      return fn();
    });
    tail = task.then(
      () => {},
      () => {},
    );
    return task;
  }
  async function read() {
    const list = parseItems(await store.getItem(key));
    check();
    return list;
  }
  async function save(items: QueueItem[]) {
    check();
    if (items.length) await store.setItem(key, JSON.stringify(items));
    else await store.removeItem(key);
  }
  async function send({ id, change }: QueueItem) {
    type Resource = {
      create?(input: object, options: object): Promise<unknown>;
      update?(id: ID, input: object, options: object): Promise<unknown>;
      delete?(id: ID, options: object): Promise<void>;
    };
    const model = client.model(change.model as Name<D>) as unknown as Resource;
    const options = { idempotencyKey: id, signal: session };
    if (change.action === "create" && model.create && change.input)
      return model.create(change.input, options);
    if (
      change.action === "update" &&
      model.update &&
      change.id != null &&
      change.input
    )
      return model.update(change.id, change.input, options);
    if (change.action === "delete" && model.delete && change.id != null)
      return model.delete(change.id, options);
    throw new TypeError("Unavailable operation or invalid queued data");
  }
  return {
    list: () => serialize(read),
    enqueue<N extends Name<D>>(
      model: N,
      change: D["models"][N]["writable"][number] extends never
        ? never
        : Mutation<D, N>,
    ) {
      return serialize(async () => {
        const items = await read();
        if (items.length >= (opts.maxEntries ?? 500))
          throw new Error("Offline queue full");
        const id = nextID();
        if (!id || items.some((i) => i.id === id))
          throw new Error("Expected a unique idempotency key");
        items.push({
          id,
          change: { ...change, model },
          createdAt: Date.now(),
          attempts: 0,
        });
        await save(items);
        return id;
      });
    },
    discard: (id: string) =>
      serialize(async () => save((await read()).filter((i) => i.id !== id))),
    clear: () => serialize(() => save([])),
    flush: () =>
      serialize(async () => {
        const items = await read();
        let sent = 0;
        while (items.length) {
          check();
          const item = items[0];
          if (
            Date.now() - item.createdAt >= maxAge ||
            item.createdAt > Date.now() + 60_000
          )
            throw new Error("Replay window expired, review the pending change");
          item.attempts++;
          await save(items);
          try {
            await send(item);
            sent++;
          } catch (error) {
            // A receipt in progress is never a record conflict. Keep the same
            // key for a later attempt, even if an application merges conflicts.
            if (
              !(error instanceof ForestError) ||
              ![409, 412].includes(error.status) ||
              error.code === "idempotency_in_progress" ||
              error.retryAfter !== undefined
            )
              throw error;
            const resolution =
              (await opts.onConflict?.(item, error)) ?? "pause";
            if (resolution === "pause")
              return { sent, pending: items.length, conflict: item };
            if (resolution !== "discard") {
              items[0] = {
                change: resolution.retry,
                createdAt: Date.now(),
                id: nextID(),
                attempts: 0,
              };
              await save(items);
              return { sent, pending: items.length, conflict: items[0] };
            }
          }
          items.shift();
          await save(items);
        }
        return { sent, pending: 0 };
      }),
  };
}

export async function restoreCache<D extends Schema>(
  client: SessionClient<D>,
  store: Store,
  maxAge = 300_000,
) {
  const key = "forest:cache:" + client.namespace;
  const value = await store.getItem(key);
  if (!value) return false;
  try {
    const data = JSON.parse(value) as Snapshot;
    if (client.hydrate(data, maxAge)) return true;
  } catch {
    /* Invalid stored data is discarded. */
  }
  await store.removeItem(key);
  return false;
}

// Call after restoreCache. A change in identity deletes the old snapshot.
// Storage is opt-in; choose an encrypted application store for private data.
export function persistCache<D extends Schema>(
  client: SessionClient<D>,
  store: Store,
  opts: { delay?: number; onError?: (e: unknown) => void } = {},
) {
  const key = "forest:cache:" + client.namespace;
  const signal = client.signal;
  let timeout: ReturnType<typeof setTimeout> | undefined;
  let pending = Promise.resolve();
  const report = (e: unknown) => {
    opts.onError?.(e);
  };
  function flush() {
    clearTimeout(timeout);
    if (signal.aborted) return pending;
    const data = JSON.stringify(client.snapshot());
    pending = pending
      .then(async () => {
        if (!signal.aborted) await store.setItem(key, data);
      })
      .catch(report);
    return pending;
  }
  const off = client.queryClient.getQueryCache().subscribe(({ type }) => {
    if (type !== "updated" && type !== "removed") return;
    clearTimeout(timeout);
    timeout = setTimeout(flush, opts.delay ?? 250);
  });
  function stop() {
    off();
    clearTimeout(timeout);
    signal.removeEventListener("abort", purge);
  }
  function purge() {
    stop();
    pending = pending.then(() => store.removeItem(key)).catch(report);
  }
  signal.addEventListener("abort", purge, { once: true });
  return {
    stop,
    flush,
    clear: async () => {
      purge();
      await pending;
    },
  };
}
