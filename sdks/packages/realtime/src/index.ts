export type RealtimeEvent = {
  id: string;
  event: "invalidate" | "reset" | "broadcast" | "presence" | "typing";
  model?: string;
  action?: string;
  channel?: string;
  data?: { sender: string; payload: unknown };
};
type Listener = (event: RealtimeEvent) => void;
type Credential = string | null | undefined;
export type RealtimeState =
  "idle" | "connecting" | "connected" | "retrying" | "paused" | "closed";
export interface RealtimeOptions {
  baseURL?: string;
  fetch?: typeof fetch;
  token?: string | (() => Credential | Promise<Credential>);
  transport?: "sse" | "websocket" | "poll";
  /** Use a custom constructor in environments without a global WebSocket. */
  webSocket?: (url: string) => WebSocket;
  pollInterval?: number;
  retryDelay?: (failure: number) => number;
  onError?: (error: unknown) => void;
  onState?: (state: RealtimeState) => void;
}
export class RealtimeError extends Error {
  constructor(public status: number) {
    super("Realtime request failed (" + status + ")");
    this.name = "RealtimeError";
  }
}
function checkChannel(name: string) {
  if (!/^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$/.test(name))
    throw new TypeError("Invalid channel");
  return name;
}
function delay(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve) => {
    if (signal.aborted) return resolve();
    const finish = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", finish);
      resolve();
    };
    const timer = setTimeout(finish, ms);
    signal.addEventListener("abort", finish, { once: true });
  });
}

