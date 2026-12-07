// TASK-0286 (P-01): the pure timeline model: categories, day groups in the
// account's zone, runs of identical events (never across actors or IPs) and
// the time labels.
import { setupI18n } from "@lingui/core";
import { describe, expect, it } from "vitest";
import {
  activityCategory,
  dayKey,
  dayLabel,
  groupTimeline,
  isFailureEvent,
  MIN_RUN,
  mainSubject,
  runKey,
} from "@/features/activity/activity-timeline-model";
import { makeActivityEvent } from "@/mocks/auth-flows";

const i18n = setupI18n({ locale: "de", messages: { de: {} } });

function failedLogin(id: number, minute: number, ip: string) {
  return makeActivityEvent({
    id,
    occurred_at: new Date(Date.UTC(2026, 10, 24, 10, minute)).toISOString(),
    event: "auth:login.failed",
    actor: { kind: "user", id: null, name: null },
    subjects: [{ type: "user", id: "usr_01jd0000000000000000000002", name: "player" }],
    properties: { reason: "invalid_credentials" },
    ip,
  });
}

describe("activity timeline model (TASK-0286)", () => {
  it("sorts events into the five areas", () => {
    expect(activityCategory("server:power.start")).toBe("power");
    expect(activityCategory("server:crashed")).toBe("power");
    expect(activityCategory("server:sftp.write")).toBe("files");
    expect(activityCategory("server:backup.fail")).toBe("backup");
    expect(activityCategory("admin:backup_target.create")).toBe("backup");
    expect(activityCategory("auth:login")).toBe("access");
    expect(activityCategory("server:subuser.update")).toBe("access");
    expect(activityCategory("admin:user.suspend")).toBe("access");
    expect(activityCategory("admin:settings.update")).toBe("settings");
    expect(activityCategory("server:not-yet-in-catalog")).toBe("settings");
  });

  it("marks failures and security warnings", () => {
    expect(isFailureEvent({ event: "auth:login.failed", properties: {} })).toBe(true);
    expect(
      isFailureEvent({ event: "server:install.finish", properties: { succeeded: false } }),
    ).toBe(true);
    expect(
      isFailureEvent({ event: "server:install.finish", properties: { succeeded: true } }),
    ).toBe(false);
    expect(isFailureEvent({ event: "auth:login", properties: {} })).toBe(false);
  });

  it("takes the most specific catalog subject as the object", () => {
    const event = makeActivityEvent({
      event: "server:backup.fail",
      subjects: [
        { type: "server", id: "srv_01jd0000000000000000000001", name: "Lobby" },
        { type: "backup", id: "bkp_01jd0000000000000000000001", name: "Nacht" },
      ],
    });
    expect(mainSubject(event)?.name).toBe("Nacht");
  });

  it("groups by day in the display time zone, not in UTC", () => {
    const late = makeActivityEvent({ id: 2, occurred_at: "2026-11-23T23:30:00Z" });
    const early = makeActivityEvent({ id: 1, occurred_at: "2026-11-23T22:30:00Z" });
    expect(groupTimeline([late, early], "UTC").map((day) => day.key)).toEqual(["2026-11-23"]);
    expect(groupTimeline([late, early], "Europe/Berlin").map((day) => day.key)).toEqual([
      "2026-11-24",
      "2026-11-23",
    ]);
  });

  it(`collapses ${MIN_RUN} or more identical events into one run, fewer stay single rows`, () => {
    const three = [1, 2, 3].map((id) => makeActivityEvent({ id, event: "auth:login" }));
    expect(groupTimeline(three, "UTC")[0]?.runs.map((run) => run.events.length)).toEqual([3]);
    const two = three.slice(0, 2);
    expect(groupTimeline(two, "UTC")[0]?.runs.map((run) => run.events.length)).toEqual([1, 1]);
  });

  it("never merges failed sign-ins from different IPs or actors into one run", () => {
    const events = [
      failedLogin(9, 50, "198.51.100.1"),
      failedLogin(8, 49, "198.51.100.1"),
      failedLogin(7, 48, "198.51.100.1"),
      failedLogin(6, 47, "198.51.100.2"),
      {
        ...failedLogin(5, 46, "198.51.100.1"),
        actor: { kind: "user" as const, id: null, name: "x" },
      },
    ];
    const runs = groupTimeline(events, "UTC")[0]?.runs ?? [];
    expect(runs.map((run) => run.events.map((event) => event.id))).toEqual([[9, 8, 7], [6], [5]]);
    expect(runKey(events[0] as never)).not.toBe(runKey(events[3] as never));
  });

  it("ignores per-occurrence IDs such as command_id when comparing", () => {
    const a = makeActivityEvent({ event: "server:power.start", properties: { command_id: "a" } });
    const b = makeActivityEvent({ event: "server:power.start", properties: { command_id: "b" } });
    expect(runKey(a)).toBe(runKey(b));
  });

  it("labels days as today, yesterday or a short date", () => {
    const now = Date.UTC(2026, 10, 24, 12);
    expect(dayLabel(i18n, dayKey(now, "UTC"), now, "UTC")).toBe("Today");
    expect(dayLabel(i18n, "2026-11-23", now, "UTC")).toBe("Yesterday");
    expect(dayLabel(i18n, "2026-11-20", now, "UTC")).toBe("Fr., 20. Nov.");
    expect(dayLabel(i18n, "2025-11-20", now, "UTC")).toContain("2025");
  });
});
