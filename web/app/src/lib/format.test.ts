// SPEC-0013 D16 (TASK-0125 AC 2), SPEC-0014 D40: the date formatter in the
// account's time zone, the datetime-local helpers and the unit system.
import { afterEach, describe, expect, it } from "vitest";
import {
  formatByteRate,
  formatBytes,
  formatBytesOf,
  formatDateTime,
  formatListTime,
  formatMiB,
  fromZonedInputValue,
  getDisplayTimeZone,
  getUnitSystem,
  inputUnits,
  setDisplayTimeZone,
  setInstanceUnitSystem,
  setUnitSystem,
  subscribeUnitSystem,
  toZonedInputValue,
} from "@/lib/format";

afterEach(() => {
  setDisplayTimeZone(undefined);
  setUnitSystem(undefined);
  setInstanceUnitSystem(undefined);
});

describe("formatDateTime (D16)", () => {
  it("formats in the account's zone, not the process zone", () => {
    const at = "2026-11-25T12:00:00Z";
    setDisplayTimeZone("Asia/Tokyo");
    expect(formatDateTime(at, "en")).toBe("Nov 25, 2026, 9:00:00 PM");
    setDisplayTimeZone("America/New_York");
    expect(formatDateTime(at, "en")).toBe("Nov 25, 2026, 7:00:00 AM");
    expect(formatDateTime(at, "de")).toBe("25.11.2026, 07:00:00");
    // An explicit zone wins (the shell passes the reactive one).
    expect(formatDateTime(at, "en", "Europe/Berlin")).toBe("Nov 25, 2026, 1:00:00 PM");
  });

  it("ignores a zone Intl does not know and keeps invalid input as is", () => {
    setDisplayTimeZone("Mars/Olympus_Mons");
    expect(getDisplayTimeZone()).toBeUndefined();
    expect(formatDateTime("not a date", "en")).toBe("not a date");
  });
});

describe("datetime-local in the account's zone (D16)", () => {
  it("round-trips a wall time", () => {
    const ms = fromZonedInputValue("2026-11-25T21:00", "Asia/Tokyo");
    expect(new Date(ms ?? 0).toISOString()).toBe("2026-11-25T12:00:00.000Z");
    expect(toZonedInputValue("2026-11-25T12:00:00Z", "Asia/Tokyo")).toBe("2026-11-25T21:00");
    expect(toZonedInputValue(null, "Asia/Tokyo")).toBe("");
    expect(fromZonedInputValue("", "Asia/Tokyo")).toBeUndefined();
    expect(fromZonedInputValue("25.11.2026 21:00", "Asia/Tokyo")).toBeUndefined();
  });

  it("resolves a skipped hour after the gap and a repeated hour to its first occurrence", () => {
    // Europe/Berlin: 2026-03-29 02:00 → 03:00 (CET → CEST); 2026-10-25 03:00 → 02:00.
    expect(
      new Date(fromZonedInputValue("2026-03-29T02:30", "Europe/Berlin") ?? 0).toISOString(),
    ).toBe("2026-03-29T01:30:00.000Z");
    expect(
      new Date(fromZonedInputValue("2026-10-25T02:30", "Europe/Berlin") ?? 0).toISOString(),
    ).toBe("2026-10-25T00:30:00.000Z");
  });

  it("uses the display zone by default", () => {
    setDisplayTimeZone("America/New_York");
    expect(toZonedInputValue("2026-11-25T12:00:00Z")).toBe("2026-11-25T07:00");
    expect(new Date(fromZonedInputValue("2026-11-25T07:00") ?? 0).toISOString()).toBe(
      "2026-11-25T12:00:00.000Z",
    );
  });
});

