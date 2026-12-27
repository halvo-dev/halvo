import { DirectionProvider } from "@base-ui/react/direction-provider";
import { useLingui } from "@lingui/react";
import type { ReactNode } from "react";
import { directionOf } from "@/lib/i18n";

/**
 * Tells menus, tabs and dialogs the direction of the active language, for the
 * arrow keys and the side they open to. `<html dir>` (activateLocale) does the
 * same for the layout; both follow a language switch at once.
 */
export function WritingDirection({ children }: { children: ReactNode }) {
  const { i18n } = useLingui();
  return <DirectionProvider direction={directionOf(i18n.locale)}>{children}</DirectionProvider>;
}
