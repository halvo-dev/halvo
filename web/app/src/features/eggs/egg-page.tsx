import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { CircleAlertIcon, RefreshCwIcon, Trash2Icon, TriangleAlertIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Skeleton } from "@/components/ui/skeleton";
import { BackLink } from "@/features/admin/admin-ui";
import {
  EggEditor,
  type EggEditorTab,
  ReadOnlyNote,
  useEditorErrors,
} from "@/features/eggs/egg-editor";
import { EggDefinitionView } from "@/features/eggs/egg-preview";
import { eggKeys, eggQueryOptions } from "@/features/eggs/egg-queries";
import { useImportErrorText } from "@/features/eggs/import-errors";
import { EggPictureSheet } from "@/features/icons/egg-picture";
import { ApiError, api, type EggRecord, isApiError, unwrap } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** `/admin/eggs/$eggId`: view, edit, refresh and delete one egg (AC-35). */
export function EggPage({
  eggId,
  tab,
  onTab,
}: {
  eggId: string;
  /** The editor tab from `?tab=` (TASK-0313). */
  tab?: EggEditorTab | undefined;
  onTab?: (tab: EggEditorTab) => void;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  // Hidden only (S-01): without admin.eggs.read the page neither asks nor renders.
  const allowed = canPerform(user, "admin.eggs.read");
  const query = useQuery({ ...eggQueryOptions(eggId), enabled: allowed });
  const notFound = query.isError && isApiError(query.error, "not_found");
  const title = query.data?.definition.name ?? (notFound ? t`Egg not found` : t`Egg`);

  let body: ReactNode;
  if (!allowed) {
    body = (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to see eggs.</Trans>
        </AlertDescription>
      </Alert>
    );
  } else if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-4">
        <p role="status" className="sr-only">
          {t`Loading the egg…`}
        </p>
        <Skeleton className="h-40 w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  } else if (query.isError) {
    const forbidden = isApiError(query.error, "forbidden");
    body = (
      <LoadError
        title={
          notFound ? (
            <Trans>This egg does not exist.</Trans>
          ) : forbidden ? (
            <Trans>You do not have permission to see eggs.</Trans>
          ) : isApiError(query.error, "feature_unavailable") ? (
            problemMessage(i18n, "feature_unavailable")
          ) : (
            <Trans>The egg could not be loaded</Trans>
          )
        }
        {...(!notFound && !forbidden ? { onRetry: () => query.refetch() } : {})}
        actions={
          <Link to="/admin/eggs" className={buttonVariants({ variant: "outline" })}>
            <Trans>Back to eggs</Trans>
          </Link>
        }
      />
    );
  } else {
    body = (
      <>
        <EggOrigin record={query.data} />
        <ReimportWarning record={query.data} />
        <EggDetails
          record={query.data}
          onReload={async () => (await query.refetch()).data}
          tab={tab}
          onTab={onTab}
        />
      </>
    );
  }

  const record = allowed ? query.data : undefined;
  return (
    <>
      <BackLink to="/admin/eggs">
        <Trans>All eggs</Trans>
      </BackLink>
      <PageHeader
        title={title}
        description={record !== undefined ? <EggMeta record={record} /> : undefined}
        action={record !== undefined ? <EggActions record={record} /> : undefined}
      />
      {body}
    </>
  );
}

/**
 * SPEC-0014 D35 (TASK-0137): an egg imported before ini, xml and toml were
 * supported lost those config files at import (`parser_unsupported`). It is
 * never changed by itself; re-importing is the admin's explicit action.
 */
