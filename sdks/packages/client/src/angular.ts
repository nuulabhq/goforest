import { DestroyRef, inject, signal } from "@angular/core";
import type { Watch } from "./types.js";

export function injectForestQuery<T>(watch: Watch<T>) {
  const scope = inject(DestroyRef);
  const state = signal(watch.snapshot());
  scope.onDestroy(watch.subscribe((next) => state.set(next)));
  return state.asReadonly();
}
