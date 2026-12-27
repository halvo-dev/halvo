// "Duplicate" on the egg page (TASK-0595 AC-01): asks for the name of the copy, then opens it.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { CopyPlusIcon } from "lucide-react";
import { type FormEvent, type RefObject, useEffect, useId, useRef, useState } from "react";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { eggKeys } from "@/features/eggs/egg-queries";
import { eggFailureText } from "@/features/eggs/import-errors";
import { ApiError, api, type EggRecord, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";

/** EggDuplicateRequest.name, in characters. */
const NAME_MAX = 64;

export function DuplicateEggSheet({ record }: { record: EggRecord }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const inputRef = useRef<HTMLInputElement>(null);
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  // The copy that was made. Its page opens at once, unless the admin keeps unsaved
  // changes on this page: then the sheet says so and links to it.
  const [copy, setCopy] = useState<EggRecord | undefined>(undefined);
  const copyRef = useRef<HTMLAnchorElement>(null);
  const source = record.definition.name;

  function start() {
    setName([...t`Copy of ${source}`].slice(0, NAME_MAX).join("").trimEnd());
    setFieldError(undefined);
    setError(undefined);
    setCopy(undefined);
  }

  // The form went away together with the button that had the focus.
  useEffect(() => {
    if (copy !== undefined) copyRef.current?.focus();
  }, [copy]);

  function refuseName() {
    setFieldError(t`Enter a name of 1 to 64 characters.`);
    inputRef.current?.focus();
  }

  async function duplicate(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setFieldError(undefined);
    setError(undefined);
    if (name.trim() === "" || [...name].length > NAME_MAX) {
      refuseName();
      return;
    }
    setPending(true);
    await attempt(
      async () => {
        const made = await unwrap(
          api.POST("/api/application/eggs/{egg_id}/duplicate", {
            params: { path: { egg_id: record.id } },
            body: { name },
          }),
        );
        queryClient.setQueryData(eggKeys.detail(made.id), made);
        void queryClient.invalidateQueries({ queryKey: eggKeys.list() });
        void queryClient.invalidateQueries({ queryKey: eggKeys.options() });
        setCopy(made);
        // Not awaited: the promise of a navigation that the admin declines never settles.
        void navigate({ to: "/admin/eggs/$eggId", params: { eggId: made.id } });
      },
      {
        onError: (failure) => {
          if (
            failure instanceof ApiError &&
            failure.fieldErrors.some((entry) => entry.pointer === "/name")
          ) {
            refuseName();
          } else {
            setError(eggFailureText(i18n, failure, t`The egg could not be duplicated. Try again.`));
          }
        },
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <SideSheet
      // Nothing is left to lose once the copy exists.
      {...(copy !== undefined ? { dirty: false } : {})}
      open={open}
      onOpenChange={(next) => {
        if (!next && pending) return;
        if (next) start();
        setOpen(next);
      }}
    >
      <SideSheetTrigger className={buttonVariants({ variant: "outline" })}>
        <CopyPlusIcon aria-hidden="true" />
        <Trans>Duplicate</Trans>
      </SideSheetTrigger>
      <SideSheetContent size="sm" initialFocus={inputRef}>
        <form
          noValidate
          onSubmit={(event) => void duplicate(event)}
          className="flex min-h-0 min-w-0 flex-1 flex-col"
        >
          <SideSheetHeader>
            <SideSheetTitle>{t`Duplicate ${source}`}</SideSheetTitle>
            <SideSheetDescription>
              <Trans>
                The copy starts as version 1 with the picture of this egg. No server uses it, and it
                gets no updates from the source.
              </Trans>
            </SideSheetDescription>
          </SideSheetHeader>
          {copy !== undefined ? (
            <CopyMade copy={copy} linkRef={copyRef} />
          ) : (
            <>
              <SideSheetBody>
                <div className="flex min-w-0 flex-col gap-2">
                  <Label htmlFor={`${id}-name`}>
                    <Trans>Name of the copy</Trans>
                  </Label>
                  <Input
                    ref={inputRef}
                    id={`${id}-name`}
                    value={name}
                    onChange={(event) => setName(event.currentTarget.value)}
                    autoComplete="off"
                    className="h-10"
                    aria-invalid={fieldError !== undefined}
                    aria-describedby={
                      fieldError !== undefined
                        ? `${id}-name-hint ${id}-name-error`
                        : `${id}-name-hint`
                    }
                  />
                  <p id={`${id}-name-hint`} className="text-sm text-muted-foreground">
                    <Trans>
                      The saved version is copied, without unsaved changes on this page.
                    </Trans>
                  </p>
                  {fieldError !== undefined && (
                    <p id={`${id}-name-error`} className="text-sm break-words text-destructive">
                      {fieldError}
                    </p>
                  )}
                </div>
                {error !== undefined && (
                  <p role="alert" className="text-sm break-words text-destructive">
                    {error}
                  </p>
                )}
              </SideSheetBody>
              <SideSheetFooter>
                <SideSheetClose render={<Button type="button" variant="outline" />}>
                  <Trans>Cancel</Trans>
                </SideSheetClose>
                <Button type="submit" aria-busy={pending} aria-disabled={pending}>
                  {pending ? <Trans>Duplicating…</Trans> : <Trans>Duplicate egg</Trans>}
                </Button>
              </SideSheetFooter>
            </>
          )}
        </form>
      </SideSheetContent>
    </SideSheet>
  );
}

function CopyMade({
  copy,
  linkRef,
}: {
  copy: EggRecord;
  linkRef: RefObject<HTMLAnchorElement | null>;
}) {
  const { t } = useLingui();
  const name = copy.definition.name;
  return (
    <>
      <SideSheetBody>
        <p role="status" className="text-sm break-words" data-egg-copy="">
          {t`“${name}” was created. This page still shows the original egg.`}
        </p>
      </SideSheetBody>
      <SideSheetFooter>
        <SideSheetClose render={<Button type="button" variant="outline" />}>
          <Trans>Close</Trans>
        </SideSheetClose>
        <Link
          ref={linkRef}
          to="/admin/eggs/$eggId"
          params={{ eggId: copy.id }}
          className={buttonVariants()}
        >
          <Trans>Open the copy</Trans>
        </Link>
      </SideSheetFooter>
    </>
  );
}
