// Fails when the committed catalogs are stale or a locale has missing translations.
//   1. `lingui extract --clean` must not change any catalog (all source strings are extracted).
//   2. No translation may be missing.
// Both apply to en and de. The other catalogs are reviewed by the community and hold
// translated messages only, so messages may be missing there.
//   3. In every catalog no message may be unknown, repeated, fuzzy, malformed, or have other
//      placeholders, tags or plural forms than it needs, and a catalog may not be empty
//      (i18n-catalogs.ts).
//
//   node scripts/i18n-check.mjs --missing pt_BR   lists what a locale lacks, as PO entries
//   node scripts/i18n-check.mjs --prune           drops the messages that no longer exist
//
// On failure it prints what changed (a unified diff) and the exact command that fixes
// it. A common case is a catalog that holds the right entries in the wrong order: git
// merges the PO files line by line, so two branches that add neighbouring strings can
// leave an entry out of lingui's sort order. That is reported as "order only".
import { execFileSync } from "node:child_process";
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, relative } from "node:path";
import {
  catalogProblems,
  missingMessages,
  parseCatalog,
  pruned,
  repeatedMessages,
} from "./i18n-catalogs.ts";

const appDir = new URL("../", import.meta.url).pathname;
const repoDir = join(appDir, "../..");
const localesDir = join(appDir, "src/locales");
const EXTRACT_FIX = "pnpm --dir web/app i18n:extract";
const PRUNE_FIX = "pnpm --dir web/app i18n:prune";
/** Extracted in full and complete; the community reviews the others. */
const MAINTAINED = ["en", "de"];
const MAX_DIFF_LINES = 200;

const raw = new Map();

/** Every locale: the BCP 47 tag by its directory (pt_BR for pt-BR). */
const tags = new Map(
  Object.keys(JSON.parse(readFileSync(join(localesDir, "locales.json"), "utf8"))).map((tag) => [
    tag.replaceAll("-", "_"),
    tag,
  ]),
);

function catalogFile(directory) {
  return join(localesDir, directory, "messages.po");
}

function english() {
  return parseCatalog("en", readFileSync(catalogFile("en"), "utf8"));
}

/** The directories of the community-reviewed catalogs that exist. */
function communityCatalogs() {
  return [...tags.keys()].filter(
    (directory) => !MAINTAINED.includes(directory) && existsSync(catalogFile(directory)),
  );
}

async function printMissing(name) {
  const directory = name?.replaceAll("-", "_");
  const tag = tags.get(directory);
  if (tag === undefined) {
    console.error(
      `usage: pnpm --dir web/app i18n:missing <locale>, one of: ${[...tags.keys()].join(" ")}`,
    );
    process.exit(2);
  }
  const file = catalogFile(directory);
  const catalog = existsSync(file) ? await parseCatalog(tag, readFileSync(file, "utf8")) : {};
  const source = await english();
  const { count, po } = await missingMessages(tag, catalog, source);
  process.stdout.write(po);
  console.error(`${directory}: ${count} of ${Object.keys(source).length} messages are missing`);
}

async function prune() {
  const source = await english();
  for (const directory of communityCatalogs()) {
    const file = catalogFile(directory);
    const { removed, po } = await pruned(tags.get(directory), readFileSync(file, "utf8"), source);
    if (removed > 0) writeFileSync(file, po);
    console.log(`${directory}: ${removed} messages removed`);
  }
}

/** Every problem of the existing catalogs, and how far the community-reviewed ones are. */
async function checkCatalogs() {
  const problems = readdirSync(localesDir, { withFileTypes: true })
    .filter((entry) => entry.isDirectory() && !tags.has(entry.name))
    .map((entry) => `${entry.name}: not a locale of src/locales/locales.json`);
  const source = await english();
  const total = Object.keys(source).length;
  const state = [];
  for (const directory of [...MAINTAINED, ...communityCatalogs()]) {
    const tag = tags.get(directory);
    const po = readFileSync(catalogFile(directory), "utf8");
    const catalog = await parseCatalog(tag, po);
    for (const problem of [...repeatedMessages(po), ...catalogProblems(tag, catalog, source)]) {
      problems.push(`${directory}: ${problem}`);
    }
    if (!MAINTAINED.includes(directory)) {
      state.push(`${directory} ${Object.keys(catalog).length}/${total}`);
    }
  }
  return { problems, state };
}

