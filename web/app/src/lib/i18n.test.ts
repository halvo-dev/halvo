// SPEC-0013 D16 (TASK-0125 AC 2): the language before the session is known.
import { settingsCatalog } from "@halvo/api-client";
import { afterEach, describe, expect, expectTypeOf, it, onTestFinished, vi } from "vitest";
import type { Schemas } from "@/lib/api";
import { formatBytes, formatDateTime } from "@/lib/format";
import {
  activateLocale,
  detectLocale,
  directionOf,
  i18n,
  isLocale,
  isMachineTranslated,
  LOCALES,
  type Locale,
  localeDirectory,
  localeName,
  localesOfTag,
} from "@/lib/i18n";
import localeNames from "@/locales/locales.json";
import { withoutTranslation } from "@/test/languages";

afterEach(() => {
  window.localStorage.clear();
  vi.restoreAllMocks();
  document.documentElement.lang = "en";
  activateLocale("en");
});

function browser(languages: string[]) {
  vi.spyOn(window.navigator, "languages", "get").mockReturnValue(languages);
  vi.spyOn(window.navigator, "language", "get").mockReturnValue(languages[0] ?? "");
}

describe("detectLocale (signed out)", () => {
  it("prefers the stored choice", () => {
    browser(["en-US"]);
    window.localStorage.setItem("halvo.locale", "de");
    expect(detectLocale()).toBe("de");
  });

  it("then the browser's languages in order", () => {
    browser(["hi-IN", "fr-FR", "de-AT", "en"]);
    expect(detectLocale()).toBe("fr");
  });

  it("but none without a translation", () => {
    withoutTranslation("fr");
    browser(["fr-FR", "de-AT", "en"]);
    expect(detectLocale()).toBe("de");
  });

  it("then the instance default the panel wrote into <html lang>", () => {
    withoutTranslation("fr");
    browser(["fr-FR", "hi"]);
    document.documentElement.lang = "de";
    expect(detectLocale()).toBe("de");
  });

  it("then English, ignoring an unknown stored value", () => {
    withoutTranslation("fr");
    browser(["fr-FR"]);
    window.localStorage.setItem("halvo.locale", "xx");
    document.documentElement.lang = "fr";
    expect(detectLocale()).toBe("en");
  });
});

