// The client-side bounds of a server's name and description (SPEC-0005 D24),
// shared by the owner's form and the admin details form (TASK-0435).
import { useLingui } from "@lingui/react/macro";

export const NAME_MAX = 64;
export const DESCRIPTION_MAX = 500;

/** Whether `text` has a control character other than a line feed (D24). */
function hasControlCharacter(text: string): boolean {
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    if (char !== "\n" && (code < 0x20 || code === 0x7f)) return true;
  }
  return false;
}

/** Client-side bounds of D24 (the panel checks the same and more). */
export function checkDetails(name: string, description: string): Set<"/name" | "/description"> {
  const problems = new Set<"/name" | "/description">();
  if (name.trim().length < 1 || [...name].length > NAME_MAX) problems.add("/name");
  if ([...description].length > DESCRIPTION_MAX || hasControlCharacter(description)) {
    problems.add("/description");
  }
  return problems;
}

export function useDetailsErrorText() {
  const { t } = useLingui();
  return (pointer: string): string | undefined => {
    switch (pointer) {
      case "/name":
        return t`Enter a name with 1 to 64 characters.`;
      case "/description":
        return t`Enter at most 500 characters; line breaks are allowed, other control characters are not.`;
      default:
        return undefined;
    }
  };
}
