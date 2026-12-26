// TASK-0280 AC-02: adding a node and enrolling it happen in one modal dialog
// instead of a form that sits on the page. The dialog first shows the create
// form; once the node exists it shows the one-time enrollment commands
// (SPEC-0001 § Behavior 3) in the same dialog. A new token for an existing
// node opens it on the commands directly. Base UI traps the focus, Escape
// closes it and the focus returns to the button that opened it. The
// enrollment lives only in the page's state: closing the dialog drops it.
import { Trans, useLingui } from "@lingui/react/macro";
import { XIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Button, buttonVariants } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { type CreatedNode, CreateNodeForm } from "@/features/nodes/create-node-form";
import { EnrollmentPanel } from "@/features/nodes/enrollment-panel";
import { usePanelUrls } from "@/features/nodes/same-host-warning";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

/** What the dialog shows: the create form, or the commands of one enrollment. */
export type EnrollDialogContent = { kind: "create" } | ({ kind: "enroll" } & CreatedNode);

export function NodeEnrollDialog({
  open,
  content,
  returnFocus,
  onCreated,
  onClose,
  onClosed,
}: {
  open: boolean;
  /** Kept while the dialog closes, so its content does not jump during the exit. */
  content: EnrollDialogContent | undefined;
  /** Where the focus goes back to: the control that opened the dialog, if it is still there. */
  returnFocus: () => HTMLElement | null;
  onCreated: (value: CreatedNode) => void;
  onClose: () => void;
  /** The dialog is gone (after its exit): drop the enrollment. */
  onClosed: () => void;
}) {
  const { t } = useLingui();
  const panelUrls = usePanelUrls();
  const titleRef = useRef<HTMLHeadingElement>(null);
  const [creating, setCreating] = useState(false);
  const enrolling = content?.kind === "enroll";
  const enrollKey = content?.kind === "enroll" ? content.enrollment.expires_at : undefined;

  // The form became the commands: move the focus from the gone submit button to the title.
  useEffect(() => {
    if (enrollKey !== undefined) titleRef.current?.focus();
  }, [enrollKey]);

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        // Like ConfirmDialog: open while the node is created, so neither an error nor
        // the one-time commands get lost.
        if (!next && !creating) onClose();
      }}
      onOpenChangeComplete={(next) => {
        if (!next) onClosed();
      }}
      // A stray click beside the one-time commands must not throw them away.
      disablePointerDismissal={enrolling}
    >
      <DialogContent
        size={enrolling ? "lg" : "md"}
        finalFocus={() => returnFocus() ?? true}
        className="gap-5"
        data-node-dialog={content?.kind ?? "closed"}
      >
        {content?.kind === "enroll" ? (
          <>
            <div className="flex min-w-0 flex-col gap-1 pr-10">
              <DialogTitle
                ref={titleRef}
                tabIndex={-1}
                className={cn("text-lg", headingFocusClass)}
              >
                <EnrollTitle name={content.node.name} />
              </DialogTitle>
            </div>
            <EnrollmentPanel
              key={`${content.node.id}:${content.enrollment.expires_at}`}
              node={content.node}
              enrollment={content.enrollment}
              onClose={onClose}
              bare
            />
          </>
        ) : (
          <>
            <div className="flex min-w-0 flex-col gap-1 pr-10">
              <DialogTitle className="text-lg">
                <Trans>Add a node</Trans>
              </DialogTitle>
              <DialogDescription>
                <Trans>
                  Name the machine and give the address of its daemon. Next you get the command that
                  installs and enrolls it.
                </Trans>
              </DialogDescription>
            </div>
            <CreateNodeForm
              onCreated={onCreated}
              panelUrls={panelUrls}
              onPendingChange={setCreating}
              footer={(submit) => (
                <DialogFooter>
                  <DialogClose render={<Button type="button" variant="outline" />}>
                    <Trans>Cancel</Trans>
                  </DialogClose>
                  {submit}
                </DialogFooter>
              )}
            />
          </>
        )}
        {/* Last in the DOM, so the first field (not this) takes the initial focus. */}
        <DialogClose
          className={cn(
            buttonVariants({ variant: "ghost", size: "icon" }),
            "absolute top-2.5 right-2.5 size-10",
          )}
          aria-label={t`Close`}
        >
          <XIcon aria-hidden="true" />
        </DialogClose>
      </DialogContent>
    </Dialog>
  );
}

function EnrollTitle({ name }: { name: string }) {
  return <Trans>Enroll {name}</Trans>;
}
