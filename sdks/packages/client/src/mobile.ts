import { onlineManager, focusManager } from "@tanstack/query-core";

export interface MobilePlatform {
  onNetwork(fn: (online: boolean) => void): () => void;
  onActive(fn: (foreground: boolean) => void): () => void;
  onDeepLink?(fn: (url: string) => void): () => void;
  onPushToken?(fn: (token: string) => void): () => void;
}

// Register one app-wide adapter to bridge e.g. NetInfo, AppState and Linking
// without importing any React Native modules into other runtimes.
export function connectMobile(
  platform: MobilePlatform,
  opts: {
    flush?: () => Promise<unknown>;
    resumeUploads?: () => Promise<void>;
    onError?: (e: unknown) => void;
    onLink?: (url: URL) => void;
    redirectURL?: string;
    registerPush?: (token: string) => Promise<unknown>;
  } = {},
) {
  let active = true,
    online = onlineManager.isOnline(),
    busy = false,
    closed = false;
  const cleanups: (() => void)[] = [];
  const report = (e: unknown) => opts.onError?.(e);
  async function resume() {
    if (!active || !online || busy || closed) return;
    busy = true;
    try {
      await opts.flush?.();
      if (active && online && !closed) await opts.resumeUploads?.();
    } catch (e) {
      report(e);
    } finally {
      busy = false;
    }
  }
  cleanups.push(
    platform.onNetwork((value) => {
      online = value;
      onlineManager.setOnline(value);
      if (value) void resume();
    }),
  );
  cleanups.push(
    platform.onActive((value) => {
      active = value;
      focusManager.setFocused(value);
      if (value) void resume();
    }),
  );
  if (platform.onDeepLink && opts.redirectURL && opts.onLink) {
    const expected = new URL(opts.redirectURL);
    cleanups.push(
      platform.onDeepLink((raw) => {
        try {
          const url = new URL(raw);
          if (
            !url.username &&
            !url.password &&
            url.protocol === expected.protocol &&
            url.host === expected.host &&
            url.pathname === expected.pathname
          )
            opts.onLink!(url);
        } catch (e) {
          report(e);
        }
      }),
    );
  }
  if (platform.onPushToken && opts.registerPush)
    cleanups.push(
      platform.onPushToken((token) => {
        void opts.registerPush!(token).catch(report);
      }),
    );
  return {
    resume,
    dispose() {
      if (closed) return;
      closed = true;
      for (const stop of cleanups) stop();
      focusManager.setFocused(undefined);
    },
  };
}
