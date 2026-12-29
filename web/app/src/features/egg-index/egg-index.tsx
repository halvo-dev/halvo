// The SPEC-0012 egg index (P-EGG-06, D24, D38(13); TASK-0118): the index
// sources with the state of their last fetch (signed, unsigned, expired,
// failing), adding and deleting a source, and the eggs of the enabled
// sources. "Import" fetches the egg and leads into the SPEC-0002 import
// preview; nothing installs without it. Reading needs admin.eggs.read,
// changes admin.eggs.manage (S-01). Names, descriptions and tags are plain
// text (T-B07). Used by `/admin/egg-index` and the setup wizard.

import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ShieldAlertIcon, ShieldCheckIcon, Trash2Icon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import { FilterBar, FilterSelect } from "@/features/admin/admin-filters";
import {
  AdminQueryFrame,
  flushListClass,
  framedItemClass,
  ListSkeleton,
} from "@/features/admin/admin-ui";
import { CheckboxField, FieldErrorsContext, fieldId, TextField } from "@/features/eggs/form-fields";
import { Pill, type Tone } from "@/features/resources/resource-ui";
import { type RemovalFocus, useRemovalFocus } from "@/lib/action-focus";
import {
  api,
  type EggIndexSource,
  type EggIndexSourceState,
  type IndexEgg,
  isApiError,
  unwrap,
} from "@/lib/api";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

export const INDEX_EGG_PAGE_SIZE = 50;

export const eggIndexKeys = {
  all: ["egg-index"] as const,
  sources: () => [...eggIndexKeys.all, "sources"] as const,
  eggs: (sourceId: string) => [...eggIndexKeys.all, "eggs", sourceId] as const,
};

export const eggIndexSourcesQueryOptions = {
  queryKey: eggIndexKeys.sources(),
  queryFn: () => unwrap(api.GET("/api/application/egg-index/sources")),
  retry: false,
} as const;

