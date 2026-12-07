import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { downgradeTrueColor } from "@/features/console/ansi";
import {
  KLARSICHT_PALETTE_256,
  nearestPaletteIndex,
  PALETTE_256,
  terminalColorsCss,
} from "@/features/console/palette";

const cssFile = join(import.meta.dirname, "terminal-colors.css");
const ESC = String.fromCharCode(27);

describe("terminal palette (S2: ANSI colours under the strict CSP)", () => {
  it("terminal-colors.css is generated from palette.ts", () => {
    // Regenerate with: UPDATE_TERMINAL_CSS=1 pnpm exec vitest run src/features/console/palette.test.ts
    if (process.env.UPDATE_TERMINAL_CSS === "1") writeFileSync(cssFile, terminalColorsCss());
    expect(readFileSync(cssFile, "utf8")).toBe(terminalColorsCss());
  });

  it("covers every palette class, the inverse class and the text attributes", () => {
    const css = terminalColorsCss();
    for (let index = 0; index < 256; index += 1) {
      expect(css).toContain(`.xterm-fg-${index} {`);
      expect(css).toContain(`.xterm-bg-${index} {`);
    }
    expect(css).toContain(".xterm-fg-1 { color: #cc0000; }");
    expect(css).toContain(".xterm-fg-257 {");
    expect(css).toContain(".xterm-bg-257 {");
    expect(css).toContain("span.xterm-bold { font-weight: bold; }");
    expect(css).toContain("span.xterm-italic { font-style: italic; }");
  });

  it("matches xterm.js's default 256-colour palette", () => {
    expect(PALETTE_256).toHaveLength(256);
    expect(PALETTE_256[16]).toEqual([0, 0, 0]);
    expect(PALETTE_256[196]).toEqual([255, 0, 0]);
    expect(PALETTE_256[231]).toEqual([255, 255, 255]);
    expect(PALETTE_256[232]).toEqual([8, 8, 8]);
    expect(PALETTE_256[255]).toEqual([238, 238, 238]);
  });

  it("finds the nearest palette colour for true colours", () => {
    expect(nearestPaletteIndex(255, 0, 0)).toBe(196);
    expect(nearestPaletteIndex(250, 5, 3)).toBe(196);
    expect(nearestPaletteIndex(0, 0, 0)).toBe(16);
    expect(nearestPaletteIndex(128, 128, 128)).toBe(244);
  });

  // Task: TASK-0445 AC-02
  it("ships opaque Klarsicht foregrounds without rewriting ANSI backgrounds", () => {
    expect(KLARSICHT_PALETTE_256).toHaveLength(256);
    const css = terminalColorsCss();
    for (const [index, color] of KLARSICHT_PALETTE_256.entries()) {
      const hex = `#${color.map((channel) => channel.toString(16).padStart(2, "0")).join("")}`;
      expect(css).toContain(
        `.klarsicht .halvo-terminal .xterm .xterm-fg-${index} { color: ${hex}; }`,
      );
      expect(css).toContain(
        `.klarsicht .halvo-terminal .xterm .xterm-fg-${index}.xterm-dim { color: ${hex}; }`,
      );
    }
    expect(css).not.toContain(".klarsicht .halvo-terminal .xterm .xterm-bg-");
  });
});

describe("downgradeTrueColor", () => {
  it.each([
    [`${ESC}[38;2;255;0;0mred`, `${ESC}[38;5;196mred`],
    [`${ESC}[1;48;2;0;0;0;38;2;250;5;3mx${ESC}[0m`, `${ESC}[1;48;5;16;38;5;196mx${ESC}[0m`],
    [`${ESC}[38:2::255:0:0mx`, `${ESC}[38:5:196mx`],
    [`${ESC}[38:2:255:0:0mx`, `${ESC}[38:5:196mx`],
    [`${ESC}[38;5;2;1mkeep`, `${ESC}[38;5;2;1mkeep`],
    [`${ESC}[31mplain`, `${ESC}[31mplain`],
    ["no escapes", "no escapes"],
    [`${ESC}[2Kcursor ops stay`, `${ESC}[2Kcursor ops stay`],
  ])("%j → %j", (input, expected) => {
    expect(downgradeTrueColor(input)).toBe(expected);
  });
});