// TASK-0187 (audit WEB-02): catalogs are chunks loaded on first activation.
describe("activateLocale (lazy catalogs)", () => {
  type Gate = { promise: Promise<void>; open: () => void; fail: (error: Error) => void };
  function gate(): Gate {
    let open = () => {};
    let fail: (error: Error) => void = () => {};
    const promise = new Promise<void>((resolve, reject) => {
      open = resolve;
      fail = reject;
    });
    // The catalog import awaits it later; a failure before that is not unhandled.
    promise.catch(() => undefined);
    return { promise, open, fail };
  }

  const LOCALE_IDS = ["en", "de"] as const;
  let loads: Record<string, number>;

  /** A fresh i18n module whose catalog imports wait for their gate. */
  async function freshModule(gates: Partial<Record<(typeof LOCALE_IDS)[number], Gate>>) {
    vi.resetModules();
    loads = { en: 0, de: 0 };
    for (const locale of LOCALE_IDS) {
      vi.doMock(`@/locales/${locale}/messages.po`, async () => {
        loads[locale] = (loads[locale] ?? 0) + 1;
        await gates[locale]?.promise;
        return { messages: { "t0187.hello": `hello-${locale}` } };
      });
    }
    return import("@/lib/i18n");
  }

  afterEach(() => {
    for (const locale of LOCALE_IDS) vi.doUnmock(`@/locales/${locale}/messages.po`);
    vi.resetModules();
  });

  it("loads no catalog before the first activation, and each one once", async () => {
    const mod = await freshModule({});
    expect(loads).toEqual({ en: 0, de: 0 });
    await mod.activateLocale("de");
    await mod.activateLocale("en");
    await mod.activateLocale("de");
    expect(loads).toEqual({ en: 1, de: 1 });
    expect(mod.i18n._("t0187.hello")).toBe("hello-de");
  });

  it("keeps the shown language until the new catalog has loaded", async () => {
    const de = gate();
    const mod = await freshModule({ de });
    await mod.activateLocale("en");
    const switching = mod.activateLocale("de", { persist: true });
    await Promise.resolve();
    expect(mod.i18n.locale).toBe("en");
    expect(document.documentElement.lang).toBe("en");
    expect(window.localStorage.getItem("halvo.locale")).toBeNull();
    de.open();
    await switching;
    expect(mod.i18n.locale).toBe("de");
    expect(document.documentElement.lang).toBe("de");
    expect(window.localStorage.getItem("halvo.locale")).toBe("de");
    expect(mod.i18n._("t0187.hello")).toBe("hello-de");
  });

  it("activates a loaded catalog in the same tick", async () => {
    const mod = await freshModule({});
    await mod.loadCatalog("de");
    void mod.activateLocale("de");
    expect(mod.i18n.locale).toBe("de");
  });

  it("lets the latest request win when an earlier catalog arrives later", async () => {
    const de = gate();
    const mod = await freshModule({ de });
    const toGerman = mod.activateLocale("de");
    await mod.activateLocale("en");
    expect(mod.i18n.locale).toBe("en");
    de.open();
    await toGerman;
    expect(mod.i18n.locale).toBe("en");
    expect(document.documentElement.lang).toBe("en");
  });

  it("rejects a catalog that cannot be loaded and keeps the shown language", async () => {
    const de = gate();
    const mod = await freshModule({ de });
    await mod.activateLocale("en");
    const switching = mod.activateLocale("de", { persist: true });
    de.fail(new Error("chunk failed"));
    // Vitest wraps a failing mock factory in its own error.
    await expect(switching).rejects.toThrow();
    expect(mod.i18n.locale).toBe("en");
    expect(window.localStorage.getItem("halvo.locale")).toBeNull();
  });

  // Task: TASK-0676 AC-02
  it("knows the language chosen last while its catalog loads, and forgets one that failed", async () => {
    const de = gate();
    const mod = await freshModule({ de });
    await mod.activateLocale("en");
    const switching = mod.activateLocale("de");
    expect([mod.chosenLocale(), mod.i18n.locale]).toEqual(["de", "en"]);
    de.fail(new Error("chunk failed"));
    await expect(switching).rejects.toThrow();
    // So choosing it again tries again.
    expect(mod.chosenLocale()).toBe("en");
  });

  it("loads a catalog again after it failed", async () => {
    const gates: { de?: Gate } = { de: gate() };
    const mod = await freshModule(gates);
    await mod.activateLocale("en");
    gates.de?.fail(new Error("chunk failed"));
    await expect(mod.activateLocale("de")).rejects.toThrow();
    delete gates.de;
    // The browser fetches a failed chunk again; Vitest keeps a failed mock until it is replaced.
    vi.doMock("@/locales/de/messages.po", () => ({
      messages: { "t0187.hello": "hello-de" },
    }));
    await mod.activateLocale("de");
    expect(mod.i18n._("t0187.hello")).toBe("hello-de");
  });
});

