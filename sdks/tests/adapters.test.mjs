import test from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { renderToString } from "react-dom/server";
import { effectScope } from "vue";
import { createRoot } from "solid-js";
import "@angular/compiler";
import {
  createEnvironmentInjector,
  runInInjectionContext,
} from "@angular/core";
import { build } from "esbuild";
import { createForest, onlineManager } from "@forest/client";
import { schema } from "./forest.generated.ts";
import { useForestQuery } from "@forest/client/react";
import { useForestQuery as useVue } from "@forest/client/vue";
import { createForestQuery } from "@forest/client/solid";
import { injectForestQuery } from "@forest/client/angular";
import { forestQuery } from "@forest/client/svelte";
import { connectMobile } from "@forest/client/mobile";

test("five framework adapters read the same prefetched result and release their observers", async () => {
  const api = createForest({
    schema,
    fetch: async () => Response.json({ items: [{ id: 5 }], has_more: false }),
  });
  await api.orders.prefetch();
  const watch = api.orders.watch();
  function Screen() {
    return String(useForestQuery(watch).data.items[0].id);
  }
  assert.equal(renderToString(React.createElement(Screen)), "5");
  const vue = effectScope();
  const ref = vue.run(() => useVue(watch));
  let last;
  const unsub = forestQuery(watch).subscribe((v) => {
    last = v;
  });
  const injector = createEnvironmentInjector([], null);
  const state = runInInjectionContext(injector, () => injectForestQuery(watch));
  createRoot((dispose) => {
    const solid = createForestQuery(watch);
    for (const r of [ref.value, last, state(), solid()])
      assert.equal(r.data.items[0].id, 5);
    api.queryClient.setQueryData(api.orders.queryOptions().queryKey, {
      items: [{ id: 8 }],
    });
    for (const r of [ref.value, last, state(), solid()])
      assert.equal(r.data.items[0].id, 8);
    dispose();
  });
  vue.stop();
  unsub();
  injector.destroy();
  assert.equal(
    api.queryClient.getQueryCache().getAll()[0].getObserversCount(),
    0,
  );
  api.dispose();
});
test("mobile listeners gate replay and match approved deep links", async () => {
  let network,
    link,
    resumes = 0,
    links = 0,
    stops = 0;
  const dispose = () => stops++;
  const bridge = connectMobile(
    {
      onNetwork(fn) {
        network = fn;
        return dispose;
      },
      onActive() {
        return dispose;
      },
      onDeepLink(fn) {
        link = fn;
        return dispose;
      },
    },
    {
      flush: async () => {
        resumes++;
      },
      redirectURL: "https://app.test/oauth",
      onLink: () => links++,
    },
  );
  network(false);
  await bridge.resume();
  assert.equal(resumes, 0);
  network(true);
  assert.ok(onlineManager.isOnline());
  assert.equal(resumes, 1);
  link("https://other.test/oauth");
  link("https://app.test/oauth/extra");
  link("https://app.test/oauth?code=ok");
  assert.equal(links, 1);
  bridge.dispose();
  assert.equal(stops, 3);
});
test("portable package builds for browsers and workers with no framework or Node polyfills", async () => {
  const result = await build({
    entryPoints: ["bundle/sdk/index.js"],
    bundle: true,
    write: false,
    metafile: true,
    platform: "browser",
    format: "esm",
  });
  const files = Object.keys(result.metafile.inputs);
  assert.ok(files.some((f) => f.includes("query-core")));
  assert.ok(
    !files.some((f) =>
      /node_modules\/(react|vue|@angular|solid-js|svelte)\//.test(f),
    ),
  );
});