function ReimportWarning({ record }: { record: EggRecord }) {
  const user = useCurrentUser();
  if (record.import_warnings?.includes("parser_reimport") !== true) return null;
  // TASK-0309 (density rule 10): the consequence and the action stay
  // visible; why the files were left out sits behind "Why". Static notice,
  // no live region.
  return (
    <Callout
      className="mb-4"
      data-egg-reimport=""
      icon={<TriangleAlertIcon aria-hidden="true" />}
      title={<Trans>Re-import to restore the ini/xml/toml config files</Trans>}
      description={
        <Trans>Servers of this egg do not get their ini, xml and toml config files patched.</Trans>
      }
      {...(canPerform(user, "admin.eggs.manage")
        ? {
            actions: (
              <Link to="/admin/eggs/import" className={buttonVariants({ variant: "outline" })}>
                <Trans>Import the egg again</Trans>
              </Link>
            ),
          }
        : {})}
      detailsLabel={<Trans>Why</Trans>}
      details={
        <p>
          <Trans>
            When this egg was imported, Halvo could not edit ini, xml and toml config files yet, so
            those entries were left out. Import the egg again to restore them; the egg is not
            changed until you do.
          </Trans>
        </p>
      }
    />
  );
}

/** Under the facts of the page header: the last change and where the egg came from. */
function EggOrigin({ record }: { record: EggRecord }) {
  const { i18n } = useLingui();
  const source = record.source;
  const updated = formatDateTime(record.updated_at, i18n.locale);
  return (
    <p className="-mt-4 mb-5 text-sm break-words text-muted-foreground">
      <Trans>Updated {updated}</Trans>
      {source !== null && (
        <>
          {" · "}
          {source.update_url !== null ? (
            <Trans>
              Source: <span className="wrap-anywhere">{source.update_url}</span>, imported{" "}
              {formatDateTime(source.imported_at, i18n.locale)}.
            </Trans>
          ) : (
            <Trans>
              Imported {formatDateTime(source.imported_at, i18n.locale)}, without a source URL.
            </Trans>
          )}
        </>
      )}
    </p>
  );
}

function EggMeta({ record }: { record: EggRecord }) {
  const { t } = useLingui();
  const servers = record.server_count;
  return (
    <span className="flex flex-wrap gap-x-3 gap-y-0.5 text-sm">
      <span>{t`Version ${record.version}`}</span>
      <span>{servers === 1 ? t`Used by 1 server` : t`Used by ${servers} servers`}</span>
      <span>
        {record.source !== null ? t`Imported from ${record.source.format}` : t`Created in Halvo`}
      </span>
    </span>
  );
}

function EggActions({ record }: { record: EggRecord }) {
  const user = useCurrentUser();
  if (!canPerform(user, "admin.eggs.manage")) return null;
  return (
    <div className="flex min-w-0 flex-wrap items-start gap-2">
      {record.source?.update_url != null && <RefreshButton record={record} />}
      <EggPictureSheet record={record} />
      <DeleteEggDialog record={record} />
    </div>
  );
}

function RefreshButton({ record }: { record: EggRecord }) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const errorText = useImportErrorText();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);

  async function refresh() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    try {
      const preview = await unwrap(
        api.POST("/api/application/eggs/{egg_id}/refresh", {
          params: { path: { egg_id: record.id } },
        }),
      );
      queryClient.setQueryData(eggKeys.preview(preview.id), preview);
      await navigate({ to: "/admin/eggs/import", search: { preview: preview.id } });
    } catch (failure) {
      setError(errorText(failure));
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex max-w-sm flex-col gap-2">
      <Button
        variant="outline"
        aria-busy={pending}
        aria-disabled={pending}
        onClick={() => void refresh()}
      >
        <RefreshCwIcon aria-hidden="true" />
        {pending ? <Trans>Fetching the source…</Trans> : <Trans>Update from source</Trans>}
      </Button>
      {error !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

function DeleteEggDialog({ record }: { record: EggRecord }) {
  const { t, i18n } = useLingui();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const name = record.definition.name;
  const servers = record.server_count;

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/application/eggs/{egg_id}", { params: { path: { egg_id: record.id } } }),
      );
    } catch (failure) {
      if (isApiError(failure, "egg_in_use")) {
        return t`Servers still use this egg. Move or delete those servers first; the egg stays unchanged.`;
      }
      if (failure instanceof ApiError && failure.code !== undefined) {
        return problemMessage(i18n, failure.code);
      }
      return t`The egg could not be deleted. Check your connection and try again.`;
    }
    queryClient.removeQueries({ queryKey: eggKeys.detail(record.id) });
    await queryClient.invalidateQueries({ queryKey: eggKeys.all });
    await navigate({ to: "/admin/eggs", ignoreBlocker: true });
    return undefined;
  }

  return (
    <ConfirmDialog
      trigger={
        <>
          <Trash2Icon aria-hidden="true" />
          <Trans>Delete egg</Trans>
        </>
      }
      triggerVariant="destructive"
      title={t`Delete ${name}?`}
      description={
        servers > 0 ? (
          t`${plural(servers, {
            one: "# server still uses this egg. Move or delete it first; an egg in use cannot be deleted.",
            other:
              "# servers still use this egg. Move or delete them first; an egg in use cannot be deleted.",
          })}`
        ) : (
          <Trans>The egg is deleted for good. This cannot be undone.</Trans>
        )
      }
      confirmDisabled={servers > 0}
      confirmLabel={t`Delete egg`}
      pendingLabel={t`Deleting…`}
      destructive
      onConfirm={remove}
    />
  );
}

