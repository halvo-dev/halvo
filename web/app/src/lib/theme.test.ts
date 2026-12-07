import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// TASK-0262 AC-01: dark ("Nachtrelief") is the default theme; a stored choice wins.
async function freshTheme() {
  vi.resetModules();
  return import("@/lib/theme");
}

describe("theme preference", () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.classList.remove("dark");
  });
  afterEach(() => {
    window.localStorage.clear();
  });

  it("defaults to dark without a stored choice", async () => {
    const theme = await freshTheme();
    theme.initTheme();
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  });

  it("keeps a stored light choice", async () => {
    window.localStorage.setItem("halvo.theme", "light");
    document.documentElement.classList.add("dark"); // as index.html ships it
    const theme = await freshTheme();
    theme.initTheme();
    expect(document.documentElement.classList.contains("dark")).toBe(false);
  });

  it("keeps a stored system choice and follows the system", async () => {
    window.localStorage.setItem("halvo.theme", "system");
    const matchMedia = vi.fn(() => ({
      matches: false,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }));
    vi.stubGlobal("matchMedia", matchMedia);
    document.documentElement.classList.add("dark");
    try {
      const theme = await freshTheme();
      theme.initTheme();
      expect(document.documentElement.classList.contains("dark")).toBe(false);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  // Task: TASK-0282 AC-03
  it("gives the browser chrome the chosen page colour and restores it for system", async () => {
    for (const [content, scheme] of [
      ["#0a0f13", "dark"],
      ["#f3f1ec", "light"],
    ] as const) {
      const meta = document.createElement("meta");
      meta.name = "theme-color";
      meta.content = content;
      meta.media = `(prefers-color-scheme: ${scheme})`;
      document.head.append(meta);
    }
    const metas = () =>
      [...document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')].map(
        (meta) => meta.content,
      );
    try {
      const theme = await freshTheme();
      theme.initTheme();
      expect(metas()).toEqual(["#0a0f13", "#0a0f13"]);
      theme.setThemePreference("light");
      expect(metas()).toEqual(["#f3f1ec", "#f3f1ec"]);
      theme.setThemePreference("system");
      expect(metas()).toEqual(["#0a0f13", "#f3f1ec"]);
    } finally {
      for (const meta of document.querySelectorAll('meta[name="theme-color"]')) meta.remove();
    }
  });

  // Task: TASK-0282 AC-03
  it("follows a theme chosen in another tab", async () => {
    const theme = await freshTheme();
    theme.initTheme();
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    window.localStorage.setItem("halvo.theme", "light");
    window.dispatchEvent(new StorageEvent("storage", { key: "halvo.theme", newValue: "light" }));
    expect(document.documentElement.classList.contains("dark")).toBe(false);
  });
});

describe("Klarsicht contrast preference", () => {
  let systemContrast = false;
  let systemDark = false;
  let stop: (() => void) | undefined;
  let contrastEvents: EventTarget;
  let schemeEvents: EventTarget;

  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.classList.remove("dark", "klarsicht");
    systemContrast = false;
    systemDark = false;
    contrastEvents = new EventTarget();
    schemeEvents = new EventTarget();
    vi.stubGlobal("matchMedia", (query: string) => {
      const contrast = query === "(prefers-contrast: more)";
      const events = contrast ? contrastEvents : schemeEvents;
      return {
        get matches() {
          return contrast ? systemContrast : systemDark;
        },
        addEventListener: events.addEventListener.bind(events),
        removeEventListener: events.removeEventListener.bind(events),
      };
    });
  });

  afterEach(() => {
    stop?.();
    stop = undefined;
    window.localStorage.clear();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // Task: TASK-0445 AC-01
  it("follows live contrast changes without changing the existing scheme default", async () => {
    const theme = await freshTheme();
    stop = theme.initTheme();
    expect(document.documentElement.classList.contains("klarsicht")).toBe(false);
    systemContrast = true;
    contrastEvents.dispatchEvent(new Event("change"));
    expect(document.documentElement.classList.contains("klarsicht")).toBe(true);
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    systemContrast = false;
    contrastEvents.dispatchEvent(new Event("change"));
    expect(document.documentElement.classList.contains("klarsicht")).toBe(false);
  });

  // Task: TASK-0445 AC-01
  it.each(["dark", "light", "system"] as const)(
    "applies contrast independently of the %s scheme and persists both overrides",
    async (scheme) => {
      systemContrast = true;
      const theme = await freshTheme();
      stop = theme.initTheme();
      theme.setThemePreference(scheme);
      expect(document.documentElement.classList.contains("klarsicht")).toBe(true);
      theme.setHighContrast(false);
      expect(window.localStorage.getItem("halvo.contrast")).toBe("normal");
      contrastEvents.dispatchEvent(new Event("change"));
      expect(document.documentElement.classList.contains("klarsicht")).toBe(false);
      stop();
      const reloaded = await freshTheme();
      stop = reloaded.initTheme();
      expect(document.documentElement.classList.contains("klarsicht")).toBe(false);
      reloaded.setHighContrast(true);
      expect(window.localStorage.getItem("halvo.contrast")).toBe("more");
      systemContrast = false;
      systemDark = true;
      contrastEvents.dispatchEvent(new Event("change"));
      schemeEvents.dispatchEvent(new Event("change"));
      expect(document.documentElement.classList.contains("klarsicht")).toBe(true);
      expect(document.documentElement.classList.contains("dark")).toBe(scheme !== "light");
    },
  );

  // Task: TASK-0445 AC-01
  it("follows cross-tab contrast changes and resumes the system after storage is cleared", async () => {
    const theme = await freshTheme();
    stop = theme.initTheme();
    window.localStorage.setItem("halvo.contrast", "more");
    window.dispatchEvent(new StorageEvent("storage", { key: "halvo.contrast" }));
    expect(document.documentElement.classList.contains("klarsicht")).toBe(true);
    window.localStorage.setItem("halvo.contrast", "normal");
    window.dispatchEvent(new StorageEvent("storage", { key: "halvo.contrast" }));
    expect(document.documentElement.classList.contains("klarsicht")).toBe(false);
    systemContrast = true;
    window.localStorage.clear();
    window.dispatchEvent(new StorageEvent("storage", { key: null }));
    expect(document.documentElement.classList.contains("klarsicht")).toBe(true);
  });

  // Task: TASK-0445 AC-01
  it("treats an unknown stored value as system and survives blocked storage", async () => {
    window.localStorage.setItem("halvo.contrast", "unknown");
    systemContrast = true;
    const theme = await freshTheme();
    stop = theme.initTheme();
    expect(document.documentElement.classList.contains("klarsicht")).toBe(true);
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Storage blocked", "SecurityError");
    });
    theme.setHighContrast(false);
    expect(document.documentElement.classList.contains("klarsicht")).toBe(false);
  });

  // Task: TASK-0445 AC-03
  it("updates browser chrome in both Klarsicht schemes", async () => {
    const meta = document.createElement("meta");
    meta.name = "theme-color";
    document.head.append(meta);
    try {
      const theme = await freshTheme();
      stop = theme.initTheme();
      theme.setHighContrast(true);
      expect(meta.content).toBe("#05080a");
      theme.setThemePreference("light");
      expect(meta.content).toBe("#f7f5f0");
      theme.setHighContrast(false);
      expect(meta.content).toBe("#f3f1ec");
    } finally {
      meta.remove();
    }
  });
});
