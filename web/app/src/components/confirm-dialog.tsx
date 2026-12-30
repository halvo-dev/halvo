// One confirmation dialog for the SPEC-0005 actions (remove, kill, leave,
// suspend, reinstall, delete). Base UI's AlertDialog traps the focus, closes on
// Escape and returns the focus to the trigger (05 §3, AC-35). The dialog stays
// open with the error when the request fails, and stays open while the request
// runs, so Escape or Cancel cannot hide it and its error (audit WEB-17).
//
// Controlled mode (TASK-0298): leave out `trigger` and pass `open`,
// `onOpenChange` and `finalFocus`, so a row menu item can open the dialog and
// the focus returns to the menu button once the item is gone.
//
// Focus (`lib/action-focus.ts`): the confirm button keeps it while the request
// runs and when the error shows; on close it goes to `finalFocus`, else to the
// trigger, else (trigger gone or disabled by the action) to the page's heading.
import { Trans } from "@lingui/react/macro";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import {
  AlertDialog,
  AlertDialogClose,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { pageHeading, useFocusTarget } from "@/lib/action-focus";
import { attempt } from "@/lib/attempt";

export function ConfirmDialog({
  trigger,
  triggerVariant: triggerVariantProp,
  triggerLabel,
  triggerDisabled: triggerDisabledProp,
  triggerDescribedBy,
  title,
  description,
  children,
  confirmLabel,
  pendingLabel,
  dismissLabel,
  destructive: destructiveProp,
  confirmDisabled: confirmDisabledProp,
  onConfirm,
  onOpenChange,
  open: openProp,
  finalFocus,
  size: sizeProp,
}: {
  /** The trigger's content; leave it out in controlled mode. */
  trigger?: ReactNode;
  triggerVariant?: "outline" | "destructive" | "default" | "ghost";
  /** Accessible name of the trigger when its content is not enough (e.g. per row). */
  triggerLabel?: string;
  triggerDisabled?: boolean;
  triggerDescribedBy?: string | undefined;
  title: string;
  description: ReactNode;
  children?: ReactNode;
  confirmLabel: string;
  pendingLabel: string;
  /**
   * The button that closes without acting; default "Cancel". Name it when the
   * action itself is a cancel, so the two buttons cannot be confused.
   */
  dismissLabel?: string;
  destructive?: boolean;
  confirmDisabled?: boolean;
  /** Resolves to an error text to show, or undefined when done (the dialog closes). */
  onConfirm: () => Promise<string | undefined>;
  onOpenChange?: (open: boolean) => void;
  /** Controlled mode: the dialog is open while this is true. */
  open?: boolean;
  /** Where the focus goes on close (controlled mode: the menu button). */
  finalFocus?: RefObject<HTMLElement | null>;
  /** `md` only for a confirmation with options or long consequences (rule 7). */
  size?: "sm" | "md";
}) {
  const triggerVariant = triggerVariantProp ?? "outline";
  const triggerDisabled = triggerDisabledProp ?? false;
  const destructive = destructiveProp ?? false;
  const confirmDisabled = confirmDisabledProp ?? false;
  const size = sizeProp ?? "sm";
  const [ownOpen, setOwnOpen] = useState(false);
  const controlled = openProp !== undefined;
  const open = controlled ? openProp : ownOpen;
  function setOpen(next: boolean) {
    if (!controlled) setOwnOpen(next);
  }
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const returnFocus = useFocusTarget(() => {
    const target = finalFocus?.current ?? null;
    if (target !== null || trigger === undefined) return target;
    const button = triggerRef.current;
    return button?.isConnected === true && !button.disabled ? button : pageHeading.current;
  });

  async function confirm() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    await attempt(
      async () => {
        const failure = await onConfirm();
        if (failure === undefined) {
          setOpen(false);
          onOpenChange?.(false);
        } else setError(failure);
      },
      { onSettled: () => setPending(false) },
    );
  }

  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (!next && pending) return;
        setOpen(next);
        if (!next) setError(undefined);
        onOpenChange?.(next);
      }}
    >
      {trigger !== undefined && (
        <AlertDialogTrigger
          ref={triggerRef}
          render={
            <Button
              variant={triggerVariant}
              disabled={triggerDisabled}
              {...(triggerLabel !== undefined ? { "aria-label": triggerLabel } : {})}
              {...(triggerDescribedBy !== undefined
                ? { "aria-describedby": triggerDescribedBy }
                : {})}
            />
          }
        >
          {trigger}
        </AlertDialogTrigger>
      )}
      <AlertDialogContent size={size} finalFocus={returnFocus}>
        {/* It names what is removed or changed, often by address: no added hyphens. */}
        <AlertDialogTitle className="hyphens-manual">{title}</AlertDialogTitle>
        <AlertDialogDescription render={<div />}>{description}</AlertDialogDescription>
        {children}
        {error !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogClose render={<Button variant="outline" />} aria-disabled={pending}>
            {dismissLabel ?? <Trans>Cancel</Trans>}
          </AlertDialogClose>
          <Button
            size="wrap"
            variant={destructive ? "destructive-solid" : "default"}
            aria-busy={pending}
            aria-disabled={pending}
            disabled={confirmDisabled && !pending}
            onClick={() => void confirm()}
          >
            {pending ? pendingLabel : confirmLabel}
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