// Task: TASK-0690 AC-02
// Here the second half of a catalog is empty (scripts/catalog-split.ts), so it is mocked.
describe("the texts of the signed-in pages", () => {
  const signedInPart = (locale: string) => `@/locales/${locale}/messages.po?signed-in`;
  /** Opens or fails the load of a language's second half. */
  let answers: Record<string, { ok: () => void; fail: () => void }>;
  let loads: string[];

  async function freshModule() {
    vi.resetModules();
    answers = {};
    loads = [];
    for (const locale of ["en", "de"]) {
      vi.doMock(`@/locales/${locale}/messages.po`, () => ({
        messages: { "t0690.sign-in": `sign-in-${locale}` },
      }));
      mockSignedIn(locale);
    }
    return import("@/lib/i18n");
  }

  function mockSignedIn(locale: string) {
    const answer = new Promise<void>((resolve, reject) => {
      answers[locale] = { ok: resolve, fail: () => reject(new Error("chunk failed")) };
    });
    answer.catch(() => undefined);
    vi.doMock(signedInPart(locale), async () => {
      loads.push(locale);
      await answer;
      return { messages: { "t0690.servers": `servers-${locale}` } };
    });
  }

  afterEach(() => {
    for (const locale of ["en", "de"]) {
      vi.doUnmock(`@/locales/${locale}/messages.po`);
      vi.doUnmock(signedInPart(locale));
    }
    vi.resetModules();
  });

  it("do not hold up the sign-in page, also after a change of the language", async () => {
    const mod = await freshModule();
    await mod.activateLocale("en");
    expect(mod.i18n._("t0690.sign-in")).toBe("sign-in-en");
    await mod.activateLocale("de");
    expect(mod.i18n._("t0690.sign-in")).toBe("sign-in-de");
    expect(loads).toEqual([]);
  });

  it("are there before a signed-in page goes on, loaded once", async () => {
    const mod = await freshModule();
    await mod.activateLocale("de");
    mod.preloadSignedInTexts();
    const ready = vi.fn();
    const waiting = mod.activateSignedInTexts().then(ready);
    await vi.waitFor(() => expect(loads).toEqual(["de"]));
    expect(ready).not.toHaveBeenCalled();
    answers.de?.ok();
    await waiting;
    expect(mod.i18n._("t0690.servers")).toBe("servers-de");
    expect(mod.i18n._("t0690.sign-in")).toBe("sign-in-de");
    await mod.activateSignedInTexts();
    expect(loads).toEqual(["de"]);
  });

  it("a language chosen on a signed-in page shows only with all its texts", async () => {
    const mod = await freshModule();
    await mod.activateLocale("en");
    answers.en?.ok();
    await mod.activateSignedInTexts();
    const switching = mod.activateLocale("de");
    await vi.waitFor(() => expect(loads).toEqual(["en", "de"]));
    expect(mod.i18n.locale).toBe("en");
    answers.de?.ok();
    await switching;
    expect(mod.i18n._("t0690.servers")).toBe("servers-de");
  });

  it("a language chosen right before the sign-in waits for them too", async () => {
    const mod = await freshModule();
    await mod.activateLocale("en");
    // Both start in the same tick: German asked for its first half only.
    const switching = mod.activateLocale("de");
    const ready = mod.activateSignedInTexts();
    answers.en?.ok();
    await ready;
    expect([mod.i18n.locale, mod.i18n._("t0690.servers")]).toEqual(["en", "servers-en"]);
    answers.de?.ok();
    await switching;
    expect([mod.i18n.locale, mod.i18n._("t0690.servers")]).toEqual(["de", "servers-de"]);
  });

  it("falls back to English as a whole, and rejects without that", async () => {
    const mod = await freshModule();
    const errors = vi.spyOn(console, "error").mockImplementation(() => undefined);
    await mod.activateLocale("de");
    answers.de?.fail();
    answers.en?.ok();
    await mod.activateSignedInTexts();
    expect(mod.i18n.locale).toBe("en");
    expect(mod.i18n._("t0690.servers")).toBe("servers-en");
    expect(errors).toHaveBeenCalledOnce();

    const other = await freshModule();
    await other.activateLocale("en");
    answers.en?.fail();
    await expect(other.activateSignedInTexts()).rejects.toThrow();
    // "Try again" on the error page loads them again.
    mockSignedIn("en");
    answers.en?.ok();
    await other.activateSignedInTexts();
    expect(other.i18n._("t0690.servers")).toBe("servers-en");
  });

  it("a failure in the background is silent and tried again", async () => {
    const mod = await freshModule();
    await mod.activateLocale("en");
    answers.en?.fail();
    mod.preloadSignedInTexts();
    await vi.waitFor(() => expect(loads).toEqual(["en"]));
    mockSignedIn("en");
    answers.en?.ok();
    await mod.activateSignedInTexts();
    expect(mod.i18n._("t0690.servers")).toBe("servers-en");
  });
});

