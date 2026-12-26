import { test } from "node:test";
import assert from "node:assert/strict";
import { setTimeout as delay } from "node:timers/promises";
import { createForest, QueryClient } from "@forest/client";
import { createForest as createSDK } from "@forest/sdk";
import {
  createQueue,
  restoreCache,
  persistCache,
} from "@forest/client/offline";
import { inspect } from "@forest/client/devtools";
import { schema } from "./forest.generated.ts";

const item = { id: 1, status: "pending", customer_id: 4, total: "2.00" };
const page = (row = item) =>
  Response.json({ items: [row], limit: 20, offset: 0, has_more: false });
function memory() {
  const map = new Map();
  return {
    getItem: (k) => map.get(k) ?? null,
    setItem: (k, v) => {
      map.set(k, v);
    },
    removeItem: (k) => {
      map.delete(k);
    },
    map,
  };
}
test("shared QueryClient deduplicates, invalidates relation dependencies and keeps other entries", async () => {
  let requests = 0;
  const queryClient = new QueryClient();
  queryClient.setQueryData(["preferences"], 1);
  const api = createForest({
    schema,
    queryClient,
    fetch: async () => {
      requests++;
      return page();
    },
  });
  const opts = { include: { customer: true } };
  await Promise.all(
    Array.from({ length: 32 }, () => api.orders.findMany(opts)),
  );
  assert.equal(requests, 1);
  await api.orders.prefetch(opts);
  await api.orders.findMany();
  await api.invalidate("Customer");
  await api.orders.findMany();
  assert.equal(requests, 2);
  await api.orders.findMany(opts);
  assert.equal(requests, 3);
  assert.equal(api.snapshot().state.queries.length, 2);
  api.dispose();
  assert.equal(queryClient.getQueryCache().getAll().length, 1);
});
test("hydration checks scope, age and key integrity, never includes bearer or mutation state", async () => {
  const create = (scope) =>
    createForest({
      schema,
      scope,
      token: "sensitive",
      fetch: async () => page(),
    });
  assert.throws(() => create(undefined), /scope/);
  const server = create("viewer:15");
  await server.orders.findMany({ where: { customer_id: "private-filter" } });
  const snapshot = JSON.parse(JSON.stringify(server.snapshot()));
  assert.doesNotMatch(JSON.stringify(snapshot), /sensitive/);
  assert.doesNotMatch(
    JSON.stringify(inspect(server)),
    /viewer|private-filter|sensitive/,
  );
  const client = create("viewer:16");
  assert.equal(client.hydrate(snapshot), false);
  client.setScope("viewer:15");
  assert.equal(client.hydrate({ ...snapshot, savedAt: 0 }), false);
  assert.equal(client.hydrate(snapshot), true);
  snapshot.state.queries[0].queryHash = "forged";
  assert.equal(client.hydrate(snapshot), false);
  server.dispose();
  client.dispose();
});
test("live observers share a connection across non-live reads and release it at unsubscribe", async () => {
  let callback,
    requests = 0;
  const api = createForest({
    schema,
    fetch: async () => {
      requests++;
      return page();
    },
    realtime: {
      subscribe: (fn) => {
        assert.equal(callback, undefined);
        callback = fn;
        return () => {
          callback = undefined;
        };
      },
    },
  });
  const watch = api.orders.watch({ realtime: true });
  const stop = watch.subscribe(() => {});
  const other = api.orders.watch().subscribe(() => {});
  await api.orders.findMany();
  assert.equal(requests, 1);
  callback({ event: "invalidate", model: "Order" });
  await delay(1);
  assert.equal(requests, 2);
  stop();
  stop();
  assert.equal(callback, undefined);
  other();
  api.dispose();
});
test("organization switch cancels the old reads, clears stale watches and restarts active observers", async () => {
  const session = (tenant) => ({
    access_token: tenant + "-token",
    refresh_token: tenant + "-refresh",
    expires_at: Date.now() / 1000 + 7200,
    user: { id: "a", tenant_id: tenant, roles: ["admin"], email: "e" },
  });
  const waiting = Promise.withResolvers();
  const started = Promise.withResolvers();
  const sdk = createSDK({
    schema,
    auth: { session: session("one") },
    fetch: async (url, req) => {
      if (url === "/auth/switch") return Response.json(session("two"));
      if (url.endsWith("/99")) {
        started.resolve(req.signal);
        await waiting.promise;
        return Response.json(item);
      }
      return page({
        ...item,
        total: req.headers.Authorization === "Bearer one-token" ? "1" : "2",
      });
    },
  });
  await sdk.orders.findMany();
  const active = sdk.orders.watch();
  const stop = active.subscribe(() => {});
  const inactive = sdk.orders.watch();
  const pending = assert.rejects(sdk.orders.get(99));
  const signal = await started.promise;
  await sdk.auth.switchOrganization("two");
  waiting.resolve();
  await pending;
  assert.ok(signal.aborted);
  await sdk.orders.findMany();
  assert.equal(active.snapshot().data.items[0].total, "2");
  assert.equal(inactive.snapshot().data.items[0].total, "2");
  stop();
  sdk.dispose();
});
test("optimistic writes roll back on failure and never restore discarded cache partitions", async () => {
  const gate = Promise.withResolvers();
  const patched = Promise.withResolvers();
  const api = createForest({
    schema,
    fetch: async (_, init) => {
      if (init.method === "GET") return page();
      patched.resolve();
      await gate.promise;
      return new Response("", { status: 409 });
    },
  });
  await api.orders.findMany();
  const attempt = api.orders.update(
    1,
    { status: "paid" },
    { optimistic: (r) => ({ ...r, status: "paid" }) },
  );
  await patched.promise;
  assert.equal((await api.orders.findMany()).items[0].status, "paid");
  gate.resolve();
  await assert.rejects(attempt, { status: 409 });
  assert.equal((await api.orders.findMany()).items[0].status, "pending");
  api.dispose();
});
test("durable queue reuses keys on response loss, pauses on conflict and stays account-bound", async () => {
  const keys = [];
  const api = createForest({
    schema,
    scope: "alice",
    fetch: async (_, init) => {
      keys.push(init.headers["Idempotency-Key"]);
      if (keys.length === 1) throw new TypeError("connection lost");
      if (keys.length === 3) return new Response("", { status: 409 });
      return Response.json(item);
    },
  });
  const store = memory();
  const opts = { store, maxAge: 60_000 };
  const queue = createQueue(api, opts);
  const change = { action: "update", id: 1, input: { status: "paid" } };
  const ids = await Promise.all([
    queue.enqueue("Order", change),
    queue.enqueue("Order", change),
  ]);
  await assert.rejects(queue.flush(), /connection lost/);
  const restored = createQueue(api, opts);
  const result = await restored.flush();
  assert.equal(result.sent, 1);
  assert.equal(result.conflict.id, ids[1]);
  assert.deepEqual(keys, [ids[0], ...ids]);
  api.setScope("bob");
  await assert.rejects(restored.flush(), /account changed/);
  assert.deepEqual(await createQueue(api, opts).list(), []);
  api.dispose();
});
test("cache persistence purges on a change of user", async () => {
  const store = memory();
  const api = createForest({ schema, fetch: async () => page() });
  const sync = persistCache(api, store);
  await api.orders.findMany();
  await sync.flush();
  const copy = createForest({ schema });
  assert.ok(await restoreCache(copy, store));
  assert.equal(copy.snapshot().state.queries.length, 1);
  api.setScope("b");
  await sync.flush();
  assert.equal(store.map.size, 0);
  api.dispose();
  copy.dispose();
});
test("rejects unsafe identifiers, malformed paging and writes to private fields before fetch", async () => {
  let calls = 0;
  const api = createForest({
    schema,
    fetch: async () => {
      calls++;
      return page();
    },
  });
  for (const id of ["..", "a/b", Number.MAX_SAFE_INTEGER + 1])
    await assert.rejects(api.orders.get(id));
  await assert.rejects(api.orders.findMany({ offset: 1, cursor: "secret" }));
  await assert.rejects(api.orders.create({ tenant_id: "bad" }));
  assert.equal(calls, 0);
  api.dispose();
});

