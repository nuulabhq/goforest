import { ForestError, mergeSignal, type Token } from "@forest/client";

type Field = {
  type: "string" | "number" | "integer" | "boolean";
  optional?: boolean;
  description?: string;
};
type Fields = Record<string, Field>;
type Value<F extends Field> = F["type"] extends "string"
  ? string
  : F["type"] extends "boolean"
    ? boolean
    : number;
type Shape<F extends Fields> = {
  [K in keyof F as F[K]["optional"] extends true ? never : K]: Value<F[K]>;
} & {
  [K in keyof F as F[K]["optional"] extends true ? K : never]?: Value<F[K]>;
};

export interface PluginContract {
  schema_version: 1;
  id: string;
  version: string;
  actions: Record<
    string,
    {
      method: "POST";
      path: string;
      description: string;
      input: Fields;
      output: Fields;
      read_only: boolean;
      permission?: string;
      approval?: boolean;
    }
  >;
}
export type PluginClient<D extends PluginContract> = {
  [K in keyof D["actions"]]: (
    input: Shape<D["actions"][K]["input"]>,
    options?: { signal?: AbortSignal },
  ) => Promise<Shape<D["actions"][K]["output"]>>;
};
export interface PluginOptions {
  baseURL?: string;
  fetch?: typeof fetch;
  token?: Token;
  credentials?: RequestCredentials;
  signal?: AbortSignal;
}

const reserved = new Set(["then", "constructor", "prototype"]);
const identifier = /^[a-z][A-Za-z0-9_]{0,47}$/;
const release = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/;

function isRecord(value: unknown) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

// Validate both directions before sending any request. An invalid output
// contract should never be discovered after running a mutation.
function snapshot(fields: Fields): Fields {
  if (!isRecord(fields) || Object.keys(fields).length > 128)
    throw new TypeError("Invalid plugin fields");
  const copy: Fields = Object.create(null);
  for (const [name, field] of Object.entries(fields)) {
    const { type, optional, description } = field;
    if (
      !/^[A-Za-z][A-Za-z0-9_]{0,63}$/.test(name) ||
      reserved.has(name) ||
      !["string", "boolean", "number", "integer"].includes(type) ||
      (optional !== undefined && typeof optional !== "boolean") ||
      (description !== undefined && typeof description !== "string")
    )
      throw new TypeError("Invalid plugin field definition " + name);
    copy[name] = { type, optional };
  }
  return copy;
}

function check(fields: Fields, value: unknown) {
  if (!isRecord(value)) throw new TypeError("Expected a plugin record");
  const record = value as Record<string, unknown>;
  const clean: Record<string, unknown> = Object.create(null);
  for (const k of Object.keys(record))
    if (!Object.hasOwn(fields, k))
      throw new TypeError("Unexpected plugin field " + k);
  for (const [k, field] of Object.entries(fields)) {
    const v = Object.hasOwn(record, k) ? record[k] : undefined;
    if (v === undefined && field.optional) continue;
    const ok =
      field.type === "integer"
        ? Number.isSafeInteger(v)
        : field.type === "number"
          ? Number.isFinite(v)
          : (field.type === "string" || field.type === "boolean") &&
            typeof v === field.type;
    if (!ok) throw new TypeError("Invalid plugin field " + k);
    clean[k] = v;
  }
  return clean;
}

// Bind a reviewed contract to one trusted API origin. Never retry actions or
// follow redirects. A session-bound client cancels calls on identity changes.
export function createPlugin<const D extends PluginContract>(
  contract: D,
  options: PluginOptions = {},
): PluginClient<D> {
  const { schema_version, version, id, actions } = contract;
  if (
    schema_version !== 1 ||
    typeof version !== "string" ||
    version.length > 40 ||
    !release.test(version) ||
    typeof id !== "string" ||
    !/^[a-z][a-z0-9-]{0,31}\/[a-z][a-z0-9-]{0,31}$/.test(id) ||
    !isRecord(actions) ||
    Object.keys(actions).length > 128
  )
    throw new TypeError("Unsupported plugin contract");
  const base = (options.baseURL ?? "").replace(/\/+$/, "");
  const client = Object.create(null);
  const prefix = "/plugins/" + id + "/";
  const paths = new Set<string>();
  for (const [key, op] of Object.entries(actions)) {
    const { path, permission, approval, read_only, description } = op;
    if (
      op.method !== "POST" ||
      !identifier.test(key) ||
      key.includes("__") ||
      reserved.has(key) ||
      typeof path !== "string" ||
      paths.has(path) ||
      !path.startsWith(prefix) ||
      !identifier.test(path.slice(prefix.length)) ||
      typeof description !== "string" ||
      !description.trim() ||
      typeof read_only !== "boolean" ||
      (!read_only && !permission) ||
      (permission !== undefined &&
        (typeof permission !== "string" ||
          !/^[a-z][a-z0-9_.:-]{0,95}$/.test(permission))) ||
      (approval !== undefined && typeof approval !== "boolean")
    )
      throw new TypeError("Unexpected plugin endpoint");
    paths.add(path);
    const request = snapshot(op.input);
    const result = snapshot(op.output);
    client[key] = async (input: unknown, opts?: { signal?: AbortSignal }) => {
      const body = JSON.stringify(check(request, input));
      const combined = options.signal
        ? mergeSignal(options.signal, opts?.signal)
        : undefined;
      const signal = combined?.signal ?? opts?.signal;
      try {
        signal?.throwIfAborted();
        const token =
          typeof options.token === "function"
            ? await options.token()
            : options.token;
        signal?.throwIfAborted();
        const headers = new Headers({
          "Content-Type": "application/json",
          Accept: "application/json",
        });
        if (token) headers.set("Authorization", "Bearer " + token);
        const response = await (options.fetch ?? globalThis.fetch)(
          base + path,
          {
            method: "POST",
            headers,
            body,
            signal,
            redirect: "error",
            cache: "no-store",
            credentials: options.credentials ?? "omit",
          },
        );
        signal?.throwIfAborted();
        if (!response.ok)
          throw new ForestError("Plugin action failed", response.status);
        const out = await response.json();
        signal?.throwIfAborted();
        return { ...check(result, out) };
      } finally {
        combined?.close();
      }
    };
  }
  return client;
}
