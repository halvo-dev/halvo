// Task: TASK-0603
// scripts/precompress.mjs leaves the message catalogs compressed only; the panel
// unpacks the .gz for a client that takes no copy (internal/panel/webui).
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { brotliDecompressSync, gunzipSync } from "node:zlib";
import { afterEach, beforeEach, expect, it } from "vitest";

const TEXT = "export const messages = {};\n".repeat(50);
let dist: string;

beforeEach(() => {
  dist = mkdtempSync(join(tmpdir(), "halvo-precompress-"));
  mkdirSync(join(dist, "assets"));
});
afterEach(() => rmSync(dist, { recursive: true }));

const write = (name: string, text: string) => writeFileSync(join(dist, name), text);
const precompress = () =>
  spawnSync(process.execPath, [join(process.cwd(), "scripts/precompress.mjs"), dist], {
    encoding: "utf8",
  });

it("keeps only the copies of a catalog, and every other file", () => {
  write("index.html", TEXT);
  for (const name of ["messages-Ab_1", "messages-signed-in-Cd-2", "file-messages-Ef3", "app-1"]) {
    write(`assets/${name}.js`, TEXT);
  }
  expect(precompress()).toMatchObject({ status: 0, stderr: "" });
  expect(readdirSync(dist).sort()).toEqual([
    "assets",
    "index.html",
    "index.html.br",
    "index.html.gz",
  ]);
  const copies = (name: string) => [`${name}.js.br`, `${name}.js.gz`];
  expect(readdirSync(join(dist, "assets")).sort()).toEqual(
    [
      "app-1.js",
      ...copies("app-1"),
      "file-messages-Ef3.js",
      ...copies("file-messages-Ef3"),
      ...copies("messages-Ab_1"),
      ...copies("messages-signed-in-Cd-2"),
    ].sort(),
  );
  const copy = (suffix: string) => readFileSync(join(dist, `assets/messages-Ab_1.js${suffix}`));
  expect(gunzipSync(copy(".gz")).toString()).toBe(TEXT);
  expect(brotliDecompressSync(copy(".br")).toString()).toBe(TEXT);
});

it("fails the build over a catalog without a .gz, and keeps the file", () => {
  write("assets/messages-tiny.js", "x");
  const { status, stderr } = precompress();
  expect(status).not.toBe(0);
  expect(stderr).toContain("messages-tiny.js: no smaller .gz");
  expect(readdirSync(join(dist, "assets"))).toEqual(["messages-tiny.js"]);
});
