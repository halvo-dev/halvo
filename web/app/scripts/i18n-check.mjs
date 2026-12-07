// Fails when the committed catalogs are stale or a locale has missing translations.
//   1. `lingui extract --clean` must not change any catalog (all source strings are extracted).
//   2. `lingui compile --strict` must succeed (no missing translations in any locale).
//
// On failure it prints what changed (a unified diff) and the exact command that fixes
// it. A common case is a catalog that holds the right entries in the wrong order: git
// merges the PO files line by line, so two branches that add neighbouring strings can
// leave an entry out of lingui's sort order. That is reported as "order only".
import { execFileSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, relative } from "node:path";

const appDir = new URL("../", import.meta.url).pathname;
const repoDir = join(appDir, "../..");
const localesDir = join(appDir, "src/locales");
const EXTRACT_FIX = "pnpm --dir web/app i18n:extract";
const MAX_DIFF_LINES = 200;

const raw = new Map();

/** The header date changes on every extract; it is not content. */
function withoutDate(text) {
  return text.replace(/^"POT-Creation-Date: .*\n/m, "");
}

function snapshot() {
  const out = new Map();
  for (const locale of readdirSync(localesDir)) {
    const file = join(localesDir, locale, "messages.po");
    try {
      const text = readFileSync(file, "utf8");
      if (!raw.has(file)) raw.set(file, text);
      out.set(file, withoutDate(text));
    } catch {
      out.set(file, null);
    }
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

const before = snapshot();
run(["extract", "--clean"]);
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

try {
  run(["compile", "--strict"]);
} catch {
  console.error(
    "\ni18n:check failed: missing translations (see above). Fill in the empty msgstr " +
      "entries in web/app/src/locales/de/messages.po, then run: pnpm --dir web/app i18n:check",
  );
  process.exit(1);
}
console.log("i18n:check passed: catalogs are current and complete.");
