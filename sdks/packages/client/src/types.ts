import type {
  QueryClient,
  DehydratedState,
  InfiniteData,
  QueryObserverOptions,
  QueryObserverResult,
  QueryFunctionContext,
  MutationObserverOptions,
  MutationObserver,
} from "@tanstack/query-core";

export type ID = string | number;
export type Token =
  | string
  | (() => string | null | undefined | Promise<string | null | undefined>);
export interface Field {
  type: string;
  nullable?: boolean;
  optional?: boolean;
  enum?: readonly string[];
}
export interface Relation {
  model: string;
  many: boolean;
}
export interface Model {
  table: string;
  fields: Readonly<Record<string, Field>>;
  writable: readonly string[];
  keys: readonly string[];
  canCreate: boolean;
  relations: Readonly<Record<string, Relation>>;
}
export interface Schema {
  version: 1;
  revision: string;
  rest: boolean;
  graphql: boolean;
  models: Readonly<Record<string, Model>>;
}
export type Name<D extends Schema> = keyof D["models"] & string;
type M<D extends Schema, N extends Name<D>> = D["models"][N];
type Fields<D extends Schema, N extends Name<D>> = M<D, N>["fields"];
type Scalar<F extends Field> = F["enum"] extends readonly string[]
  ? F["enum"][number]
  : F["type"] extends "int" | "float"
    ? number
    : F["type"] extends "bigint"
      ? number | string
      : F["type"] extends "bool"
        ? boolean
        : F["type"] extends "json"
          ? unknown
          : string;
export type Row<D extends Schema, N extends Name<D>> = {
  -readonly [K in keyof Fields<D, N>]:
    | Scalar<Fields<D, N>[K]>
    | (Fields<D, N>[K]["nullable"] extends true ? null : never);
};
type InputKeys<D extends Schema, N extends Name<D>> = M<
  D,
  N
>["writable"][number] &
  keyof Row<D, N>;
type RequiredKeys<D extends Schema, N extends Name<D>> = {
  [K in InputKeys<D, N>]: Fields<D, N>[K]["optional"] extends true ? never : K;
}[InputKeys<D, N>];
export type Input<D extends Schema, N extends Name<D>> = Pick<
  Row<D, N>,
  RequiredKeys<D, N>
> &
  Partial<Pick<Row<D, N>, InputKeys<D, N>>>;
type Related<
  D extends Schema,
  N extends Name<D>,
  K extends keyof M<D, N>["relations"],
> = M<D, N>["relations"][K]["model"] & Name<D>;
export type Include<D extends Schema, N extends Name<D>> = keyof M<
  D,
  N
>["relations"] extends never
  ? never
  : {
      [K in keyof M<D, N>["relations"]]?: true | Include<D, Related<D, N, K>>;
    };
type WithRelated<
  D extends Schema,
  N extends Name<D>,
  K extends keyof M<D, N>["relations"],
  I,
> = M<D, N>["relations"][K]["many"] extends true
  ? Result<D, Related<D, N, K>, I>[]
  : Result<D, Related<D, N, K>, I> | null;
export type Result<D extends Schema, N extends Name<D>, I> = Row<D, N> &
  (I extends object
    ? {
        -readonly [K in keyof I & keyof M<D, N>["relations"]]: WithRelated<
          D,
          N,
          K,
          I[K]
        >;
      }
    : unknown);
type Predicate<V> = {
  eq?: V;
  ne?: V;
  in?: readonly V[];
  isNull?: boolean;
} & (NonNullable<V> extends string | number
  ? { gt?: V; gte?: V; lt?: V; lte?: V }
  : unknown) &
  (NonNullable<V> extends string ? { contains?: string } : unknown);
export type Where<T> = { [K in keyof T]?: T[K] | Predicate<T[K]> };
export interface Page<T> {
  items: T[];
  limit: number;
  offset: number;
  has_more: boolean;
  next_cursor?: string | null;
}
export type Order<T> = { [K in keyof T]?: "asc" | "desc" };
export type ReadArgs<D extends Schema, N extends Name<D>, I = undefined> = {
  where?: Where<Row<D, N>>;
  orderBy?: Order<Row<D, N>>;
  limit?: number;
  offset?: number;
  cursor?: string;
  include?: I;
};
export type QueryOptions<T> = QueryObserverOptions<
  T,
  Error,
  T,
  T,
  readonly unknown[]
