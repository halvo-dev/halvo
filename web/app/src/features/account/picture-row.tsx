// The own picture of an account (SPEC-0009 D102, D104; TASK-0601): upload,
// replace and remove it, at once like the pictures of servers and eggs
// (features/icons/picture-field.tsx). The panel checks the file, scales it
// without cropping and stores its own copy; only that copy is shown (CSP
// `img-src 'self'`). A panel without uploads sends no `avatar_upload_enabled`,
// or false: then only a picture that is still stored can be removed.
import { useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Trash2Icon, UploadIcon } from "lucide-react";
import { type ChangeEvent, type RefObject, useId, useRef, useState } from "react";
import { Avatar } from "@/components/avatar";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Button } from "@/components/ui/button";
import { accountQueryKey, storeSaved } from "@/features/account/account-queries";
import { ICON_MAX_BYTES, ICON_TYPES, iconFileProblem } from "@/features/icons/icon-api";
import { useRemovalFocus } from "@/lib/action-focus";
import { type Account, api, isApiError, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";
import { useLoadedPicture } from "@/lib/loaded-picture";

function uploadPicture(file: Blob): Promise<Schemas["AccountAvatar"]> {
  return unwrap(
    api.PUT("/api/client/account/avatar", {
      // The contract body is the raw image; the typed placeholder is replaced by the file itself.
      body: "",
      bodySerializer: () => file,
      headers: { "Content-Type": "application/octet-stream" },
    }),
  );
}

export function PictureRow({
  account,
  fallbackFocus,
}: {
  account: Account;
  /** Takes the focus when removing the picture leaves no button here. */
  fallbackFocus: RefObject<HTMLElement | null>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const fileRef = useRef<HTMLInputElement>(null);
  const uploadRef = useRef<HTMLButtonElement>(null);
  const busyRef = useRef(false);
  const removal = useRemovalFocus(uploadRef, fallbackFocus);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [removing, setRemoving] = useState(false);
  const size = formatBytes(ICON_MAX_BYTES, i18n.locale);
  const enabled = account.avatar_upload_enabled === true;
  const uploaded = account.has_uploaded_avatar === true;
  // What just happened stays readable when it leaves nothing to do here.
  if (!enabled && !uploaded && error === undefined && status === "") return null;

  const accountRead = { queryKey: accountQueryKey, exact: true };

  async function chooseFile(event: ChangeEvent<HTMLInputElement>) {
    const input = event.currentTarget;
    const file = input.files?.[0];
    if (file === undefined || busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    setError(undefined);
    setStatus("");
    await attempt(
      async () => {
        const problem = iconFileProblem(file);
        if (problem !== undefined) {
          setError(
            problem === "type"
              ? t`Choose a PNG, JPEG, WebP or GIF file.`
              : t`The file is larger than ${size}.`,
          );
          return;
        }
        const stored = await uploadPicture(file);
        await storeSaved(queryClient, { ...stored, has_uploaded_avatar: true });
        setStatus(uploaded ? t`Your picture was replaced.` : t`Your picture was uploaded.`);
      },
      {
        onError: (failure) => {
          if (isApiError(failure, "avatar_invalid")) {
            setError(
              t`The panel did not accept this picture. Each side must have 16 to 4096 pixels and the picture at most 4 megapixels, for example 2000 × 2000. Choose another file or make it smaller.`,
            );
          } else if (isApiError(failure, "integration_disabled")) {
            setError(t`An admin has turned off uploads of pictures, so nothing was saved.`);
            void queryClient.invalidateQueries(accountRead);
          } else {
            setError(
              failureText(
                i18n,
                failure,
                t`The picture could not be uploaded. Check your connection and try again.`,
              ),
            );
          }
        },
        onSettled: () => {
          // The same file can be chosen again after a failure.
          input.value = "";
          busyRef.current = false;
          setBusy(false);
        },
      },
    );
  }

  return (
    <div className="flex min-w-0 flex-col gap-3" data-own-picture={uploaded ? "uploaded" : "none"}>
      <h3 className="text-sm leading-snug font-medium">{t`Profile picture`}</h3>
      <div className="flex min-w-0 flex-wrap items-center gap-4">
        {enabled && <WholePicture account={account} />}
        <div className="flex flex-wrap gap-2">
          {enabled && (
            <>
              <input
                ref={fileRef}
                type="file"
                accept={ICON_TYPES.join(",")}
                // Opened by the button; the input itself is not shown or focusable.
                className="hidden"
                tabIndex={-1}
                aria-hidden="true"
                onChange={(event) => void chooseFile(event)}
              />
              <Button
                ref={uploadRef}
                type="button"
                variant="outline"
                aria-busy={busy}
                aria-disabled={busy || undefined}
                aria-describedby={error === undefined ? `${id}-hint` : `${id}-hint ${id}-error`}
                onClick={() => {
                  if (!busy) fileRef.current?.click();
                }}
              >
                <UploadIcon aria-hidden="true" />
                {busy ? t`Uploading…` : uploaded ? t`Replace the picture` : t`Upload a picture`}
              </Button>
            </>
          )}
          {uploaded && (
            <Button
              type="button"
              variant="outline"
              aria-disabled={busy || undefined}
              aria-describedby={enabled ? undefined : `${id}-hint`}
              onClick={() => {
                if (!busy) setRemoving(true);
              }}
            >
              <Trash2Icon aria-hidden="true" />
              {t`Remove the picture`}
            </Button>
          )}
        </div>
      </div>
      {(enabled || uploaded) && (
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {enabled
            ? t`PNG, JPEG, WebP or GIF, at most ${size} and 4 megapixels. It is shown as a circle cut from the middle. Admins who can view users see it, and so do people who share a server with you, once you have signed in after you were added to it.`
            : t`Uploads of pictures are turned off on this panel, so nobody sees the one you uploaded. The panel still stores it until you remove it.`}
        </p>
      )}
      {error !== undefined && (
        <p id={`${id}-error`} role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
      <ConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title={t`Remove your picture?`}
        description={t`The panel deletes the file. Others see your initials again, or the picture of a service that an admin has set up.`}
        confirmLabel={t`Remove the picture`}
        pendingLabel={t`Removing…`}
        destructive
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          try {
            await unwrap(api.DELETE("/api/client/account/avatar"));
          } catch (failure) {
            return failureText(i18n, failure, t`The picture could not be removed. Try again.`);
          }
          // The remove button goes with the picture.
          removal.removed();
          setError(undefined);
          setStatus(t`Your picture was removed.`);
          await storeSaved(queryClient, {
            has_uploaded_avatar: false,
            // With uploads off, the picture shown is already the one of the service.
            ...(enabled ? { avatar_url: null } : {}),
          });
          // The picture of a service, if there is one, has an address only the panel knows.
          void queryClient.invalidateQueries(accountRead);
          return undefined;
        }}
      />
    </div>
  );
}

/** The stored picture uncropped; without one, or if it does not load, the initials. */
function WholePicture({ account }: { account: Account }) {
  const { picture, onError } = useLoadedPicture(account.avatar_url ?? undefined);
  if (picture === undefined) return <Avatar size="xl" name={account.username} src={null} />;
  return (
    <img
      src={picture}
      alt=""
      width={80}
      height={80}
      onError={onError}
      className="size-20 shrink-0 rounded-lg bg-secondary object-contain outline-1 -outline-offset-1 outline-foreground/10"
    />
  );
}
