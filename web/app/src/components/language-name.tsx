import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { Trans } from "@lingui/react/macro";
import { isMachineTranslated, localeName } from "@/lib/i18n";

/**
 * A language in a `<select>`, by its own name. Nobody has to have read a
 * machine translation, so the choice says that it is one (ADR-0046 §8).
 */
export function languageLabel(i18n: I18n, code: string): string {
  const name = localeName(code);
  return isMachineTranslated(code) ? i18n._(msg`${name} (machine-translated)`) : name;
}

/** The same with the note on a line of its own, for a menu. */
export function LanguageName({ code }: { code: string }) {
  return (
    <span className="flex min-w-0 flex-col">
      {/* The space parts the two in the name of the choice, "Français machine-translated". */}
      <span lang={code}>{localeName(code)}</span>{" "}
      {isMachineTranslated(code) && (
        <span className="text-xs text-muted-foreground">
          <Trans>machine-translated</Trans>
        </span>
      )}
    </span>
  );
}
