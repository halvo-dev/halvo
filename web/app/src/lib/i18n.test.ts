// SPEC-0013 D16 (TASK-0125 AC 2): the language before the session is known.
import { afterEach, describe, expect, it, vi } from "vitest";
import { activateLocale, detectLocale } from "@/lib/i18n";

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
    browser(["fr-FR", "de-AT", "en"]);
    expect(detectLocale()).toBe("de");
  });

  it("then the instance default the panel wrote into <html lang>", () => {
    browser(["fr-FR", "ja"]);
    document.documentElement.lang = "de";
    expect(detectLocale()).toBe("de");
  });

  it("then English, ignoring an unknown stored value", () => {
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
});
