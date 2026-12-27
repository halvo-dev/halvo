// SPEC-0010 D10 (TASK-0095 AC-06): the SPA's texts for the health checks.
import { describe, expect, it } from "vitest";
import {
  CHECK_ORDER,
  checkLines,
  checkLink,
  checkMessage,
  checkTitle,
  detailSentences,
  formatAgo,
  groupChecks,
  HEALTH_MESSAGE_KEYS,
  type HealthCheck,
  sortChecks,
  summarySentence,
} from "@/features/admin-health/health-model";
import { setUnitSystem } from "@/lib/format";
import { activateLocale, i18n } from "@/lib/i18n";

function check(
  id: HealthCheck["id"],
  status: HealthCheck["status"],
  details: Record<string, string> = {},
  state = "x",
): HealthCheck {
  return {
    id,
    status,
    message_key: `health.${id}.${state}`,
    details: Object.entries(details).map(([name, value]) => ({ name, value })),
    checked_at: "2026-11-25T08:00:00Z",
  };
}

describe("health texts", () => {
  it("has a title for every check ID and an ok message for each", () => {
    activateLocale("en");
    for (const id of CHECK_ORDER) {
      expect(checkTitle(i18n, id)).not.toBe(id);
      expect(HEALTH_MESSAGE_KEYS).toContain(`health.${id}.ok`);
    }
    // Every key follows `health.<check id>.<state>`.
    for (const key of HEALTH_MESSAGE_KEYS) {
      const [, id] = key.split(".");
      expect(CHECK_ORDER).toContain(id);
    }
  });

  it("falls back to the status text for a key it does not know", () => {
    activateLocale("en");
    expect(checkMessage(i18n, { message_key: "health.database.melted", status: "failed" })).toBe(
      "Failed.",
    );
    expect(
      checkMessage(i18n, { message_key: "health.mail.not_configured", status: "warning" }),
    ).toMatch(/^Mail is not set up:/);
    activateLocale("de");
    expect(checkMessage(i18n, { message_key: "unknown", status: "ok" })).not.toBe(
      "No problem found.",
    );
    activateLocale("en");
  });

  it("sorts failed checks first, then warnings, then the rest in page order", () => {
    const sorted = sortChecks([
      check("mail", "ok"),
      check("daemons", "warning"),
      check("database", "ok"),
      check("scheduler", "failed"),
    ]).map((entry) => entry.id);
    expect(sorted).toEqual(["scheduler", "daemons", "database", "mail"]);
  });
});

