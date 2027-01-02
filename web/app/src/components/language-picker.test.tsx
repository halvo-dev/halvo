// Task: TASK-0602 AC-01
import { I18nProvider } from "@lingui/react";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import {
  FEW_LANGUAGES,
  type Language,
  LanguageMenuGroup,
  languages,
} from "@/components/language-picker";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { activateLocale, i18n, LOCALES } from "@/lib/i18n";
import names from "@/locales/locales.json";

const all: Language[] = Object.entries(names).map(([code, name]) => ({ code, name }));

async function openMenu(offered: readonly Language[], onChange = vi.fn()) {
  await activateLocale("en");
  const user = userEvent.setup();
  render(
    <I18nProvider i18n={i18n}>
      <DropdownMenu>
        <DropdownMenuTrigger>Account</DropdownMenuTrigger>
        <DropdownMenuContent>
          <LanguageMenuGroup value="en" onChange={onChange} offered={offered} />
        </DropdownMenuContent>
      </DropdownMenu>
    </I18nProvider>,
  );
  await user.click(screen.getByRole("button", { name: "Account" }));
  return { user, onChange, menu: await screen.findByRole("menu") };
}

describe("LanguageMenuGroup", () => {
  it("offers a few languages in the open, English and German without a marker", async () => {
    const { menu } = await openMenu(all.filter(({ code }) => ["en", "de"].includes(code)));
    const names = within(menu)
      .getAllByRole("menuitemradio")
      .map((item) => item.textContent.trim());
    expect(names).toEqual(["English", "Deutsch"]);
  });

  it("says in words which languages are machine translations", async () => {
    const { menu, user, onChange } = await openMenu(
      all.filter(({ code }) => ["en", "de", "pt-BR"].includes(code)),
    );
    const item = within(menu).getByRole("menuitemradio", {
      name: "Português (Brasil) machine-translated",
    });
    expect(within(item).getByText("Português (Brasil)")).toHaveAttribute("lang", "pt-BR");
    expect(within(menu).getAllByText("machine-translated")).toHaveLength(1);
    await user.click(item);
    expect(onChange).toHaveBeenCalledWith("pt-BR");
  });

  it("offers every translated language of this build", () => {
    expect(languages).toEqual(all.filter(({ code }) => code in LOCALES));
    expect(languages.length).toBeGreaterThan(FEW_LANGUAGES);
  });

  it("puts a long list into a menu of its own and names the current language", async () => {
    expect(all.length).toBeGreaterThan(FEW_LANGUAGES);
    const { menu, user, onChange } = await openMenu(all);
    expect(within(menu).queryByRole("menuitemradio")).not.toBeInTheDocument();
    const trigger = within(menu).getByRole("menuitem", { name: "Language English" });
    trigger.focus();
    await user.keyboard("{ArrowRight}");
    expect(await screen.findAllByRole("menuitemradio")).toHaveLength(32);
    expect(screen.getAllByText("machine-translated")).toHaveLength(30);
    expect(screen.getByRole("menuitemradio", { name: "English" })).toBeChecked();
    await user.click(screen.getByRole("menuitemradio", { name: "Polski machine-translated" }));
    expect(onChange).toHaveBeenCalledWith("pl");
  });
});
