// TASK-0443: the header trigger of the Wegweiser palette and its shortcut.
//
// Chunking (AC-03): the palette ships in the signed-in shell's route chunk
// (`_app`, itself split from the entry and loaded only after sign-in), so the
// sign-in graph of TASK-0437 keeps its 38 scripts and its bytes. A separate
// `import()` was measured and rejected: a new dynamic entry that uses Base UI's
// Dialog and Autocomplete makes Rolldown re-cut the Base UI, Query and Router
// chunks the sign-in page shares, which adds 3–4 scripts to that graph
// (41–42 > the 40 limit). The palette mounts on its first opening only.
import { useLingui } from "@lingui/react/macro";
import { SearchIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import CommandPalette from "@/components/command-palette/command-palette";
import { Kbd } from "@/components/command-palette/kbd";
import type { NavEntry } from "@/components/layout/main-nav";
import { buttonVariants } from "@/components/ui/button";
import { isApplePlatform, isPaletteShortcut, shortcutIsLocal } from "@/lib/keyboard";
import { cn } from "@/lib/utils";

function platformName(): string {
  if (typeof navigator === "undefined") return "";
  const data = (navigator as Navigator & { userAgentData?: { platform?: string } }).userAgentData;
  return data?.platform ?? navigator.platform ?? "";
}

export function PaletteTrigger({ pages }: { pages: NavEntry[] }) {
  const { t } = useLingui();
  const [open, setOpen] = useState(false);
  // Mounted from the first opening on, so it keeps its recent list and the
  // close animation runs.
  const [loaded, setLoaded] = useState(false);
  const returnFocus = useRef<HTMLElement | null>(null);
  // The listener is installed once; it reads the current state from here.
  const openRef = useRef(open);
  useEffect(() => {
    openRef.current = open;
  }, [open]);
  const apple = isApplePlatform(platformName());
  const shortcut = apple ? "⌘ K" : t({ message: "Ctrl K", context: "keyboard shortcut" });

  function show() {
    const active = document.activeElement;
    returnFocus.current = active instanceof HTMLElement && active !== document.body ? active : null;
    setLoaded(true);
    setOpen(true);
  }

  useEffect(() => {
    function onKeyDown(event: KeyboardEvent) {
      if (!isPaletteShortcut(event)) return;
      // Closed: the console, the editors and handled events keep their Ctrl/⌘ K.
      // Open: a second press closes it again, like Escape.
      if (!openRef.current && shortcutIsLocal(event)) return;
      event.preventDefault();
      setOpen((current) => {
        if (current) return false;
        const active = document.activeElement;
        returnFocus.current =
          active instanceof HTMLElement && active !== document.body ? active : null;
        setLoaded(true);
        return true;
      });
    }
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  return (
    <>
      <button
        type="button"
        onClick={show}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-keyshortcuts="Control+K Meta+K"
        data-palette-trigger=""
        className={cn(
          buttonVariants({ variant: "ghost", size: "icon-lg" }),
          "text-muted-foreground",
          // Alpenglow `.jump`: a quiet field on the page colour, up to 300 px wide.
          "md:w-[min(27vw,18.75rem)] md:justify-start md:gap-2 md:border-border md:bg-background md:pe-2 md:ps-3 md:font-normal",
        )}
      >
        <SearchIcon aria-hidden="true" className="size-4.5 md:size-4" />
        {/* TASK-0442 (WCAG 2.5.3, seen on integration/m6): the button is named
            by this text, read on phones too, never by an aria-label that the
            visible content would contradict; the kbd hint stays aria-hidden. */}
        <span className="sr-only text-start md:not-sr-only md:min-w-0 md:flex-1 md:truncate">
          {t`Jump to …`}
        </span>
        <Kbd className="hidden md:inline-grid" aria-hidden="true">
          {shortcut}
        </Kbd>
      </button>
      {loaded && (
        <CommandPalette
          open={open}
          onOpenChange={setOpen}
          pages={pages}
          returnFocus={returnFocus}
        />
      )}
    </>
  );
}
