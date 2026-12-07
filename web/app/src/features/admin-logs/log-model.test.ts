// SPEC-0010 D12, D34 (TASK-0095 AC-06, T-B07; TASK-0289): the windowing of
// the log viewer, how a line is parsed into columns and how it is filtered.
import { describe, expect, it } from "vitest";
import {
  displayLine,
  extraJson,
  filterRecords,
  levelCounts,
  logDownloadHref,
  parseLine,
  rowAt,
  rowTop,
  statusTone,
  todayUtc,
  windowRange,
} from "@/features/admin-logs/log-model";

const level = (line: string) => parseLine(line, 0).level;

describe("windowRange", () => {
  it("renders the rows in view plus the overscan, clamped to the list", () => {
    expect(windowRange(0, 280, 28, 1000, undefined, 0, 5)).toEqual({ start: 0, end: 16 });
    expect(windowRange(2800, 280, 28, 1000, undefined, 0, 5)).toEqual({ start: 95, end: 116 });
    expect(windowRange(28_000, 280, 28, 1000, undefined, 0, 5)).toEqual({ start: 995, end: 1000 });
  });

  it("handles empty lists, negative scroll and no layout", () => {
    expect(windowRange(0, 280, 28, 0)).toEqual({ start: 0, end: 0 });
    expect(windowRange(-50, 280, 28, 3, undefined, 0, 0)).toEqual({ start: 0, end: 3 });
    expect(windowRange(0, 0, 28, 100, undefined, 0, 0)).toEqual({ start: 0, end: 1 });
    expect(windowRange(0, 280, 0, 100)).toEqual({ start: 0, end: 0 });
  });

  it("accounts for the details of the one open row", () => {
    // Row 3 is open with 200 px of details: rows after it move down by 200 px.
    expect(rowTop(3, 36, 3, 200)).toBe(108);
    expect(rowTop(4, 36, 3, 200)).toBe(344);
    expect(rowTop(4, 36)).toBe(144);
    expect(rowAt(150, 36, 3, 200)).toBe(3);
    expect(rowAt(343, 36, 3, 200)).toBe(3);
    expect(rowAt(344, 36, 3, 200)).toBe(4);
    expect(rowAt(-10, 36, 3, 200)).toBe(0);
    expect(windowRange(344, 72, 36, 100, 3, 200, 0)).toEqual({ start: 4, end: 7 });
  });
});

describe("parseLine levels", () => {
  it("reads slog levels case-insensitively", () => {
    expect(level('{"level":"INFO","msg":"x"}')).toBe("info");
    expect(level('{"level":"WARN"}')).toBe("warn");
    expect(level('{"level":"warning"}')).toBe("warn");
    expect(level('{"level":"ERROR"}')).toBe("error");
    expect(level('{"level":"DEBUG-4"}')).toBeUndefined();
  });

  it("never fails on a line that is not a JSON record", () => {
    expect(level("<img src=x onerror=alert(1)>")).toBeUndefined();
    expect(level('{"msg":"truncated')).toBeUndefined();
    expect(level("[1,2]")).toBeUndefined();
    expect(level("null")).toBeUndefined();
  });
});

describe("dates and links", () => {
  it("uses the UTC day of the file names", () => {
    expect(todayUtc(new Date("2026-11-25T23:30:00-02:00"))).toBe("2026-11-26");
  });

  it("builds the download link from the date only", () => {
    expect(logDownloadHref("2026-11-25")).toBe("/api/application/logs/2026-11-25/download");
    expect(logDownloadHref("../x")).toBe("/api/application/logs/..%2Fx/download");
  });
});

describe("displayLine (bidi controls)", () => {
  it("makes every bidi control visible and leaves other text alone", () => {
    const spoof =
      '{"msg":"login","client_ip":"\u202E42.0.113.302\u202C","user":"a\u2066b\u2069\u200Fc"}';
    expect(displayLine(spoof)).toBe(
      '{"msg":"login","client_ip":"⟨U+202E⟩42.0.113.302⟨U+202C⟩","user":"a⟨U+2066⟩b⟨U+2069⟩⟨U+200F⟩c"}',
    );
    expect(displayLine("Grüße \u061C ok")).toBe("Grüße ⟨U+061C⟩ ok");
    expect(displayLine("<img src=x onerror=alert(1)> ü 日本")).toBe(
      "<img src=x onerror=alert(1)> ü 日本",
    );
  });
});

describe("parseLine", () => {
  it("reads the columns of a request record and keeps the other fields", () => {
    const record = parseLine(
      JSON.stringify({
        time: "2026-11-30T08:00:02Z",
        level: "ERROR",
        msg: "node request failed",
        method: "GET",
        path: "/api/client/servers/x",
        status: 502,
        duration_ms: 12.5,
        client_ip: "203.0.113.24",
      }),
      4,
    );
    expect(record).toMatchObject({
      index: 4,
      parsed: true,
      level: "error",
      time: "2026-11-30T08:00:02Z",
      message: "node request failed",
      method: "GET",
      path: "/api/client/servers/x",
      status: 502,
      durationMs: 12.5,
      extra: { client_ip: "203.0.113.24" },
    });
    expect(extraJson(record)).toBe('{\n  "client_ip": "203.0.113.24"\n}');
  });

  it("reads slog's duration in nanoseconds", () => {
    expect(parseLine('{"msg":"x","duration":2500000}', 0).durationMs).toBe(2.5);
  });

  it("keeps column fields of an unexpected type among the other fields", () => {
    const record = parseLine('{"time":"yesterday","msg":5,"status":"502","level":"TRACE"}', 0);
    expect(record.time).toBeUndefined();
    expect(record.message).toBe("");
    expect(record.status).toBeUndefined();
    expect(record.level).toBeUndefined();
    expect(record.extra).toEqual({ time: "yesterday", msg: 5, status: "502", level: "TRACE" });
  });

  it("shows a line that is not a JSON object as text", () => {
    const record = parseLine("<img src=x onerror=alert(1)>", 1);
    expect(record).toMatchObject({ parsed: false, message: "<img src=x onerror=alert(1)>" });
    expect(extraJson(record)).toBe("");
  });

  it("makes bidi controls in the other fields visible", () => {
    const record = parseLine('{"msg":"x","client_ip":"\u202E1.2.3.4"}', 0);
    expect(extraJson(record)).toContain("⟨U+202E⟩1.2.3.4");
  });
});

describe("filters", () => {
  const records = [
    '{"level":"INFO","msg":"request served","path":"/a"}',
    '{"level":"ERROR","msg":"node request failed","client_ip":"203.0.113.24"}',
    '{"level":"warn","msg":"Slow Query"}',
    "plain text",
  ].map(parseLine);

  it("counts the loaded lines per level", () => {
    expect(levelCounts(records)).toEqual({ all: 4, debug: 0, info: 1, warn: 1, error: 1 });
  });

  it("filters by level and by text over the whole line, case-insensitively", () => {
    expect(filterRecords(records, "error", "").map((r) => r.index)).toEqual([1]);
    expect(filterRecords(records, "all", "slow query").map((r) => r.index)).toEqual([2]);
    expect(filterRecords(records, "all", " 203.0.113 ").map((r) => r.index)).toEqual([1]);
    expect(filterRecords(records, "info", "failed")).toEqual([]);
    expect(filterRecords(records, "all", "")).toHaveLength(4);
  });

  it("tones a status by its class", () => {
    expect(statusTone(502)).toBe("bad");
    expect(statusTone(404)).toBe("warn");
    expect(statusTone(200)).toBe("neutral");
  });
});
