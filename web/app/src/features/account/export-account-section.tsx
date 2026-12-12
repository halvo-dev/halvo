// Account data export on `/account` (TASK-0148 FT-P1; PRIV-NC, GDPR access
// and portability). One button: the sudo confirmation (D9, `sudo.run`), then
// GET /api/client/account/export and a local JSON file. The export is never
// kept in React Query, state or storage; it only lives for the download.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, DownloadIcon } from "lucide-react";
import { useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { SectionCard } from "@/features/account/account-ui";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { ApiError, api, type Schemas, unwrap } from "@/lib/api";
import { saveTextFile } from "@/lib/download";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";

/** The file name the panel names in Content-Disposition, from the export date. */
export function exportFileName(data: Schemas["AccountExport"]): string {
  const day = /^\d{4}-\d{2}-\d{2}/.exec(data.exported_at)?.[0] ?? "export";
  return `halvo-account-export-${day}.json`;
}

function saveJson(data: Schemas["AccountExport"]): void {
  saveTextFile(
    exportFileName(data),
    JSON.stringify(data, null, 2),
    "application/json;charset=utf-8",
  );
}

export function ExportAccountSection() {
  const { t, i18n } = useLingui();
  const sudo = useSudo();
  const buttonRef = useRef<HTMLButtonElement>(null);
  const [pending, setPending] = useState(false);
  const [done, setDone] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);

  async function download() {
    if (pending) return;
    setPending(true);
    setDone(false);
    setFailure(undefined);
    try {
      const data = await sudo.run(() => unwrap(api.GET("/api/client/account/export")));
      saveJson(data);
      setDone(true);
    } catch (error) {
      if (error instanceof SudoCancelled) {
        // The user closed the confirmation; nothing was exported.
      } else if (error instanceof ApiError && error.code === "rate_limited") {
        // TASK-0490: the budget is per caller, shared with the exports of other
        // users' data the caller makes as an administrator; one wording fits both.
        if (error.retryAfterSeconds === undefined) {
          setFailure(
            t`You have reached the hourly limit for data exports. All data exports you started in the last hour count toward it. Try again later.`,
          );
        } else {
          const wait = formatWait(error.retryAfterSeconds, i18n.locale);
          setFailure(
            t`You have reached the hourly limit for data exports. All data exports you started in the last hour count toward it. Try again in ${wait}.`,
          );
        }
      } else {
        setFailure(
          failureText(
            i18n,
            error,
            t`Your data could not be exported. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
      // Back to the button after the sudo dialog (WCAG 2.4.3).
      buttonRef.current?.focus();
    }
  }

  return (
    <SectionCard
      title={t`Export your data`}
      description={
        <Trans>
          Download a copy of the data the panel stores about your account as a JSON file: profile,
          preferences, sign-in methods, sessions, API keys, SSH keys, your servers and your account
          activity. Passwords, keys and other secrets are never part of it.
        </Trans>
      }
    >
      <div role="status" aria-live="polite" className="empty:sr-only">
        {done && (
          <p className="text-sm">
            <Trans>Your data was exported. Keep the file safe: it contains personal data.</Trans>
          </p>
        )}
      </div>
      {failure !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{failure}</AlertDescription>
        </Alert>
      )}
      {/* aria-disabled, not disabled: a disabled button would drop the focus. */}
      <Button
        ref={buttonRef}
        type="button"
        variant="outline"
        className="self-start"
        aria-busy={pending}
        aria-disabled={pending}
        onClick={() => void download()}
      >
        <DownloadIcon aria-hidden="true" />
        {pending ? <Trans>Preparing the export…</Trans> : <Trans>Export my data</Trans>}
      </Button>
    </SectionCard>
  );
}
