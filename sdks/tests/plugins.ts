import { createForest } from "@forest/sdk";
import { createPlugin, type PluginContract } from "@forest/sdk/plugins";

// The same public literal format emitted in sdk/actions.ts by the CLI.
export const contract = {
  schema_version: 1,
  id: "north/trails",
  version: "v1.2.0",
  actions: {
    inspect: {
      method: "POST",
      path: "/plugins/north/trails/inspect",
      description: "Check current trail conditions",
      input: {
        slug: { type: "string" },
        day: { type: "integer", optional: true },
      },
      output: {
        open: { type: "boolean" },
        length: { type: "number", optional: true },
      },
      read_only: true,
    },
    close: {
      method: "POST",
      path: "/plugins/north/trails/close",
      description: "Close one trail",
      input: {
        id: { type: "integer" },
        notify: { type: "boolean" },
      },
      output: { count: { type: "integer" } },
      read_only: false,
      permission: "trails.close",
      approval: true,
    },
  },
} as const satisfies PluginContract;

export async function checkPluginTypes(
  schema: typeof import("./forest.generated.js").schema,
) {
  const api = createForest({ schema });
  const direct = createPlugin(contract);
  const scoped = api.plugin(contract);
  const result = await direct.inspect({ slug: "cedar" });
  const open: boolean = result.open;
  const length: number | undefined = result.length;
  const count: number = (
    await scoped.close({ id: 21, notify: false }, { signal: api.signal })
  ).count;
  await scoped.inspect({ slug: "cedar", day: 2 });
  // @ts-expect-error This operation is not exported to the SDK.
  await direct.admin();
  // @ts-expect-error Slug is required.
  await direct.inspect({ day: 1 });
  // @ts-expect-error A string cannot stand in for a boolean.
  await scoped.close({ id: 1, notify: "yes" });
  // @ts-expect-error Permissions belong to the server.
  await scoped.close({ id: 1, notify: false, approval: true });
  // @ts-expect-error Optional fields can be absent.
  const always: number = result.length;
  // @ts-expect-error Responses contain only declared fields.
  void (await scoped.inspect({ slug: "cedar" })).secret;
  return { open, length, count, always };
}