export function indexEggsQueryOptions(sourceId: string) {
  return {
    queryKey: eggIndexKeys.eggs(sourceId),
    queryFn: ({ pageParam }: { pageParam: string | undefined }) =>
      unwrap(
        api.GET("/api/application/egg-index/eggs", {
          params: {
            query: {
              limit: INDEX_EGG_PAGE_SIZE,
              ...(sourceId !== "" ? { source_id: sourceId } : {}),
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page: { next_cursor: string | null }) => page.next_cursor ?? undefined,
    retry: false,
  };
}

function sourceTone(state: EggIndexSourceState["state"]): Tone {
  switch (state) {
    case "signed":
      return "good";
    case "never_fetched":
      return "neutral";
    case "unsigned":
    case "expired":
    case "unreachable":
      return "warn";
    case "invalid":
      return "bad";
  }
}

/** The source state as a map symbol (DESIGN.md "Status"). */
const sourceMapState: Record<Tone, MapState> = {
  good: "running",
  neutral: "offline",
  warn: "starting",
  bad: "error",
  busy: "installing",
};

function SourceStatePill({ state }: { state: EggIndexSourceState["state"] }) {
  const { t } = useLingui();
  const label = {
    never_fetched: t`Not fetched yet`,
    signed: t`Signed`,
    unsigned: t`Unsigned`,
    expired: t`Outdated`,
    invalid: t`Not valid`,
    unreachable: t`Not reachable`,
  }[state];
  return (
    <StateLabel state={sourceMapState[sourceTone(state)]} data-source-state={state}>
      {label}
    </StateLabel>
  );
}

function SourceRow({
  source,
  canManage,
  removal,
  onDelete,
}: {
  source: EggIndexSource;
  canManage: boolean;
  removal: RemovalFocus;
  onDelete: (source: EggIndexSource) => void;
}) {
  const { t, i18n } = useLingui();
  const { state } = source;
  const eggs = t`${plural(state.egg_count, { one: "# egg", other: "# eggs" })}`;
  const fetched =
    state.fetched_at === null ? undefined : formatDateTime(state.fetched_at, i18n.locale);
  return (
    <li
      className={cn(
        framedItemClass,
        "flex-row items-start justify-between gap-2 px-0 last:pb-0 hover:bg-transparent xl:px-0",
      )}
      data-source={source.id}
    >
      <div className="flex min-w-0 flex-col gap-1">
        <p className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          <span className="min-w-0 font-semibold break-words">{source.name}</span>
          <SourceStatePill state={state.state} />
          {source.default && <Pill data-badge="default">{t`Halvo index`}</Pill>}
          {!source.enabled && (
            <Pill tone="warn" data-badge="disabled">
              {t`Turned off`}
            </Pill>
          )}
        </p>
        <p className="font-mono text-xs break-all text-muted-foreground">{source.url}</p>
        <p className="text-sm break-words text-muted-foreground">
          {fetched === undefined ? eggs : t`${eggs} · fetched ${fetched}`}
        </p>
        {state.state === "unsigned" && (
          <p className="flex items-start gap-2 text-sm break-words" data-warning="unsigned">
            <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            <Trans>
              This index is not signed by Halvo. Check each egg in the preview before you import it.
            </Trans>
          </p>
        )}
        {state.error_code !== null && (
          <p className="text-sm break-words text-destructive">
            {problemMessage(i18n, state.error_code)}{" "}
            {state.state !== "never_fetched" && (
              <Trans>The eggs of the last accepted index stay listed.</Trans>
            )}
          </p>
        )}
      </div>
      {canManage && (
        <Button
          {...removal.control(source.id)}
          variant="ghost"
          size="icon"
          className="-my-1.5"
          aria-label={t`Delete the source ${source.name}`}
          title={t`Delete the source ${source.name}`}
          onClick={() => onDelete(source)}
        >
          <Trash2Icon aria-hidden="true" />
        </Button>
      )}
    </li>
  );
}

function AddSourceForm({ onAdded }: { onAdded: (name: string) => void }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const formId = useId();
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [enabled, setEnabled] = useState(true);
  const [pending, setPending] = useState(false);
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [failure, setFailure] = useState<string | undefined>(undefined);
  useUnsavedChangesGuard((name !== "" || url !== "") && !pending);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    const local = new Map<string, string>();
    if (name.trim() === "") local.set("/name", t`Enter a name for the source.`);
    if (!/^https:\/\/[^\s@/?#]+(\/\S*)?$/.test(url.trim())) {
      local.set("/url", t`Enter an address that starts with https:// and has no user name.`);
    }
    setErrors(local);
    setFailure(undefined);
    if (local.size > 0) {
      const first = [...local.keys()][0] ?? "/name";
      document.getElementById(fieldId(formId, first))?.focus();
      return;
    }
    setPending(true);
    try {
      const source = await unwrap(
        api.POST("/api/application/egg-index/sources", {
          body: { name: name.trim(), url: url.trim(), enabled },
        }),
      );
      setName("");
      setUrl("");
      setEnabled(true);
      await queryClient.invalidateQueries({ queryKey: eggIndexKeys.all });
      onAdded(source.name);
    } catch (error) {
      const mapped = pointerErrors(error, (pointer) =>
        pointer === "/name"
          ? t`The name is not valid.`
          : pointer === "/url"
            ? t`The address is not valid.`
            : undefined,
      );
      setErrors(mapped.errors);
      if (isApiError(error, "conflict")) {
        setFailure(t`A source with this name or address exists, or there are already 32 sources.`);
      } else if (mapped.errors.size === 0 || mapped.unmapped) {
        setFailure(failureText(i18n, error, t`The source could not be added.`));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <FieldErrorsContext value={{ formId, errors }}>
      <form
        noValidate
        onSubmit={(event) => void submit(event)}
        className="@container flex min-w-0 flex-col gap-4 border-t pt-4"
        aria-label={t`Add a source`}
      >
        <h3 className="text-sm font-medium">
          <Trans>Add a source</Trans>
        </h3>
        <div className="grid min-w-0 items-start gap-4 @2xl:grid-cols-[1fr_2fr]">
          <TextField
            pointer="/name"
            label={t`Name`}
            value={name}
            onChange={setName}
            maxLength={64}
          />
          <TextField
            pointer="/url"
            label={t`Index address`}
            hint={t`An https address of an index file. Indexes not signed by Halvo are marked as unsigned.`}
            value={url}
            onChange={setUrl}
            type="url"
            inputMode="url"
            mono
            maxLength={2048}
          />
        </div>
        <CheckboxField
          pointer="/enabled"
          label={t`List the eggs of this source`}
          checked={enabled}
          onChange={setEnabled}
        />
        {failure !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}
          </p>
        )}
        <Button
          type="submit"
          variant="outline"
          className="self-start"
          aria-busy={pending}
          aria-disabled={pending}
        >
          {pending ? t`Adding…` : t`Add source`}
        </Button>
      </form>
    </FieldErrorsContext>
  );
}

export function EggIndexSources({ canManage }: { canManage: boolean }) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const sources = useQuery(eggIndexSourcesQueryOptions);
  const [deleting, setDeleting] = useState<EggIndexSource | undefined>(undefined);
  const [message, setMessage] = useState<string | undefined>(undefined);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const removal = useRemovalFocus(headingRef);
  const deletingName = deleting?.name ?? "";

  async function remove(source: EggIndexSource) {
    await unwrap(
      api.DELETE("/api/application/egg-index/sources/{source_id}", {
        params: { path: { source_id: source.id } },
      }),
    );
    removal.removed(source.id);
    const name = source.name;
    setMessage(t`The source ${name} was deleted. Eggs imported from it stay.`);
    await queryClient.invalidateQueries({ queryKey: eggIndexKeys.all });
  }

  return (
    <SectionCard
      title={t`Sources`}
      headingRef={headingRef}
      description={
        <Trans>
          Indexes that list eggs. The Halvo index is signed; other sources are shown as unsigned
          unless they are signed with the Halvo release keys.
        </Trans>
      }
    >
      <AdminQueryFrame
        query={sources}
        loadingLabel={t`Loading the sources…`}
        errorTitle={t`The sources could not be loaded`}
        noAccess={<Trans>You do not have permission to see the egg index.</Trans>}
        skeleton={<ListSkeleton rows={2} />}
      >
        {(data) =>
          data.data.length === 0 ? (
            <EmptyState
              data-empty="sources"
              titleAs="h3"
              title={<Trans>There is no source. Add one to browse eggs.</Trans>}
            />
          ) : (
            <ul aria-label={t`Sources`} className={flushListClass}>
              {data.data.map((source) => (
                <SourceRow
                  key={source.id}
                  source={source}
                  canManage={canManage}
                  removal={removal}
                  onDelete={setDeleting}
                />
              ))}
            </ul>
          )
        }
      </AdminQueryFrame>
      <div role="status" aria-live="polite" className="text-sm empty:sr-only">
        {message !== undefined && <p>{message}</p>}
      </div>
      {canManage && (
        <AddSourceForm onAdded={(name) => setMessage(t`The source ${name} was added.`)} />
      )}
      <SudoConfirmDialog
        open={deleting !== undefined}
        onOpenChange={(open) => {
          if (!open) setDeleting(undefined);
        }}
        title={t`Delete the source ${deletingName}?`}
        description={
          <Trans>
            Its eggs are no longer listed here. Eggs already imported from it stay and keep working.
          </Trans>
        }
        confirmLabel={t`Delete source`}
        pendingLabel={t`Deleting…`}
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          if (deleting !== undefined) await remove(deleting);
        }}
      />
    </SectionCard>
  );
}

function IndexEggRow({
  egg,
  sourceName,
  canManage,
  importing,
  onImport,
}: {
  egg: IndexEgg;
  sourceName: string;
  canManage: boolean;
  importing: boolean;
  onImport: (egg: IndexEgg) => void;
}) {
  const { t } = useLingui();
  return (
    <li
      className={cn(
        framedItemClass,
        "items-start gap-3 sm:flex-row sm:justify-between sm:gap-4 px-0 last:pb-0 hover:bg-transparent xl:px-0",
      )}
      data-index-egg={egg.id}
    >
      <div className="flex min-w-0 flex-col gap-1">
        <p className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          <span className="min-w-0 font-semibold break-words">{egg.name}</span>
          {egg.signed ? (
            <Pill
              tone="good"
              icon={<ShieldCheckIcon aria-hidden="true" className="size-3" />}
              data-badge="signed"
            >
              {t`Signed`}
            </Pill>
          ) : (
            <Pill
              tone="warn"
              icon={<ShieldAlertIcon aria-hidden="true" className="size-3" />}
              data-badge="unsigned"
            >
              {t`Unsigned`}
            </Pill>
          )}
        </p>
        {/* D24: the description is plain text from the index, never markup. */}
        {egg.description !== "" && (
          <p className="text-sm break-words whitespace-pre-line text-muted-foreground">
            {egg.description}
          </p>
        )}
        <p className="text-xs break-words text-muted-foreground">
          {[sourceName, egg.format, ...egg.tags].join(" · ")}
        </p>
      </div>
      {canManage && (
        <Button
          variant="outline"
          className="shrink-0"
          aria-busy={importing}
          aria-disabled={importing}
          aria-label={t`Import ${egg.name}`}
          onClick={() => onImport(egg)}
        >
          {importing ? t`Fetching…` : t`Import`}
        </Button>
      )}
    </li>
  );
}

/**
 * "Import" of an index egg: fetches it into a SPEC-0002 preview and hands the
 * preview on (D24: nothing installs without the preview and its
 * confirmation). One import at a time; a failure names the egg.
 */
export function useIndexEggImport(onPreview: (egg: IndexEgg, previewId: string) => unknown) {
  const { t, i18n } = useLingui();
  const [importing, setImporting] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);

  async function importEgg(egg: IndexEgg) {
    if (importing !== undefined) return;
    setImporting(egg.id);
    setFailure(undefined);
    try {
      const preview = await unwrap(
        api.POST("/api/application/egg-index/eggs/{index_egg_id}/import", {
          params: { path: { index_egg_id: egg.id } },
          body: { source_id: egg.source_id },
        }),
      );
      await onPreview(egg, preview.id);
    } catch (error) {
      const name = egg.name;
      setFailure(
        `${t`${name} could not be fetched.`} ${failureText(i18n, error, t`Check your connection and try again.`)}`,
      );
    } finally {
      setImporting(undefined);
    }
  }

  return { importing, failure, importEgg };
}

