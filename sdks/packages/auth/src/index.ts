/** Browser, worker and server-safe Forest sessions. No ambient cookie or
 * localStorage access. Use one client per request on the server. */
export interface User {
  id: string;
  email: string;
  tenant_id: string;
  roles: string[];
}
export interface Session {
  access_token: string;
  refresh_token: string;
  expires_at: number;
  user: User;
}
export interface Device {
  id: string;
  device: string;
  created_at: number;
  current: boolean;
}
type Awaitable<T> = T | Promise<T>;
export interface SessionStore {
  read(): Awaitable<Session | null>;
  write(session: Session | null): Awaitable<void>;
}
export interface AuthOptions {
  baseURL?: string;
  fetch?: typeof fetch;
  /** A private client session, never a server-rendered page property. */
  session?: Session | null;
  /** Optional application-owned secure store, e.g. platform Keychain. */
  store?: SessionStore;
  /** Opt into tab invalidation and browser refresh coordination. */
  channel?: string;
  refreshBefore?: number;
}
export interface ProviderFlow<T = unknown> {
  provider: string;
  input?: unknown;
  /** Verify the redirect origin/state or invoke a platform credential API.
   * Submit the resulting provider credential to the server for verification. */
  authorize: (challenge: T) => Awaitable<unknown>;
  factor?: string;
}
export class AuthError extends Error {
  constructor(
    public status: number,
    message = "Authentication request failed",
  ) {
    super(message);
    this.name = "AuthError";
  }
}
function checked(value: Session): Session {
  if (
    !value ||
    typeof value.access_token !== "string" ||
    !value.access_token ||
    typeof value.refresh_token !== "string" ||
    !value.refresh_token ||
    !Number.isFinite(value.expires_at) ||
    !value.user ||
    typeof value.user.id !== "string" ||
    !value.user.id ||
    typeof value.user.tenant_id !== "string" ||
    !Array.isArray(value.user.roles)
  ) {
    throw new AuthError(0, "Invalid Forest session");
  }
  return value;
}
function providerName(provider: string) {
  if (!/^[A-Za-z0-9_-]{1,100}$/.test(provider))
    throw new TypeError("Invalid provider");
  return provider;
}
export function createAuth(options: AuthOptions = {}) {
  const base = (options.baseURL ?? "").replace(/\/+$/, "") + "/auth";
  const transport = options.fetch ?? globalThis.fetch?.bind(globalThis);
  const listeners = new Set<(session: Session | null) => void>();
  let session = options.session ? checked(options.session) : null;
  let generation = 0,
    closed = false;
  let rotation: Promise<Session> | undefined;
  let mutation: Promise<void> = Promise.resolve();
  const channel =
    options.channel &&
    typeof window !== "undefined" &&
    typeof BroadcastChannel !== "undefined"
      ? new BroadcastChannel("forest.auth." + options.channel)
      : undefined;
  const current = () => session;
  function notify() {
    for (const listen of [...listeners]) listen(session);
  }
  const ready =
    options.store && options.session === undefined
      ? Promise.resolve(options.store.read()).then((s) => {
          if (generation === 0 && !closed && s) {
            session = checked(s);
            notify();
          }
        })
      : Promise.resolve();
  // Listener-only apps can observe a failed restore through ready() or token().
  void ready.catch(() => {});
  function assertActive() {
    if (closed) throw new AuthError(0, "Forest auth client closed");
  }
  async function request<T>(
    path: string,
    body?: unknown,
    bearer?: string,
    method?: string,
  ): Promise<T> {
    assertActive();
    const response = await transport(base + path, {
      method: method ?? (body === undefined ? "GET" : "POST"),
      headers: {
        Accept: "application/json",
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
        ...(bearer ? { Authorization: "Bearer " + bearer } : {}),
      },
      body: JSON.stringify(body),
      credentials: "omit",
      redirect: "error",
      cache: "no-store",
    });
    if (!response.ok) throw new AuthError(response.status);
    return response.status === 204
      ? (undefined as T)
      : ((await response.json()) as T);
  }
  async function publish(next: Session | null, announce = true) {
    assertActive();
    session = next ? checked(next) : null;
    generation++;
    const snapshot = session;
    const write = mutation.then(() => options.store?.write(snapshot));
    mutation = write.catch(() => {});
    notify();
    await write;
    // Send a change signal only. Credentials stay inside the selected store.
    if (announce) channel?.postMessage(next ? "changed" : "clear");
  }
  async function update(promise: Promise<Session>) {
    const expected = generation;
    const next = checked(await promise);
    if (expected !== generation)
      throw new AuthError(0, "Session changed during request");
    await publish(next);
    return next;
  }
  async function withRefreshLock<T>(task: () => Promise<T>): Promise<T> {
    if (channel && typeof navigator !== "undefined" && navigator.locks)
      return await navigator.locks.request(channel.name, task);
    return task();
  }
  if (channel)
    channel.onmessage = () => {
      // A signal can arrive after another rotation. Read the latest store value
      // under the same browser lock instead of replaying the older notification.
      void withRefreshLock(async () => {
        if (closed) return;
        const expected = generation;
        let next: Session | null = null;
        try {
          await mutation;
          const stored = await options.store?.read();
          if (stored) next = checked(stored);
        } catch {
          // Failed restores leave this tab signed out.
        }
        if (
          closed ||
          generation !== expected ||
          session?.refresh_token === next?.refresh_token
        )
          return;
        session = next;
        generation++;
        notify();
      }).catch(() => {});
    };
  async function rotate(tenant?: string): Promise<Session> {
    assertActive();
    if (!session) throw new AuthError(401, "Sign in to renew the session");
    let expected = session;
    return withRefreshLock(async () => {
      if (options.store && channel) {
        await mutation;
        const latest = await options.store.read();
        if (
          !latest ||
          latest.user.id !== expected.user.id ||
          latest.user.tenant_id !== expected.user.tenant_id
        ) {
          // Another tab signed out or switched scope. Do not overwrite its store.
          if (session === expected) {
            session = null;
            generation++;
            notify();
          }
          throw new AuthError(401, "Stored account changed");
        }
        if (latest.refresh_token !== expected.refresh_token) {
          if (expected === session) {
            session = checked(latest);
            generation++;
            notify();
          }
          if (session?.refresh_token !== latest.refresh_token)
            throw new AuthError(401, "Session invalidated");
          expected = session;
          if (tenant === undefined) return session;
        }
      }
      if (session !== expected) throw new AuthError(401, "Stale session");
      try {
        return await update(
          request<Session>(tenant === undefined ? "/refresh" : "/switch", {
            refresh_token: expected.refresh_token,
            tenant_id: tenant,
          }),
        );
      } catch (error) {
        // A denied organization switch leaves the current membership usable.
        if (
          tenant === undefined &&
          error instanceof AuthError &&
          error.status === 401 &&
          expected === session &&
          !closed
        )
          await publish(null);
        throw error;
      }
    });
  }
  // Every successful switch already yields a fresh credential. Concurrent
  // renewals join it. Distinct switches consume the token in sequence.
  function enqueueRotation(tenant?: string): Promise<Session> {
    const previous = rotation;
    if (tenant === undefined && previous) return previous;
    const work = previous
      ? previous.then((latest) => {
          if (session !== latest)
            throw new AuthError(0, "Session changed before switch");
          return rotate(tenant);
        })
      : rotate(tenant);
    const pending = work.finally(() => {
      if (rotation === pending) rotation = undefined;
    });
    rotation = pending;
    return pending;
  }
  async function refreshSession() {
    await ready;
    return enqueueRotation();
  }
  async function token(): Promise<string | null> {
    await ready;
    assertActive();
    if (!session) return null;
    if (
      rotation ||
      session.expires_at <= Date.now() / 1000 + (options.refreshBefore ?? 30)
    ) {
      const next = await enqueueRotation();
      if (session !== next)
        throw new AuthError(0, "Session changed during request");
      return next.access_token;
    }
    return session.access_token;
  }
  async function authenticated<T>(
    path: string,
    body?: unknown,
    method?: string,
  ) {
    const bearer = await token();
    if (!bearer) throw new AuthError(401, "Sign in first");
    return request<T>(path, body, bearer, method);
  }
  async function signOut() {
    await ready.catch(() => {});
    const old = session;
    // Revoke even if the secure-store write fails.
    try {
      await publish(null);
    } finally {
      if (old) await request("/sign-out", { refresh_token: old.refresh_token });
    }
  }
  async function begin<T = unknown>(provider: string, input: unknown = {}) {
    return request<{ id: string; challenge: T }>(
      "/providers/" + providerName(provider) + "/begin",
      input,
    );
  }
  async function complete(
    provider: string,
    id: string,
    response: unknown,
    factor?: string,
  ) {
    await ready;
    return update(
      request<Session>("/providers/" + providerName(provider) + "/complete", {
        id,
        response,
        factor,
      }),
    );
  }
  async function flow<T = unknown>(opts: ProviderFlow<T>) {
    await ready;
    const expected = generation;
    const { id, challenge } = await begin<T>(opts.provider, opts.input);
    const response = await opts.authorize(challenge);
    if (generation !== expected)
      throw new AuthError(0, "Session changed during provider login");
    return complete(opts.provider, id, response, opts.factor);
  }
  return {
    ready: () => ready,
    getSession: current,
    token,
    refreshSession,
    signOut,
    user: () => authenticated<User>("/user"),
    signUp: (credentials: { email: string; password: string }) =>
      request<{ sent: boolean }>("/sign-up", credentials),
    verifyEmail: (token: string) =>
      request<{ verified: boolean }>("/verify-email", { token }),
    forgotPassword: (email: string) =>
      request<{ sent: boolean }>("/forgot-password", { email }),
    resetPassword: async (token: string, newPassword: string) => {
      const result = await request<{ reset: boolean }>("/reset-password", {
        token,
        password: newPassword,
      });
      await publish(null);
      return result;
    },
    signIn: async (credentials: {
      email: string;
      password: string;
      factor?: string;
    }) => {
      await ready;
      return update(request<Session>("/sign-in", credentials));
    },
    signInAnonymously: async () => {
      await ready;
      return update(request<Session>("/anonymous", {}));
    },
    sendMagicLink: (email: string) =>
      request<{ sent: boolean }>("/magic", { email }),
    verifyMagicLink: async (token: string, factor?: string) => {
      await ready;
      return update(request<Session>("/verify", { token, factor }));
    },
    begin,
    complete,
    beginPasskeyEnrollment: <T = unknown>() =>
      authenticated<{ id: string; challenge: T }>("/passkeys/enroll/begin", {}),
    completePasskeyEnrollment: (id: string, response: unknown) =>
      authenticated<unknown>("/passkeys/enroll/complete", { id, response }),
    signInWithOAuth: flow,
    signInWithSSO: flow,
    signInWithPasskey: flow,
    switchOrganization: async (tenant_id: string) => {
      await ready;
      return enqueueRotation(tenant_id);
    },
    hasRole: (role: string) => !!session?.user.roles.includes(role),
    devices: () => authenticated<Device[]>("/devices"),
    revokeDevice: async (id: string) => {
      if (!/^[a-z0-9]+$/i.test(id)) throw new TypeError("Invalid device ID");
      await authenticated<void>("/devices/" + id, undefined, "DELETE");
      // authenticated() may have renewed this same device while sending.
      if (session?.access_token.startsWith("fs_" + id + "."))
        await publish(null);
    },
    registerPush: (platform: string, token: string) =>
      authenticated<{ registered: boolean }>("/push", { platform, token }),
    onChange: (listener: (session: Session | null) => void) => {
      assertActive();
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    close() {
      closed = true;
      generation++;
      session = null;
      listeners.clear();
      channel?.close();
    },
  };
}
export type AuthClient = ReturnType<typeof createAuth>;
