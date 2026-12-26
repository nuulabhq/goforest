export interface StorageOptions {
  baseURL?: string;
  fetch?: typeof fetch;
  token?:
    | string
    | (() => string | null | undefined | Promise<string | null | undefined>);
}
export interface StoredFile {
  key: string;
  size: number;
  content_type: string;
}
export interface Progress {
  id: string;
  offset: number;
  size: number;
}
export interface UploadOptions {
  signal?: AbortSignal;
  contentType?: string;
  resumable?: boolean;
  /** Pass a previous upload ID and the same original file to resume. */
  uploadID?: string;
  partSize?: number;
  retries?: number;
  onProgress?: (
    fraction: number,
    bytes: { loaded: number; total: number },
  ) => void;
  /** Persist the ID in application storage if a page reload must survive. */
  onCheckpoint?: (upload: Progress) => void | Promise<void>;
}
export interface DownloadOptions {
  signal?: AbortSignal;
  width?: number;
  height?: number;
}
export class StorageError extends Error {
  constructor(public status: number) {
    super("Storage request failed (" + status + ")");
    this.name = "StorageError";
  }
}
type FileSource = Blob | Uint8Array | ArrayBuffer | string;
function encodePath(path: string) {
  if (
    !path ||
    path.includes("..") ||
    /[:\\\u0000-\u001f\u007f]/.test(path) ||
    path.split("/").some((s) => !s || s.trim() !== s || s.endsWith("."))
  )
    throw new TypeError("Invalid object key");
  return path.split("/").map(encodeURIComponent).join("/");
}
function uploadPath(id: string) {
  if (!/^[a-zA-Z0-9_-]+$/.test(id)) throw new TypeError("Invalid upload ID");
  return "/uploads/" + id;
}
function body(source: FileSource, type?: string) {
  if (typeof Blob !== "undefined" && source instanceof Blob) return source;
  return new Blob(
    [source instanceof Uint8Array ? new Uint8Array(source) : source],
    { type },
  );
}
function wait(ms: number, signal?: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason);
    const onabort = () => {
      clearTimeout(timer);
      reject(signal?.reason);
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onabort);
      resolve();
    }, ms);
    signal?.addEventListener("abort", onabort, { once: true });
  });
}
export function createStorage(options: StorageOptions = {}) {
  const base = (options.baseURL ?? "").replace(/\/+$/, "");
  const transport = options.fetch ?? globalThis.fetch?.bind(globalThis);
  async function call(
    path: string,
    method: string,
    signal?: AbortSignal,
    data?: BodyInit,
    headers?: Record<string, string>,
  ) {
    const token =
      typeof options.token === "function"
        ? await options.token()
        : options.token;
    const response = await transport(base + "/storage" + path, {
      method,
      signal,
      body: data,
      headers: {
        ...headers,
        ...(token ? { Authorization: "Bearer " + token } : {}),
      },
      credentials: "omit",
      redirect: "error",
      cache: "no-store",
    });
    if (!response.ok) throw new StorageError(response.status);
    return response;
  }
  async function post<T>(
    path: string,
    value: unknown,
    signal?: AbortSignal,
  ): Promise<T> {
    const result = await call(path, "POST", signal, JSON.stringify(value), {
      "Content-Type": "application/json",
    });
    return (await result.json()) as T;
  }
  async function status(id: string, signal?: AbortSignal) {
    return (await (
      await call(uploadPath(id), "GET", signal)
    ).json()) as Progress;
  }
  function bucket(name: string) {
    if (
      !/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$/.test(name) ||
      ["uploads", "sign", "init"].includes(name)
    )
      throw new TypeError("Invalid bucket");
    const location = (key: string) => "/" + name + "/" + encodePath(key);
    const downloadURL = (key: string, opts: DownloadOptions) => {
      const q = new URLSearchParams();
      if (opts.width !== undefined) q.set("width", String(opts.width));
      if (opts.height !== undefined) q.set("height", String(opts.height));
      return location(key) + (q.size ? "?" + q : "");
    };
    async function sign(
      key: string,
      method: "GET" | "PUT",
      expiresIn: number,
      signal?: AbortSignal,
    ) {
      const { url } = await post<{ url: string }>(
        "/sign" + location(key),
        { expires_in: expiresIn, method },
        signal,
      );
      if (/^\/[^/\\]/.test(url)) return base + url;
      const absolute = new URL(url);
      if (
        absolute.protocol !== "https:" &&
        !(
          absolute.protocol === "http:" &&
          ["127.0.0.1", "[::1]", "localhost"].includes(absolute.hostname)
        )
      )
        throw new TypeError("Unexpected signed URL scheme");
      return url;
    }
    async function upload(
      key: string,
      source: FileSource,
      opts: UploadOptions = {},
    ): Promise<StoredFile> {
      const blob = body(source, opts.contentType);
      const type = opts.contentType || blob.type || "application/octet-stream";
      const signal = opts.signal;
      const progress = (loaded: number) =>
        opts.onProgress?.(blob.size ? loaded / blob.size : 1, {
          loaded,
          total: blob.size,
        });
      if (!opts.resumable && !opts.uploadID) {
        const res = await call(location(key), "PUT", signal, blob, {
          "Content-Type": type,
        });
        progress(blob.size);
        return (await res.json()) as StoredFile;
      }
      const part = opts.partSize ?? 1 << 20;
      if (!Number.isInteger(part) || part < 1 || part > 4 << 20)
        throw new RangeError("Invalid upload part size");
      let checkpoint = opts.uploadID
        ? await status(opts.uploadID, signal)
        : await post<Progress>(
            "/init" + location(key),
            { size: blob.size, content_type: type },
            signal,
          );
      const id = checkpoint.id,
        segment = uploadPath(id);
      const confirm = async () => {
        if (
          checkpoint.size !== blob.size ||
          checkpoint.id !== id ||
          !Number.isSafeInteger(checkpoint.offset) ||
          checkpoint.offset < 0 ||
          checkpoint.offset > blob.size ||
          ("key" in checkpoint && checkpoint.key !== key) ||
          ("bucket" in checkpoint && checkpoint.bucket !== name)
        )
          throw new TypeError("Mismatched upload checkpoint");
        await opts.onCheckpoint?.({ ...checkpoint });
        progress(checkpoint.offset);
      };
      await confirm();
      let failures = 0;
      const retries = Math.max(0, Math.min(opts.retries ?? 3, 8));
      while (checkpoint.offset < blob.size) {
        const previous = checkpoint.offset;
        const chunk = blob.slice(previous, previous + part);
        try {
          const res = await call(segment, "PATCH", signal, chunk, {
            "Upload-Offset": String(previous),
          });
          checkpoint = (await res.json()) as Progress;
          if (checkpoint.offset !== previous + chunk.size)
            throw new StorageError(409);
          failures = 0;
        } catch (err) {
          if (
            signal?.aborted ||
            failures >= retries ||
            (err instanceof StorageError &&
              err.status < 500 &&
              err.status !== 409 &&
              err.status !== 429)
          )
            throw err;
          await wait(250 * 2 ** failures++, signal);
          checkpoint = await status(id, signal);
        }
        await confirm();
      }
      return post<StoredFile>(segment + "/complete", {}, signal);
    }
    return {
      upload,
      /** The storage origin receives only the presigned URL, never the session. */
      async uploadDirect(
        key: string,
        source: FileSource,
        opts: Pick<UploadOptions, "signal" | "contentType"> = {},
      ) {
        const url = await sign(key, "PUT", 300, opts.signal);
        const blob = body(source, opts.contentType);
        const response = await transport(url, {
          method: "PUT",
          body: blob,
          credentials: "omit",
          redirect: "error",
          signal: opts.signal,
          headers: {
            "Content-Type":
              opts.contentType || blob.type || "application/octet-stream",
          },
        });
        if (!response.ok) throw new StorageError(response.status);
        return {
          key,
          size: blob.size,
          content_type:
            opts.contentType || blob.type || "application/octet-stream",
        };
      },
      status,
      async abort(id: string, signal?: AbortSignal) {
        await call(uploadPath(id), "DELETE", signal);
      },
      async download(key: string, opts: DownloadOptions = {}) {
        return (await call(downloadURL(key, opts), "GET", opts.signal)).blob();
      },
      async stream(key: string, opts: DownloadOptions = {}) {
        return (await call(downloadURL(key, opts), "GET", opts.signal)).body;
      },
      signedUrl: (
        key: string,
        opts: { expiresIn?: number; signal?: AbortSignal } = {},
      ) => sign(key, "GET", opts.expiresIn ?? 300, opts.signal),
      async list(prefix = "", signal?: AbortSignal) {
        const response = await call(
          "/" + name + "?prefix=" + encodeURIComponent(prefix),
          "GET",
          signal,
        );
        return (await response.json()) as StoredFile[];
      },
      async delete(key: string, signal?: AbortSignal) {
        await call(location(key), "DELETE", signal);
      },
    };
  }
  return { bucket };
}
export type StorageClient = ReturnType<typeof createStorage>;