// One connection carries all change notifications and subscribed channels.
// No work starts until subscribe() or listen() is called.
export function createRealtime(options: RealtimeOptions = {}) {
  const path = (options.baseURL ?? "").replace(/\/+$/, "") + "/realtime";
  const transport = options.fetch ?? globalThis.fetch?.bind(globalThis);
  const listeners = new Set<Listener>();
  const rooms = new Map<string, Set<Listener>>();
  let active: AbortController | undefined;
  let scope = new AbortController();
  let cursor = "",
    closed = false,
    paused = false,
    queued = false;
  let state: RealtimeState = "idle";
  const set = (next: RealtimeState) => {
    if (next !== state) {
      state = next;
      options.onState?.(state);
    }
  };
  const roomQuery = () => {
    const q = new URLSearchParams();
    for (const name of rooms.keys()) q.append("channel", name);
    if (cursor) q.set("since", cursor);
    return q;
  };
  function emit(event: RealtimeEvent) {
    if (
      !event?.id ||
      !event.event ||
      typeof event.id !== "string" ||
      event.id === cursor
    )
      return;
    cursor = event.id;
    const targets = event.channel ? rooms.get(event.channel) : listeners;
    for (const listener of [...(targets ?? [])])
      try {
        listener(event);
      } catch (e) {
        options.onError?.(e);
      }
  }
  async function request(
    suffix: string,
    optionsBody?: unknown,
    signal?: AbortSignal,
  ) {
    const token =
      typeof options.token === "function"
        ? await options.token()
        : options.token;
    if (closed || signal?.aborted) throw new Error("Connection closed");
    const response = await transport(path + suffix, {
      signal,
      method: optionsBody === undefined ? "GET" : "POST",
      credentials: "omit",
      redirect: "error",
      cache: "no-store",
      headers: {
        ...(token ? { Authorization: "Bearer " + token } : {}),
        ...(optionsBody !== undefined
          ? { "Content-Type": "application/json" }
          : {}),
      },
      body: JSON.stringify(optionsBody),
    });
    if (!response.ok) throw new RealtimeError(response.status);
    return response;
  }
  async function receiveSSE(signal: AbortSignal) {
    const response = await request("?" + roomQuery(), undefined, signal);
    if (!response.body?.getReader) {
      await response.body?.cancel?.();
      return false;
    }
    const reader = response.body.getReader(),
      decoder = new TextDecoder();
    let buf = "";
    const cancel = () => {
      void reader.cancel().catch(() => {});
    };
    signal.addEventListener("abort", cancel, { once: true });
    try {
      if (signal.aborted) {
        cancel();
        return true;
      }
      set("connected");
      while (!signal.aborted) {
        const { done, value } = await reader.read();
        if (signal.aborted || done) break;
        buf += decoder.decode(value, { stream: true });
        buf = buf.replace(/\r\n/g, "\n");
        for (
          let end = buf.indexOf("\n\n");
          end >= 0;
          end = buf.indexOf("\n\n")
        ) {
          const frame = buf.slice(0, end);
          buf = buf.slice(end + 2);
          const data = frame
            .split("\n")
            .filter((line) => line.startsWith("data:"))
            .map((line) => line.slice(5).trimStart())
            .join("\n");
          if (data && !signal.aborted) emit(JSON.parse(data));
        }
        if (buf.length > 1 << 20) throw new Error("Realtime frame too large");
      }
      return true;
    } finally {
      signal.removeEventListener("abort", cancel);
      await reader.cancel().catch(() => {});
      reader.releaseLock();
    }
  }
  async function receiveSocket(signal: AbortSignal) {
    const query = roomQuery();
    const { ticket } = (await (
      await request("/ticket?" + query, {}, signal)
    ).json()) as { ticket: string };
    if (signal.aborted) return;
    const url = new URL(path + "/socket", globalThis.location?.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    query.set("ticket", ticket);
    url.search = query.toString();
    const ws = options.webSocket?.(url.href) ?? new WebSocket(url.href);
    await new Promise<void>((resolve, reject) => {
      function finish(error?: unknown) {
        signal.removeEventListener("abort", stop);
        ws.onmessage = null;
        ws.onclose = null;
        ws.onopen = null;
        ws.onerror = null;
        if (ws.readyState < 2) ws.close();
        if (error) reject(error);
        else resolve();
      }
      function stop() {
        finish();
      }
      signal.addEventListener("abort", stop, { once: true });
      ws.onopen = () => {
        if (!signal.aborted) set("connected");
      };
      ws.onclose = () => finish();
      ws.onerror = () => finish(new Error("Socket connection failed"));
      ws.onmessage = (msg) => {
        try {
          if (!signal.aborted) emit(JSON.parse(String(msg.data)));
        } catch (error) {
          finish(error);
        }
      };
    });
  }
  async function poll(signal: AbortSignal) {
    while (!signal.aborted) {
      const response = await request("/poll?" + roomQuery(), undefined, signal);
      const events = (await response.json()) as RealtimeEvent[];
      if (signal.aborted) return;
      set("connected");
      for (const event of events) if (!signal.aborted) emit(event);
      if (!signal.aborted)
        cursor = response.headers.get("Forest-Cursor") || cursor;
      await delay(Math.max(100, options.pollInterval ?? 3000), signal);
    }
  }
  async function run(controller: AbortController) {
    const { signal } = controller;
    let failures = 0;
    while (!signal.aborted) {
      set("connecting");
      const start = Date.now();
      try {
        if (options.transport === "websocket") await receiveSocket(signal);
        else if (options.transport === "poll" || !(await receiveSSE(signal)))
          await poll(signal);
      } catch (err) {
        if (!signal.aborted) options.onError?.(err);
      }
      if (signal.aborted) break;
      failures = Date.now() - start > 30000 ? 1 : failures + 1;
      set("retrying");
      const backoff =
        options.retryDelay?.(failures) ??
        (Math.random() + 0.5) *
          Math.min(30000, 500 * 2 ** Math.min(failures - 1, 6));
      await delay(Math.max(100, backoff), signal);
    }
  }
  function reconnect(clear = false) {
    active?.abort();
    active = undefined;
    if (clear) cursor = "";
    if (queued) return;
    queued = true;
    queueMicrotask(() => {
      queued = false;
      if (closed) return;
      if (paused) return set("paused");
      if (!listeners.size && !rooms.size) return set("idle");
      const c = (active = new AbortController());
      void run(c).catch((e) => {
        if (!c.signal.aborted) options.onError?.(e);
      });
    });
  }
  function subscribe(fn: Listener) {
    if (closed) throw new Error("Realtime client closed");
    const callback: Listener = (event) => fn(event);
    listeners.add(callback);
    if (!active) reconnect();
    return () => {
      listeners.delete(callback);
      if (!listeners.size && !rooms.size) reconnect();
    };
  }
  function channel(name: string) {
    checkChannel(name);
    const { signal } = scope;
    function listen(fn: Listener) {
      if (closed) throw new Error("Realtime client closed");
      if (signal.aborted) throw new Error("Realtime session changed");
      let members = rooms.get(name);
      if (!members) {
        if (rooms.size >= 32) throw new Error("Too many realtime channels");
        members = new Set();
        rooms.set(name, members);
        reconnect(true);
      }
      const callback: Listener = (event) => fn(event);
      members.add(callback);
      return () => {
        members.delete(callback);
        if (!members.size && rooms.get(name) === members) {
          rooms.delete(name);
          reconnect(true);
        }
      };
    }
    async function send(
      event: "broadcast" | "presence" | "typing",
      data: unknown,
    ) {
      if (signal.aborted) throw new Error("Realtime session changed");
      await (
        await request("/send", { channel: name, event, data }, signal)
      ).json();
    }
    return {
      listen,
      broadcast: (data: unknown) => send("broadcast", data),
      typing: (active = true) => send("typing", active),
      presence: (data: unknown) => send("presence", data),
    };
  }
  return {
    subscribe,
    channel,
    reset() {
      if (closed) return;
      scope.abort();
      scope = new AbortController();
      rooms.clear();
      reconnect(true);
    },
    state: () => state,
    setOnline(online: boolean) {
      if (paused === online) {
        paused = !online;
        reconnect();
      }
    },
    close() {
      closed = true;
      listeners.clear();
      rooms.clear();
      scope.abort();
      active?.abort();
      active = undefined;
      set("closed");
    },
  };
}
export type RealtimeClient = ReturnType<typeof createRealtime>;
