// The two checksums of a backup (TASK-0589, SPEC-0006 D125). Most people want
// to check a file they downloaded, so that one comes first and says so when it
// does not exist. The other one identifies the saved content and matches no
// file; it is labelled that way, so nobody compares it with one.
import { Trans, useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { CopyButton } from "@/components/ui/copy-button";
import { Mono } from "@/features/admin/admin-ui";
import type { Backup } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

export function BackupChecksums({ backup }: { backup: Backup }) {
  const { t, i18n } = useLingui();
  const file = backup.archive_sha256;
  const content = backup.content_digest;
  const computed =
    backup.archive_sha256_at != null
      ? formatDateTime(backup.archive_sha256_at, i18n.locale)
      : undefined;
  return (
    <section className="flex min-w-0 flex-col gap-2" aria-label={t`Checksums`} data-checksums="">
      <Checksum
        kind="file"
        label={t`Checksum of the download file (SHA-256)`}
        value={file ?? undefined}
        copyLabel={t`Copy the checksum of the download file`}
        missing={
          <Trans>
            Not available yet: the panel knows it only once it has built the download file.
          </Trans>
        }
      >
        <FileChecksumHelp />
        {computed !== undefined && <> {t`Computed ${computed}.`}</>}
      </Checksum>
      <Checksum
        kind="content"
        label={t`Checksum of the saved content`}
        value={content}
        copyLabel={t`Copy the checksum of the saved content`}
        missing={<Trans>Not recorded for this backup.</Trans>}
      >
        <Trans>
          Two backups with the same value hold the same files. It does not match the downloaded
          file.
        </Trans>
      </Checksum>
    </section>
  );
}

/** How to compare the SHA-256 of a downloaded file. */
export function FileChecksumHelp() {
  return (
    <Trans>
      Compare it with the file you downloaded: <code translate="no">sha256sum</code> (Linux),{" "}
      <code translate="no">shasum -a 256</code> (macOS) or <code translate="no">Get-FileHash</code>{" "}
      (Windows) must print the same value.
    </Trans>
  );
}

function Checksum({
  kind,
  label,
  value,
  copyLabel,
  missing,
  children,
}: {
  kind: "file" | "content";
  label: string;
  value: string | undefined;
  copyLabel: string;
  missing: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5" data-checksum={kind}>
      <p className="text-xs text-muted-foreground">{label}</p>
      {value === undefined ? (
        <p className="text-muted-foreground">{missing}</p>
      ) : (
        <>
          <p className="flex min-w-0 items-start gap-1.5">
            <Mono>{value}</Mono>
            <CopyButton value={value} label={copyLabel} iconOnly className="-my-1.5" />
          </p>
          <p className="max-w-[70ch] text-xs text-muted-foreground">{children}</p>
        </>
      )}
    </div>
  );
}