function EggDetails({
  record,
  onReload,
  tab,
  onTab,
}: {
  record: EggRecord;
  onReload: () => Promise<EggRecord | undefined>;
  tab: EggEditorTab | undefined;
  onTab: ((tab: EggEditorTab) => void) | undefined;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const { fromError } = useEditorErrors();
  // A new editor (fresh draft) after an explicit reload; saving keeps the draft.
  const [editorKey, setEditorKey] = useState(0);
  // The definition the draft started from and the version it is based on. Both change
  // only on an explicit reload or after this editor's own save, never when a background
  // refetch (reconnect, focus) brings a newer egg into the cache: otherwise a stale draft
  // would be sent with the newer expected_version and silently overwrite it.
  const [base, setBase] = useState({ definition: record.definition, version: record.version });
  const [saved, setSaved] = useState<number | undefined>(undefined);

  if (!canPerform(user, "admin.eggs.manage")) {
    return (
      <div className="flex flex-col gap-4">
        <ReadOnlyNote />
        <EggDefinitionView definition={record.definition} />
      </div>
    );
  }

  async function reload() {
    const fresh = await onReload();
    if (fresh !== undefined) setBase({ definition: fresh.definition, version: fresh.version });
    setSaved(undefined);
    setEditorKey((key) => key + 1);
  }

  return (
    <div className="flex flex-col gap-4">
      <EggEditor
        key={editorKey}
        initial={base.definition}
        tab={tab}
        onTab={onTab}
        quietUntilChanged
        submitLabel={t`Save changes`}
        pendingLabel={t`Saving…`}
        status={
          <p role="status" className={cn("text-sm", saved === undefined && "sr-only")}>
            {saved !== undefined ? t`Saved as version ${saved}.` : ""}
          </p>
        }
        onSubmit={async (definition) => {
          setSaved(undefined);
          try {
            const updated = await unwrap(
              api.PUT("/api/application/eggs/{egg_id}", {
                params: { path: { egg_id: record.id } },
                body: { expected_version: base.version, definition },
              }),
            );
            // The draft now equals what was saved; keep it and move to the new version.
            setBase({ definition: updated.definition, version: updated.version });
            queryClient.setQueryData(eggKeys.detail(record.id), updated);
            void queryClient.invalidateQueries({ queryKey: eggKeys.list() });
            void queryClient.invalidateQueries({ queryKey: eggKeys.options() });
            setSaved(updated.version);
            return { ok: true };
          } catch (error) {
            if (isApiError(error, "conflict")) {
              return {
                ok: false,
                formError: (
                  <span className="flex flex-col items-start gap-3">
                    <span>
                      <Trans>
                        Someone else changed this egg after you opened it. Reload it to see the
                        current version; your changes here are discarded.
                      </Trans>
                    </span>
                    <Button type="button" variant="outline" onClick={() => void reload()}>
                      <Trans>Reload egg</Trans>
                    </Button>
                  </span>
                ),
              };
            }
            if (isApiError(error, "egg_update_incompatible")) {
              return {
                ok: false,
                formError: t`The change would make existing servers of this egg invalid, for example a new required variable without a default, or a stored value that no longer fits the rules. Nothing was changed.`,
              };
            }
            return fromError(error);
          }
        }}
      />
    </div>
  );
}
