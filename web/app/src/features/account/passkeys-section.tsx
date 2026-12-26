// Passkeys on the account security page (SPEC-0009 D6, D47; AC-15): list,
// add (sudo, the browser ceremony, recovery codes once when it is the first
// factor), rename and remove. A suspect passkey (counter went backwards) is
// marked and can only be removed.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { FingerprintIcon, PencilIcon, Trash2Icon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { accountQueryKey, passkeysQueryOptions } from "@/features/account/account-queries";
import {
  Badge,
  changeFailureText,
  EmptyNote,
  FullTime,
  ListTime,
  QueryFrame,
  SectionCard,
  SectionRow,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import { RecoveryCodesPanel } from "@/features/auth/factor-ui";
import { PASSKEY_NAME_MAX, PasskeyNameForm } from "@/features/auth/first-factor-setup-page";
import { useSudo } from "@/features/auth/sudo";
import { createPasskey, passkeysSupported } from "@/features/auth/webauthn";
import { useRemovalFocus } from "@/lib/action-focus";
import { api, type Passkey, type RecoveryCodes, unwrap } from "@/lib/api";
import { useFocusReturn } from "@/lib/focus";

/** D6: at most 20 passkeys per user. */
export const PASSKEY_LIMIT = 20;

export function PasskeysSection() {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const passkeys = useQuery(passkeysQueryOptions);
  const [adding, setAdding] = useState(false);
  const [renaming, setRenaming] = useState<Passkey | undefined>(undefined);
  const [removing, setRemoving] = useState<Passkey | undefined>(undefined);
  const [codes, setCodes] = useState<RecoveryCodes | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  // Hidden while the sudo dialog asks again in the middle of a dialog (F2).
  const [addHidden, setAddHidden] = useState(false);
  const [renameHidden, setRenameHidden] = useState(false);
  // Like ConfirmDialog: open while the request runs, so its error stays visible.
  const [saving, setSaving] = useState(false);
  // WCAG 2.4.3: after the codes, the focus goes to "Add passkey", or the heading at the limit.
  const headingRef = useRef<HTMLHeadingElement>(null);
  const addRef = useRef<HTMLButtonElement>(null);
  const returnFocus = useFocusReturn();
  const removal = useRemovalFocus(addRef, headingRef);

  const refresh = () => queryClient.invalidateQueries({ queryKey: accountQueryKey });

  async function withSudo(open: () => void) {
    setFailure(undefined);
    setNotice(undefined);
    try {
      if (await sudo.ensure()) open();
    } catch (error) {
      setFailure(changeFailureText(i18n, error));
    }
  }

  async function register(name: string) {
    setSaving(true);
    const result = await sudo
      .retryInDialog(
        async () => {
          const options = await unwrap(api.POST("/api/client/account/passkeys/options"));
          const credential = await createPasskey(options.public_key);
          return unwrap(
            api.POST("/api/client/account/passkeys", {
              body: { challenge_id: options.challenge_id, credential, name },
            }),
          );
        },
        { setHidden: setAddHidden, close: () => setAdding(false) },
      )
      .finally(() => setSaving(false));
    if (result === undefined) return;
    setAdding(false);
    setNotice(t`The passkey “${result.passkey.name}” was added.`);
    if (result.recovery_codes !== null) setCodes(result.recovery_codes);
    await refresh();
  }

  const supported = passkeysSupported();

  return (
    <SectionCard
      title={t`Passkeys`}
      headingRef={headingRef}
      description={
        <Trans>
          Sign in without a password, with your fingerprint, face or device PIN. A passkey also
          counts as a second factor.
        </Trans>
      }
      action={
        supported &&
        passkeys.data !== undefined &&
        passkeys.data.data.length < PASSKEY_LIMIT && (
          <Button
            ref={addRef}
            variant="outline"
            onClick={() => void withSudo(() => setAdding(true))}
          >
            <FingerprintIcon aria-hidden="true" />
            <Trans>Add passkey</Trans>
          </Button>
        )
      }
    >
      {!supported && (
        <p className="text-sm break-words text-muted-foreground">
          <Trans>This browser does not support passkeys. You can still remove existing ones.</Trans>
        </p>
      )}
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {notice ?? ""}
      </p>
      {codes !== undefined && (
        <RecoveryCodesPanel
          codes={codes}
          doneLabel={t`I have stored the codes`}
          onDone={() => {
            setCodes(undefined);
            returnFocus(addRef, headingRef);
          }}
        />
      )}
      <QueryFrame
        query={passkeys}
        loadingLabel={t`Loading your passkeys…`}
        errorTitle={t`Your passkeys could not be loaded`}
      >
        {(list) =>
          list.data.length === 0 ? (
            <EmptyNote>
              <Trans>You have no passkeys yet.</Trans>
            </EmptyNote>
          ) : (
            <ul aria-label={t`Passkeys`} className="flex min-w-0 flex-col divide-y">
              {list.data.map((passkey) => (
                <SectionRow
                  key={passkey.id}
                  inline
                  actions={
                    <>
                      {!passkey.suspect && (
                        <Button
                          variant="ghost"
                          size="icon"
                          className="size-10 text-muted-foreground hover:text-foreground"
                          aria-label={t`Rename passkey ${passkey.name}`}
                          aria-describedby={`${id}-${passkey.id}`}
                          title={t`Rename`}
                          onClick={() => void withSudo(() => setRenaming(passkey))}
                        >
                          <PencilIcon aria-hidden="true" />
                        </Button>
                      )}
                      <Button
                        {...removal.control(passkey.id)}
                        variant="ghost"
                        size="icon"
                        className="size-10 text-muted-foreground hover:text-destructive"
                        aria-label={t`Remove passkey ${passkey.name}`}
                        aria-describedby={`${id}-${passkey.id}`}
                        title={t`Remove`}
                        onClick={() => void withSudo(() => setRemoving(passkey))}
                      >
                        <Trash2Icon aria-hidden="true" />
                      </Button>
                    </>
                  }
                >
                  <p className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 font-medium">
                    <span className="min-w-0 break-words">{passkey.name}</span>
                    {passkey.requires_reregistration === true && (
                      <Badge tone="warning">{t`Register again`}</Badge>
                    )}
                    {passkey.suspect && <Badge tone="danger">{t`Blocked`}</Badge>}
                    {passkey.backup_state && <Badge>{t`Synced`}</Badge>}
                  </p>
                  <p className="text-sm break-words text-muted-foreground tabular-nums">
                    {passkey.last_used_at === null ? (
                      t`Never used`
                    ) : (
                      <Trans>
                        Last used <ListTime at={passkey.last_used_at} />
                      </Trans>
                    )}
                    {" · "}
                    <Trans>
                      Added <FullTime id={`${id}-${passkey.id}`} at={passkey.created_at} />
                    </Trans>
                  </p>
                  {passkey.requires_reregistration === true && (
                    <p className="text-sm break-words text-muted-foreground">
                      <Trans>
                        This passkey belongs to the previous panel domain. Add a new passkey on this
                        domain before removing the old one.
                      </Trans>
                    </p>
                  )}
                  {passkey.suspect && (
                    <p className="text-sm break-words text-destructive">
                      <Trans>
                        This passkey may have been copied and can no longer be used. Remove it.
                      </Trans>
                    </p>
                  )}
                </SectionRow>
              ))}
            </ul>
          )
        }
      </QueryFrame>
      <Dialog
        open={adding && !addHidden}
        onOpenChange={(open) => {
          if (open || !saving) setAdding(open);
        }}
      >
        {adding && (
          <DialogContent size="md" keepMounted>
            <DialogTitle>
              <Trans>Add a passkey</Trans>
            </DialogTitle>
            <DialogDescription>
              <Trans>Your browser asks where to store the passkey and how to confirm it.</Trans>
            </DialogDescription>
            <PasskeyNameForm
              submitLabel={t`Create passkey`}
              onSubmit={register}
              footer={(submit) => (
                <DialogFooter>
                  <DialogClose render={<Button type="button" variant="outline" />}>
                    <Trans>Cancel</Trans>
                  </DialogClose>
                  {submit}
                </DialogFooter>
              )}
            />
          </DialogContent>
        )}
      </Dialog>
      <Dialog
        open={renaming !== undefined && !renameHidden}
        onOpenChange={(open) => {
          if (!open && !saving) setRenaming(undefined);
        }}
      >
        {renaming !== undefined && (
          <RenameDialog
            passkey={renaming}
            pending={saving}
            onPendingChange={setSaving}
            sudoDialog={{ setHidden: setRenameHidden, close: () => setRenaming(undefined) }}
            onRenamed={async () => {
              setRenaming(undefined);
              await refresh();
            }}
          />
        )}
      </Dialog>
      <SudoConfirmDialog
        open={removing !== undefined}
        onOpenChange={(open) => {
          if (!open) setRemoving(undefined);
        }}
        title={t`Remove the passkey “${removing?.name ?? ""}”?`}
        description={
          <>
            {removing !== undefined && (
              <p className="font-medium text-foreground tabular-nums">
                <Trans>
                  Added <FullTime at={removing.created_at} />
                </Trans>
              </p>
            )}
            <p>
              <Trans>
                You can no longer sign in with it. Remove it also from the device if you like.
              </Trans>
            </p>
          </>
        }
        confirmLabel={t`Remove`}
        pendingLabel={t`Removing…`}
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          if (removing === undefined) return;
          // 409 mfa_last_factor and identity_last_login_method stay in the dialog (D90).
          await unwrap(
            api.DELETE("/api/client/account/passkeys/{passkey_id}", {
              params: { path: { passkey_id: removing.id } },
            }),
          );
          removal.removed(removing.id);
          setNotice(t`The passkey “${removing.name}” was removed.`);
          await refresh();
        }}
      />
    </SectionCard>
  );
}

