// Review F9 of TASK-0065: every server-scope group of the permission catalog
// has its own localized title in the subuser matrix (no raw catalog keys).
import { I18nProvider } from "@lingui/react";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it } from "vitest";
import { useGroupLabel } from "@/features/subusers/permission-matrix";
import { activateLocale, i18n } from "@/lib/i18n";
import { serverPermissionGroups } from "@/lib/permissions";

function labels(locale: "en" | "de"): Map<string, string> {
  activateLocale(locale);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <I18nProvider i18n={i18n}>{children}</I18nProvider>
  );
  const { result } = renderHook(() => useGroupLabel(), { wrapper });
  return new Map(serverPermissionGroups().map(({ group }) => [group, result.current(group)]));
}

describe("permission group titles (review F9)", () => {
  it("has an English and a German title for every catalog group", () => {
    const en = labels("en");
    const de = labels("de");
    for (const [group, title] of en) expect(title, group).not.toBe(group);
    for (const [group, title] of de) expect(title, group).not.toBe(group);
    expect(en.get("backups")).toBe("Backups");
    expect(de.get("schedules")).toBe("Zeitpläne");
    expect(de.get("databases")).toBe("Datenbanken");
  });
});