describe("the status board (P-06, TASK-0287)", () => {
  it("groups by area, worst group first, findings before passed checks", () => {
    const groups = groupChecks([
      check("mail", "ok"),
      check("database", "ok"),
      check("disk_space", "warning"),
      check("daemons", "ok"),
      check("admins_without_mfa", "failed"),
      check("panel_version", "ok"),
      check("brand_new" as HealthCheck["id"], "ok"),
    ]);
    expect(groups.map((group) => [group.id, group.status])).toEqual([
      ["security", "failed"],
      ["data", "warning"],
      ["nodes", "ok"],
      ["services", "ok"],
      ["other", "ok"],
    ]);
    const data = groups[1];
    expect(data?.attention.map((entry) => entry.id)).toEqual(["disk_space"]);
    expect(data?.ok.map((entry) => entry.id)).toEqual(["database"]);
    // Every check of the contract belongs to exactly one named group.
    const all = groupChecks(CHECK_ORDER.map((id) => check(id, "ok")));
    expect(all.flatMap((group) => group.ok.map((entry) => entry.id)).sort()).toEqual(
      [...CHECK_ORDER].sort(),
    );
    expect(all.some((group) => group.id === "other")).toBe(false);
  });

  it("turns the panel's details into sentences and ignores what it does not know", () => {
    activateLocale("en");
    setUnitSystem("binary");
    const say = (entry: HealthCheck) => detailSentences(i18n, entry);
    expect(say(check("daemons", "failed", { nodes: "3", offline: "2", outdated: "1" }))).toEqual([
      "2 of 3 nodes have been offline for more than 5 minutes.",
      "1 node runs another daemon or contract version.",
    ]);
    expect(say(check("daemons", "ok", { nodes: "4", offline: "0", outdated: "0" }))).toEqual([
      "All 4 nodes are online.",
    ]);
    expect(say(check("job_queue", "warning", { stuck: "0", retryable: "1200" }))).toEqual([
      "1,200 jobs are waiting for a retry.",
    ]);
    expect(
      say(
        check("disk_space", "ok", {
          "data.free_bytes": "48318382080",
          "data.free_percent": "38",
          "log.free_bytes": "1073741824",
        }),
      ),
    ).toEqual(["Data directory: 45 GiB free (38%).", "Log directory: 1 GiB free."]);
    expect(say(check("scheduler", "ok", { last_run_age_s: "150" }))).toEqual([
      "Last run 2 minutes ago.",
    ]);
    expect(say(check("scheduler", "failed", { last_run: "never" }))).toEqual(["It has never run."]);
    expect(say(check("database", "ok", { latency_ms: "3" }))).toEqual(["Answered in 3 ms."]);
    expect(say(check("admins_without_mfa", "warning", { admins: "1" }))).toEqual([
      "1 admin has no second factor.",
    ]);
    // Not a count, an unknown name or an unknown check: no sentence.
    expect(say(check("admins_without_mfa", "warning", { admins: "-1" }))).toEqual([]);
    expect(say(check("database", "ok", { latency_ms: "1e3" }))).toEqual([]);
    expect(say(check("mail", "ok", { smtp_host: "mail.example" }))).toEqual([]);
    expect(say(check("backup_gateway", "failed", { error: "timeout" }, "error"))).toEqual([
      "It did not finish within 5 seconds.",
    ]);
    setUnitSystem("decimal");
    expect(say(check("disk_space", "ok", { "data.free_bytes": "48318382080" }))).toEqual([
      "Data directory: 48.3 GB free.",
    ]);
    setUnitSystem(null);
  });

  it("writes the hero sentence and the relative time", () => {
    activateLocale("en");
    const report = (failed: number, warnings: number) => ({
      failed_count: failed,
      warning_count: warnings,
      checks: CHECK_ORDER.map((id) => check(id, "ok")),
    });
    expect(summarySentence(i18n, report(1, 2))).toBe("1 check failed, 2 warnings");
    expect(summarySentence(i18n, report(3, 0))).toBe("3 checks failed");
    expect(summarySentence(i18n, report(0, 1))).toBe("1 warning");
    expect(summarySentence(i18n, report(0, 0))).toBe("All 12 checks passed");
    expect(formatAgo(5, "en")).toBe("5 seconds ago");
    expect(formatAgo(125, "de")).toBe("vor 2 Minuten");
    expect(formatAgo(7300, "en")).toBe("2 hours ago");
    expect(formatAgo(-3, "en")).toBe("now");
  });

  it("links a finding to where it is fixed, and a failed check run to the log", () => {
    expect(checkLink(check("daemons", "failed"))?.to).toBe("/admin/nodes");
    expect(checkLink(check("mail", "warning"))?.to).toBe("/admin/settings/mail");
    expect(checkLink(check("panel_version", "ok"))).toBeUndefined();
    expect(checkLink(check("mail", "failed", {}, "error"))?.to).toBe("/admin/logs");
  });

  it("knows the check-run error key of every check, never shown raw", () => {
    activateLocale("en");
    expect(checkMessage(i18n, { message_key: "health.mail.error", status: "failed" })).toBe(
      "The check itself could not run.",
    );
    expect(checkMessage(i18n, { message_key: "health.mail.error.x", status: "failed" })).toBe(
      "Failed.",
    );
  });

  it("never says the same thing twice in a row", () => {
    activateLocale("en");
    const offline = {
      ...check("daemons", "failed", { nodes: "3", offline: "1" }),
      message_key: "health.daemons.offline",
    };
    expect(checkLines(i18n, offline)).toEqual({
      message: undefined,
      facts: ["1 of 3 nodes has been offline for more than 5 minutes."],
    });
    // Without a sentence the message stays; a complementary message stays beside its facts.
    expect(checkLines(i18n, { ...offline, details: [] }).message).toMatch(/offline/);
    const database = {
      ...check("database", "ok", { latency_ms: "3" }),
      message_key: "health.database.ok",
    };
    expect(checkLines(i18n, database)).toEqual({
      message: "The database answers quickly.",
      facts: ["Answered in 3 ms."],
    });
  });
});

