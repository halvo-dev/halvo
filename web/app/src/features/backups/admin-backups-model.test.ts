// TASK-0290 (P-08): sorting, summary and duration of the admin backup table.
import { describe, expect, it } from "vitest";
import {
  adminBackupDurationSeconds,
  formatAdminBackupDuration,
  formatAdminBackupTime,
  hasAdminBackupFilters,
  nextAdminBackupsSort,
  sortAdminBackups,
  summarizeAdminBackups,
} from "@/features/backups/admin-backups-model";
import { makeAdminBackup } from "@/mocks/backup-fixtures";

const a = makeAdminBackup({
  id: "bkp_01jd0000000000000000000021",
  name: "a",
  created_at: "2026-11-20T10:00:00Z",
  total_bytes: 300,
});
const b = makeAdminBackup({
  id: "bkp_01jd0000000000000000000022",
  name: "b",
  created_at: "2026-11-22T10:00:00Z",
  total_bytes: 100,
  locked: true,
});
const running = makeAdminBackup({
  id: "bkp_01jd0000000000000000000023",
  name: "running",
  state: "running",
  created_at: "2026-11-23T10:00:00Z",
  total_bytes: null,
  finished_at: null,
});
const failed = makeAdminBackup({
  id: "bkp_01jd0000000000000000000024",
  name: "failed",
  state: "failed",
  created_at: "2026-11-21T10:00:00Z",
  total_bytes: 999,
});

describe("admin backup table model (TASK-0290)", () => {
  // Task: TASK-0290 AC-01
  it("sorts by creation and by size, rows without a size last", () => {
    const rows = [a, b, running, failed];
    const names = (sorted: typeof rows) => sorted.map((row) => row.name);
    expect(names(sortAdminBackups(rows, { key: "created", direction: "descending" }))).toEqual([
      "running",
      "b",
      "failed",
      "a",
    ]);
    expect(names(sortAdminBackups(rows, { key: "size", direction: "ascending" }))).toEqual([
      "b",
      "a",
      "running",
      "failed",
    ]);
    expect(names(sortAdminBackups(rows, { key: "size", direction: "descending" }))).toEqual([
      "a",
      "b",
      "running",
      "failed",
    ]);
    expect(names(rows)).toEqual(["a", "b", "running", "failed"]);
  });

  // Task: TASK-0290 AC-01
  it("starts a new column ascending and toggles the same column", () => {
    expect(nextAdminBackupsSort({ key: "created", direction: "descending" }, "size")).toEqual({
      key: "size",
      direction: "ascending",
    });
    expect(nextAdminBackupsSort({ key: "size", direction: "ascending" }, "size")).toEqual({
      key: "size",
      direction: "descending",
    });
  });

  // Task: TASK-0290 AC-01
  it("sums only finished sizes and counts active, failed and locked", () => {
    expect(summarizeAdminBackups([a, b, running, failed])).toEqual({
      count: 4,
      totalBytes: 400,
      active: 1,
      failed: 1,
      locked: 1,
    });
  });

  // Task: TASK-0290 AC-01
  it("measures and formats the duration", () => {
    expect(
      adminBackupDurationSeconds({
        created_at: "2026-11-23T09:00:00Z",
        started_at: "2026-11-23T09:00:05Z",
        finished_at: "2026-11-23T09:03:15Z",
      }),
    ).toBe(190);
    expect(adminBackupDurationSeconds(running)).toBeNull();
    expect(formatAdminBackupDuration(45, "de-DE")).toBe("45 Sek.");
    expect(formatAdminBackupDuration(190, "en")).toBe("3 min 10 sec");
    expect(formatAdminBackupDuration(7500, "en")).toBe("2 hr 5 min");
  });

  // Task: TASK-0290 AC-03
  it("counts only filter keys and formats the short time", () => {
    expect(hasAdminBackupFilters({})).toBe(false);
    expect(hasAdminBackupFilters({ mock: "servers" } as never)).toBe(false);
    expect(hasAdminBackupFilters({ orphaned: false })).toBe(true);
    expect(formatAdminBackupTime("2026-11-23T09:00:00Z", "de-DE", "UTC")).toBe("23.11.2026, 09:00");
  });
});
