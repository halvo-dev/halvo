import { act, screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { onTestFinished } from "vitest";
import { type Language, languages } from "@/components/language-picker";
import { LOCALES, type Locale } from "@/lib/i18n";

/** Chooses a language in the open account menu, whose list has a menu of its own. */
export async function chooseLanguage(user: UserEvent, name: string) {
  // The list stays open after a choice.
  if (screen.queryAllByRole("menuitemradio", { name }).length === 0) {
    const list = await screen.findByRole("menuitem", { name: /^(Language|Sprache) / });
    act(() => list.focus());
    await user.keyboard("{ArrowRight}");
  }
  await user.click(await screen.findByRole("menuitemradio", { name }));
}

/**
 * Until the test ends, this build has no translation of `locale`, which is so
 * for a language of Halvo until its catalog is there.
 */
export function withoutTranslation(locale: Locale) {
  const offered = Object.entries(LOCALES);
  const listed = [...languages];
  const show = (names: typeof offered, list: Language[]) => {
    for (const code of Object.keys(LOCALES)) Reflect.deleteProperty(LOCALES, code);
    Object.assign(LOCALES, Object.fromEntries(names));
    (languages as Language[]).splice(0, languages.length, ...list);
  };
  show(
    offered.filter(([code]) => code !== locale),
    listed.filter(({ code }) => code !== locale),
  );
  onTestFinished(() => show(offered, listed));
}
