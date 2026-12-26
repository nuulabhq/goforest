import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { createInterface } from "node:readline";
import { once } from "node:events";
import { fileURLToPath } from "node:url";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { createAuth } from "../packages/auth/dist/index.js";
import { createStorage } from "../packages/storage/dist/index.js";
import { createRealtime } from "../packages/realtime/dist/index.js";

let proc, baseURL, fixture;
before(async () => {
  const cwd = fileURLToPath(new URL("../../", import.meta.url));
  fixture = mkdtempSync(resolve(tmpdir(), "forest-services-"));
  const exe = resolve(
    fixture,
    process.platform === "win32" ? "services.exe" : "services",
  );
  execFileSync("go", ["build", "-o", exe, "./blueprint/services/testdata"], {
    cwd,
  });
  proc = spawn(exe, [], { stdio: ["pipe", "pipe", "inherit"] });
  const lines = createInterface({ input: proc.stdout });
  [baseURL] = await once(lines, "line", { signal: AbortSignal.timeout(15000) });
  assert.match(baseURL, /^http:\/\/127\.0\.0\.1:\d+$/);
});
after(async () => {
  if (proc && proc.exitCode === null) {
    proc.stdin.end();
    try {
      await once(proc, "exit", { signal: AbortSignal.timeout(5000) });
    } catch {
      proc.kill();
    }
  }
  if (fixture) rmSync(fixture, { recursive: true, force: true });
});

async function login(email = "test@example.test", options = {}) {
  const auth = createAuth({ baseURL, ...options });
  await auth.signIn({ email, password: "fixture-password" });
  return auth;
}

test("single refresh, secure store, tenant changes and revocation", async () => {
  let value = null,
    count = 0;
  const store = {
    read: () => value,
    write: (s) => {
      value = s;
    },
  };
  const auth = await login(undefined, {
    store,
    fetch: (url, opts) => {
      if (url.endsWith("/refresh")) count++;
      return fetch(url, opts);
    },
  });
  const seen = [];
  auth.onChange((s) => seen.push(s?.user.tenant_id));
  assert.equal(auth.hasRole("staff"), true);
  assert.equal((await auth.user()).tenant_id, "demo");
  assert.equal((await auth.devices()).length, 1);
  const prior = value;
  const sessions = await Promise.all(
    Array.from({ length: 12 }, () => auth.refreshSession()),
  );
  assert.equal(count, 1);
  assert.equal(new Set(sessions.map((s) => s.access_token)).size, 1);
  assert.notEqual(prior.access_token, value.access_token);
  await auth.switchOrganization("other");
  assert.equal((await auth.user()).tenant_id, "other");
  const restore = createAuth({ baseURL, store });
  await restore.ready();
  assert.equal((await restore.user()).tenant_id, "other");
  restore.close();
  await auth.signOut();
  assert.deepEqual(seen, ["demo", "other", undefined]);
  assert.equal(value, null);
  assert.equal(await auth.token(), null);
  auth.close();
});

test("account and provider wire contracts", async () => {
  const history = [];
  const session = {
    access_token: "a",
    refresh_token: "r",
    expires_at: 9999999999,
    user: { id: "u", roles: [], email: "test@example.test", tenant_id: "" },
  };
  const auth = createAuth({
    fetch: async (path, options) => {
      history.push([path, JSON.parse(options.body)]);
      if (path.endsWith("/begin"))
        return Response.json({ id: "challenge-id", challenge: { text: "go" } });
      if (path.endsWith("/complete")) return Response.json(session);
      return Response.json({ sent: true });
    },
  });
  await auth.signUp({ email: "a", password: "abc" });
  await auth.verifyEmail("confirmation");
  await auth.forgotPassword("a");
  await auth.resetPassword("reset", "def");
  await auth.signInWithPasskey({
    provider: "custom",
    authorize: async (challenge) => challenge.text,
  });
  assert.equal(await auth.token(), "a");
  assert.deepEqual(history, [
    ["/auth/sign-up", { email: "a", password: "abc" }],
    ["/auth/verify-email", { token: "confirmation" }],
    ["/auth/forgot-password", { email: "a" }],
    ["/auth/reset-password", { token: "reset", password: "def" }],
    ["/auth/providers/custom/begin", {}],
    ["/auth/providers/custom/complete", { id: "challenge-id", response: "go" }],
  ]);
  auth.close();
});

