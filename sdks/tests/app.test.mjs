// Generate a real service from the manual's example. No network providers,
// pre-existing application, database or bearer tokens are required.
import test from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, copyFileSync, readFileSync, rmSync } from "node:fs";
import { once } from "node:events";
import { execFileSync, spawn } from "node:child_process";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { tmpdir } from "node:os";
import { createServer } from "node:net";
import { setTimeout as delay } from "node:timers/promises";
import { randomUUID } from "node:crypto";
import { createForest } from "../bundle/sdk/index.js";
import { schema } from "./forest.generated.ts";

async function openPort() {
  const listener = createServer().listen(0, "127.0.0.1");
  await once(listener, "listening");
  const port = listener.address().port;
  listener.close();
  await once(listener, "close");
  return port;
}

test(
  "generated shop signs in, enforces roles, serves the two protocols and revokes access",
  { timeout: 180000 },
  async (t) => {
    const root = fileURLToPath(new URL("../../", import.meta.url));
    const cwd = mkdtempSync(join(tmpdir(), "forest-sdk-test-"));
    t.after(() => rmSync(cwd, { force: true, recursive: true }));
    const ext = process.platform === "win32" ? ".exe" : "";
    const cli = join(cwd, "forest-cli" + ext),
      server = join(cwd, "shop" + ext);
    const addr = "127.0.0.1:" + (await openPort());
    const url = "http://" + addr;
    const email = "admin@example.test",
      password = randomUUID();
    const env = {
      ...process.env,
      DATABASE_URL: join(cwd, "shop.db"),
      FOREST_ADDR: addr,
      FOREST_SDK_SERVICES: "1",
      FOREST_SDK_EMAIL: email,
      FOREST_SDK_ROLES: "admin",
      FOREST_TENANT_ID: "one",
      FOREST_IDEMPOTENCY: "memory",
      FOREST_API_TOKEN: "",
    };
    const run = (file, args, opts = {}) =>
      execFileSync(file, args, { cwd, env, encoding: "utf8", ...opts });
    run("go", ["build", "-o", cli, "./cmd/forest"], { cwd: root });
    copyFileSync(
      new URL("./shop.yaml", import.meta.url),
      join(cwd, "forest.yaml"),
    );
    const args = ["generate", "sdk", "--all", "--forest-dir", root];
    run(cli, [...args, "--dry-run"]);
    run(cli, [...args, "--verify"]);
    run(cli, ["sdk", "validate", "--forest-dir", root]);
    assert.equal(
      readFileSync(join(cwd, "sdk/forest.generated.ts"), "utf8"),
      readFileSync(new URL("./forest.generated.ts", import.meta.url), "utf8"),
    );
    env.FOREST_SDK_PASSWORD_HASH = run(cli, ["sdk", "password-hash"], {
      input: password + "\n",
    }).trim();
    assert.ok(
      env.FOREST_SDK_PASSWORD_HASH &&
        !env.FOREST_SDK_PASSWORD_HASH.includes(password),
    );
    run("go", ["run", "./cmd/forestmigrate", "up", "--confirm"]);
    run("go", ["build", "-o", server, "./cmd/forestapp"]);
    const app = spawn(server, [], {
      cwd,
      env,
      stdio: ["ignore", "ignore", "inherit"],
    });
    t.after(async () => {
      if (app.exitCode === null && app.signalCode === null) {
        app.kill();
        await once(app, "exit");
      }
    });
    for (let i = 0; i < 100; i++) {
      try {
        await fetch(url + "/health");
        break;
      } catch (e) {
        if (app.exitCode !== null || i === 99) throw e;
        await delay(50);
      }
    }
    for (const transport of ["rest", "graphql"])
      await t.test(transport, async () => {
        const api = createForest({ url, schema, transport });
        try {
          await assert.rejects(api.orders.findMany());
          await assert.rejects(api.auth.signIn({ email, password: "wrong" }), {
            status: 401,
          });
          const login = await api.auth.signIn({ email, password });
          assert.equal(api.auth.hasRole("admin"), true);
          assert.equal((await api.auth.user()).tenant_id, "one");
          const [first, second] = await Promise.all([
            api.auth.refreshSession(),
            api.auth.refreshSession(),
          ]);
          assert.equal(first.access_token === second.access_token, true);
          assert.notEqual(first.access_token === login.access_token, true);
          assert.equal((await api.auth.devices()).length, 1);
          const person = await api.customers.create({ email, name: "Ada" });
          const input = {
            customer_id: person.id,
            total: "9.95",
            status: "paid",
          };
          const idempotencyKey = randomUUID();
          const order = await api.orders.create(input, { idempotencyKey });
          assert.equal(
            (await api.orders.create(input, { idempotencyKey })).id,
            order.id,
          );
          const order2 = await api.orders.create(input);
          const filter = {
            limit: 1,
            include: { customer: true },
            where: { status: { in: ["paid"] } },
            orderBy: { id: "asc" },
          };
          const page = await api.orders.findMany(filter);
          assert.equal(page.items[0].customer.email, email);
          assert.ok(page.next_cursor);
          assert.equal(
            (await api.orders.findMany({ ...filter, cursor: page.next_cursor }))
              .items[0].id,
            order2.id,
          );
          const pages = await api.queryClient.fetchInfiniteQuery({
            ...api.orders.infiniteQueryOptions(filter),
            pages: 2,
          });
          assert.equal(pages.pages[1].items[0].id, order2.id);
          assert.equal(
            (await api.customers.relations.orders(person.id)).items.length,
            2,
          );
          assert.equal(
            (await api.orders.relations.customer(order.id)).name,
            "Ada",
          );
          await api.orders.update(order.id, { status: "shipped" });
          assert.equal((await api.orders.get(order.id)).status, "shipped");
          await api.orders.delete(order.id);
          await api.orders.delete(order2.id);
          await api.customers.delete(person.id);
          assert.ok(api.snapshot().state.queries.length);
          const privateState = api.snapshot();
          await api.auth.signOut();
          assert.equal(api.hydrate(privateState), false);
          assert.equal(api.queryClient.getQueryCache().getAll().length, 0);
          assert.equal(
            (
              await fetch(url + "/auth/user", {
                headers: { Authorization: "Bearer " + first.access_token },
              })
            ).status,
            401,
          );
          await assert.rejects(api.orders.findMany(filter));
        } finally {
          api.dispose();
        }
      });
  },
);
