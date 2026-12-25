import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import {
  KLARSICHT_PALETTE_256,
  TERMINAL_BACKGROUND,
  TERMINAL_FOREGROUND,
} from "@/features/console/palette";

// TASK-0254 AC-02/AC-04, TASK-0262 AC-01: every token pair the app uses for
// text (4.5:1) and for non-text UI such as control borders, focus rings, state
// map symbols and chart lines (3:1, WCAG 1.4.11) is checked here against the
// values in styles.css, in both themes. The test parses the stylesheet (hex
// and oklch values), so it fails as soon as a token changes in a way that
// breaks a pair.

const css = readFileSync(join(import.meta.dirname, "../../styles.css"), "utf8");

function block(selector: string): Record<string, string> {
  const start = css.indexOf(`${selector} {`);
  if (start < 0) throw new Error(`no ${selector} block`);
  const end = css.indexOf("\n}", start);
  const tokens: Record<string, string> = {};
  for (const match of css
    .slice(start, end)
    .matchAll(/--([a-z0-9-]+):\s*(oklch\([^)]*\)|var\(--[a-z0-9-]+\)|#[0-9a-fA-F]{6}\b)/g)) {
    tokens[match[1] as string] = match[2] as string;
  }
  return tokens;
}

type Rgb = [number, number, number];

/** oklch(L C H) → linear sRGB (Björn Ottosson's matrices), clamped to the gamut. */
function oklchToLinear(value: string): Rgb {
  const parts = /oklch\(\s*([\d.]+)\s+([\d.]+)\s+([\d.]+)/.exec(value);
  if (parts === null) throw new Error(`not oklch: ${value}`);
  const l = Number(parts[1]);
  const c = Number(parts[2]);
  const h = (Number(parts[3]) * Math.PI) / 180;
  const a = c * Math.cos(h);
  const b = c * Math.sin(h);
  const l_ = (l + 0.3963377774 * a + 0.2158037573 * b) ** 3;
  const m_ = (l - 0.1055613458 * a - 0.0638541728 * b) ** 3;
  const s_ = (l - 0.0894841775 * a - 1.291485548 * b) ** 3;
  const clamp = (x: number) => Math.min(1, Math.max(0, x));
  return [
    clamp(4.0767416621 * l_ - 3.3077115913 * m_ + 0.2309699292 * s_),
    clamp(-1.2684380046 * l_ + 2.6097574011 * m_ - 0.3413193965 * s_),
    clamp(-0.0041960863 * l_ - 0.7034186147 * m_ + 1.707614701 * s_),
  ];
}

/** #rrggbb → linear sRGB. */
function hexToLinear(value: string): Rgb {
  const channel = (offset: number) => {
    const c = Number.parseInt(value.slice(offset, offset + 2), 16) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return [channel(1), channel(3), channel(5)];
}

function luminance(value: string): number {
  const [r, g, b] = value.startsWith("#") ? hexToLinear(value) : oklchToLinear(value);
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(fg: string, bg: string): number {
  const [hi, lo] = [luminance(fg), luminance(bg)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

const surfaces = [
  "background",
  "card",
  "popover",
  "muted",
  "subtle",
  "sidebar",
  "sidebar-accent",
];

/** [foreground token, background tokens] for text: 4.5:1. */
const textPairs: [string, string[]][] = [
  ["foreground", surfaces],
  ["muted-foreground", surfaces],
  ["faint-foreground", ["background", "card", "subtle", "sidebar"]],
  ["secondary-foreground", ["secondary"]],
  ["accent-foreground", ["accent"]],
  ["sidebar-foreground", ["sidebar", "sidebar-accent"]],
  ["sidebar-accent-foreground", ["sidebar-accent"]],
  ["primary-foreground", ["primary", "primary-hover"]],
  // The filled primary action, apricot with dark text in both themes.
  ["cta-foreground", ["cta", "cta-hover"]],
  // Quiet tags and the offline pill; a destructive button at rest and on hover.
  ["muted-foreground", ["secondary"]],
  ["destructive", ["secondary", "accent"]],
  ["primary", ["background", "card", "popover", "subtle", "sidebar"]],
  ["destructive", ["background", "card", "popover", "subtle", "danger-soft"]],
  ["destructive-foreground", ["destructive"]],
  ["success-foreground", ["background", "card", "popover", "success-soft"]],
  ["warning-foreground", ["background", "card", "popover", "warning-soft"]],
  ["info-foreground", ["background", "card", "popover", "info-soft"]],
  [
    "foreground",
    ["success-soft", "warning-soft", "danger-soft", "info-soft", "accent", "secondary"],
  ],
];

/** Non-text UI (WCAG 1.4.11): 3:1. */
// The state map symbols (StateMark) sit on the page, on panels, in menus and
// on the sunken table heads and empty states.
const markSurfaces = ["background", "card", "popover", "subtle"];

const uiPairs: [string, string[]][] = [
  ["input", ["background", "card", "popover", "subtle"]],
  ["ring", ["background", "card", "popover", "sidebar", "muted", "subtle"]],
  ["primary", ["background", "card", "popover"]],
  ["chart-1", ["background", "card", "subtle"]],
  ["chart-2", ["background", "card", "subtle"]],
  ["chart-3", ["background", "card", "subtle"]],
  ["success-solid", markSurfaces],
  ["warning-solid", markSurfaces],
  ["danger-solid", [...markSurfaces, "danger-soft"]],
  ["info-solid", markSurfaces],
  ["neutral-solid", markSurfaces],
  // The cross cut into the filled "error" square.
  ["on-solid", ["danger-solid"]],
];

describe.each([
  ["light", false, false],
  ["dark", true, false],
  ["Klarsicht light", false, true],
  ["Klarsicht dark", true, true],
])("%s theme tokens", (_name, dark, klarsicht) => {
  const theme = {
    ...block(":root"),
    ...(dark ? block(".dark") : {}),
    ...(klarsicht ? block(".klarsicht") : {}),
    ...(klarsicht && dark ? block(".dark.klarsicht") : {}),
  };
  const textMinimum = klarsicht ? 7 : 4.5;
  const uiMinimum = klarsicht ? 4.5 : 3;
  const value = (token: string, seen = new Set<string>()): string => {
    if (seen.has(token)) throw new Error(`cyclic token --${token}`);
    seen.add(token);
    const found = theme[token];
    if (found === undefined) throw new Error(`token --${token} missing`);
    const alias = /^var\(--([a-z0-9-]+)\)$/.exec(found)?.[1];
    return alias === undefined ? found : value(alias, seen);
  };

  for (const [fg, bgs] of textPairs) {
    for (const bg of bgs) {
      // Task: TASK-0445 AC-02
      it(`text --${fg} on --${bg} ≥ ${textMinimum}:1`, () => {
        expect(contrast(value(fg), value(bg))).toBeGreaterThanOrEqual(textMinimum);
      });
    }
  }
  for (const [fg, bgs] of uiPairs) {
    for (const bg of bgs) {
      // Task: TASK-0445 AC-02
      it(`ui --${fg} on --${bg} ≥ ${uiMinimum}:1`, () => {
        expect(contrast(value(fg), value(bg))).toBeGreaterThanOrEqual(uiMinimum);
      });
    }
  }
  if (klarsicht) {
    const editorSurfaces = [
      "editor-selection-background",
      "editor-selection-match-background",
      "editor-search-match-background",
      "editor-search-selected-background",
      "editor-bracket-match-background",
    ];
    const additionalTextPairs: [string, string[]][] = [
      ["foreground", editorSurfaces],
      ["card-foreground", ["card"]],
      ["popover-foreground", ["popover"]],
      ["muted-foreground", ["accent", "secondary"]],
      ["faint-foreground", [...surfaces, "accent", "secondary"]],
      ...["keyword", "string", "number", "atom", "property", "comment"].map(
        (name): [string, string[]] => [
          `syntax-${name}`,
          [...surfaces, "accent", "secondary", ...editorSurfaces],
        ],
      ),
    ];
    for (const [fg, bgs] of additionalTextPairs) {
      for (const bg of bgs) {
        // Task: TASK-0445 AC-02
        it(`Klarsicht text --${fg} on --${bg} ≥ 7:1`, () => {
          expect(contrast(value(fg), value(bg))).toBeGreaterThanOrEqual(7);
        });
      }
    }
    for (const bg of [...surfaces, "accent", "secondary"]) {
      // Task: TASK-0445 AC-02
      it(`Klarsicht control boundary --border-strong on --${bg} ≥ 4.5:1`, () => {
        expect(contrast(value("border-strong"), value(bg))).toBeGreaterThanOrEqual(4.5);
      });
    }
    // Task: TASK-0445 AC-02
    it("primary hover has a distinct shade and a high-contrast inset cue", () => {
      expect(contrast(value("primary"), value("primary-hover"))).toBeGreaterThanOrEqual(1.15);
      for (const background of ["primary", "primary-hover"]) {
        expect(contrast(value("primary-foreground"), value(background))).toBeGreaterThanOrEqual(4.5);
      }
    });
    // Task: TASK-0445 AC-02
    it("the bracket outline remains visible on its Klarsicht highlight", () => {
      expect(contrast(value("ring"), value("editor-bracket-match-background"))).toBeGreaterThanOrEqual(4.5);
    });
    // Task: TASK-0445 AC-02
    it("Klarsicht danger boundary on its soft fill ≥ 4.5:1", () => {
      expect(contrast(value("danger-line"), value("danger-soft"))).toBeGreaterThanOrEqual(4.5);
    });
  }
});

describe("Klarsicht terminal text (dark ground in both page schemes)", () => {
  // Task: TASK-0445 AC-02
  it("default and inverse text reach AAA", () => {
    expect(contrast(TERMINAL_FOREGROUND, TERMINAL_BACKGROUND)).toBeGreaterThanOrEqual(7);
  });
  for (const [index, color] of KLARSICHT_PALETTE_256.entries()) {
    // Task: TASK-0445 AC-02
    it(`palette ${index}, including dim, reaches AAA on the terminal ground`, () => {
      const hex = `#${color.map((channel) => channel.toString(16).padStart(2, "0")).join("")}`;
      expect(contrast(hex, TERMINAL_BACKGROUND)).toBeGreaterThanOrEqual(7);
    });
  }
});