test("uploads survive interruption with server offsets. signed URLs work without session credentials", async () => {
  const auth = await login("storage@example.test");
  const files = createStorage({ baseURL, token: auth.token }).bucket("photos");
  const input = new Blob(["ABCDEFGHIJK"], { type: "text/plain" });
  const key = "folder/avatar + one.txt";
  let id;
  const interrupted = new AbortController();
  await assert.rejects(
    files.upload(key, input, {
      resumable: true,
      signal: interrupted.signal,
      partSize: 3,
      onCheckpoint: (checkpoint) => {
        id = checkpoint.id;
        if (checkpoint.offset === 3) interrupted.abort();
      },
    }),
  );
  assert.equal((await files.status(id)).offset, 3);
  await assert.rejects(files.upload("wrong-key", input, { uploadID: id }));
  const offsets = [];
  const result = await files.upload(key, input, {
    uploadID: id,
    partSize: 4,
    onCheckpoint: (s) => offsets.push(s.offset),
  });
  assert.equal(result.size, 11);
  assert.deepEqual(offsets, [3, 7, 11]);
  assert.equal(await (await files.download(key)).text(), await input.text());
  assert.equal((await files.list("folder/"))[0].key, key);
  assert.equal(
    await (await fetch(await files.signedUrl(key))).text(),
    await input.text(),
  );
  await auth.switchOrganization("other");
  await assert.rejects(files.download(key), (e) => e.status === 404);
  await auth.switchOrganization("demo");
  await files.delete(key);
  assert.deepEqual(await files.list(), []);
  auth.close();
});

function waitFor(receive, timeout = 6000) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(
      () => reject(new Error("No authorized realtime event arrived")),
      timeout,
    );
    receive((event) => {
      clearTimeout(timer);
      resolve(event);
    });
  });
}
for (const transport of ["sse", "websocket", "poll"]) {
  test(
    "one " +
      transport +
      " stream delivers a committed change and authorized broadcast",
    async (t) => {
      const auth = await login(transport + "@example.test");
      const errors = [];
      const realtime = createRealtime({
        baseURL,
        transport,
        pollInterval: 100,
        token: auth.token,
        onError: (e) => errors.push(e),
      });
      t.after(() => {
        realtime.close();
        auth.close();
      });
      assert.equal(realtime.state(), "idle");
      let onReset, onChange, onChat;
      const chat = realtime.channel("chat");
      const start = waitFor((done) => {
        onReset = done;
        realtime.subscribe((e) => {
          if (e.event === "reset") onReset(e);
          if (e.event === "invalidate") onChange?.(e);
        });
        chat.listen((e) => onChat?.(e));
      });
      await start;
      const changed = waitFor((done) => {
        onChange = done;
      });
      const res = await fetch(baseURL + "/api/tasks", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Authorization: "Bearer " + (await auth.token()),
        },
        body: JSON.stringify({ label: "private row" }),
      });
      assert.equal(res.ok, true);
      const event = await changed;
      assert.equal(event.model, "Task");
      assert.equal(event.action, "create");
      assert.equal(JSON.stringify(event).includes("private row"), false);
      const typing = waitFor((done) => {
        onChat = done;
      });
      await chat.typing(true);
      assert.equal((await typing).data.payload, true);
      await assert.rejects(
        realtime.channel("private").broadcast({}),
        (e) => e.status === 403,
      );
      assert.deepEqual(errors, []);
    },
  );
}

test("sign out and password reset discard a delayed refresh", async () => {
  for (const action of ["signOut", "resetPassword"]) {
    const session = {
      access_token: "old",
      refresh_token: "previous",
      expires_at: 1,
      user: { id: "a", email: "a@example.test", tenant_id: "a", roles: [] },
    };
    const began = Promise.withResolvers();
    const release = Promise.withResolvers();
    const auth = createAuth({
      session,
      fetch: async (path) => {
        if (path.endsWith("/refresh")) {
          began.resolve();
          await release.promise;
          return Response.json({
            ...session,
            access_token: "new",
            refresh_token: "rotated",
          });
        }
        return Response.json({ signed_out: true, reset: true });
      },
    });
    const refresh = auth.refreshSession();
    await began.promise;
    if (action === "signOut") await auth.signOut();
    else await auth.resetPassword("token", "strong-password-example");
    release.resolve();
    await assert.rejects(refresh, /Session changed/);
    assert.equal(auth.getSession(), null);
    auth.close();
  }
});

test("revoking the current device still clears the session after automatic rotation", async () => {
  const auth = await login("revoked@example.test");
  const [device] = await auth.devices();
  const session = auth.getSession();
  auth.close();
  const renewed = createAuth({
    baseURL,
    session: { ...session, expires_at: 0 },
  });
  await renewed.revokeDevice(device.id);
  assert.equal(renewed.getSession(), null);
  renewed.close();
});

test("session reset drops memberships, channel actions and the resume cursor", async (t) => {
  const requests = [];
  const client = createRealtime({
    transport: "poll",
    baseURL: "http://localhost",
    fetch: async (url) => {
      requests.push(url);
      return Response.json([{ id: String(requests.length), event: "reset" }]);
    },
  });
  t.after(() => client.close());
  const chat = client.channel("chat");
  let next;
  const first = waitFor((done) => {
    next = done;
    client.subscribe((e) => next(e));
    chat.listen(() => assert.fail("old listener"));
  });
  await first;
  assert.equal(new URL(requests[0]).searchParams.get("channel"), "chat");
  const second = waitFor((done) => {
    next = done;
    client.reset();
  });
  await second;
  assert.equal(new URL(requests[1]).search, "");
  await assert.rejects(chat.typing(), /session changed/);
  assert.throws(() => chat.listen(() => {}), /session changed/);
});

