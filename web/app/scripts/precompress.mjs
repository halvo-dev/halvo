// Audit WEB-01 (TASK-0187): writes a Brotli (.br) and a gzip (.gz) copy next to
// every text file of the production build, so the panel serves them by
// Accept-Encoding without compressing at request time
// (internal/panel/webui). A copy that is not smaller than its file is not
// written. The output is deterministic: Brotli has no header fields, and the
// gzip header carries no name and a zero mtime; its OS byte is fixed to Unix,
// so a build on another platform yields the same bytes.
//
// TASK-0603: of the message catalogs only the copies stay. Uncompressed, those of
// 32 languages weigh more than all other files together, and every browser takes a
// copy; for another client the panel unpacks the .gz. `vite preview` cannot, so it
// needs the output of `vite build` alone.
//
// Usage: node scripts/precompress.mjs [dist directory, default ./dist]
import { readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { extname, join, relative, resolve, sep } from "node:path";
import { promisify } from "node:util";
import { brotliCompress, constants, gzip } from "node:zlib";

const COMPRESSIBLE = new Set([
  ".css",
  ".html",
  ".js",
  ".json",
  ".map",
  ".mjs",
  ".svg",
  ".txt",
  ".webmanifest",
  ".xml",
]);
/** As `catalogPrefix` in internal/panel/webui/webui.go. */
const CATALOG = /^assets\/messages-[^/]+\.js$/;
const GZIP_OS_BYTE = 9;
const GZIP_OS_UNIX = 3;

const brotli = promisify(brotliCompress);
const gz = promisify(gzip);

const dist = resolve(process.argv[2] ?? join(import.meta.dirname, "..", "dist"));

/** The regular files below dir, in a stable order. */
function files(dir) {
  return readdirSync(dir, { withFileTypes: true, recursive: true })
    .filter((entry) => entry.isFile() && COMPRESSIBLE.has(extname(entry.name)))
    .map((entry) => join(entry.parentPath, entry.name))
    .sort();
}

async function compress(file) {
  const data = readFileSync(file);
  const [br, gzipped] = await Promise.all([
    brotli(data, {
      params: {
        [constants.BROTLI_PARAM_MODE]: constants.BROTLI_MODE_TEXT,
        [constants.BROTLI_PARAM_QUALITY]: constants.BROTLI_MAX_QUALITY,
        [constants.BROTLI_PARAM_SIZE_HINT]: data.length,
      },
    }),
    gz(data, { level: constants.Z_BEST_COMPRESSION }),
  ]);
  gzipped[GZIP_OS_BYTE] = GZIP_OS_UNIX;
  const isCatalog = CATALOG.test(relative(dist, file).replaceAll(sep, "/"));
  if (isCatalog && gzipped.length >= data.length) {
    throw new Error(`${relative(dist, file)}: no smaller .gz, and the panel needs one`);
  }
  let written = 0;
  for (const [suffix, out] of [
    [".br", br],
    [".gz", gzipped],
  ]) {
    if (out.length < data.length) {
      writeFileSync(file + suffix, out);
      written += 1;
    }
  }
  if (isCatalog) rmSync(file);
  return { raw: data.length, br: Math.min(br.length, data.length), written };
}

const list = files(dist);
const results = await Promise.all(list.map(compress));
const raw = results.reduce((sum, r) => sum + r.raw, 0);
const br = results.reduce((sum, r) => sum + r.br, 0);
const written = results.reduce((sum, r) => sum + r.written, 0);
console.log(
  `precompress: ${list.length} files in ${relative(process.cwd(), dist) || "."}, ${written} copies, ${raw} bytes raw, ${br} bytes brotli`,
);
