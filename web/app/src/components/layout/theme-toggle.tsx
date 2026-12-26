import { useLingui } from "@lingui/react/macro";
import { ContrastIcon, MonitorIcon, MoonIcon, SunIcon } from "lucide-react";
import { useRef } from "react";
import { PortalContainerContext } from "@/components/layout/portal-container";
import { buttonVariants } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  setHighContrast,
  setThemePreference,
  type ThemePreference,
  useHighContrast,
  useThemePreference,
} from "@/lib/theme";
import { cn } from "@/lib/utils";

function isThemePreference(value: unknown): value is ThemePreference {
  return value === "system" || value === "light" || value === "dark";
}

export function ThemeToggle() {
  const { t } = useLingui();
  const preference = useThemePreference();
  const highContrast = useHighContrast();
  const portal = useRef<HTMLDivElement>(null);
  const Icon = preference === "dark" ? MoonIcon : preference === "light" ? SunIcon : MonitorIcon;

  return (
    // The portal's zero-width host would add a flex gap in the shell header.
    // The shared host is inside that gap container too (app-shell.tsx).
    // Keep this host beside the trigger until the shell host can move out;
    // the browser regression includes shifts while the menu opens/closes.
    <PortalContainerContext value={portal}>
      <div className="flex">
        <DropdownMenu>
          <DropdownMenuTrigger
            className={cn(
              buttonVariants({ variant: "ghost", size: "icon-lg" }),
              "text-muted-foreground",
            )}
            aria-label={t`Theme`}
          >
            <Icon aria-hidden="true" className="size-4.5" />
          </DropdownMenuTrigger>
          <DropdownMenuContent
            align="end"
            className="w-72 max-[24.5rem]:w-[calc(100vw-1.25rem)] max-w-[calc(100vw-1rem)]"
          >
            <DropdownMenuGroup>
              <DropdownMenuLabel>{t`Theme`}</DropdownMenuLabel>
              <DropdownMenuRadioGroup
                value={preference}
                onValueChange={(value: unknown) => {
                  if (isThemePreference(value)) setThemePreference(value);
                }}
              >
                <DropdownMenuRadioItem value="system">{t`System`}</DropdownMenuRadioItem>
                <DropdownMenuRadioItem value="light">{t`Light`}</DropdownMenuRadioItem>
                <DropdownMenuRadioItem value="dark">{t`Dark`}</DropdownMenuRadioItem>
              </DropdownMenuRadioGroup>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuCheckboxItem checked={highContrast} onCheckedChange={setHighContrast}>
                <ContrastIcon aria-hidden="true" />
                <span className="min-w-0">
                  {t`High contrast`}
                  <span className="block text-xs text-muted-foreground">
                    {t`Klarsicht: stronger lines and text`}
                  </span>
                </span>
              </DropdownMenuCheckboxItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
        <div ref={portal} className="contents" />
      </div>
    </PortalContainerContext>
  );
}
