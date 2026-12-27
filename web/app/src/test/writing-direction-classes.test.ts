// TASK-0676 AC-01: the app is used from right to left too, so a class names
// the start and the end of a line, not the left and the right side (`ms-2`,
// `end-0`, `text-start`). A side of the screen that is meant says why, in a
// comment "physical: <reason>" on the line or in the three lines above.
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { describe, expect, it } from "vitest";

const SRC = join(import.meta.dirname, "..");
/** Generated catalogs, and mocks, which render nothing. */
const SKIPPED = new Set(["locales", "mocks"]);

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return SKIPPED.has(entry.name) ? [] : sourceFiles(path);
    return /\.tsx?$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name) ? [path] : [];
  });
}

const VALUE = String.raw`(?:\d[\d.]*(?:/\d+)?|px|auto|full|\[[^\]\s]+\]|\([^)\s]+\))`;
/** One class: its variants, then a utility that names a side of the screen. */
const CLASS = new RegExp(
  String.raw`(?<=^|[\s"'\`])((?:[^\s"'\`]*:)?)-?(?:` +
    [
      `(?:scroll-)?(?:ml|mr|pl|pr)-${VALUE}`,
      `(?:left|right)-${VALUE}`,
      "(?:text|float|clear)-(?:left|right)",
      String.raw`border-[lr](?:-[^\s"'\`]+)?`,
      String.raw`rounded-(?:l|r|tl|tr|bl|br)(?:-[^\s"'\`]+)?`,
      "origin-(?:(?:top|bottom)-)?(?:left|right)",
      `translate-x-${VALUE}`,
      String.raw`slide-(?:in-from|out-to)-(?:left|right)[^\s"'\`]*`,
      "bg-(?:linear|gradient)-to-(?:[tb]?[lr])",
      String.raw`\[mask-image:[^\s"'\`]*to_(?:left|right)[^\s"'\`]*\]`,
    ].join("|") +
    String.raw`)(?=[\s"'\`]|$)`,
  "g",
);
const STYLE =
  /style=\{\{[^}]*\b(?:left|right|(?:margin|padding|border)(?:Left|Right)|textAlign: "(?:left|right)")\b/;
const COMMENT = /^\s*(?:\/\/|\/?\*|\{\/\*)/;

/** The lines that name a side of the screen without saying why. */
function violations(source: string): number[] {
  const lines = source.split("\n");
  return lines.flatMap((line, index) => {
    if (COMMENT.test(line)) return [];
    const found = [...line.matchAll(CLASS)].filter(([name, variants = ""]) => {
      // Said for one direction, or for the side a popup opened to.
      if (/(?:^|:)(?:rtl|ltr):|data-\[side=(?:left|right)\]:/.test(variants)) return false;
      // Centred on the screen: the same in both directions.
      if (/(?:^|:|-)(?:left|translate-x)-1\/2$/.test(name)) {
        return !(/\bleft-1\/2/.test(line) && line.includes("-translate-x-1/2"));
      }
      // Its mirror image stands beside it.
      const kind = /(origin|translate-x|slide|mask-image|bg-linear)/.exec(name)?.[1];
      return kind === undefined || !new RegExp(String.raw`rtl:[^\s"'\`]*${kind}`).test(line);
    });
    if (found.length === 0 && !STYLE.test(line)) return [];
    const above = lines.slice(Math.max(0, index - 3), index + 1).join("\n");
    return above.includes("physical: ") ? [] : [index + 1];
  });
}

describe("classes follow the writing direction", () => {
  it.each([
    ['className="ml-2"', true],
    ['className="flex -mr-1.5"', true],
    ['className="@max-3xl/rows:right-2"', true],
    ['className="[&>svg]:mr-1"', true],
    ['cn("text-left", on)', true],
    ["className={`flex pl-[3px]`}", true],
    ['className="border-l"', true],
    ['className="rounded-tl-lg"', true],
    ['className="hover:translate-x-0.5"', true],
    ['className="left-1/2"', true],
    ["style={{ left: 0 }}", true],
    ['className="ms-2 pe-1 text-start border-s rounded-ss-lg inset-x-0"', false],
    ['className="left-1/2 -translate-x-1/2"', false],
    ['className="origin-left rtl:origin-right"', false],
    ['className="pe-2 rtl:pl-2"', false],
    ['className="data-[side=left]:slide-in-from-right-2"', false],
    ['steam("left-4-dead-2", "Left 4 Dead 2")', false],
    ["// ml-2 was here", false],
    ['// physical: lines end at the right.\nclassName="right-3"', false],
  ])("%s", (source, broken) => {
    expect(violations(source).length > 0).toBe(broken);
  });

  it("no class names a side of the screen without a reason", () => {
    const broken = sourceFiles(SRC).flatMap((path) =>
      violations(readFileSync(path, "utf8")).map((line) => `${relative(SRC, path)}:${line}`),
    );
    expect(
      broken,
      'use start and end (ms-, pe-, end-, text-start), or say why: "physical: <reason>"',
    ).toEqual([]);
  });
});
