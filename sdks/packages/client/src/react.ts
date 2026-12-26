import { useCallback, useSyncExternalStore } from "react";
import type { Watch } from "./types.js";

// Memoize the watch by query arguments, just like any external store.
export function useForestQuery<T>(watch: Watch<T>) {
  const subscribe = useCallback(
    (notify: () => void) => watch.subscribe(notify),
    [watch],
  );
  return useSyncExternalStore(subscribe, watch.snapshot, watch.snapshot);
}
