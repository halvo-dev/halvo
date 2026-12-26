// Logo and favicon (SPEC-0010 AC-06, D17, D32; T-B07): the upload goes to the
// panel as raw bytes, the panel decodes and re-encodes it as PNG and serves
// it from `/branding/logo.png` and `/branding/favicon.png`. The preview shows
// only that served file, never the picked file itself (no blob or data URL
// of unchecked bytes); SVG is never accepted.

import { Trans, useLingui } from "@lingui/react/macro";
import { ImageIcon, Trash2Icon, UploadIcon } from "lucide-react";
import { type ChangeEvent, useId, useRef, useState } from "react";
import { SettingsRow, SettingsSection } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { SudoConfirmDialog } from "@/features/account/account-ui";
import { useRemovalFocus } from "@/lib/action-focus";
import { api, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";

type Asset = Schemas["BrandingAssetName"];

export const BRANDING_LIMITS: Record<
  Asset,
  { bytes: number; pixels: number; types: readonly string[]; path: string }
> = {
  logo: {
    bytes: 512 * 1024,
    pixels: 1024,
    types: ["image/png", "image/webp"],
    path: "/branding/logo.png",
  },
  favicon: { bytes: 64 * 1024, pixels: 256, types: ["image/png"], path: "/branding/favicon.png" },
};

/** A client-side pre-check; the panel decides from the bytes (D32), never from the type or name. */
export function brandingProblem(
  asset: Asset,
  file: Pick<File, "size" | "type">,
): "type" | "size" | undefined {
  const limits = BRANDING_LIMITS[asset];
  if (!limits.types.includes(file.type)) return "type";
  if (file.size > limits.bytes) return "size";
  return undefined;
}

export function uploadBranding(asset: Asset, file: Blob) {
  return unwrap(
    api.PUT("/api/application/settings/branding/{asset}", {
      params: { path: { asset } },
      // The contract body is the raw image (application/octet-stream); the
      // typed placeholder is replaced by the file itself, never read as text.
      body: "",
      bodySerializer: () => file,
      headers: { "Content-Type": "application/octet-stream" },
    }),
  );
}

export function BrandingSection() {
  const { t } = useLingui();
  return (
    <SettingsSection
      id="settings-branding"
      title={t`Logo and favicon`}
      description={
        <Trans>
          The panel checks every image and stores it again as PNG. SVG files are not accepted.
        </Trans>
      }
    >
      <BrandingAssetField asset="logo" />
      <BrandingAssetField asset="favicon" />
    </SettingsSection>
  );
}

function BrandingAssetField({ asset }: { asset: Asset }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const uploadRef = useRef<HTMLButtonElement>(null);
  const removal = useRemovalFocus(uploadRef);
  const limits = BRANDING_LIMITS[asset];
  // Changes after every upload or removal so the browser loads the served file again.
  const [version, setVersion] = useState(() => String(Date.now()));
  const [shown, setShown] = useState<"loading" | "present" | "absent">("loading");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [removing, setRemoving] = useState(false);
  const label = asset === "logo" ? t`Logo` : t`Favicon`;
  const size = formatBytes(limits.bytes, i18n.locale);
  const pixels = new Intl.NumberFormat(i18n.locale).format(limits.pixels);
  const hint =
    asset === "logo"
      ? t`PNG or WebP, at most ${size} and ${pixels} × ${pixels} pixels.`
      : t`PNG, at most ${size} and ${pixels} × ${pixels} pixels.`;

  async function choose(event: ChangeEvent<HTMLInputElement>) {
    const file = event.currentTarget.files?.[0];
    event.currentTarget.value = "";
    if (file === undefined || pending) return;
    setError(undefined);
    setStatus("");
    const problem = brandingProblem(asset, file);
    if (problem === "type") {
      setError(asset === "logo" ? t`Choose a PNG or WebP file.` : t`Choose a PNG file.`);
      return;
    }
    if (problem === "size") {
      setError(t`The file is larger than ${size}.`);
      return;
    }
    setPending(true);
    try {
      const info = await uploadBranding(asset, file);
      // A replaced image stays "present", or its remove button would vanish for a moment.
      setShown((before) => (before === "present" ? before : "loading"));
      setVersion(info.updated_at);
      const dimensions = `${new Intl.NumberFormat(i18n.locale).format(info.width)} × ${new Intl.NumberFormat(i18n.locale).format(info.height)}`;
      setStatus(
        asset === "logo"
          ? t`The logo was saved (${dimensions} pixels).`
          : t`The favicon was saved (${dimensions} pixels).`,
      );
    } catch (failure) {
      setError(failureText(i18n, failure, t`The image could not be uploaded. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <SettingsRow
      data-branding={asset}
      label={<h3 className="text-sm font-medium">{label}</h3>}
      description={<p id={`${id}-hint`}>{hint}</p>}
    >
      <div className="flex min-w-0 flex-wrap items-center gap-4">
        <div
          className="flex size-20 shrink-0 items-center justify-center overflow-hidden rounded-lg border border-dashed border-border-strong bg-subtle"
          data-preview={shown}
        >
          <img
            key={version}
            src={`${limits.path}?v=${encodeURIComponent(version)}`}
            alt={asset === "logo" ? t`Current logo` : t`Current favicon`}
            className={shown === "present" ? "max-h-full max-w-full object-contain" : "sr-only"}
            // An image that is not there is not announced (it still loads, so onLoad/onError fire).
            hidden={shown === "absent"}
            onLoad={() => setShown("present")}
            onError={() => setShown("absent")}
          />
          {shown === "absent" && (
            <ImageIcon aria-hidden="true" className="size-6 text-muted-foreground" />
          )}
        </div>
        <div className="flex min-w-0 flex-1 basis-48 flex-col gap-2">
          <p className="text-sm break-words">
            {shown === "absent"
              ? asset === "logo"
                ? t`No logo is set; Halvo's mark is shown.`
                : t`No favicon is set; Halvo's icon is used.`
              : shown === "present"
                ? asset === "logo"
                  ? t`This logo is shown now.`
                  : t`This favicon is used now.`
                : t`Loading the current image…`}
          </p>
          <input
            ref={inputRef}
            id={`${id}-file`}
            type="file"
            accept={limits.types.join(",")}
            // Opened by the button below; the input itself is not shown or focusable.
            className="hidden"
            tabIndex={-1}
            aria-hidden="true"
            onChange={(event) => void choose(event)}
          />
          <div className="flex flex-wrap gap-2">
            <Button
              ref={uploadRef}
              type="button"
              variant="outline"
              aria-busy={pending}
              aria-disabled={pending || undefined}
              aria-describedby={`${id}-hint`}
              onClick={() => {
                if (!pending) inputRef.current?.click();
              }}
            >
              <UploadIcon aria-hidden="true" />
              {pending ? t`Uploading…` : asset === "logo" ? t`Upload a logo` : t`Upload a favicon`}
            </Button>
            {shown === "present" && (
              <Button type="button" variant="outline" onClick={() => setRemoving(true)}>
                <Trash2Icon aria-hidden="true" />
                {asset === "logo" ? t`Remove the logo` : t`Remove the favicon`}
              </Button>
            )}
          </div>
        </div>
      </div>
      {error !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
      <SudoConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title={asset === "logo" ? t`Remove the logo?` : t`Remove the favicon?`}
        description={
          asset === "logo"
            ? t`The panel shows Halvo's mark again.`
            : t`Browsers show Halvo's icon again.`
        }
        confirmLabel={asset === "logo" ? t`Remove the logo` : t`Remove the favicon`}
        pendingLabel={t`Removing…`}
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          await unwrap(
            api.DELETE("/api/application/settings/branding/{asset}", {
              params: { path: { asset } },
            }),
          );
          // The remove button goes with the image.
          removal.removed();
          setShown("loading");
          setVersion(String(Date.now()));
          setStatus(asset === "logo" ? t`The logo was removed.` : t`The favicon was removed.`);
        }}
      />
    </SettingsRow>
  );
}
