// The upload to the paste service of the operator (SPEC-0010 D57, D58): a panel
// log or the diagnostics bundle of a node. The dialog shows the text in full and
// the address it goes to; the panel sends nothing but that text, and a text that
// changed meanwhile is shown again instead of sent (409 preview_stale). The link
// the service returns is shown once and kept nowhere.
//
// Without an address to show there is no upload: the button is there only while
// the operator has turned uploads on, and only for a viewer who may read the
// settings.
import { Trans, useLingui } from "@lingui/react/macro";
import { useIsFetching, useQuery, useQueryClient } from "@tanstack/react-query";
import { UploadIcon } from "lucide-react";
import { type ReactNode, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { Label } from "@/components/ui/label";
import { SudoConfirmDialog } from "@/features/account/account-ui";
import { AdminQueryFrame, useNumber } from "@/features/admin/admin-ui";
import {
  currentValue,
  findSetting,
  settingsKeys,
  useInstanceSettings,
} from "@/features/admin-settings/settings-model";
import { CodeBlock } from "@/features/eggs/egg-preview";
import { selectClass } from "@/features/eggs/form-fields";
import { isApiError, type Schemas } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { formatBytes } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

type Expires = NonNullable<Schemas["UploadRequest"]["expires"]>;

/** How long the paste service keeps an upload; the first one is the default of the panel. */
const EXPIRES: readonly Expires[] = ["14d", "1d", "1h"];

/** Give it a `key` that names the text, so that a link never stands next to another one. */
export function PasteUpload({
  name,
  title,
  note,
  load,
  send,
}: {
  /** Names the text in the query cache. */
  name: readonly string[];
  /** The question of the dialog. */
  title: string;
  /** What to know about this text before it leaves. */
  note: ReactNode;
  load: () => Promise<Schemas["UploadPreview"]>;
  send: (body: Schemas["UploadRequest"]) => Promise<Schemas["UploadResult"]>;
}) {
  const { t, i18n } = useLingui();
  const n = useNumber();
  const id = useId();
  const queryClient = useQueryClient();
  const button = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  // Part of the key: a new dialog starts without the text of the one before.
  const [opened, setOpened] = useState(0);
  const [expires, setExpires] = useState<Expires>("14d");
  const [link, setLink] = useState<string | undefined>(undefined);
  const settings = useInstanceSettings(canPerform(useCurrentUser(), "admin.settings.read"));
  const settingsLoading = useIsFetching({ queryKey: settingsKeys.all, exact: true }) > 0;
  const preview = useQuery({
    queryKey: ["admin", "upload-preview", ...name, opened],
    queryFn: load,
    enabled: open,
    // An open dialog changes only after the panel refused its text: what was
    // read is what is sent.
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
  });

  const list = settings.data;
  const on =
    list !== undefined && currentValue(findSetting(list, "integrations.paste.enabled")) === true;
  const target =
    list === undefined || !on
      ? ""
      : String(currentValue(findSetting(list, "integrations.paste.url")) ?? "").trim();
  if (target === "" && !open && link === undefined) return null;

  const labels: Record<Expires, string> = { "1h": t`1 hour`, "1d": t`1 day`, "14d": t`14 days` };

  async function upload() {
    if (!preview.isSuccess) return;
    const seen = preview.data;
    await attempt(
      async () => {
        const result = await send({ content_sha256: seen.sha256, expires });
        setLink(result.url);
      },
      {
        onError: async (error) => {
          // The dialog stays open and shows the text as it is now.
          if (isApiError(error, "preview_stale")) await preview.refetch();
          throw error;
        },
      },
    );
  }

  return (
    <>
      {target !== "" && (
        <Button
          ref={button}
          type="button"
          variant="outline"
          onClick={() => {
            setLink(undefined);
            setOpened((count) => count + 1);
            setOpen(true);
            // The address as it is now, not when the page was opened.
            void queryClient.invalidateQueries({ queryKey: settingsKeys.all });
          }}
        >
          <UploadIcon aria-hidden="true" />
          <Trans>Upload as a link…</Trans>
        </Button>
      )}
      {/* Mounted from the start, so the result is announced. */}
      <div role="status" className="min-w-0 basis-full text-sm empty:sr-only">
        {link !== undefined && (
          <div className="flex min-w-0 flex-col items-start gap-2" data-upload-link="">
            <p className="break-words">
              <Trans>
                Uploaded. Copy the link now: the panel does not keep it and does not show it again.
              </Trans>
            </p>
            <a
              href={link}
              target="_blank"
              rel="noopener noreferrer"
              className="max-w-full break-all underline underline-offset-4"
            >
              {link}
            </a>
            <CopyButton value={link} label={t`Copy the link of the upload`} />
          </div>
        )}
      </div>
      <SudoConfirmDialog
        open={open}
        onOpenChange={setOpen}
        size="md"
        destructive={false}
        title={title}
        description={
          target === "" ? (
            <Trans>Uploads were turned off in the settings.</Trans>
          ) : (
            <>
              <p className="break-words" data-upload-target="">
                <Trans>
                  The panel sends exactly the text below to {target}. Whoever has the link can
                  usually read it until it expires.
                </Trans>
              </p>
              <p>{note}</p>
            </>
          )
        }
        confirmLabel={t`Upload`}
        pendingLabel={t`Uploading…`}
        confirmDisabled={
          !preview.isSuccess ||
          preview.isFetching ||
          preview.data.lines === 0 ||
          settingsLoading ||
          target === ""
        }
        finalFocus={button}
        onConfirm={upload}
      >
        <AdminQueryFrame
          query={preview}
          loadingLabel={t`Loading the text to upload…`}
          errorTitle={t`The text to upload could not be loaded`}
        >
          {(data) =>
            data.lines === 0 ? (
              <p className="text-sm break-words">
                <Trans>There is no text to upload.</Trans>
              </p>
            ) : (
              <div className="flex min-w-0 flex-col gap-3">
                <CodeBlock
                  label={
                    data.lines === 1
                      ? t`Text to upload: 1 line, ${formatBytes(data.bytes, i18n.locale)}`
                      : t`Text to upload: ${n(data.lines)} lines, ${formatBytes(data.bytes, i18n.locale)}`
                  }
                  value={data.content}
                  rows={10}
                />
                <div className="flex min-w-0 flex-col gap-2">
                  <Label htmlFor={`${id}-expires`}>{t`The link expires after`}</Label>
                  <select
                    id={`${id}-expires`}
                    className={selectClass}
                    value={expires}
                    onChange={(event) => {
                      const next = EXPIRES.find((value) => value === event.currentTarget.value);
                      if (next !== undefined) setExpires(next);
                    }}
                  >
                    {EXPIRES.map((value) => (
                      <option key={value} value={value}>
                        {labels[value]}
                      </option>
                    ))}
                  </select>
                </div>
              </div>
            )
          }
        </AdminQueryFrame>
      </SudoConfirmDialog>
    </>
  );
}
