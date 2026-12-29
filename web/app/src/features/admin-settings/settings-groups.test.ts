// SPEC-0010 D16, D18 (TASK-0095 AC-06): the settings pages are generated from
// the catalog — every key of contracts/settings.yaml is on exactly one page,
// in exactly one section, except the settings nothing uses yet.
import { type SettingKey, settingsCatalog } from "@halvo/api-client";
import { afterEach, describe, expect, it } from "vitest";
import {
  areaOfHash,
  captchaKeys,
  compatShown,
  GENERAL_PAGE_SECTIONS,
  NOT_SHOWN_YET as HIDDEN_PREFIXES,
  MAIL_PAGE_SECTIONS,
  mailServerKeys,
  offeredValues,
  SETTINGS_AREAS,
  sectionKeys,
  sectionOf,
  shownAreas,
} from "@/features/admin-settings/settings-groups";
import { catalogEntry } from "@/features/admin-settings/settings-model";
import { LOCALES } from "@/lib/i18n";

/** Named one by one, so that a new key below a hidden prefix is not hidden unnoticed. */
const NOT_SHOWN_YET: readonly SettingKey[] = [
  "compat.cors_origins",
  "compat.enabled",
  "compat.websocket.enabled",
  "daemon.connect_timeout",
  "daemon.request_timeout",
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

  // Task: TASK-0512 AC-03, TASK-0514 AC-03, TASK-0598 AC-03
  // The task that implements a setting removes it from both lists.
  it("show no setting that nothing uses yet", () => {
    const shown = shownKeys();
    expect(NOT_SHOWN_YET.filter((key) => shown.includes(key))).toEqual([]);
    expect(shownAreas().map((area) => area.id)).toEqual([
      "general",
      "appearance",
      "sign-in",
      "servers",
      "network",
      "data",
      "integrations",
    ]);
    // Task: TASK-0548 AC-02
    expect(shownAreas().at(-1)?.sections).toEqual(["avatars"]);
    expect(areaOfHash("integrations")).toBe("integrations");
    expect(areaOfHash("settings-avatars")).toBe("integrations");
    expect(areaOfHash("settings-telemetry")).toBe("general");
    expect(shownAreas().find((area) => area.id === "network")?.sections).toEqual([
      "proxies",
      "api",
    ]);
  });

  describe("once the panel implements them", () => {
    const hidden = [...HIDDEN_PREFIXES];
    afterEach(() => {
      HIDDEN_PREFIXES.splice(0, HIDDEN_PREFIXES.length, ...hidden);
    });

    // Task: TASK-0598 AC-03
    it("show every setting; only an enum with a single value is no question", () => {
      HIDDEN_PREFIXES.length = 0;
      const shown = shownKeys();
      expect(new Set(shown).size).toBe(shown.length);
      expect(
        settingsCatalog.map((entry) => entry.key).filter((key) => !shown.includes(key)),
      ).toEqual(["integrations.paste.preset", "integrations.telemetry.preset"]);
      expect(shownAreas().at(-1)).toEqual({
        id: "integrations",
        sections: ["avatars", "paste", "telemetry"],
      });
      expect(areaOfHash("settings-telemetry")).toBe("integrations");
    });

    // Task: TASK-0614 AC-06
    it("show the compatible API next to the rate limits, with its switch first", () => {
      HIDDEN_PREFIXES.splice(0, HIDDEN_PREFIXES.length, "daemon.", "compat.");
      expect(compatShown()).toBe(false);
      HIDDEN_PREFIXES.splice(0, HIDDEN_PREFIXES.length, "daemon.");
      expect(compatShown()).toBe(true);
      expect(shownAreas().find((area) => area.id === "network")?.sections).toEqual([
        "proxies",
        "api",
        "compat",
      ]);
      expect(sectionKeys("compat")).toEqual([
        "compat.enabled",
        "compat.websocket.enabled",
        "compat.cors_origins",
      ]);
      expect(areaOfHash("settings-compat")).toBe("network");
    });

    // Task: TASK-0598 AC-03
    // Task: TASK-0548 AC-01
    it("offer the captcha kind recaptcha together with its keys, never without them", () => {
      HIDDEN_PREFIXES.push("auth.recaptcha.");
      expect(offeredValues(catalogEntry("auth.captcha"))).toEqual(["off", "pow", "turnstile"]);
      expect(captchaKeys("recaptcha").used).toEqual(["auth.captcha"]);
      HIDDEN_PREFIXES.splice(0, HIDDEN_PREFIXES.length, ...hidden);
      expect(offeredValues(catalogEntry("auth.captcha"))).toContain("recaptcha");
      expect(captchaKeys("recaptcha")).toEqual({
        used: ["auth.captcha", "auth.recaptcha.site_key", "auth.recaptcha.secret_key"],
        other: [
          "auth.captcha.pow_difficulty",
          "auth.turnstile.site_key",
          "auth.turnstile.secret_key",
        ],
      });
    });
  });

  // Task: TASK-0514 AC-03, TASK-0548 AC-01
  it("offer every captcha kind, and every choice of another setting", () => {
    const values = (key: SettingKey) => offeredValues(catalogEntry(key));
    expect(values("auth.captcha")).toEqual(["off", "pow", "turnstile", "recaptcha"]);
    expect(values("auth.mfa_required")).toEqual(["none", "admins", "all"]);
  });

  // Task: TASK-0672 AC-01
  it("offer the translated languages and the stored one as the default language", () => {
    const entry = catalogEntry("app.default_locale");
    expect(entry.values).toHaveLength(32);
    const translated = Object.keys(LOCALES);
    expect(offeredValues(entry)).toEqual(translated);
    expect(offeredValues(entry, "de")).toEqual(translated);
    // Stored through the API, or its translation is gone: the field still shows it.
    const other = entry.values?.find((value) => !translated.includes(value));
    if (other !== undefined) {
      expect(offeredValues(entry, other)).toHaveLength(translated.length + 1);
      expect(offeredValues(entry, other)).toContain(other);
    }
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
    expect(areaOfHash("settings-api")).toBe("network");
    expect(areaOfHash("settings-proxies")).toBe("network");
    expect(areaOfHash("settings-databases")).toBe("servers");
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

  // Task: TASK-0598 AC-03
  it("keep General to the panel itself; what applies to every game server is one area", () => {
    expect(sectionKeys("general")).toEqual(["app.name", "app.public_url", "app.debug"]);
    expect(sectionKeys("updates")).toEqual(["update.channel", "update.base_url"]);
    expect(sectionKeys("servers")).toEqual([
      "servers.description_editable",
      "files.pull_enabled",
      "files.editor_max_bytes",
      "schedules.task_limit",
      "transfers.concurrency",
    ]);
    expect(sectionKeys("databases")).toEqual([
      "databases.client_creation_enabled",
      "databases.prefer_local_hosts",
    ]);
    expect(sectionKeys("logs")).toEqual(["logs.retention_days"]);
  });

  it("split the captcha keys by kind", () => {
    expect(captchaKeys("off")).toEqual({
      used: ["auth.captcha"],
      other: [
        "auth.captcha.pow_difficulty",
        "auth.turnstile.site_key",
        "auth.turnstile.secret_key",
        "auth.recaptcha.site_key",
        "auth.recaptcha.secret_key",
      ],
    });
    expect(captchaKeys("pow").used).toEqual(["auth.captcha", "auth.captcha.pow_difficulty"]);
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
