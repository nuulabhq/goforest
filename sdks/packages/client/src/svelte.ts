import { readable } from "svelte/store";
import type { Watch } from "./types.js";

export function forestQuery<T>(watch: Watch<T>) {
  return readable(watch.snapshot(), (set) => watch.subscribe(set));
}
