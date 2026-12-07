// SPEC-0013 D18 (TASK-0125): the test-only pseudo-locale keeps placeholders
// and choices, accents text and adds 40 % length.
import { setupI18n } from "@lingui/core";
import { describe, expect, it } from "vitest";
import { messages as enMessages } from "@/locales/en/messages.po";
import { pseudoMessages } from "@/mocks/pseudo-locale";
import { accent, pseudoPattern } from "@/mocks/pseudo-text";

describe("pseudo-locale en-XA", () => {
  const i18n = setupI18n({ locale: "en-XA", messages: { "en-XA": pseudoMessages(enMessages) } });

  it("accents, brackets and pads every message", () => {
    const ids = Object.keys(enMessages);
    expect(ids.length).toBeGreaterThan(1000);
    for (const id of ids) {
      const pseudo = i18n._(id, { count: 2, n: 1 });
      expect(pseudo.startsWith("["), id).toBe(true);
      expect(pseudo.endsWith("~]"), id).toBe(true);
    }
  });

  it("keeps placeholders and plural choices", () => {
    const english = setupI18n({ locale: "en", messages: { en: enMessages } });
    const id = Object.keys(enMessages).find(
      (key) => english._(key, { unread: 3 }) === "3 unread notifications",
    );
    expect(id).toBeDefined();
    expect(i18n._(id ?? "", { unread: 3 })).toBe(`[3 ${accent("unread notifications")}~~~~~~~~~]`);
    const named = Object.keys(enMessages).find(
      (key) => english._(key, { server_name: "Lobby" }) === "A backup of Lobby failed.",
    );
    expect(i18n._(named ?? "", { server_name: "Lobby" })).toBe(
      `[${accent("A backup of ")}Lobby${accent(" failed.")}~~~~~~~~]`,
    );
    expect(pseudoPattern("Review").test(`[${accent("Review")}~~~]`)).toBe(true);
    expect(pseudoPattern("Review").test("Review")).toBe(false);
  });
});
