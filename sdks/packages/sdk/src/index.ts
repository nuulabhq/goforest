import {
  createPlugin,
  type PluginContract,
  type PluginClient,
} from "./plugins.js";
export * from "./plugins.js";
import { createForest as createClient, mergeSignal } from "@forest/client";
import type { ClientOptions, Schema, Forest } from "@forest/client";
import { createAuth, type AuthOptions, type Session } from "@forest/auth";
import { createRealtime, type RealtimeOptions } from "@forest/realtime";
import { createStorage, type StorageOptions } from "@forest/storage";

export * from "@forest/client";
export * from "@forest/auth";
export * from "@forest/realtime";
export * from "@forest/storage";

export interface SDKOptions<D extends Schema> extends Omit<
  ClientOptions<D>,
  "realtime"
> {
  auth?: Omit<AuthOptions, "baseURL" | "fetch">;
  realtime?: Omit<RealtimeOptions, "baseURL" | "fetch" | "token">;
  storage?: Omit<StorageOptions, "baseURL" | "fetch" | "token">;
}

export type SDK<D extends Schema> = Forest<D> & {
  plugin<const C extends PluginContract>(contract: C): PluginClient<C>;
  auth: ReturnType<typeof createAuth>;
  realtime: ReturnType<typeof createRealtime>;
  storage: ReturnType<typeof createStorage>;
};

function partition(session: Session | null) {
  if (!session) return "public";
  const { id, tenant_id, roles } = session.user;
  return JSON.stringify([id, tenant_id, [...roles].sort()]);
}

// One object per browser app, or per server request. A caller-provided token
// has an external lifecycle. Its owner must update the scope on identity change.
export function createForest<const D extends Schema>(
  opts: SDKOptions<D>,
): SDK<D> {
  if (
    (opts.token || (opts.credentials && opts.credentials !== "omit")) &&
    !opts.scope
  )
    throw new Error("Set scope for externally managed sessions");
  if (opts.token && opts.auth)
    throw new Error("Choose a managed session or an external token");
  const common = { baseURL: opts.url ?? opts.baseURL, fetch: opts.fetch };
  const auth = createAuth({ ...opts.auth, ...common });
  const token = opts.token ?? auth.token;
  const realtime = createRealtime({ ...opts.realtime, ...common, token });
  const scoped = (session: Session | null) =>
    opts.token
      ? opts.scope!
      : JSON.stringify([opts.scope ?? "", partition(session)]);
  const client = createClient({
    ...opts,
    scope: scoped(auth.getSession()),
    token,
    realtime,
  });
  // Keep handles and all transfer steps, including signed PUTs, bound to
  // the user who opened the bucket. A refresh within that scope is fine.
  const storage = {
    bucket(name: string) {
      const account = client.signal;
      const fetcher = opts.fetch ?? globalThis.fetch.bind(globalThis);
      return createStorage({
        ...opts.storage,
        ...common,
        token,
        fetch: async (input, init) => {
          if (account.aborted) throw new Error("Storage session changed");
          const { signal, close } = mergeSignal(account, init?.signal);
          try {
            if (signal.aborted) throw signal.reason;
            const response = await fetcher(input, { ...init, signal });
            if (signal.aborted) throw signal.reason;
            return response;
          } finally {
            close();
          }
        },
      }).bucket(name);
    },
  };
  const onChange = client.setScope;
  client.setScope = (next: string) => {
    if (next === client.scope) return;
    onChange(next);
    realtime.reset();
  };
  const stop = auth.onChange((session) => {
    if (!opts.token) client.setScope(scoped(session));
  });
  const destroy = client.dispose;
  client.dispose = () => {
    stop();
    destroy();
    realtime.close();
    auth.close();
  };
  function plugin<const C extends PluginContract>(contract: C) {
    return createPlugin(contract, {
      ...common,
      credentials: opts.credentials,
      token,
      signal: client.signal,
    });
  }
  return Object.assign(client, { auth, realtime, storage, plugin });
}
