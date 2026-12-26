
// Supply a token callback to read a short-lived session on each request.
export function createClient({ baseURL = "", token = "", fetch = globalThis.fetch } = {}) {
  async function request(path, method = "GET", body, nullable = false) {
    const headers = { Accept: "application/json" };
    const bearer = typeof token === "function" ? token() : token;
    if (bearer) headers.Authorization = "Bearer " + bearer;
    if (body !== undefined) headers["Content-Type"] = "application/json";
    const response = await fetch(baseURL.replace(/\/$/, "") + path, {
      method, headers, body: JSON.stringify(body), cache: "no-store", credentials: "omit", redirect: "error",
    });
    if (response.status === 404 && nullable) return null;
    if (!response.ok) throw new Error("Forest request failed (HTTP " + response.status + ")");
    if (response.status === 204) return;
    return JSON.parse(await response.text(), (_, value, context) => {
      if (Number.isInteger(value) && !Number.isSafeInteger(value)) {
        // Never issue a follow-up mutation using a rounded database key.
        if (!context?.source) throw new RangeError("Unsafe JSON integer in this browser");
        return context.source;
      }
      return value;
    });
  }

  async function graphql(query, variables) {
    const result = await request("/graphql", "POST", { query, variables });
    if (result.errors?.length) throw new Error(result.errors[0].message);
    return result.data.result;
  }

  return Object.fromEntries(Object.entries(resources).map(([name, model]) => {
    const collection = "/api/" + model.table;
    const select = model.fields.join(" ");
    const route = id => {
      const value = String(id);
      if (!value || value === "." || value === ".." || /[/\\]/.test(value)) throw new Error("Invalid key");
      return collection + "/" + encodeURIComponent(value);
    };

    const list = async ({ limit = 20, offset = 0, sort, filter } = {}, id, relation) => {
      if (useREST) {
        const query = new URLSearchParams({ limit, offset });
        if (sort) query.set("sort", sort);
        for (const [key, value] of Object.entries(filter || {})) {
          query.set("filter[" + key + "]", typeof value === "object" ? JSON.stringify(value) : String(value));
        }
        const path = relation ? route(id) + "/" + relation : collection;
        return request(path + "?" + query);
      }
      const target = relation ? model.relations[relation].model : name;
      const fields = resources[target].fields.join(" ");
      const args = "(limit:$limit, offset:$offset, sort:$sort, filter:$filter)";
      const selection = relation
        ? `get${name}(id:$id) { rows:${relation}${args} { ${fields} } }`
        : `list${name}${args} { ${fields} }`;
      const query = `query(${relation ? "$id:ID!," : ""} $limit:Int, $offset:Int, $sort:String, $filter:${target}Filter) { result:${selection} }`;
      if (!Number.isInteger(limit) || limit < 1 || limit > 99) throw new RangeError("GraphQL page size must be 1–99");
      const result = await graphql(query, { id, limit: limit + 1, offset, sort, filter });
      if (result === null) throw new Error("Parent record not found");
      const rows = relation ? result.rows : result;
      return { items: rows.slice(0, limit), offset, limit, has_more: rows.length > limit };
    };

    const methods = {
      list: params => list(params),
      get: id => useREST ? request(route(id), "GET", undefined, true) : graphql(`query($id: ID!) { result:get${name}(id:$id) { ${select} } }`, { id }),
      relations: Object.fromEntries(Object.entries(model.relations).map(([rel, target]) => [
        rel, target.many ? (id, params) => list(params, id, rel) : async id => {
          if (useREST) return request(route(id) + "/" + rel, "GET", undefined, true);
          const fields = resources[target.model].fields.join(" ");
          const result = await graphql(`query($id:ID!) { result:get${name}(id:$id) { row:${rel} { ${fields} } } }`, { id });
          return result?.row ?? null;
        },
      ])),
    };
    if (model.canCreate) {
      methods.create = input => useREST ? request(collection, "POST", input)
        : graphql(`mutation($input:${name}Input!) { result:create${name}(input:$input) { ${select} } }`, { input });
    }
    if (model.writable.length) {
      methods.update = (id, input) => useREST ? request(route(id), "PATCH", input)
        : graphql(`mutation($id:ID!, $input:${name}Input!) { result:update${name}(id:$id,input:$input) { ${select} } }`, { id, input });
      methods.delete = async id => {
        if (useREST) await request(route(id), "DELETE");
        else await graphql(`mutation($id:ID!) { result:delete${name}(id:$id) }`, { id });
      };
    }
    return [name, methods];
  }));
}
