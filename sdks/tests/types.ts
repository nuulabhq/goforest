import { createForest } from "@forest/sdk";
import { createQueue, type QueueOptions } from "@forest/client/offline";
import { useQuery, useMutation, useInfiniteQuery } from "@tanstack/react-query";
import { schema } from "./forest.generated.js";

const api = createForest({ schema, url: "https://example.org" });
const orders = api.orders;
export async function checkTypes(queue: QueueOptions) {
  await api.auth.signIn({ email: "x", password: "y", factor: "000000" });
  // @ts-expect-error The server owns authorization.
  await api.auth.signIn({ email: "x", password: "y", roles: ["admin"] });
  const rows = await orders.findMany({
    include: { customer: { orders: true } },
    where: { status: { in: ["paid", "pending"] } },
  });
  const customer: string | undefined = rows.items[0].customer?.name;
  const total: string | undefined = rows.items[0].customer?.orders[0].total;
  // @ts-expect-error Include the relation before reading it.
  void (await orders.get(45))?.customer;
  // @ts-expect-error The tenant field is private.
  void rows.items[0].tenant_id;
  // @ts-expect-error Fields are checked in filters.
  await orders.findMany({ where: { user_id: "123" } });
  // @ts-expect-error Enum value is not present.
  await orders.update("1", { status: "typo" });
  // @ts-expect-error Missing required fields.
  await orders.create({ total: "2" });
  // @ts-expect-error Wrong relation name.
  await orders.findMany({ include: { email: true } });
  // @ts-expect-error Wrong nested relation name.
  await orders.findMany({ include: { customer: { user: true } } });
  await createQueue(api, queue).enqueue("Order", {
    action: "update",
    id: 2,
    // @ts-expect-error Non-writable field.
    input: { tenant_id: "abc" },
  });
  const readonly = createForest({
    schema: {
      ...schema,
      models: {
        Order: {
          ...schema.models.Order,
          relations: {},
          writable: [],
          canCreate: false,
        },
      },
    },
  });
  // @ts-expect-error A read-only resource has no update method.
  await readonly.orders.update(1, { status: "pending" });
  return { customer, total };
}

export function useOrders() {
  const result = useQuery(
    orders.queryOptions({ include: { customer: true } }),
    api.queryClient,
  );
  const email: string | undefined = result.data?.items[0].customer?.email;
  const pages = useInfiniteQuery(
    orders.infiniteQueryOptions(),
    api.queryClient,
  );
  const amount: string | undefined = pages.data?.pages[0].items[0].total;
  const mutation = useMutation(orders.mutationOptions(), api.queryClient);
  mutation.mutate({ action: "update", id: 2, input: { status: "paid" } });
  return { email, amount };
}
