// SPEC-0010 D16, D18 (TASK-0095 AC-06): the settings pages are generated from
// the catalog — every key of contracts/settings.yaml is on exactly one page,
// in exactly one section.
import { settingsCatalog } from "@halvo/api-client";
import { describe, expect, it } from "vitest";
import {
  areaOfHash,
  GENERAL_PAGE_SECTIONS,
  MAIL_PAGE_SECTIONS,
  SETTINGS_AREAS,
  sectionKeys,
  sectionOf,
} from "@/features/admin-settings/settings-groups";

describe("settings sections", () => {
  it("place every catalog key in exactly one section of one page", () => {
    const shown = [...GENERAL_PAGE_SECTIONS, ...MAIL_PAGE_SECTIONS].flatMap(sectionKeys);
    expect(new Set(shown).size).toBe(shown.length);
    expect([...shown].sort()).toEqual(settingsCatalog.map((entry) => entry.key).sort());
  });

  // Task: TASK-0305 AC-01
  it("put every section of the general page into exactly one area", () => {
    const placed = SETTINGS_AREAS.flatMap((area) => area.sections);
    expect(new Set(placed).size).toBe(placed.length);
    expect([...placed].sort()).toEqual([...GENERAL_PAGE_SECTIONS].sort());
  });

  // Task: TASK-0305 AC-01
  it("open the area of a hash, an old section link or General", () => {
    expect(areaOfHash("")).toBe("general");
    expect(areaOfHash("sign-in")).toBe("sign-in");
    expect(areaOfHash("settings-captcha")).toBe("sign-in");
    expect(areaOfHash("settings-webhooks")).toBe("data");
    expect(areaOfHash("settings-branding")).toBe("appearance");
    expect(areaOfHash("settings-daemon")).toBe("network");
    expect(areaOfHash("settings-proxies")).toBe("network");
    expect(areaOfHash("nonsense")).toBe("general");
  });

  it("group by prefix, with a general fallback for a new prefix", () => {
    expect(sectionOf("mail.notify.backup_finished")).toBe("notifications");
    expect(sectionOf("mail.host")).toBe("mail-server");
    expect(sectionOf("auth.captcha.pow_difficulty")).toBe("captcha");
    expect(sectionOf("auth.mfa_required")).toBe("sign-in");
    expect(sectionOf("security.trusted_proxies")).toBe("proxies");
    expect(sectionOf("app.units")).toBe("appearance");
    expect(sectionOf("app.name")).toBe("general");
    expect(sectionOf("daemon.request_timeout")).toBe("daemon");
    expect(sectionOf("something.new")).toBe("general");
  });

  it("keep the reading order of the mail server form", () => {
    expect(sectionKeys("mail-server").slice(0, 4)).toEqual([
      "mail.transport",
      "mail.host",
      "mail.port",
      "mail.encryption",
    ]);
  });
});
