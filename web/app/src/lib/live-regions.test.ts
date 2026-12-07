// WCAG 4.1.3 (TASK-0153 review N1, fixed repo-wide in TASK-0154): a live
// region must be in the accessibility tree before its text changes, or screen
// readers do not announce the change. `display: none` while empty or by
// default (`empty:hidden`, `hidden`, also conditionally through `cn(…)`)
// removes it from the tree; an empty live region is hidden visually with
// `empty:sr-only` (or `sr-only`) instead, which keeps it present.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

const SRC = join(import.meta.dirname, "..");

/** The opening tag of a live region, across lines (JSX attributes may hold `{…}` with `>`). */
const LIVE_TAG =
  /<[a-z]+\b(?:[^>{]|\{(?:[^{}]|\{[^{}]*\})*\})*?(?:role="(?:status|log|alert)"|aria-live=)(?:[^>{]|\{(?:[^{}]|\{[^{}]*\})*\})*>/gs;
/** A `hidden` or `empty:hidden` class token (also inside a `cn(…)` string). */
const HIDDEN_TOKEN = /(?:^|[\s"'`])(?:[a-z-]+:)*hidden(?:[\s"'`]|$)/;

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return sourceFiles(path);
    return /\.tsx$/.test(entry.name) && !/\.test\.tsx$/.test(entry.name) ? [path] : [];
  });
}

function hiddenLiveRegions(source: string): string[] {
  const found: string[] = [];
  for (const match of source.matchAll(LIVE_TAG)) {
    // `aria-hidden` and the HTML `hidden` attribute are no class tokens; strip them first.
    const tag = match[0].replace(/aria-hidden=\{?["']?[a-z]*["']?\}?/g, "");
    const classes = [...tag.matchAll(/className=(?:"([^"]*)"|\{([\s\S]*)\})/g)]
      .map((m) => m[1] ?? m[2] ?? "")
      .join(" ");
    if (HIDDEN_TOKEN.test(classes) || /\shidden(?:[\s>=]|$)/.test(tag)) found.push(match[0]);
  }
  return found;
}

describe("live regions", () => {
  it("detects hidden live regions in any shape", () => {
    expect(hiddenLiveRegions(`<p role="status" className="text-sm empty:hidden">`)).toHaveLength(1);
    expect(
      hiddenLiveRegions(`<div\n  className={cn("text-sm", busy && "hidden")}\n  role="status"\n>`),
    ).toHaveLength(1);
    expect(hiddenLiveRegions(`<div aria-live="polite" className="hidden md:block">`)).toHaveLength(
      1,
    );
    expect(hiddenLiveRegions(`<p role="alert" hidden>`)).toHaveLength(1);
    expect(hiddenLiveRegions(`<p role="status" className="text-sm empty:sr-only">`)).toEqual([]);
    expect(hiddenLiveRegions(`<p role="status" className="sr-only" aria-hidden="false">`)).toEqual(
      [],
    );
    expect(hiddenLiveRegions(`<p className="empty:hidden" data-x>`)).toEqual([]);
  });

  it("are never display:none while empty", () => {
    const offenders: string[] = [];
    let scanned = 0;
    for (const file of sourceFiles(SRC)) {
      const source = readFileSync(file, "utf8");
      scanned += [...source.matchAll(LIVE_TAG)].length;
      for (const tag of hiddenLiveRegions(source)) {
        offenders.push(`${file.slice(SRC.length + 1)}: ${tag.replace(/\s+/g, " ")}`);
      }
    }
    expect(offenders).toEqual([]);
    // The scan is not vacuous: the app has dozens of live regions.
    expect(scanned).toBeGreaterThan(30);
  });
});