test("a pending receipt never enters conflict resolution or changes replay key", async () => {
  const keys = [];
  const api = createForest({
    schema,
    fetch: async (_, init) => {
      keys.push(init.headers["Idempotency-Key"]);
      if (keys.length === 1)
        return Response.json(
          { code: "idempotency_in_progress" },
          { status: 409 },
        );
      if (keys.length === 2)
        return new Response("", {
          status: 409,
          headers: { "Retry-After": "1" },
        });
      return Response.json(item);
    },
  });
  const queue = createQueue(api, {
    store: memory(),
    maxAge: 60_000,
    onConflict: () => assert.fail("not a conflict"),
  });
  const key = await queue.enqueue("Order", {
    action: "update",
    id: 1,
    input: { status: "paid" },
  });
  await assert.rejects(queue.flush(), { code: "idempotency_in_progress" });
  await assert.rejects(queue.flush(), { retryAfter: "1" });
  assert.equal((await queue.flush()).sent, 1);
  assert.deepEqual(keys, [key, key, key]);
  api.dispose();
});

test("private bucket transfers and stale handles cannot cross an identity change", async () => {
  const started = Promise.withResolvers();
  const finish = Promise.withResolvers();
  let requests = 0;
  const sdk = createSDK({
    schema,
    scope: "north",
    token: "external",
    fetch: async (url, init) => {
      if (++requests === 1) {
        started.resolve(init.signal);
        await finish.promise;
      }
      return Response.json([]);
    },
  });
  const old = sdk.storage.bucket("private");
  const read = assert.rejects(old.list());
  const signal = await started.promise;
  sdk.setScope("south");
  assert.equal(signal.aborted, true);
  finish.resolve();
  await read;
  await assert.rejects(old.list(), /session changed/);
  assert.deepEqual(await sdk.storage.bucket("private").list(), []);
  assert.equal(requests, 2);
  sdk.dispose();
});

test("refresh keeps the same partition when roles match and purges it when roles change", async () => {
  const login = (roles) => ({
    access_token: "test",
    refresh_token: "test-refresh",
    expires_at: Date.now() / 1000 + 3600,
    user: { id: "user", email: "x", tenant_id: "one", roles },
  });
  let roles = ["admin", "editor"];
  const sdk = createSDK({
    schema,
    auth: { session: login(roles) },
    fetch: async (url) =>
      url === "/auth/refresh" ? Response.json(login(roles)) : page(),
  });
  await sdk.orders.findMany();
  const signal = sdk.signal;
  roles = ["editor", "admin"];
  await sdk.auth.refreshSession();
  assert.ok(!signal.aborted);
  const before = sdk.snapshot();
  assert.equal(before.state.queries.length, 1);
  roles = ["viewer"];
  await sdk.auth.refreshSession();
  assert.ok(signal.aborted);
  assert.equal(sdk.snapshot().state.queries.length, 0);
  assert.equal(sdk.hydrate(before), false);
  sdk.dispose();
});
