import { useLingui } from "@lingui/react/macro";
import { LanguageName } from "@/components/language-name";
import {
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
} from "@/components/ui/dropdown-menu";
import { LOCALES } from "@/lib/i18n";

export interface Language {
  code: string;
  /** In the language itself. */
  name: string;
}

/** The languages to choose from, English and German first. */
export const languages: readonly Language[] = Object.entries(LOCALES).map(([code, name]) => ({
  code,
  name,
}));

/** Up to this many languages stand in the open; more go into a list of their own. */
export const FEW_LANGUAGES = 5;

/**
 * On a phone the list does not fit beside the account menu; there it made the
 * page wider than the screen. Read when the menu opens.
 */
function noRoomBeside(): boolean {
  return typeof window.matchMedia === "function" && window.matchMedia("(max-width: 27rem)").matches;
}

/** The language choice of the account menu. */
export function LanguageMenuGroup({
  value,
  onChange,
  offered: choice,
}: {
  value: string;
  onChange: (code: string) => void;
  /** Every language of this build without it. */
  offered?: readonly Language[];
}) {
  const { t } = useLingui();
  const offered = choice ?? languages;
  const choices = (
    <DropdownMenuRadioGroup
      value={value}
      onValueChange={(next: unknown) => {
        if (typeof next === "string") onChange(next);
      }}
    >
      {offered.map((language) => (
        <DropdownMenuRadioItem key={language.code} value={language.code}>
          <LanguageName code={language.code} />
        </DropdownMenuRadioItem>
      ))}
    </DropdownMenuRadioGroup>
  );
  if (offered.length <= FEW_LANGUAGES) {
    return (
      <DropdownMenuGroup>
        <DropdownMenuLabel>{t`Language`}</DropdownMenuLabel>
        {choices}
      </DropdownMenuGroup>
    );
  }
  const current = offered.find((language) => language.code === value);
  return (
    <DropdownMenuSub>
      <DropdownMenuSubTrigger>
        <span className="flex min-w-0 flex-col">
          <span>{t`Language`}</span>{" "}
          {current !== undefined && (
            <span lang={current.code} className="text-xs text-muted-foreground">
              {current.name}
            </span>
          )}
        </span>
      </DropdownMenuSubTrigger>
      <DropdownMenuSubContent side={noRoomBeside() ? "top" : "inline-end"}>
        {choices}
      </DropdownMenuSubContent>
    </DropdownMenuSub>
  );
}