// Task: TASK-0602 AC-01
describe("the languages of Halvo", () => {
  const all = Object.keys(localeNames) as Locale[];
  const catalogs = Object.keys(import.meta.glob("../locales/*/messages.po")).map(
    (path) => path.split("/")[2],
  );

  it("has 32", () => {
    expect(all).toHaveLength(32);
  });

  it.each(all)("%s loads with a text for every message", async (locale) => {
    vi.resetModules();
    const { messages } = await import("@/locales/en/messages.po");
    const mod = await import("@/lib/i18n");
    const errors = vi.spyOn(console, "error");
    await mod.activateLocale(locale);
    expect(mod.i18n.locale).toBe(locale);
    expect(document.documentElement).toHaveAttribute("lang", locale);
    const ids = Object.keys(messages);
    expect(ids.length).toBeGreaterThan(1000);
    // Every message has a text; a missing one would show its id.
    expect(ids.filter((id) => mod.i18n.messages[id] === undefined)).toEqual([]);
    expect(errors).not.toHaveBeenCalled();
  });

  it("a language without a catalog is not offered, and shows English", async () => {
    vi.resetModules();
    vi.doMock("@/locales/locales.json", () => ({ default: { ...localeNames, hi: "हिन्दी" } }));
    onTestFinished(() => {
      vi.doUnmock("@/locales/locales.json");
      vi.resetModules();
    });
    const mod = await import("@/lib/i18n");
    const { messages } = await import("@/locales/en/messages.po");
    expect(mod.localeName("hi")).toBe("हिन्दी");
    expect(mod.isKnownLocale("hi")).toBe(true);
    expect(mod.isLocale("hi")).toBe(false);
    expect(Object.keys(mod.LOCALES)).toEqual(Object.keys(LOCALES));
    browser(["hi-IN", "de"]);
    expect(mod.detectLocale()).toBe("de");
    await mod.activateLocale("hi" as Locale);
    expect(mod.i18n.locale).toBe("hi");
    expect(mod.i18n.messages).toEqual(messages);
  });

  it("names its directories like Pelican and its tags like BCP 47", () => {
    const directories = all.map(localeDirectory);
    expect(directories.filter((name) => name.includes("_"))).toEqual(["pt_BR", "zh_CN", "zh_TW"]);
    expect(directories.filter((name) => name.includes("-"))).toEqual([]);
    expect(new Set(directories).size).toBe(all.length);
    // Intl knows each tag as it is, so dates, numbers and plurals follow it.
    expect(Intl.PluralRules.supportedLocalesOf(all)).toEqual(all);
    expect(all.map((locale) => new Intl.Locale(locale).toString())).toEqual(all);
    for (const name of catalogs) expect(directories).toContain(name);
  });

  // Task: TASK-0672 AC-03
  it("are the ones that the account, the setup and the settings store", () => {
    expectTypeOf<Schemas["Account"]["language"]>().toEqualTypeOf<Locale>();
    expectTypeOf<NonNullable<Schemas["AccountUpdate"]["language"]>>().toEqualTypeOf<Locale>();
    expectTypeOf<NonNullable<Schemas["SetupStepUpdate"]["language"]>>().toEqualTypeOf<Locale>();
    expect(settingsCatalog.find(({ key }) => key === "app.default_locale")).toHaveProperty(
      "values",
      all,
    );
  });

  // Task: TASK-0672 AC-01
  it("offers exactly the languages that are translated", () => {
    expect(Object.keys(LOCALES)).toEqual(
      all.filter((locale) => catalogs.includes(localeDirectory(locale))),
    );
    expect(all.filter(isLocale)).toEqual(Object.keys(LOCALES));
    expect(isLocale("xx")).toBe(false);
  });

  it("names every language in the language itself", () => {
    expect(localeName("fr")).toBe("Français");
    expect(localeName("xx")).toBe("xx");
  });

  it("marks every language but English and German as machine-translated", () => {
    expect(all.filter((locale) => !isMachineTranslated(locale))).toEqual(["en", "de"]);
  });

  it.each([
    ["de-AT", ["de"]],
    ["pt", ["pt"]],
    ["pt-PT", ["pt"]],
    ["pt-BR", ["pt-BR", "pt"]],
    ["zh", ["zh-CN"]],
    ["zh-Hans-HK", ["zh-CN"]],
    ["zh-Hant", ["zh-TW"]],
    ["zh-HK", ["zh-TW"]],
    ["nb-NO", ["no"]],
    ["nn", ["no"]],
    ["xx", []],
    ["", []],
  ])("reads the browser language %s as %j", (tag, locales) => {
    expect(localesOfTag(tag)).toEqual(locales);
  });

  it("formats dates and numbers in the language", async () => {
    const shown = async (locale: Locale) => {
      await activateLocale(locale);
      return [
        formatBytes(1.5 * 1024 ** 3, i18n.locale),
        formatDateTime("2026-12-27T10:00:00Z", i18n.locale),
      ];
    };
    const [polishSize, polishDate] = await shown("pl");
    expect(polishSize).toBe("1,5 GiB");
    expect(polishDate).toContain("gru");
    const [brazilianSize, brazilianDate] = await shown("pt-BR");
    expect(brazilianSize).toBe("1,5 GiB");
    expect(brazilianDate).toContain("dez");
  });
});

// Task: TASK-0602 AC-02
describe("the writing direction", () => {
  it("is right-to-left for Arabic only", () => {
    const rtl = Object.keys(localeNames).filter((locale) => directionOf(locale) === "rtl");
    expect(rtl).toEqual(["ar"]);
    expect(directionOf("ar-EG")).toBe("rtl");
  });

  it("changes with the language, without a reload", async () => {
    await activateLocale("ar");
    expect(document.documentElement).toHaveAttribute("lang", "ar");
    expect(document.documentElement).toHaveAttribute("dir", "rtl");
    await activateLocale("de");
    expect(document.documentElement).toHaveAttribute("lang", "de");
    expect(document.documentElement).toHaveAttribute("dir", "ltr");
  });
});
