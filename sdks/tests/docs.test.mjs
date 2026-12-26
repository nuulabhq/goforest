import test from "node:test";
import assert from "node:assert/strict";
import {
  readFileSync,
  writeFileSync,
  copyFileSync,
  mkdtempSync,
  rmSync,
  mkdirSync,
  symlinkSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { execFileSync } from "node:child_process";

// Use the exact ESM exports installed by a frontend. The workspace packages
// have different names for the framework and offline entry points.
function examples(name) {
  const markdown = readFileSync(
    resolve("../docs/content/sdks", name + ".md"),
    "utf8",
  );
  const blocks = [...markdown.matchAll(/```(tsx?)\n([\s\S]*?)\n```/g)];
  assert.ok(blocks.length, "missing TypeScript examples in " + name);
  return blocks.map((m) => ({ lang: m[1], code: m[2] }));
}

test("the universal client, auth and service guides compile against the portable SDK", (t) => {
  const dir = mkdtempSync(resolve(".sdk-guides-"));
  t.after(() => rmSync(dir, { force: true, recursive: true }));
  mkdirSync(join(dir, "node_modules/@forest"), { recursive: true });
  symlinkSync(
    resolve("bundle"),
    join(dir, "node_modules/@forest/sdk"),
    "junction",
  );
  mkdirSync(join(dir, "sdk"));
  copyFileSync(
    "tests/forest.generated.ts",
    join(dir, "sdk/forest.generated.ts"),
  );
  const files = [];
  function add(name, source) {
    const path = join(dir, name);
    files.push(path);
    writeFileSync(path, source + "\n");
  }
  const queries = [
    'import {shop} from "./shop"',
    "declare const encryptedStore: Store",
  ];
  add(
    "first-order.ts",
    examples("../21-sdks")
      .map((block) => block.code)
      .join("\n"),
  );
  for (const { lang, code } of examples("01-universal-sdk")) {
    if (lang === "tsx") add("screen.tsx", code);
    else if (code.includes("export const shop =")) add("shop.ts", code);
    else if (code.includes("function loadPage(")) add("ssr.ts", code);
    else if (code.includes("function attachMobile(")) add("mobile.ts", code);
    else queries.push(code);
  }
  add("queries.ts", queries.join("\n"));
  for (const page of ["03-sdk-services", "05-identity-providers", "07-account-mail"]) {
    add(
      page + ".ts",
      examples(page)
        .map((s) => s.code)
        .join("\n"),
    );
  }
  try {
    execFileSync(
      process.execPath,
      [
        resolve("node_modules/typescript/bin/tsc"),
        "--noEmit",
        "--strict",
        "--module",
        "esnext",
        "--moduleResolution",
        "bundler",
        "--target",
        "es2022",
        "--lib",
        "es2023,dom,dom.iterable",
        "--jsx",
        "react-jsx",
        ...files,
      ],
      { encoding: "utf8" },
    );
  } catch (error) {
    assert.fail(error.stdout || error.message);
  }
});