describe("units (SPEC-0014 D40)", () => {
  // Task: TASK-0676 AC-03
  it("keeps a size left-to-right in right-to-left text only", () => {
    expect(formatBytes(6 * 1024 ** 3, "ar")).toMatch(/^\u2066\S+ GiB\u2069$/);
    const share = formatBytesOf(6 * 1024 ** 3, 20 * 1024 ** 3, "ar");
    expect(share.startsWith("\u2066") && share.endsWith("\u2069")).toBe(true);
    expect(formatBytesOf(6 * 1024 ** 3, 20 * 1024 ** 3, "en")).toBe("6 GiB / 20 GiB");
  });

  it("formats binary by default and decimal by the account's choice", () => {
    expect(formatBytes(1_048_576, "en")).toBe("1 MiB");
    expect(formatMiB(2048, "en")).toBe("2 GiB");
    setUnitSystem("decimal");
    expect(formatBytes(1_048_576, "en")).toBe("1 MB");
    expect(formatBytes(1500, "de")).toBe("1,5 kB");
    expect(formatBytes(999, "en")).toBe("999 B");
    setUnitSystem(null);
    expect(formatBytes(1536, "en")).toBe("1.5 KiB");
  });

  // AC: SPEC-0014 AC-10
  it("follows the instance's app.units when the account has no choice (TASK-0137)", () => {
    setInstanceUnitSystem("decimal");
    expect(getUnitSystem()).toBe("decimal");
    expect(formatBytes(1_000_000, "en")).toBe("1 MB");
    // The account's choice wins over the instance.
    setUnitSystem("binary");
    expect(formatBytes(1_048_576, "en")).toBe("1 MiB");
    // null follows the instance again.
    setUnitSystem(null);
    expect(getUnitSystem()).toBe("decimal");
    // An unknown instance value falls back to binary.
    setInstanceUnitSystem(undefined);
    expect(getUnitSystem()).toBe("binary");
  });

  it("notifies subscribers only when the units in force change", () => {
    const calls: string[] = [];
    const stop = subscribeUnitSystem(() => calls.push(getUnitSystem()));
    setInstanceUnitSystem("decimal");
    setUnitSystem("decimal");
    setUnitSystem("binary");
    stop();
    setUnitSystem("decimal");
    expect(calls).toEqual(["decimal", "binary"]);
  });

  it("formats transfer rates in the units in force", () => {
    expect(formatByteRate(1536.4, "en")).toBe("1.5 KiB/s");
    setUnitSystem("decimal");
    expect(formatByteRate(1500, "en")).toBe("1.5 kB/s");
  });

  it("keeps the units of stored inputs binary", () => {
    setUnitSystem("decimal");
    expect([inputUnits.mib(), inputUnits.gib(), inputUnits.kibPerSecond()]).toEqual([
      "MiB",
      "GiB",
      "KiB/s",
    ]);
  });
});

// Task: TASK-0438 AC-02
describe("formatListTime (TASK-0438)", () => {
  const now = Date.parse("2026-12-05T14:30:20Z");
  const zone = { timeZone: "Europe/Berlin" }; // 15:30 local
  const at = (iso: string, locale = "de", options: Parameters<typeof formatListTime>[3] = zone) =>
    formatListTime(iso, locale, now, options);

  it("reads recent moments relative, in German and English", () => {
    expect(at("2026-12-05T14:30:00Z")).toBe("jetzt");
    expect(at("2026-12-05T14:30:50Z")).toBe("jetzt");
    expect(at("2026-12-05T14:25:00Z")).toBe("vor 5 Min.");
    expect(at("2026-12-05T14:25:00Z", "en")).toBe("5 min. ago");
  });

  it("shows today and yesterday with the clock time, never seconds", () => {
    expect(at("2026-12-05T09:05:42Z")).toBe("heute 10:05");
    expect(at("2026-12-04T10:05:42Z")).toBe("gestern 11:05");
    expect(at("2026-12-04T10:05:42Z", "en")).toMatch(/^yesterday 11:05\sAM$/);
  });

  it("counts days in the display zone", () => {
    // 23:30 UTC on 4 Dec is already 5 Dec in Berlin.
    expect(at("2026-12-04T23:30:00Z")).toBe("heute 00:30");
    expect(at("2026-12-04T23:30:00Z", "de", { timeZone: "UTC" })).toBe("gestern 23:30");
    setDisplayTimeZone("Asia/Tokyo");
    expect(formatListTime("2026-12-04T23:30:00Z", "de", now)).toBe("heute 08:30");
  });

  it("shows a date for older moments, with the year only when it differs", () => {
    expect(at("2026-11-28T10:00:00Z")).toBe("28. Nov.");
    expect(at("2025-11-28T10:00:00Z")).toBe("28. Nov. 2025");
    expect(at("2026-11-28T10:00:00Z", "en")).toBe("Nov 28");
  });

  it("shows only the clock time in a list grouped by day", () => {
    const grouped = { ...zone, withinDay: true };
    expect(at("2026-12-05T14:25:00Z", "de", grouped)).toBe("vor 5 Min.");
    expect(at("2026-12-05T09:05:42Z", "de", grouped)).toBe("10:05");
    expect(at("2026-11-28T10:00:00Z", "de", grouped)).toBe("11:00");
  });

  it("keeps an invalid time as is and a future one as a date", () => {
    expect(at("not a date")).toBe("not a date");
    expect(at("2026-12-05T18:00:00Z")).toBe("heute 19:00");
  });
});