function RenameDialog({
  passkey,
  pending,
  onPendingChange: setPending,
  onRenamed,
  sudoDialog,
}: {
  passkey: Passkey;
  /** The request runs; the dialog around this form then stays open. */
  pending: boolean;
  onPendingChange: (pending: boolean) => void;
  onRenamed: () => Promise<void>;
  sudoDialog: { setHidden: (hidden: boolean) => void; close: () => void };
}) {
  const { t, i18n } = useLingui();
  const sudo = useSudo();
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const [error, setError] = useState<string | undefined>(undefined);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const name = String(new FormData(event.currentTarget).get("name") ?? "").trim();
    if (name === "" || [...name].length > PASSKEY_NAME_MAX) {
      setError(t`Enter a name of 1 to ${PASSKEY_NAME_MAX} characters.`);
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    setError(undefined);
    try {
      const renamed = await sudo.retryInDialog(
        () =>
          unwrap(
            api.PATCH("/api/client/account/passkeys/{passkey_id}", {
              params: { path: { passkey_id: passkey.id } },
              body: { name },
            }),
          ),
        sudoDialog,
      );
      if (renamed !== undefined) await onRenamed();
    } catch (failure) {
      setError(changeFailureText(i18n, failure));
    } finally {
      setPending(false);
    }
  }

  return (
    <DialogContent size="md" keepMounted>
      <DialogTitle>
        <Trans>Rename passkey</Trans>
      </DialogTitle>
      <form
        noValidate
        onSubmit={(event) => void handleSubmit(event)}
        className="flex flex-col gap-4"
      >
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-name`}>{t`Name of the passkey`}</Label>
          <Input
            ref={inputRef}
            id={`${id}-name`}
            name="name"
            defaultValue={passkey.name}
            maxLength={PASSKEY_NAME_MAX}
            autoComplete="off"
            className="h-10"
            aria-invalid={error !== undefined}
            aria-describedby={error !== undefined ? `${id}-error` : undefined}
          />
          {error !== undefined && (
            <p id={`${id}-error`} role="alert" className="text-sm break-words text-destructive">
              {error}
            </p>
          )}
        </div>
        <DialogFooter>
          <DialogClose render={<Button type="button" variant="outline" />}>
            <Trans>Cancel</Trans>
          </DialogClose>
          <Button type="submit" aria-busy={pending} aria-disabled={pending}>
            {pending ? t`Saving…` : t`Save`}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  );
}
