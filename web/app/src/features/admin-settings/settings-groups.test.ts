// SPEC-0010 D16, D18 (TASK-0095 AC-06): the settings pages are generated from
// the catalog — every key of contracts/settings.yaml is on exactly one page,
// in exactly one section, except the settings nothing uses yet.
import { type SettingKey, settingsCatalog } from "@halvo/api-client";
import { describe, expect, it } from "vitest";
import {
  areaOfHash,
  GENERAL_PAGE_SECTIONS,
  MAIL_PAGE_SECTIONS,
  mailServerKeys,
  offeredValues,
  SETTINGS_AREAS,
  sectionKeys,
  sectionOf,
} from "@/features/admin-settings/settings-groups";
import { catalogEntry } from "@/features/admin-settings/settings-model";

/** Named one by one, so that a new key below a hidden prefix is not hidden unnoticed. */
const NOT_SHOWN_YET: readonly SettingKey[] = [
  "app.avatars.provider",
  "app.avatars.upload",
  "auth.recaptcha.secret_key",
  "auth.recaptcha.site_key",
  "integrations.paste.allow_private_network",
  "integrations.paste.enabled",
  "integrations.paste.preset",
  "integrations.paste.token",
  "integrations.paste.url",
  "integrations.telemetry.allow_private_network",
  "integrations.telemetry.enabled",
  "integrations.telemetry.preset",
  "integrations.telemetry.url",
];

const shownKeys = () => [...GENERAL_PAGE_SECTIONS, ...MAIL_PAGE_SECTIONS].flatMap(sectionKeys);

describe("settings sections", () => {
  it("place every other catalog key in exactly one section of one page", () => {
    const shown = shownKeys();
    expect(new Set(shown).size).toBe(shown.length);
    expect([...shown, ...NOT_SHOWN_YET].sort()).toEqual(
      settingsCatalog.map((entry) => entry.key).sort(),
    );
  });

  // Task: TASK-0512 AC-03, TASK-0514 AC-03. TASK-0598 removes this test with the exception.
  it("show no setting that nothing uses yet", () => {
    const shown = shownKeys();
    expect(NOT_SHOWN_YET.filter((key) => shown.includes(key))).toEqual([]);
  });

  // Task: TASK-0514 AC-03. TASK-0598 removes this test with the exception.
  it("offer every captcha kind but recaptcha, and every choice of another setting", () => {
    const values = (key: SettingKey) => offeredValues(catalogEntry(key));
    expect(values("auth.captcha")).toEqual(["off", "pow", "turnstile"]);
    expect(values("auth.mfa_required")).toEqual(["none", "admins", "all"]);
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

  it("split the mail server keys by transport without losing one", () => {
    const all = sectionKeys("mail-server");
    for (const transport of ["smtp", "mailgun", "postmark", "mandrill", "sendmail", "log"]) {
      const { used, other } = mailServerKeys(transport);
      expect([...used, ...other].sort()).toEqual([...all].sort());
      expect(used).toEqual(
        expect.arrayContaining(["mail.transport", "mail.from_address", "mail.from_name"]),
      );
    }
    expect(mailServerKeys("mailgun").used).toEqual([
      "mail.transport",
      "mail.mailgun_domain",
      "mail.mailgun_region",
      "mail.mailgun_api_key",
      "mail.from_address",
      "mail.from_name",
    ]);
    expect(mailServerKeys("smtp").other).not.toContain("mail.allow_private_network");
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
