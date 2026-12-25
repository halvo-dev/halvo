// The one copy-to-clipboard control (TASK-0314, docs/design/patterns.md
// "Copy to clipboard", MWG `copy-button`). The icon swaps to a check, a status
// line next to the button is the visible and the announced feedback for both
// outcomes ("Copied" / "Copying failed. …") and clears
// after a moment; the button never disables. `onFailed` selects the text so it
// can be copied by hand (a secret in an input, a command in a pre).
import { useLingui } from "@lingui/react/macro";
import { CheckIcon, CopyIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { useCopyFeedback } from "@/lib/copy";
import { cn } from "@/lib/utils";

export function CopyButton({
  value,
  label,
  children,
  variant: variantProp,
  iconOnly: iconOnlyProp,
  onFailed,
  className,
}: {
  /**
   * The text to copy; a function is called only on click (TASK-0586: the
   * console's whole output is read when copied, not on every render).
   */
  value: string | (() => string);
  /** The accessible name when the visible text does not name the value (per row, icon only). */
  label?: string;
  /** The visible text; default "Copy". */
  children?: ReactNode;
  /** `default` only where copying is the primary step (an enrollment command). */
  variant?: "outline" | "default" | "ghost";
  /** A small icon button with the status line before it (inline facts). */
  iconOnly?: boolean;
  onFailed?: () => void;
  className?: string;
}) {
  const variant = variantProp ?? "outline";
  const iconOnly = iconOnlyProp ?? false;
  const { t } = useLingui();
  const { state, message, copy } = useCopyFeedback({
    copied: t`Copied`,
    failed:
      onFailed !== undefined
        ? t`Copying failed. The text is selected: copy it with your keyboard.`
        : t`Copying failed. Select the text instead.`,
  });
  const icon =
    state === "copied" ? <CheckIcon aria-hidden="true" /> : <CopyIcon aria-hidden="true" />;
  async function run() {
    const text = typeof value === "function" ? value() : value;
    if ((await copy(text)) === "failed") onFailed?.();
  }
  const status = (
    <span role="status" className="text-xs text-muted-foreground" data-copy-status="">
      {message}
    </span>
  );
  if (iconOnly) {
    return (
      <span className={cn("inline-flex shrink-0 items-center gap-1.5", className)}>
        {status}
        <Button
          variant="ghost"
          size="icon"
          // 32 px: with the usual -my-1.5 it does not stretch a 20 px text line.
          className="size-8"
          onClick={() => void run()}
          aria-label={label}
          title={label}
        >
          {icon}
        </Button>
      </span>
    );
  }
  return (
    <span className={cn("inline-flex flex-wrap items-center gap-2", className)}>
      <Button
        variant={variant}
        size={variant === "default" ? "default" : "sm"}
        onClick={() => void run()}
        {...(label !== undefined ? { "aria-label": label } : {})}
      >
        {icon}
        {children ?? t`Copy`}
      </Button>
      {status}
    </span>
  );
}

/**
 * Copying from a menu item (TASK-0586: the console's actions menu in a narrow
 * console). The menu closes on the click, so the caller puts `status` next to
 * the menu trigger, where the outcome stays visible and is announced; the
 * messages and timing are the ones of {@link CopyButton}. A function value is
 * read only when `copy` runs.
 */
export function useMenuCopy(): {
  copy: (value: string | (() => string)) => void;
  status: ReactNode;
} {
  const { t } = useLingui();
  const { message, copy: copyText } = useCopyFeedback({
    copied: t`Copied`,
    failed: t`Copying failed. Select the text instead.`,
  });
  return {
    copy: (value) => void copyText(typeof value === "function" ? value() : value),
    status: (
      <span
        role="status"
        className="text-xs text-muted-foreground not-empty:pr-2"
        data-copy-status=""
      >
        {message}
      </span>
    ),
  };
}
