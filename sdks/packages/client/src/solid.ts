import { createSignal, onCleanup } from "solid-js";
import type { Watch } from "./types.js";

export function createForestQuery<T>(watch: Watch<T>) {
  const [state, setState] = createSignal(watch.snapshot());
  onCleanup(watch.subscribe((next) => setState(() => next)));
  return state;
}
