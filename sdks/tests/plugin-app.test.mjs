import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import {
  existsSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import test from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";
import { createForest, createPlugin } from "../bundle/sdk/index.js";

test(
  "installed plugin serves generated SDK actions without mounting or migrating its database",
  { timeout: 180000 },
  async (t) => {
    const root = fileURLToPath(new URL("../../", import.meta.url));
    const dir = mkdtempSync(join(tmpdir(), "forest-plugin-app-"));
    const park = join(dir, "park");
    const registry = join(dir, "registry");
    const installed = join(park, "internal/forestplugins/acme/trails");
    const ext = process.platform === "win32" ? ".exe" : "";
    const cli = join(dir, "forest" + ext);
    const server = join(dir, "server" + ext);
    const env = {
      ...process.env,
      GOWORK: "off",
      FOREST_REDIS_ADDR: "",
      DATABASE_URL: join(park, "trails.db"),
      PORT: "0",
    };
    let app;
    t.after(async () => {
      if (app?.exitCode === null && app.signalCode === null) {
        app.kill();
        await once(app, "exit");
      }
      rmSync(dir, { recursive: true, force: true });
    });
    const run = (file, args, cwd = dir) =>
      execFileSync(file, args, { cwd, env, encoding: "utf8" });
    run("go", ["build", "-o", cli, "./cmd/forest"], root);
    const generate = [
      "plugin",
      "new",
      "acme/trails",
      "--features",
      "rest,ai,mcp,sdk,graphql",
      "--database",
      "sqlite",
      "--forest-dir",
      root,
    ];
    run(cli, [...generate, "--dry-run"]);
    assert.equal(existsSync(join(dir, "trails")), false);
    run(cli, generate);
    run(cli, ["plugin", "publish", "trails", "--registry", registry]);
    run(cli, ["new", "park", "--forest-dir", root]);
    const add = ["plugin", "add", "acme/trails", "--registry", registry];
    const preview = JSON.parse(run(cli, [...add, "--dry-run", "--json"], park));
    assert.equal(preview.applied, false);
    assert.match(preview.migration_sql["migrations/001.sql"], /CREATE TABLE/);
    assert.equal(existsSync(installed), false);
    run(cli, [...add, "--digest", preview.digest], park);

    const sdk = (name) => import(pathToFileURL(join(installed, "sdk", name)));
    const { plugin } = await sdk("actions.ts");
    const { schema } = await sdk("forest.generated.ts");
    assert.equal(plugin.id, "acme/trails");
    assert.equal(schema.models.Collection.relations.items.model, "Item");

    // Restrict the disposable starter to loopback and let the OS assign a port.
    const main = join(park, "main.go");
    const source = readFileSync(main, "utf8");
    const listen = "app.ListenContext(ctx, addr)";
    assert.ok(source.includes(listen));
    writeFileSync(
      main,
      source.replace(listen, 'app.ListenContext(ctx, "127.0.0.1"+addr)'),
    );
    run("go", ["mod", "tidy"], park);
    run("go", ["build", "-o", server, "."], park);
    app = spawn(server, [], {
      cwd: park,
      env,
      stdio: ["ignore", "ignore", "pipe"],
    });
    const lines = createInterface({ input: app.stderr });
    const [line] = await once(lines, "line", {
      signal: AbortSignal.timeout(15000),
    });
    const address = line.match(/127\.0\.0\.1:\d+/)?.[0];
    assert.ok(address, line);
    const baseURL = "http://" + address + "/api";
    const input = { name: "Timber" };
    const expected = { message: "Hello, Timber!" };
    const standalone = createPlugin(plugin, { baseURL });
    assert.deepEqual(await standalone.lookup(input), expected);
    const api = createForest({ schema, baseURL });
    try {
      assert.deepEqual(await api.plugin(plugin).lookup(input), expected);
    } finally {
      api.dispose();
    }
    const rejected = await fetch(baseURL + plugin.actions.lookup.path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name: 42 }),
    });
    assert.equal(rejected.status, 400);
    const collection = await fetch(
      baseURL + "/plugins/acme/trails/api/" + schema.models.Collection.table,
    );
    assert.equal(collection.status, 404);
    assert.equal(existsSync(env.DATABASE_URL), false);
    assert.equal(existsSync(join(park, "forest.db")), false);
  },
);
