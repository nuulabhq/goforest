import type { ClientOptions, Schema, ID, Model, WriteAction } from "./types.js";

export class ForestError extends Error {
  constructor(
    message: string,
    public readonly status: number,
    public readonly code?: string,
    public readonly retryAfter?: string,
  ) {
    super(message);
    this.name = "ForestError";
  }
  get retryable() {
    return [408, 425, 429, 500, 502, 503, 504].includes(this.status);
  }
}
export type IncludeTree = { [key: string]: true | IncludeTree };
export type Params = {
  limit?: number;
  offset?: number;
  cursor?: string;
  where?: object;
  orderBy?: Record<string, string>;
  include?: IncludeTree;
};
export type Op = {
  name: string;
  action: "list" | "get" | WriteAction;
  id?: ID;
  relation?: string;
  params?: Params;
  input?: object;
  idempotencyKey?: string;
};
type RequestSpec = {
  path: string;
  method: string;
  body?: unknown;
  nullable?: boolean;
};
function own<T>(values: Readonly<Record<string, T>>, key: string): T {
  if (!Object.hasOwn(values, key)) throw new Error("Unknown property " + key);
  return values[key];
}
function safeID(id: ID | undefined) {
  const key = String(id);
  if (
    id == null ||
    !key ||
    key === "." ||
    key === ".." ||
    /[/\\\x00-\x1f]/.test(key) ||
    (typeof id === "number" && !Number.isSafeInteger(id))
  )
    throw new TypeError("Invalid record ID");
  return encodeURIComponent(key);
}
function includes(
  schema: Schema,
  model: Model,
  tree: IncludeTree = {},
  depth = 0,
): { paths: string[]; fields: string } {
  if (depth > 8) throw new RangeError("Too many nested includes");
  const paths: string[] = [];
  const fields = Object.keys(model.fields);
  for (const [key, next] of Object.entries(tree)) {
    const rel = own(model.relations, key);
    if (next !== true && (!next || typeof next !== "object"))
      throw new TypeError("Expected true or a nested include");
    const inner = includes(
      schema,
      own(schema.models, rel.model),
      next === true ? {} : next,
      depth + 1,
    );
    fields.push(key + " { " + inner.fields + " }");
    if (inner.paths.length)
      paths.push(...inner.paths.map((p) => key + "." + p));
    else paths.push(key);
  }
  return { paths, fields: fields.join(" ") };
}
function pageArgs(model: Model, params: Params) {
  const { limit = 20, offset, cursor, where, orderBy = {} } = params;
  if (!Number.isInteger(limit) || limit < 1 || limit > 100)
    throw new RangeError("limit must be 1–100");
  if (cursor !== undefined && offset !== undefined)
    throw new TypeError("Use cursor or offset separately");
  if (offset !== undefined && (!Number.isSafeInteger(offset) || offset < 0))
    throw new TypeError("Invalid offset");
  const entries = Object.entries(orderBy);
  if (entries.length > 1)
    throw new TypeError("Choose one sort field, primary keys break ties");
  let sort: string | undefined;
  if (entries.length) {
    const [key, direction] = entries[0];
    own(model.fields, key);
    if (direction !== "asc" && direction !== "desc")
      throw new TypeError("Unknown sort direction");
    sort = (direction === "desc" ? "-" : "") + key;
  }
  return { limit, offset, sort, where, cursor };
}
function parse(body: string) {
  return JSON.parse(body, ((
    _: string,
    v: unknown,
    ctx?: { source?: string },
  ) => {
    if (
      typeof v === "number" &&
      Number.isInteger(v) &&
      !Number.isSafeInteger(v)
    ) {
      if (!ctx?.source)
        throw new RangeError("Cannot decode this 64-bit identifier safely");
      return ctx.source;
    }
    return v;
  }) as (key: string, value: unknown) => unknown);
}
export function transport<D extends Schema>(opts: ClientOptions<D>) {
  const { schema, token } = opts;
  const fetcher = opts.fetch ?? globalThis.fetch;
  const url = (opts.url ?? opts.baseURL ?? "").replace(/\/+$/, "");
  const protocol = opts.transport ?? (schema.rest ? "rest" : "graphql");
  if (!schema[protocol]) throw new Error("Transport disabled in this schema");
  if (!fetcher)
    throw new Error("Supply a fetch implementation for this platform");
  async function request(
    spec: RequestSpec,
    signal?: AbortSignal,
    key?: string,
  ) {
    const headers: Record<string, string> = { Accept: "application/json" };
    const bearer = typeof token === "function" ? await token() : token;
    if (signal?.aborted) throw signal.reason;
    if (bearer) headers.Authorization = "Bearer " + bearer;
    if (spec.body !== undefined) headers["Content-Type"] = "application/json";
    if (key) headers["Idempotency-Key"] = key;
    const response = await fetcher(url + spec.path, {
      signal,
      method: spec.method,
      headers,
      body: JSON.stringify(spec.body),
      credentials: opts.credentials ?? "omit",
      redirect: "error",
      cache: "no-store",
    });
    if (response.status === 404 && spec.nullable) return null;
    if (!response.ok) {
      let code: string | undefined;
      try {
        const error = await response.json();
        const candidate =
          error?.errors?.[0]?.extensions?.code ??
          error?.error?.code ??
          error?.code;
        if (typeof candidate === "string") code = candidate;
      } catch {
        /* Proxies may return a non-JSON error. */
      }
      throw new ForestError(
        "Forest HTTP " + response.status,
        response.status,
        code,
        response.headers.get("Retry-After") ?? undefined,
      );
    }
    if (response.status === 204) return;
    const data = parse(await response.text());
    if (protocol === "graphql") {
      if (data.errors?.length)
        throw new ForestError(
          data.errors[0].message,
          data.errors[0].extensions?.status ?? 400,
          data.errors[0].extensions?.code,
        );
      return data.data.result;
    }
    return data;
  }
  return async function execute(
    op: Op,
    signal?: AbortSignal,
  ): Promise<unknown> {
    const {
      name,
      action,
      id,
      relation,
      params = {},
      input,
      idempotencyKey,
    } = op;
    const base = own(schema.models, name);
    const edge = relation ? own(base.relations, relation) : undefined;
    const model = edge ? own(schema.models, edge.model) : base;
    const isList = action === "list",
      read = isList || action === "get";
    if (!read) {
      if (!base.writable.length || (action === "create" && !base.canCreate))
        throw new Error("Write unavailable");
      for (const key of Object.keys(input ?? {}))
        if (!base.writable.includes(key))
          throw new TypeError("Field is read-only: " + key);
    }
    const select = includes(schema, model, params.include);
    const args = isList ? pageArgs(model, params) : undefined;
    const idSegment =
      action === "create" || (isList && !edge) ? "" : "/" + safeID(id);
    if (protocol === "rest") {
      const qs = new URLSearchParams();
      if (args) {
        for (const [k, v] of Object.entries(args))
          if (v !== undefined)
            qs.set(k, k === "where" ? JSON.stringify(v) : String(v));
        if (
          args.offset === undefined &&
          model.keys.length &&
          args.cursor === undefined
        )
          qs.set("cursor", "");
      }
      if (select.paths.length) qs.set("include", select.paths.join(","));
      const path =
        "/api/" +
        base.table +
        idSegment +
        (edge ? "/" + relation : "") +
        (qs.toString() ? "?" + qs.toString() : "");
      return request(
        {
          path,
          method: read
            ? "GET"
            : action === "update"
              ? "PATCH"
              : action === "delete"
                ? "DELETE"
                : "POST",
          body: input,
          nullable: action === "get",
        },
        signal,
        idempotencyKey,
      );
    }
    const decl: string[] = [],
      fields: string[] = [];
    const variables: Record<string, unknown> = {};
    function variable(key: string, type: string, v: unknown) {
      if (v !== undefined) {
        decl.push("$" + key + ":" + type);
        variables[key] = v;
        fields.push(key + ":$" + key);
      }
    }
    if (args) {
      if (edge && args.limit >= 100)
        throw new RangeError("GraphQL relation pages support limits up to 99");
      variable("limit", "Int", args.limit + (edge ? 1 : 0));
      variable("offset", "Int", args.offset);
      variable("cursor", "String", args.cursor);
      variable("sort", "String", args.sort);
      variable("where", "JSON", args.where);
    }
    const listParams = fields.length ? "(" + fields.join(",") + ")" : "";
    if (edge) fields.length = 0;
    if (idSegment) variable("id", "ID!", String(id));
    if (input) variable("input", name + "Input!", input);
    const argumentsText = fields.length ? "(" + fields.join(",") + ")" : "";
    const row = "{ " + select.fields + " }";
    const shape = edge
      ? "{ rows:" + relation + listParams + " " + row + " }"
      : isList
        ? "{items " + row + " has_more limit offset next_cursor}"
        : action === "delete"
          ? ""
          : row;
    const query =
      (read ? "query" : "mutation") +
      (decl.length ? "(" + decl.join(",") + ")" : "") +
      " { result:" +
      (edge ? "get" : isList ? "page" : action) +
      name +
      argumentsText +
      " " +
      shape +
      " }";
    const result = await request(
      { path: "/graphql", method: "POST", body: { query, variables } },
      signal,
      idempotencyKey,
    );
    if (edge && args) {
      if (!result) throw new ForestError("Parent not found", 404);
      const rows = result.rows;
      return {
        items: rows.slice(0, args.limit),
        limit: args.limit,
        offset: args.offset ?? 0,
        has_more: rows.length > args.limit,
      };
    }
    if (edge) return result?.rows ?? null;
    if (action === "delete") return;
    return result;
  };
}