export function IndexEggList({
  canManage,
  previewInNewTab = false,
}: {
  canManage: boolean;
  /**
   * The setup wizard keeps its tab: the preview is offered as a link that
   * opens next to it instead of replacing the page.
   */
  previewInNewTab?: boolean;
}) {
  const { t } = useLingui();
  const navigate = useNavigate();
  const [sourceId, setSourceId] = useState("");
  const [imported, setImported] = useState<{ name: string; previewId: string } | undefined>(
    undefined,
  );
  const sources = useQuery(eggIndexSourcesQueryOptions);
  const eggs = useInfiniteQuery(indexEggsQueryOptions(sourceId));
  const names = new Map((sources.data?.data ?? []).map((source) => [source.id, source.name]));
  const enabled = (sources.data?.data ?? []).filter((source) => source.enabled);
  const rows = eggs.data?.pages.flatMap((page) => page.data);
  const importedName = imported?.name ?? "";

  const { importing, failure, importEgg } = useIndexEggImport(
    previewInNewTab
      ? (egg, previewId) => setImported({ name: egg.name, previewId })
      : async (_egg, previewId) => {
          await navigate({ to: "/admin/eggs/import", search: { preview: previewId } });
        },
  );

  return (
    <SectionCard
      title={t`Eggs in the index`}
      description={
        <Trans>Import opens a preview of the egg; it is only added when you confirm it.</Trans>
      }
    >
      {enabled.length > 1 && (
        <FilterBar label={t`Filter the eggs`}>
          <FilterSelect
            label={t`Source`}
            className="flex-[1_1_100%] sm:w-60"
            value={sourceId}
            onChange={(event) => setSourceId(event.currentTarget.value)}
          >
            <option value="">{t`All sources`}</option>
            {enabled.map((source) => (
              <option key={source.id} value={source.id}>
                {source.name}
              </option>
            ))}
          </FilterSelect>
        </FilterBar>
      )}
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      <div aria-live="polite" className="empty:sr-only">
        {imported !== undefined && (
          <p className="text-sm break-words" data-imported={imported.previewId}>
            <a
              href={`/admin/eggs/import?preview=${encodeURIComponent(imported.previewId)}`}
              target="_blank"
              rel="noopener"
              className="font-medium underline underline-offset-3"
            >
              {t`Review and confirm ${importedName}`}
              <span className="sr-only">{` ${t`(opens in a new tab)`}`}</span>
            </a>
          </p>
        )}
      </div>
      <AdminQueryFrame
        query={{ ...eggs, data: rows }}
        loadingLabel={t`Loading the eggs…`}
        errorTitle={t`The eggs could not be loaded`}
        noAccess={<Trans>You do not have permission to see the egg index.</Trans>}
        skeleton={<ListSkeleton />}
      >
        {(list) =>
          list.length === 0 ? (
            <EmptyState
              data-empty="index-eggs"
              titleAs="h3"
              title={<Trans>No egg is listed</Trans>}
              description={<Trans>Turn on a source or wait until it was fetched.</Trans>}
            />
          ) : (
            <ul aria-label={t`Eggs in the index`} className={flushListClass}>
              {list.map((egg) => (
                <IndexEggRow
                  key={`${egg.source_id}/${egg.id}`}
                  egg={egg}
                  sourceName={names.get(egg.source_id) ?? egg.source_id}
                  canManage={canManage}
                  importing={importing === egg.id}
                  onImport={(target) => void importEgg(target)}
                />
              ))}
            </ul>
          )
        }
      </AdminQueryFrame>
      {eggs.hasNextPage && (
        <LoadMoreButton pending={eggs.isFetchingNextPage} onLoad={eggs.fetchNextPage}>
          <Trans>Load more eggs</Trans>
        </LoadMoreButton>
      )}
    </SectionCard>
  );
}