/** The header date changes on every extract; it is not content. */
function withoutDate(text) {
  return text.replace(/^"POT-Creation-Date: .*\n/m, "");
}

function snapshot() {
  const out = new Map();
  for (const locale of MAINTAINED) {
    const file = catalogFile(locale);
    const text = readFileSync(file, "utf8");
    if (!raw.has(file)) raw.set(file, text);
    out.set(file, withoutDate(text));
  }
  return out;
}

/** The entries of a PO file (blocks separated by blank lines), without the header. */
function entries(text) {
  return text
    .split(/\n{2,}/)
    .map((block) => block.trim())
    .filter((block) => block !== "" && !block.startsWith('msgid ""\nmsgstr ""'));
}

function msgidOf(block) {
  return block.match(/^msgid (".*")$/m)?.[1] ?? block.split("\n")[0];
}

/** True when both catalogs hold the same entries and only their order differs. */
function sameEntries(before, after) {
  const a = entries(before).sort();
  const b = entries(after).sort();
  return a.length === b.length && a.every((block, index) => block === b[index]);
}

function unifiedDiff(file, before, after) {
  const dir = mkdtempSync(join(tmpdir(), "i18n-check-"));
  const name = relative(repoDir, file);
  const left = join(dir, "committed.po");
  const right = join(dir, "extracted.po");
  writeFileSync(left, before);
  writeFileSync(right, after);
  let out = "";
  try {
    execFileSync("git", ["diff", "--no-index", "--no-color", "-U2", left, right], {
      encoding: "utf8",
    });
  } catch (error) {
    // `git diff --no-index` exits 1 when the files differ; stdout holds the diff.
    out = typeof error.stdout === "string" ? error.stdout : "";
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
  const lines = out
    .split("\n")
    .filter((line) => !line.startsWith("diff --git") && !line.startsWith("index "))
    .map((line) =>
      line.startsWith("--- ")
        ? `--- ${name} (committed)`
        : line.startsWith("+++ ")
          ? `+++ ${name} (lingui extract --clean)`
          : line,
    );
  if (lines.length > MAX_DIFF_LINES) {
    const rest = lines.length - MAX_DIFF_LINES;
    return [...lines.slice(0, MAX_DIFF_LINES), `… ${rest} more lines`].join("\n");
  }
  return lines.join("\n");
}

function run(args) {
  execFileSync("lingui", args, { stdio: "inherit" });
}

async function check() {
  const before = snapshot();
  run(["extract", "--clean", "--locale", MAINTAINED.join(",")]);
  const after = snapshot();

  const stale = [...after].filter(([file, content]) => before.get(file) !== content);
  if (stale.length > 0) {
    const report = [];
    let contentChanged = false;
    for (const [file, content] of stale) {
      const old = before.get(file) ?? "";
      const now = content ?? "";
      const orderOnly = sameEntries(old, now);
      if (!orderOnly) contentChanged = true;
      const name = relative(repoDir, file);
      if (orderOnly) {
        report.push(`${name}: order only (same entries; typical after a git merge)`);
      } else {
        const oldEntries = new Set(entries(old));
        const newEntries = new Set(entries(now));
        const added = [...newEntries].filter((block) => !oldEntries.has(block));
        const gone = [...oldEntries].filter((block) => !newEntries.has(block));
        const ids = [
          ...added.map((block) => `\n    + ${msgidOf(block)}`),
          ...gone.map((block) => `\n    - ${msgidOf(block)}`),
        ];
        report.push(
          `${name}: ${added.length} entries new or changed, ${gone.length} removed or changed` +
            ids.slice(0, 20).join(""),
        );
      }
      report.push(unifiedDiff(file, old, now));
    }
    console.error(
      "\ni18n:check failed: the committed catalogs differ from `lingui extract --clean`.\n\n" +
        `${report.join("\n\n")}\n\n` +
        "The check has already written the extracted catalogs. To fix it (from the repository root):\n" +
        `  ${EXTRACT_FIX}\n` +
        (contentChanged
          ? "  # translate the new German strings in web/app/src/locales/de/messages.po (msgstr)\n"
          : "") +
        "  git add web/app/src/locales && git commit\n",
    );
    process.exit(1);
  }

  // Nothing but the header date changed: restore the committed files byte for byte.
  for (const [file, content] of raw) writeFileSync(file, content);

  const { problems, state } = await checkCatalogs();
  if (problems.length > 0) {
    console.error(
      `\ni18n:check failed:\n  ${problems.join("\n  ")}\n\n` +
        "Correct the msgstr entries in web/app/src/locales, then run: pnpm --dir web/app i18n:check\n" +
        "This removes messages that no longer exist, or have no translation, from the\n" +
        `community-reviewed catalogs: ${PRUNE_FIX}\n`,
    );
    process.exit(1);
  }
  console.log(
    "i18n:check passed: en and de are current and complete; " +
      `community-reviewed (what is missing reads English): ${state.join(", ") || "none yet"}.`,
  );
}

const [mode, locale] = process.argv.slice(2);
if (mode === "--missing") await printMissing(locale);
else if (mode === "--prune") await prune();
else await check();