test("passkey enrollment requires the active account", async () => {
  const session = {
    access_token: "token",
    refresh_token: "refresh",
    expires_at: 9999999999,
    user: {
      id: "account",
      email: "test@example.test",
      tenant_id: "north",
      roles: [],
    },
  };
  const seen = [];
  const auth = createAuth({
    store: { read: async () => session, write: () => {} },
    fetch: async (path, options) => {
      assert.equal(options.headers.Authorization, "Bearer token");
      seen.push([path, JSON.parse(options.body)]);
      if (path.endsWith("/begin"))
        return Response.json({ id: "id1", challenge: { type: "public-key" } });
      return new Response(null, { status: 204 });
    },
  });
  const { id, challenge } = await auth.beginPasskeyEnrollment();
  assert.equal(challenge.type, "public-key");
  await auth.completePasskeyEnrollment(id, { proof: "test" });
  assert.deepEqual(seen, [
    ["/auth/passkeys/enroll/begin", {}],
    [
      "/auth/passkeys/enroll/complete",
      { id: "id1", response: { proof: "test" } },
    ],
  ]);
  auth.close();
  const anon = createAuth();
  await assert.rejects(anon.beginPasskeyEnrollment(), (e) => e.status === 401);
  anon.close();
});

test("organization switches serialize with renewals and each other", async (t) => {
  const auth = await login("switch@example.test");
  t.after(() => auth.close());
  const [initial, other, back, refreshed, bearer] = await Promise.all([
    auth.refreshSession(),
    auth.switchOrganization("other"),
    auth.switchOrganization("demo"),
    auth.refreshSession(),
    auth.token(),
  ]);
  assert.deepEqual(
    [initial.user.tenant_id, other.user.tenant_id, back.user.tenant_id],
    ["demo", "other", "demo"],
  );
  assert.equal(
    new Set([initial.refresh_token, other.refresh_token, back.refresh_token])
      .size,
    3,
  );
  assert.equal(refreshed.access_token, back.access_token);
  assert.equal(bearer, back.access_token);
  assert.equal((await auth.user()).tenant_id, "demo");
  await assert.rejects(
    auth.switchOrganization("missing"),
    (e) => e.status === 401,
  );
  assert.equal((await auth.user()).tenant_id, "demo");
});

test("a second tab switches with the first tab's rotated credential", async (t) => {
  const originalWindow = Object.getOwnPropertyDescriptor(globalThis, "window");
  const originalNavigator = Object.getOwnPropertyDescriptor(
    globalThis,
    "navigator",
  );
  let locks = 0,
    queue = Promise.resolve();
  Object.defineProperty(globalThis, "window", {
    configurable: true,
    value: {},
  });
  Object.defineProperty(globalThis, "navigator", {
    configurable: true,
    value: {
      locks: {
        request: (name, task) => {
          assert.equal(name, "forest.auth.shared");
          locks++;
          const p = queue.then(task);
          queue = p.catch(() => {});
          return p;
        },
      },
    },
  });
  t.after(() => {
    if (originalWindow)
      Object.defineProperty(globalThis, "window", originalWindow);
    else delete globalThis.window;
    if (originalNavigator)
      Object.defineProperty(globalThis, "navigator", originalNavigator);
    else delete globalThis.navigator;
  });
  let current = null;
  const store = {
    read: () => current,
    write: (value) => {
      current = value;
    },
  };
  const first = await login("shared@example.test", {
    channel: "shared",
    store,
  });
  const second = createAuth({ baseURL, channel: "shared", store });
  t.after(() => {
    first.close();
    second.close();
  });
  await second.ready();
  const [fresh, switched] = await Promise.all([
    first.refreshSession(),
    second.switchOrganization("other"),
  ]);
  assert.notEqual(fresh.refresh_token, switched.refresh_token);
  assert.equal(current.user.tenant_id, "other");
  assert.equal((await second.user()).tenant_id, "other");
  assert.ok(locks >= 2);
});

test("a direct upload sends the session only to the signing service", async () => {
  const calls = [];
  const files = createStorage({
    baseURL: "https://api.example.test",
    token: "test-session",
    fetch: async (url, init) => {
      calls.push({ url, init });
      if (init.method === "POST")
        return Response.json({
          url: "https://files.example.test/upload?ticket=example",
        });
      return new Response(null, { status: 204 });
    },
  }).bucket("receipts");
  const result = await files.uploadDirect("a/b", "hello", {
    contentType: "text/plain",
  });
  assert.equal(result.size, 5);
  assert.equal(
    calls[0].url,
    "https://api.example.test/storage/sign/receipts/a/b",
  );
  assert.equal(calls[0].init.headers.Authorization, "Bearer test-session");
  assert.equal(JSON.parse(calls[0].init.body).method, "PUT");
  assert.equal(
    calls[1].url,
    "https://files.example.test/upload?ticket=example",
  );
  assert.equal(calls[1].init.headers.Authorization, undefined);
  assert.equal(calls[1].init.credentials, "omit");
  assert.equal(calls[1].init.redirect, "error");
  assert.equal(await calls[1].init.body.text(), "hello");
});
