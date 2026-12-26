// A portable local package for use before the first registry release.
// Keep ESM modules separate so bundlers can discard unused adapters.
import {
  copyFile,
  mkdir,
  readFile,
  writeFile,
  readdir,
  rm,
} from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { join } from "node:path";
const dir = new URL("../bundle/", import.meta.url);
const path = fileURLToPath(dir);
const names = ["auth", "storage", "realtime", "client", "sdk"];
const meta = async (name) =>
  JSON.parse(await readFile("packages/" + name + "/package.json", "utf8"));
const client = await meta("client");
const sdk = await meta("sdk");
await rm(dir, { recursive: true, force: true });
const output = {
  ...sdk,
  files: names,
  dependencies: client.dependencies,
  peerDependencies: client.peerDependencies,
  peerDependenciesMeta: client.peerDependenciesMeta,
  types: "./sdk/index.d.ts",
  exports: {},
};
delete output.scripts;
for (const name of names) {
  const from = "packages/" + name + "/dist";
  await mkdir(join(path, name), { recursive: true });
  for (const file of await readdir(from)) {
    if (!/\.(?:js|d\.ts)$/.test(file)) continue;
    const data = await readFile(join(from, file), "utf8");
    await writeFile(
      join(path, name, file),
      data.replace(
        /(["'])@forest\/(client|auth|realtime|storage)(?:\/([a-z]+))?\1/g,
        (_match, quote, pkg, entry) =>
          quote + "../" + pkg + "/" + (entry ?? "index") + ".js" + quote,
      ),
    );
  }
  for (const key of Object.keys((await meta(name)).exports)) {
    const entry = key === "." ? "index" : key.slice(2);
    const exported = key === "." && name !== "sdk" ? "./" + name : key;
    const target = "./" + name + "/" + entry;
    output.exports[exported] = {
      types: target + ".d.ts",
      import: target + ".js",
    };
  }
}
await writeFile(
  join(path, "package.json"),
  JSON.stringify(output, null, 2) + "\n",
);

await copyFile("../LICENSE", join(path, "LICENSE"));
