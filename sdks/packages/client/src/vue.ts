import {
  shallowRef,
  watchEffect,
  toValue,
  type MaybeRefOrGetter,
  type ShallowRef,
} from "vue";
import type { Watch, WatchState } from "./types.js";

export function useForestQuery<T>(
  source: MaybeRefOrGetter<Watch<T>>,
): Readonly<ShallowRef<WatchState<T>>> {
  const state = shallowRef<WatchState<T>>(toValue(source).snapshot());
  watchEffect((cleanup) => {
    cleanup(
      toValue(source).subscribe((value) => {
        state.value = value;
      }),
    );
  });
  return state;
}
