// TASK-0586 (AC-01): the downloaded log's file name names the server and the time.
import { describe, expect, it } from "vitest";
import { consoleLogFileName } from "@/features/console/console-export";

const AT = new Date(2026, 11, 16, 9, 5, 7);

describe("console log file name (Task: TASK-0586 AC-01)", () => {
  it("is the server name, the date and the local time", () => {
    expect(consoleLogFileName("Survival 1.21", "srv_1", AT)).toBe(
      "survival-1-21-console-2026-12-16-090507.log",
    );
  });

  it("turns German and other non-ASCII names into safe file names", () => {
    expect(consoleLogFileName("Größter Würfel – Straße", "srv_1", AT)).toBe(
      "grosster-wurfel-strasse-console-2026-12-16-090507.log",
    );
    expect(consoleLogFileName("../../etc/passwd", "srv_1", AT)).toBe(
      "etc-passwd-console-2026-12-16-090507.log",
    );
  });

  it("falls back to the server ID when the name has no usable characters", () => {
    expect(consoleLogFileName("🎮🎮", "srv_01jd01", AT)).toBe(
      "srv-01jd01-console-2026-12-16-090507.log",
    );
    expect(consoleLogFileName(undefined, "", AT)).toBe("server-console-2026-12-16-090507.log");
  });
});
