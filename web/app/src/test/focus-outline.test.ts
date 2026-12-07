// TASK-0480 (WCAG 2.4.7): in Tailwind 4 `outline-none` sets
// `--tw-outline-style: none`, and `focus-visible:outline-2` only sets the width
// and reads that variable for the style, so the focus outline never draws.
// The rule is kept simple and strict instead of analysing class expressions:
// every string literal and every template-literal chunk in `src` that sets a
// focus-visible outline width also sets `focus-visible:outline-solid` itself,
// wherever `outline-none` comes from (cn, clsx, twMerge, cva variants,
// conditional branches, nested templates).
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { describe, expect, it } from "vitest";

const SRC = join(import.meta.dirname, "..");

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return sourceFiles(path);
    return /\.tsx?$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name) ? [path] : [];
  });
}

const WIDTH = /(?:^|\s)focus-visible:outline-(?:\d+|\[[^\]\s]+\])(?=\s|$)/;
const SOLID = /(?:^|\s)focus-visible:outline-solid(?=\s|$)/;

/** A string piece of the source: a quoted literal or one chunk of a template literal. */
interface Piece {
  text: string;
  line: number;
}

/**
 * The string pieces of a TypeScript source: quoted literals and the text
 * chunks of template literals (split at `${`, nested templates included).
 * Comments are skipped; regular expression literals are not special-cased.
 */
function stringPieces(source: string): Piece[] {
  const pieces: Piece[] = [];
  // Brace depth per open `${`: a `}` at depth 0 resumes the template.
  const templates: number[] = [];
  let line = 1;
  let index = 0;

  function readTemplate() {
    // At the character after a backtick or after the `}` closing a `${`.
    let text = "";
    const start = line;
    while (index < source.length) {
      const char = source[index];
      if (char === "\\") {
        text += source.slice(index, index + 2);
        index += 2;
        continue;
      }
      if (char === "`") {
        index += 1;
        pieces.push({ text, line: start });
        return;
      }
      if (char === "$" && source[index + 1] === "{") {
        index += 2;
        pieces.push({ text, line: start });
        templates.push(0);
        return;
      }
      if (char === "\n") line += 1;
      text += char;
      index += 1;
    }
  }

  while (index < source.length) {
    const char = source[index];
    const next = source[index + 1];
    if (char === "\n") {
      line += 1;
      index += 1;
    } else if (char === "/" && next === "/") {
      while (index < source.length && source[index] !== "\n") index += 1;
    } else if (char === "/" && next === "*") {
      const end = source.indexOf("*/", index + 2);
      const stop = end === -1 ? source.length : end + 2;
      line += source.slice(index, stop).split("\n").length - 1;
      index = stop;
    } else if (char === '"' || char === "'") {
      let text = "";
      index += 1;
      while (index < source.length && source[index] !== char && source[index] !== "\n") {
        if (source[index] === "\\") {
          text += source.slice(index, index + 2);
          index += 2;
        } else {
          text += source[index];
          index += 1;
        }
      }
      index += 1;
      pieces.push({ text, line });
    } else if (char === "`") {
      index += 1;
      readTemplate();
    } else if (char === "{" && templates.length > 0) {
      templates[templates.length - 1] = (templates.at(-1) ?? 0) + 1;
      index += 1;
    } else if (char === "}" && templates.length > 0) {
      index += 1;
      if (templates.at(-1) === 0) {
        templates.pop();
        readTemplate();
      } else {
        templates[templates.length - 1] = (templates.at(-1) ?? 1) - 1;
      }
    } else {
      index += 1;
    }
  }
  return pieces;
}

/** The lines whose string pieces set a focus-visible outline width without its style. */
function violations(source: string): number[] {
  return stringPieces(source)
    .filter((piece) => WIDTH.test(piece.text) && !SOLID.test(piece.text))
    .map((piece) => piece.line);
}

describe("focus outlines (WCAG 2.4.7)", () => {
  // The six cases of the TASK-0480 Codex review, each with its verdict.
  const CASES: { name: string; source: string; broken: boolean }[] = [
    {
      name: "clsx",
      source: 'clsx("outline-none", "focus-visible:outline-2 focus-visible:outline-ring")',
      broken: true,
    },
    {
      name: "twMerge",
      source: 'twMerge("outline-none focus-visible:outline-2 focus-visible:outline-ring")',
      broken: true,
    },
    {
      name: "nested template",
      source:
        // "$" + "{" keeps the fixture a plain string (no placeholder in a string).
        "const c = `outline-none $" +
        "{on ? `focus-visible:outline-2 $" +
        '{x}` : ""} focus-visible:outline-ring`;',
      broken: true,
    },
    {
      name: "conditional false branch",
      source:
        'cn("outline-none", on ? "focus-visible:outline-2 focus-visible:outline-solid" : "focus-visible:outline-[3px]")',
      broken: true,
    },
    {
      name: "cva bad variant",
      source:
        'cva("outline-none", { variants: { tone: { ok: "focus-visible:outline-2 focus-visible:outline-solid", bad: "focus-visible:outline-2" } } })',
      broken: true,
    },
    {
      name: "split cn (now one literal)",
      source: 'cn("outline-none focus-visible:outline-solid", "focus-visible:outline-2")',
      broken: true,
    },
    {
      name: "split cn written in one literal",
      source: 'cn("outline-none", "focus-visible:outline-2 focus-visible:outline-solid")',
      broken: false,
    },
    {
      name: "a comment is not a class list",
      source: "// focus-visible:outline-2\nconst a = 1;",
      broken: false,
    },
  ];

  for (const { name, source, broken } of CASES) {
    it(`${name}: ${broken ? "rejected" : "accepted"}`, () => {
      expect(violations(source).length > 0).toBe(broken);
    });
  }

  it("every literal with a focus-visible outline width also sets outline-solid", () => {
    const broken = sourceFiles(SRC).flatMap((path) =>
      violations(readFileSync(path, "utf8")).map((line) => `${relative(SRC, path)}:${line}`),
    );
    expect(broken, "add focus-visible:outline-solid to the same literal").toEqual([]);
  });
});
