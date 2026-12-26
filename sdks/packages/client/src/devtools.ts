import type { SessionClient, Schema } from "./types.js";
import { hashKey } from "@tanstack/query-core";

// Diagnostics omit request arguments, tokens, cache contents and scope IDs.
export function inspect<D extends Schema>(client: SessionClient<D>) {
  return client.queryClient
    .getQueryCache()
    .getAll()
    .filter((q) => hashKey(q.queryKey.slice(0, 5)) === client.namespace)
    .map((q) => ({
      model: String(q.queryKey[6]),
      operation: String(q.queryKey[7]),
      status: q.state.status,
      fetchStatus: q.state.fetchStatus,
      updatedAt: q.state.dataUpdatedAt,
      failures: q.state.fetchFailureCount,
      stale: q.isStale(),
      observers: q.getObserversCount(),
    }));
}

export function mountDevtools<D extends Schema>(
  client: SessionClient<D>,
  container: HTMLElement,
) {
  const panel = container.ownerDocument.createElement("details");
  const summary = container.ownerDocument.createElement("summary");
  const output = container.ownerDocument.createElement("pre");
  const refresh = container.ownerDocument.createElement("button");
  refresh.textContent = "Refresh observed queries";
  refresh.type = "button";
  refresh.onclick = () => void client.invalidate();
  panel.append(summary, refresh, output);
  container.append(panel);
  const show = () => {
    const queries = inspect(client);
    summary.textContent = "Forest · " + queries.length + " cached queries";
    output.textContent = JSON.stringify(queries, null, 2);
  };
  const off = client.queryClient.getQueryCache().subscribe(show);
  show();
  return () => {
    off();
    panel.remove();
  };
}
