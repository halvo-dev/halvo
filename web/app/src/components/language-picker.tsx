import { Trans, useLingui } from "@lingui/react/macro";
import {
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
} from "@/components/ui/dropdown-menu";
import { isCommunityReviewed, LOCALES } from "@/lib/i18n";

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

/** A language with, in words, who reviews its translation (ADR-0046 §8). */
export function LanguageName({ language }: { language: Language }) {
  return (
    <span className="flex min-w-0 flex-col">
      {/* The space parts the two in the name of the choice, "Français community-reviewed". */}
      <span lang={language.code}>{language.name}</span>{" "}
      {isCommunityReviewed(language.code) && (
        <span className="text-xs text-muted-foreground">
          <Trans>community-reviewed</Trans>
        </span>
      )}
    </span>
  );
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
          <LanguageName language={language} />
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
      <DropdownMenuSubContent>{choices}</DropdownMenuSubContent>
    </DropdownMenuSub>
  );
}
