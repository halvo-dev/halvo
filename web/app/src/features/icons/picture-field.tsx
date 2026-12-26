// TASK-0571: set the picture of an egg or a server. Three ways to one result:
// the picture of a known game (game-pictures.ts), a file, an https address.
// The panel downloads, checks and stores it; the preview shows only that copy.
import { Trans, useLingui } from "@lingui/react/macro";
import { DownloadIcon, ImageIcon, Trash2Icon, UploadIcon } from "lucide-react";
import { type ChangeEvent, type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { SettingsRow } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { selectClass } from "@/components/ui/control";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { GAME_PICTURES, type GamePicture } from "@/features/icons/game-pictures";
import {
  fetchIcon,
  ICON_MAX_BYTES,
  ICON_TYPES,
  type IconTarget,
  iconFileProblem,
  removeIcon,
  uploadIcon,
} from "@/features/icons/icon-api";
import { useRemovalFocus } from "@/lib/action-focus";
import { failureText } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";

const SORTED = GAME_PICTURES.toSorted((a, b) => a.name.localeCompare(b.name, "en"));

type Busy = "game" | "file" | "address";

export function PictureField({
  target,
  src,
  own,
  suggestion,
  state,
  onChanged,
}: {
  target: IconTarget;
  /** The address of the picture shown now; undefined without one. */
  src: string | undefined;
  /** A picture is set right here (and can be removed), not inherited from the egg. */
  own: boolean;
  /** The game this egg is for, when its name or tags tell. */
  suggestion?: GamePicture | undefined;
  /** One line on what is shown now and where it appears. */
  state: ReactNode;
  /** After a change: refresh what shows the picture. */
  onChanged: () => Promise<unknown>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const fileRef = useRef<HTMLInputElement>(null);
  const uploadRef = useRef<HTMLButtonElement>(null);
  const removal = useRemovalFocus(uploadRef);
  const [game, setGame] = useState(suggestion?.id ?? "");
  const [address, setAddress] = useState("");
  const [busy, setBusy] = useState<Busy | undefined>(undefined);
  const [error, setError] = useState<{ from: Busy; text: string } | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [removing, setRemoving] = useState(false);
  const size = formatBytes(ICON_MAX_BYTES, i18n.locale);

  async function run(from: Busy, change: () => Promise<unknown>, done: string): Promise<void> {
    if (busy !== undefined) return;
    setBusy(from);
    setError(undefined);
    setStatus("");
    try {
      await change();
      await onChanged();
      setStatus(done);
      if (from === "address") setAddress("");
    } catch (failure) {
      setError({
        from,
        text: failureText(i18n, failure, t`The picture could not be saved. Try again.`),
      });
    }
    setBusy(undefined);
  }

  function submitGame(event: FormEvent) {
    event.preventDefault();
    const picture = GAME_PICTURES.find((candidate) => candidate.id === game);
    if (picture === undefined) {
      setError({ from: "game", text: t`Choose a game first.` });
      return;
    }
    const name = picture.name;
    void run("game", () => fetchIcon(target, picture.url), t`The picture of ${name} was saved.`);
  }

  function submitAddress(event: FormEvent) {
    event.preventDefault();
    const url = address.trim();
    if (!/^https:\/\/[!-~]+$/.test(url)) {
      setError({ from: "address", text: t`Enter an address that starts with https://.` });
      return;
    }
    void run("address", () => fetchIcon(target, url), t`The picture was saved.`);
  }

  function chooseFile(event: ChangeEvent<HTMLInputElement>) {
    const file = event.currentTarget.files?.[0];
    event.currentTarget.value = "";
    if (file === undefined) return;
    const problem = iconFileProblem(file);
    if (problem !== undefined) {
      setStatus("");
      setError({
        from: "file",
        text:
          problem === "type"
            ? t`Choose a PNG, JPEG, WebP or GIF file.`
            : t`The file is larger than ${size}.`,
      });
      return;
    }
    void run("file", () => uploadIcon(target, file), t`The picture was saved.`);
  }

  const message = (from: Busy) =>
    error?.from === from ? (
      <p id={`${id}-${from}-error`} role="alert" className="text-sm break-words text-destructive">
        {error.text}
      </p>
    ) : null;
  const waiting = busy !== undefined;

  return (
    <>
      <SettingsRow
        data-picture={src === undefined ? "none" : own ? "own" : "inherited"}
        label={<h3 className="text-sm font-medium">{t`Current picture`}</h3>}
        description={<p>{state}</p>}
      >
        <div className="flex min-w-0 flex-wrap items-center gap-4">
          <PicturePreview src={src} />
          <div className="flex flex-wrap gap-2">
            <input
              ref={fileRef}
              type="file"
              accept={ICON_TYPES.join(",")}
              // Opened by the button; the input itself is not shown or focusable.
              className="hidden"
              tabIndex={-1}
              aria-hidden="true"
              onChange={chooseFile}
            />
            <Button
              ref={uploadRef}
              type="button"
              variant="outline"
              aria-busy={busy === "file"}
              aria-disabled={waiting || undefined}
              aria-describedby={`${id}-file-hint`}
              onClick={() => {
                if (!waiting) fileRef.current?.click();
              }}
            >
              <UploadIcon aria-hidden="true" />
              {busy === "file" ? t`Uploading…` : t`Upload a picture`}
            </Button>
            {own && (
              <Button
                type="button"
                variant="outline"
                aria-disabled={waiting || undefined}
                onClick={() => {
                  if (!waiting) setRemoving(true);
                }}
              >
                <Trash2Icon aria-hidden="true" />
                {t`Remove the picture`}
              </Button>
            )}
          </div>
        </div>
        <p id={`${id}-file-hint`} className="text-xs text-muted-foreground">
          {t`PNG, JPEG, WebP or GIF, at most ${size}. Lists show a square cut from the middle.`}
        </p>
        {message("file")}
        <p role="status" className="text-sm break-words empty:sr-only">
          {status}
        </p>
      </SettingsRow>
      <SettingsRow
        label={<Label htmlFor={`${id}-game`}>{t`Picture of a game`}</Label>}
        description={
          <p id={`${id}-game-hint`}>
            {t`The panel downloads the official picture once, from Steam, Microsoft or GitHub, and keeps its own copy.`}
          </p>
        }
      >
        <form onSubmit={submitGame} className="flex min-w-0 flex-wrap gap-2">
          <select
            id={`${id}-game`}
            className={`${selectClass} flex-[1_1_12rem]`}
            value={game}
            aria-invalid={error?.from === "game" || undefined}
            aria-describedby={
              error?.from === "game" ? `${id}-game-hint ${id}-game-error` : `${id}-game-hint`
            }
            onChange={(event) => {
              setGame(event.currentTarget.value);
              if (error?.from === "game") setError(undefined);
            }}
          >
            <option value="">{t`Choose a game`}</option>
            {SORTED.map((picture) => (
              <option key={picture.id} value={picture.id} translate="no">
                {picture.name}
              </option>
            ))}
          </select>
          <Button
            type="submit"
            // The one step to take while there is no picture and the game is known.
            variant={src === undefined && suggestion !== undefined ? "default" : "outline"}
            aria-busy={busy === "game"}
            aria-disabled={waiting || undefined}
          >
            <DownloadIcon aria-hidden="true" />
            {busy === "game" ? t`Downloading…` : t`Use this picture`}
          </Button>
        </form>
        {message("game")}
      </SettingsRow>
      <SettingsRow
        label={<Label htmlFor={`${id}-address`}>{t`Picture from an address`}</Label>}
        description={
          <p id={`${id}-address-hint`}>
            {t`The panel fetches it once; a public https address only.`}
          </p>
        }
      >
        {/* noValidate: the field's own message instead of the browser's bubble. */}
        <form onSubmit={submitAddress} noValidate className="flex min-w-0 flex-wrap gap-2">
          <Input
            id={`${id}-address`}
            type="url"
            inputMode="url"
            autoComplete="off"
            spellCheck={false}
            maxLength={2048}
            placeholder="https://"
            className="flex-[1_1_12rem]"
            value={address}
            aria-invalid={error?.from === "address" || undefined}
            aria-describedby={
              error?.from === "address"
                ? `${id}-address-hint ${id}-address-error`
                : `${id}-address-hint`
            }
            onChange={(event) => {
              setAddress(event.currentTarget.value);
              if (error?.from === "address") setError(undefined);
            }}
          />
          <Button
            type="submit"
            variant="outline"
            aria-busy={busy === "address"}
            aria-disabled={waiting || undefined}
          >
            <DownloadIcon aria-hidden="true" />
            {busy === "address" ? t`Downloading…` : t`Fetch the picture`}
          </Button>
        </form>
        {message("address")}
      </SettingsRow>
      <ConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title={t`Remove the picture?`}
        description={
          target.kind === "egg" ? (
            <Trans>
              Servers of this egg without a picture of their own show one of the drawn tiles again.
            </Trans>
          ) : (
            <Trans>The server shows the picture of its egg again, or a drawn tile.</Trans>
          )
        }
        confirmLabel={t`Remove the picture`}
        pendingLabel={t`Removing…`}
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          try {
            await removeIcon(target);
          } catch (failure) {
            return failureText(i18n, failure, t`The picture could not be removed. Try again.`);
          }
          // The remove button goes with the picture.
          removal.removed();
          setError(undefined);
          await onChanged();
          setStatus(t`The picture was removed.`);
          return undefined;
        }}
      />
    </>
  );
}

/** The stored picture as lists show it, or an empty frame. */
function PicturePreview({ src }: { src: string | undefined }) {
  if (src === undefined) {
    return (
      <div className="flex size-20 shrink-0 items-center justify-center rounded-lg border border-dashed border-border-strong bg-subtle">
        <ImageIcon aria-hidden="true" className="size-6 text-muted-foreground" />
      </div>
    );
  }
  return (
    <img
      src={src}
      alt=""
      width={80}
      height={80}
      className="size-20 shrink-0 rounded-lg bg-secondary object-cover object-top outline-1 -outline-offset-1 outline-foreground/10"
    />
  );
}
