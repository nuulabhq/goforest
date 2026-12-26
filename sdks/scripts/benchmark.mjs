// A reproducible client-only workload. No server or WAN latency is measured.
import assert from "node:assert/strict";
import { build } from "esbuild";
import { gzipSync } from "node:zlib";
import { createForest } from "@forest/client";
import { schema } from "../tests/forest.generated.ts";
const iterations = 1000;
let requests = 0;
const api = createForest({
  schema,
  staleTime: Infinity,
  fetch: async () => {
    requests++;
    return Response.json({
      items: Array.from({ length: 20 }, (_, id) => ({ id, status: "paid" })),
      has_more: false,
      offset: 0,
      limit: 20,
    });
  },
});
const read = () =>
  api.orders.findMany({ where: { status: "paid" }, limit: 20 });
async function measure(label, run) {
  const before = requests;
  const start = performance.now();
  await run();
  console.log(
    JSON.stringify({
      label,
      reads: iterations,
      requests: requests - before,
      elapsedMs: +(performance.now() - start).toFixed(2),
    }),
  );
}
await measure("concurrent cold cache", () =>
  Promise.all(Array.from({ length: iterations }, read)),
);
assert.equal(requests, 1);
await measure("warm cache", async () => {
  for (let i = 0; i < iterations; i++) await read();
});
assert.equal(requests, 1);
await api.invalidate("Order");
await read();
assert.equal(requests, 2);
api.dispose();
for (const entry of ["client", "auth", "realtime", "storage", "sdk"]) {
  const out = await build({
    entryPoints: ["bundle/" + entry + "/index.js"],
    platform: "browser",
    format: "esm",
    write: false,
    minify: true,
    bundle: true,
  });
  console.log(
    JSON.stringify({
      entry,
      gzipBytes: gzipSync(out.outputFiles[0].contents).byteLength,
    }),
  );
}