describe("the panel profile hints of backup_gateway (TASK-0417)", () => {
  function gateway(state: string, details: Record<string, string>): HealthCheck {
    return check(
      "backup_gateway",
      "warning",
      {
        targets: "3",
        unreachable: "0",
        profile_failing: "0",
        profile_daemon_outdated: "0",
        ...details,
      },
      state,
    );
  }

  // Task: TASK-0417 AC-01
  it("says how many targets miss the profile, that changes are saved and that it retries", () => {
    activateLocale("en");
    expect(checkMessage(i18n, gateway("profile_failing", { profile_failing: "1" }))).toBe(
      "The panel profile could not be written to 1 backup target. Changes to settings are still saved; the panel retries writing the profile.",
    );
    expect(checkMessage(i18n, gateway("profile_failing", { profile_failing: "2" }))).toBe(
      "The panel profile could not be written to 2 backup targets. Changes to settings are still saved; the panel retries writing the profile.",
    );
    activateLocale("de");
    expect(checkMessage(i18n, gateway("profile_failing", { profile_failing: "1" }))).toBe(
      "Das Panel-Profil konnte auf 1 Backup-Ziel nicht geschrieben werden. Änderungen an Einstellungen werden trotzdem gespeichert; das Panel versucht erneut, das Profil zu schreiben.",
    );
    expect(checkMessage(i18n, gateway("profile_failing", { profile_failing: "1200" }))).toBe(
      "Das Panel-Profil konnte auf 1.200 Backup-Ziele nicht geschrieben werden. Änderungen an Einstellungen werden trotzdem gespeichert; das Panel versucht erneut, das Profil zu schreiben.",
    );
    activateLocale("en");
  });

  // Task: TASK-0417 AC-02
  it("says how many nodes run a daemon too old for the profile and asks to update it", () => {
    activateLocale("en");
    expect(
      checkMessage(i18n, gateway("profile_daemon_outdated", { profile_daemon_outdated: "1" })),
    ).toBe(
      "1 node runs a daemon that is too old for the panel profile, so no profile is written there. Update the daemon on this node.",
    );
    expect(
      checkMessage(i18n, gateway("profile_daemon_outdated", { profile_daemon_outdated: "4" })),
    ).toBe(
      "4 nodes run a daemon that is too old for the panel profile, so no profile is written there. Update the daemon on these nodes.",
    );
    activateLocale("de");
    expect(
      checkMessage(i18n, gateway("profile_daemon_outdated", { profile_daemon_outdated: "1" })),
    ).toBe(
      "Auf 1 Knoten läuft ein Daemon, der für das Panel-Profil zu alt ist; dort wird kein Profil geschrieben. Aktualisieren Sie den Daemon auf diesem Knoten.",
    );
    expect(
      checkMessage(i18n, gateway("profile_daemon_outdated", { profile_daemon_outdated: "4" })),
    ).toBe(
      "Auf 4 Knoten laufen Daemons, die für das Panel-Profil zu alt sind; dort wird kein Profil geschrieben. Aktualisieren Sie die Daemons auf diesen Knoten.",
    );
    activateLocale("en");
  });

  it("keeps the hint beside the reachability sentence and falls back without a count", () => {
    activateLocale("en");
    const failing = gateway("profile_failing", { profile_failing: "2" });
    expect(checkLines(i18n, failing)).toEqual({
      message: expect.stringMatching(
        /^The panel profile could not be written to 2 backup targets\./,
      ),
      facts: ["All 3 backup targets were reachable in the last 24 hours."],
    });
    for (const state of ["profile_failing", "profile_daemon_outdated"]) {
      const bare = { ...gateway(state, {}), details: [] };
      expect(checkMessage(i18n, bare)).toBe("Needs attention.");
      const malformed = gateway(state, { [state]: "-1" });
      expect(checkMessage(i18n, malformed)).toBe("Needs attention.");
    }
  });
});
