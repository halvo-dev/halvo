// TASK-0433: the plain-text helpers behind the console's filter, find and crash summary.
import { describe, expect, it } from "vitest";
import {
  collapseCarriageReturns,
  findInLine,
  lastErrorLine,
  lineLevel,
  logicalLine,
  matchesFilter,
  plainText,
} from "@/features/console/console-log";

const ESC = String.fromCharCode(27);

describe("console log helpers (Task: TASK-0433 AC-02)", () => {
  it("strips colour and OSC sequences", () => {
    expect(plainText(`${ESC}[31mred${ESC}[0m text`)).toBe("red text");
    expect(plainText(`${ESC}]0;title${String.fromCharCode(7)}after`)).toBe("after");
  });

  it("reads the level word of common game server logs", () => {
    expect(lineLevel("[12:00:01 WARN]: Can't keep up!")).toBe("warning");
    expect(lineLevel("[Server thread/ERROR]: boom")).toBe("error");
    expect(lineLevel("SEVERE: something")).toBe("error");
    expect(lineLevel("java.lang.IllegalStateException: x")).toBe("error");
    expect(lineLevel("\tat net.minecraft.Foo.bar(Foo.java:1)")).toBe("error");
    expect(lineLevel("[12:00:00 INFO]: Done (3.2s)!")).toBe("info");
    // Lower-case words in chat are no level.
    expect(lineLevel("<Alex> no error here, just a warning")).toBe("info");
  });

  it("shows errors under Warnings and only errors under Errors", () => {
    expect(matchesFilter("[ERROR] x", "warnings")).toBe(true);
    expect(matchesFilter("[WARN] x", "warnings")).toBe(true);
    expect(matchesFilter("[WARN] x", "errors")).toBe(false);
    expect(matchesFilter("[INFO] x", "warnings")).toBe(false);
    expect(matchesFilter("[INFO] x", "all")).toBe(true);
  });

  it("finds every case-insensitive match and maps wrapped offsets to rows", () => {
    const ascii = (text: string) => text.split("").map((chars) => ({ chars, width: 1 }));
    // "abcABCabc" wrapped at 4 columns: rows 3 ("abcA"), 4 ("BCab"), 5 ("c").
    const line = logicalLine([ascii("abcA"), ascii("BCab"), ascii("c   ")], 3);
    expect(findInLine(line, "abc", 4)).toEqual([
      { row: 3, col: 0, length: 3 },
      // Wraps: marked to the end of its first row.
      { row: 3, col: 3, length: 1 },
      { row: 4, col: 2, length: 2 },
    ]);
    expect(findInLine(line, "", 4)).toEqual([]);
  });
});

describe("find maps text to terminal cells (Task: TASK-0433 AC-02, review should-fix 2)", () => {
  it("counts wide characters as two cells", () => {
    // "漢漢 ABC": each 漢 is a cell of width 2 followed by its empty right half.
    const row = [
      { chars: "漢", width: 2 },
      { chars: "", width: 0 },
      { chars: "漢", width: 2 },
      { chars: "", width: 0 },
      { chars: " ", width: 1 },
      { chars: "A", width: 1 },
      { chars: "B", width: 1 },
      { chars: "C", width: 1 },
    ];
    expect(findInLine(logicalLine([row], 0), "abc", 8)).toEqual([{ row: 0, col: 5, length: 3 }]);
    expect(findInLine(logicalLine([row], 0), "漢", 8)).toEqual([
      { row: 0, col: 0, length: 2 },
      { row: 0, col: 2, length: 2 },
    ]);
  });

  it("keeps surrogate pairs and combining marks in their one cell", () => {
    const row = [
      { chars: "😀", width: 2 },
      { chars: "", width: 0 },
      { chars: "e\u0301", width: 1 },
      { chars: "x", width: 1 },
    ];
    expect(findInLine(logicalLine([row], 7), "x", 4)).toEqual([{ row: 7, col: 3, length: 1 }]);
    expect(findInLine(logicalLine([row], 7), "e\u0301x", 4)).toEqual([
      { row: 7, col: 2, length: 2 },
    ]);
  });
});

describe("last error line (Task: TASK-0433 AC-03)", () => {
  it("prefers the newest error line, else the newest line", () => {
    expect(lastErrorLine(["[ERROR] first", "[ERROR] second", "Stopping", ""])).toBe(
      "[ERROR] second",
    );
    expect(lastErrorLine(["a", "b", "  "])).toBe("b");
    expect(lastErrorLine([])).toBeUndefined();
  });
});

// A Minecraft-style world preparation bar as the daemon sends it: one line
// (split at \n only), every redraw after a carriage return.
const PROGRESS_FIXTURE =
  "Preparing spawn area: 0%\rPreparing spawn area: 12%\rPreparing spawn area: 57%\rPreparing spawn area: 100%";

describe("carriage returns (Task: TASK-0586 AC-04)", () => {
  it("overwrites the line with its newest part, so a progress bar does not stack", () => {
    expect(collapseCarriageReturns(PROGRESS_FIXTURE)).toBe("Preparing spawn area: 100%");
  });

  it("leaves no remains of a longer part before a shorter one", () => {
    expect(collapseCarriageReturns("Downloading 100%\rDone")).toBe("Done");
  });

  it("keeps lines without a carriage return unchanged and ignores a trailing one", () => {
    expect(collapseCarriageReturns("plain line")).toBe("plain line");
    expect(collapseCarriageReturns("50%\r")).toBe("50%");
    expect(collapseCarriageReturns("\r[12:00:00 INFO]: Done")).toBe("[12:00:00 INFO]: Done");
  });

  it("keeps the colours set in the overwritten parts", () => {
    const line = `${ESC}[32mloading 10%\rloading 90%${ESC}[0m`;
    expect(collapseCarriageReturns(line)).toBe(`${ESC}[32mloading 90%${ESC}[0m`);
    expect(plainText(collapseCarriageReturns(line))).toBe("loading 90%");
  });
});
