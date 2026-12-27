import test from "node:test";
import assert from "node:assert/strict";
import { createPlugin } from "@forest/sdk/plugins";
import { createForest, ForestError } from "@forest/sdk";
import { contract } from "./plugins.ts";
import { schema } from "./forest.generated.ts";

const input = { slug: "cedar" };
const response = { open: true, length: 3.25 };

test("a plugin binds one reviewed endpoint and snapshots both schemas", async () => {
  const source = structuredClone(contract);
  let count = 0;
  const api = createPlugin(source, {
    baseURL: "https://example.org/api/",
    token: async () => "session-" + ++count,
    fetch: async (url, opts) => {
      assert.equal(url, "https://example.org/api/plugins/north/trails/inspect");
      assert.equal(opts.method, "POST");
      assert.equal(opts.redirect, "error");
      assert.equal(opts.cache, "no-store");
      assert.equal(opts.credentials, "omit");
      assert.equal(opts.headers.get("Content-Type"), "application/json");
      assert.equal(
        opts.headers.get("Authorization"),
        "Bearer session-" + count,
      );
      assert.deepEqual(JSON.parse(opts.body), input);
      return Response.json(response);
    },
  });
  source.actions.inspect.path = "https://other.example/";
  source.actions.inspect.input.slug.type = "boolean";
  delete source.actions.inspect.output.open;
  assert.deepEqual(await api.inspect(input), response);
  assert.deepEqual(await api.inspect({ ...input, day: undefined }), response);
  assert.equal(count, 2);
});

test("reject malformed or ambiguous plugin descriptors before any operation runs", () => {
  const op = contract.actions.inspect;
  for (const bad of [
    { schema_version: 2 },
    { version: "latest" },
    { id: "../trails" },
    { actions: [] },
    { actions: { then: op } },
    { actions: { inspect: op, duplicate: op } },
    { actions: { inspect: { ...op, method: "GET" } } },
    { actions: { inspect: { ...op, read_only: false } } },
    { actions: { inspect: { ...op, approval: "false" } } },
    { actions: { inspect: { ...op, input: { slug: { type: "text" } } } } },
    {
      actions: {
        inspect: { ...op, output: { open: { type: "boolean", optional: 1 } } },
      },
    },
  ]) {
    assert.throws(() => createPlugin({ ...contract, ...bad }), TypeError);
  }
  for (const path of [
    "/plugins/south/trails/inspect",
    "/plugins/north/trails/../close",
    "/plugins/north/trails/inspect?approval=yes",
    "https://other.example/inspect",
  ]) {
    const actions = { inspect: { ...op, path } };
    assert.throws(() => createPlugin({ ...contract, actions }), TypeError);
  }
});

test("reject unknown fields, unsafe numbers and invalid responses", async () => {
  let calls = 0,
    result;
  const api = createPlugin(contract, {
    fetch: async () => {
      calls++;
      return Response.json(result);
    },
  });
  for (const value of [
    null,
    [],
    {},
    Object.create(input),
    { slug: 1 },
    { ...input, extra: 1 },
    { ...input, day: null },
    { ...input, day: 1.2 },
    { ...input, day: Number.MAX_SAFE_INTEGER + 1 },
  ]) {
    await assert.rejects(api.inspect(value), TypeError);
  }
  assert.equal(calls, 0);
  for (result of [null, [], {}, { open: "true" }, { ...response, secret: 1 }]) {
    await assert.rejects(api.inspect(input), TypeError);
  }
  result = { count: Number.MAX_SAFE_INTEGER + 1 };
  await assert.rejects(api.close({ id: 1, notify: false }), TypeError);
});

test("do not retry a mutation or expose server error details", async () => {
  let calls = 0;
  const api = createPlugin(contract, {
    fetch: async () => {
      calls++;
      return new Response("internal error details", { status: 503 });
    },
  });
  await assert.rejects(
    api.close({ id: 3, notify: false }),
    (err) =>
      err instanceof ForestError &&
      err.status === 503 &&
      !err.message.includes("internal"),
  );
  assert.equal(calls, 1);
});

test("caller or account cancellation while awaiting a token prevents dispatch", async () => {
  for (const which of ["account", "caller"]) {
    const account = new AbortController(),
      caller = new AbortController();
    const token = Promise.withResolvers();
    const api = createPlugin(contract, {
      signal: account.signal,
      token: () => token.promise,
      fetch: () => assert.fail("aborted request reached the network"),
    });
    const pending = api.inspect(input, { signal: caller.signal });
    (which === "caller" ? caller : account).abort();
    token.resolve("unused");
    await assert.rejects(pending, { name: "AbortError" });
  }
});

test("scope changes cancel in-flight calls even when fetch ignores the signal", async (t) => {
  const pending = Promise.withResolvers();
  const seen = [];
  const api = createForest({
    schema,
    scope: "north",
    token: "external",
    fetch: async (_, opts) => {
      seen.push(opts.signal);
      return seen.length === 1 ? pending.promise : Response.json(response);
    },
  });
  t.after(() => api.dispose());
  const old = api.plugin(contract);
  const call = old.inspect(input);
  api.setScope("south");
  assert.equal(seen[0].aborted, true);
  pending.resolve(Response.json(response));
  await assert.rejects(call, { name: "AbortError" });
  await assert.rejects(old.inspect(input), { name: "AbortError" });
  assert.deepEqual(await api.plugin(contract).inspect(input), response);
  assert.equal(seen.length, 2);
});

test("managed sessions respect sign-out and a table named plugin stays addressable", async (t) => {
  const tokens = [];
  const api = createForest({
    schema: {
      ...schema,
      models: {
        Plugin: { ...schema.models.Customer, table: "plugin", relations: {} },
      },
    },
    auth: {
      session: {
        access_token: "managed",
        refresh_token: "refresh",
        expires_at: Math.floor(Date.now() / 1000) + 3600,
        user: { id: "visitor", tenant_id: "north", roles: [] },
      },
    },
    fetch: async (url, opts) => {
      if (url === "/auth/sign-out") return new Response(null, { status: 204 });
      tokens.push(opts.headers.get("Authorization"));
      return Response.json(response);
    },
  });
  t.after(() => api.dispose());
  assert.equal(typeof api.model("Plugin").findMany, "function");
  const session = api.plugin(contract);
  await session.inspect(input);
  await api.auth.signOut();
  await assert.rejects(session.inspect(input), { name: "AbortError" });
  await api.plugin(contract).inspect(input);
  assert.deepEqual(tokens, ["Bearer managed", null]);
});