> & {
  queryKey: readonly unknown[];
  queryFn: (context: QueryFunctionContext) => Promise<T>;
};
export type InfiniteOptions<T> = {
  queryKey: readonly unknown[];
  queryFn: (
    ctx: QueryFunctionContext<readonly unknown[], string | number>,
  ) => Promise<Page<T>>;
  initialPageParam: string | number;
  getNextPageParam: (last: Page<T>) => string | number | undefined;
  staleTime: number;
};
export type WatchState<T> = QueryObserverResult<T, Error>;
export interface Watch<T> {
  subscribe(listener: (state: WatchState<T>) => void): () => void;
  snapshot(): WatchState<T>;
  refetch(): Promise<WatchState<T>>;
}
export type WatchArgs = {
  enabled?: boolean;
  staleTime?: number;
  gcTime?: number;
  realtime?: boolean;
  refetchInterval?: number | false;
  refetchOnWindowFocus?: boolean;
  refetchOnReconnect?: boolean;
  retry?: boolean | number;
};
export type WriteOptions<T> = {
  idempotencyKey?: string;
  signal?: AbortSignal;
  optimistic?: (value: T) => T;
  invalidate?: readonly string[];
};
export type WriteAction = "create" | "update" | "delete";
export type Change<N extends string = string> = {
  model: N;
  action: WriteAction;
  id?: ID;
  input?: object;
};
export interface Store {
  getItem(key: string): string | null | Promise<string | null>;
  setItem(key: string, value: string): void | Promise<void>;
  removeItem(key: string): void | Promise<void>;
}
export interface Snapshot {
  version: 1;
  namespace: string;
  savedAt: number;
  state: DehydratedState;
}
export interface RealtimeSource {
  subscribe(cb: (event: { event: string; model?: string }) => void): () => void;
}
export interface ClientOptions<D extends Schema> {
  schema: D;
  url?: string;
  baseURL?: string;
  transport?: "rest" | "graphql";
  fetch?: typeof fetch;
  token?: Token;
  credentials?: RequestCredentials;
  /** Non-secret partition e.g. user ID, organization, permission revision. */
  scope?: string;
  queryClient?: QueryClient;
  staleTime?: number;
  gcTime?: number;
  retries?: number;
  realtime?: RealtimeSource;
  dependencies?: Partial<Record<Name<D>, readonly Name<D>[]>>;
}
export interface SessionClient<D extends Schema> {
  readonly queryClient: QueryClient;
  readonly scope: string;
  readonly namespace: string;
  readonly schema: D;
  readonly signal: AbortSignal;
  model<N extends Name<D>>(name: N): Collection<D, N>;
  invalidate(...names: Name<D>[]): Promise<void>;
  setScope(next: string): void;
  snapshot(): Snapshot;
  hydrate(snapshot: Snapshot, maxAge?: number): boolean;
  cancel(): Promise<void>;
  dispose(): void;
}
type Selection<D extends Schema, N extends Name<D>, I> = ReadArgs<D, N, I> &
  WatchArgs;
type ReadCollection<D extends Schema, N extends Name<D>> = {
  findMany<const I extends Include<D, N> | undefined = undefined>(
    params?: Selection<D, N, I>,
  ): Promise<Page<Result<D, N, I>>>;
  get<const I extends Include<D, N> | undefined = undefined>(
    id: ID,
    params?: { include?: I; staleTime?: number },
  ): Promise<Result<D, N, I> | null>;
  watch<const I extends Include<D, N> | undefined = undefined>(
    params?: Selection<D, N, I>,
  ): Watch<Page<Result<D, N, I>>>;
  queryOptions<const I extends Include<D, N> | undefined = undefined>(
    params?: Selection<D, N, I>,
  ): QueryOptions<Page<Result<D, N, I>>>;
  infiniteQueryOptions<const I extends Include<D, N> | undefined = undefined>(
    params?: Selection<D, N, I>,
  ): InfiniteOptions<Result<D, N, I>>;
  prefetch<const I extends Include<D, N> | undefined = undefined>(
    params?: Selection<D, N, I>,
  ): Promise<void>;
  relations: {
    [K in keyof M<D, N>["relations"]]: M<
      D,
      N
    >["relations"][K]["many"] extends true
      ? (
          id: ID,
          params?: ReadArgs<D, Related<D, N, K>>,
        ) => Promise<Page<Row<D, Related<D, N, K>>>>
      : (id: ID) => Promise<Row<D, Related<D, N, K>> | null>;
  };
};
export type Mutation<D extends Schema, N extends Name<D>> =
  | (M<D, N>["canCreate"] extends true
      ? { action: "create"; input: Input<D, N> }
      : never)
  | { action: "update"; id: ID; input: Partial<Input<D, N>> }
  | { action: "delete"; id: ID };
export type Collection<D extends Schema, N extends Name<D>> = ReadCollection<
  D,
  N
> &
  (M<D, N>["canCreate"] extends true
    ? {
        create(
          input: Input<D, N>,
          options?: WriteOptions<Row<D, N>>,
        ): Promise<Row<D, N>>;
      }
    : unknown) &
  (InputKeys<D, N> extends never
    ? unknown
    : {
        update(
          id: ID,
          input: Partial<Input<D, N>>,
          options?: WriteOptions<Row<D, N>>,
        ): Promise<Row<D, N>>;
        delete(id: ID, options?: WriteOptions<Row<D, N>>): Promise<void>;
        mutationOptions(): MutationObserverOptions<
          Row<D, N> | void,
          Error,
          Mutation<D, N>
        >;
        mutation(): MutationObserver<Row<D, N> | void, Error, Mutation<D, N>>;
      });
export type Forest<D extends Schema> = SessionClient<D> & {
  [
    N in Name<D> as M<D, N>["table"] extends
      | keyof SessionClient<D>
      | "then"
      | "auth"
      | "storage"
      | "realtime"
      | "plugin"
      ? never
      : M<D, N>["table"]
  ]: Collection<D, N>;
};
export type { InfiniteData };
