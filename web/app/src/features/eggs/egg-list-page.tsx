// `/admin/eggs` (SPEC-0002 AC-35; TASK-0279): every egg with cursor paging in
// one list, in the pattern of the other administration lists. A category
// (read from the egg's tags) gets its own list and heading from two eggs on;
// the single ones share a list. Import suggestions from the egg index while
// there are few eggs; the sums and the latest change from ten eggs on, where
// they say more than the list itself. Existing APIs only: the list gives the
// summary, each row reads its egg for the variable count.
import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, EggIcon, FileUpIcon, LibraryIcon, PlusIcon } from "lucide-react";
import { type ReactNode, useId } from "react";
import { type Category, groupByCategory } from "@/components/category-model";
import { useMinuteNow } from "@/components/incident-callout";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { framedListClass, ListSkeleton, LoadingFrame, useNumber } from "@/features/admin/admin-ui";
import { EggIndexSuggestions } from "@/features/egg-index/egg-index-suggestions";
import { eggListQueryOptions, eggQueryOptions } from "@/features/eggs/egg-queries";
import { EggUpdateCheckbox, EggUpdates, UpdateBadge } from "@/features/eggs/egg-updates";
import { EggPicture, MissingPictures } from "@/features/icons/egg-picture";
import { type EggSummary, isApiError } from "@/lib/api";
import { formatDateTime, formatListTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** Below this many eggs the page suggests eggs from the index (AC-02). */
export const FEW_EGGS = 6;
/** From this many eggs on, sums and the latest change help to find one. */
export const MANY_EGGS = 10;
/** The variable count of a row may be a minute old. */
const VARIABLES_STALE_MS = 60_000;

/** `/admin/eggs`: every egg with cursor paging (AC-35). */
export function EggListPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canManage = canPerform(user, "admin.eggs.manage");
  return (
    <>
      <PageHeader
        title={t`Eggs`}
        description={<Trans>Templates that servers are created from.</Trans>}
        info={
          <span className="flex flex-col gap-2">
            <span>
              <Trans>
                Eggs from Pterodactyl or Pelican import as they are. The preview shows what Halvo
                rewrites before anything is saved.
              </Trans>
            </span>
            <span>
              <Trans>
                The Halvo egg index is signed. Eggs from other sources are marked as unsigned; check
                them in the preview.
              </Trans>
            </span>
          </span>
        }
        action={
          <>
            {canManage && <EggActions />}
            {/* SPEC-0012 D24 (TASK-0118): the signed index and other sources. */}
            <Link to="/admin/egg-index" className={buttonVariants({ variant: "outline" })}>
              <LibraryIcon aria-hidden="true" />
              <Trans>Egg index</Trans>
            </Link>
          </>
        }
      />
      {canPerform(user, "admin.eggs.read") ? (
        <EggOverview canManage={canManage} />
      ) : (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You do not have permission to see eggs.</Trans>
          </AlertDescription>
        </Alert>
      )}
    </>
  );
}

function EggActions() {
  return (
    <>
      <Link to="/admin/eggs/import" className={buttonVariants()}>
        <FileUpIcon aria-hidden="true" />
        <Trans>Import egg</Trans>
      </Link>
      <Link to="/admin/eggs/new" className={buttonVariants({ variant: "outline" })}>
        <PlusIcon aria-hidden="true" />
        <Trans>New egg</Trans>
      </Link>
    </>
  );
}

function EggOverview({ canManage }: { canManage: boolean }) {
  const { t, i18n } = useLingui();
  const query = useInfiniteQuery(eggListQueryOptions);

  if (query.isPending) {
    return (
      <LoadingFrame label={t`Loading eggs…`}>
        <ListSkeleton />
      </LoadingFrame>
    );
  }

  // Eggs that were loaded before stay on the page, with the results of an update.
  if (query.data === undefined) {
    let title: ReactNode = <Trans>Eggs could not be loaded</Trans>;
    if (isApiError(query.error, "forbidden")) {
      title = <Trans>You do not have permission to see eggs.</Trans>;
    } else if (isApiError(query.error, "feature_unavailable")) {
      title = problemMessage(i18n, "feature_unavailable");
    }
    const forbidden = isApiError(query.error, "forbidden");
    const unavailable = isApiError(query.error, "feature_unavailable");
    return (
      <LoadError
        title={title}
        {...(forbidden || unavailable ? {} : { error: query.error })}
        {...(!forbidden ? { onRetry: () => query.refetch() } : {})}
      />
    );
  }

  const stale = query.isRefetchError && (
    <LoadError
      title={<Trans>The egg list could not be loaded again</Trans>}
      description={<Trans>Below are the eggs as they were loaded before.</Trans>}
      onRetry={() => query.refetch()}
      data-egg-list-stale=""
    />
  );
  const eggs = query.data.pages.flatMap((page) => page.data);
  const names = eggs.map((egg) => egg.name);
  const suggest = canManage && !query.hasNextPage && eggs.length < FEW_EGGS;

  if (eggs.length === 0) {
    return (
      <div className="flex min-w-0 flex-col gap-8">
        {stale}
        <EmptyState
          icon={<EggIcon />}
          title={<Trans>No eggs yet</Trans>}
          description={
            <Trans>
              Import an egg from Pterodactyl or Pelican, or write a new one, before you create
              servers.
            </Trans>
          }
        />
        {suggest && <EggIndexSuggestions installedNames={names} />}
      </div>
    );
  }

  const groups = groupByCategory(eggs, (egg) => egg.tags);
  const shared = groups.filter((group) => group.items.length > 1);
  const single = groups.filter((group) => group.items.length === 1).flatMap((group) => group.items);
  const many = query.hasNextPage || eggs.length >= MANY_EGGS;
  const lists = (
    <>
      {shared.map((group) => (
        <CategoryGroup key={group.category.key} category={group.category} eggs={group.items} />
      ))}
      {single.length > 0 && <SingleEggs eggs={single} heading={shared.length > 0} />}
    </>
  );
  return (
    <div className="flex min-w-0 flex-col gap-5">
      {stale}
      {canManage && <MissingPictures eggs={eggs} />}
      {many && <SummaryStrip eggs={eggs} more={query.hasNextPage} />}
      {canManage ? (
        <EggUpdates eggs={eggs} more={query.hasNextPage}>
          {lists}
        </EggUpdates>
      ) : (
        lists
      )}
      {query.hasNextPage && (
        <div>
          <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
            <Trans>Load more eggs</Trans>
          </LoadMoreButton>
        </div>
      )}
      {query.isFetchNextPageError && (
        <p role="alert" className="text-sm text-destructive">
          <Trans>More eggs could not be loaded. Try again.</Trans>
        </p>
      )}
      {suggest && <EggIndexSuggestions installedNames={names} />}
    </div>
  );
}

/**
 * AC-03: the quiet strip under the title. "Updates available" shows once the
 * panel's update check has reported on an egg (TASK-0595).
 */
function SummaryStrip({ eggs, more }: { eggs: EggSummary[]; more: boolean }) {
  const { t, i18n } = useLingui();
  const n = useNumber();
  const now = useMinuteNow();
  const latest = eggs.toSorted((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at))[0];
  const servers = eggs.reduce((sum, egg) => sum + egg.server_count, 0);
  const unused = eggs.filter((egg) => egg.server_count === 0).length;
  const imported = eggs.filter((egg) => egg.source_format !== null).length;
  const updates = eggs.filter((egg) => egg.update_available === true).length;
  // With more pages the numbers cover the loaded eggs only; "+" says so.
  const plus = more ? "+" : "";
  const facts = [
    { key: "eggs", label: t`Eggs`, value: `${n(eggs.length)}${plus}` },
    { key: "servers", label: t`Servers using them`, value: `${n(servers)}${plus}` },
    { key: "unused", label: t`Without servers`, value: `${n(unused)}${plus}`, quiet: unused === 0 },
    {
      key: "imported",
      label: t`Imported / own`,
      value: `${n(imported)} / ${n(eggs.length - imported)}`,
    },
    ...(eggs.some((egg) => egg.update_available !== undefined)
      ? [
          {
            key: "updates",
            label: t`Updates available`,
            value: `${n(updates)}${plus}`,
            quiet: updates === 0,
          },
        ]
      : []),
  ];
  return (
    <div className="flex min-w-0 flex-col gap-2 rounded-xl border bg-card px-4 py-4 sm:px-[23px]">
      <dl
        aria-label={t`Summary`}
        data-summary="eggs"
        className="grid min-w-0 grid-cols-2 gap-x-6 gap-y-4 sm:flex sm:flex-wrap sm:gap-x-10"
      >
        {facts.map((fact) => (
          <div key={fact.key} data-fact={fact.key} className="flex min-w-0 flex-col gap-0.5">
            <dt className="text-xs break-words text-muted-foreground">{fact.label}</dt>
            <dd
              className={cn(
                "text-[1.375rem] leading-7 font-[650] tabular-nums",
                fact.quiet === true && "text-faint-foreground",
              )}
            >
              {fact.value}
            </dd>
          </div>
        ))}
        {latest !== undefined && (
          <div data-fact="latest" className="col-span-2 flex min-w-0 flex-col gap-0.5 lg:ml-auto">
            <dt className="text-xs break-words text-muted-foreground">
              <Trans>Last changed</Trans>
            </dt>
            <dd className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm leading-7">
              <Link
                to="/admin/eggs/$eggId"
                params={{ eggId: latest.id }}
                className="min-w-0 rounded-sm font-medium break-words hyphens-manual underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid"
              >
                {latest.name}
              </Link>
              <span className="text-muted-foreground">
                {formatListTime(latest.updated_at, i18n.locale, now)}
              </span>
            </dd>
          </div>
        )}
      </dl>
      {more && (
        <p className="text-xs text-muted-foreground">
          <Trans>Counted over the loaded eggs; load more for the rest.</Trans>
        </p>
      )}
    </div>
  );
}

/** The visible name of a category. */
function useCategoryLabel(): (category: Category) => string {
  const { t } = useLingui();
  return (category) => {
    switch (category.kind) {
      case "minecraft":
        return t`Minecraft`;
      case "proxy":
        return t`Proxies`;
      case "steam":
        return t`Steam games`;
      case "voice":
        return t`Voice servers`;
      case "bot":
        return t`Bots and apps`;
      case "database":
        return t`Databases`;
      case "other":
        return category.tag === "" ? t`Without category` : category.tag;
    }
  };
}

const groupHeadingClass = "mb-3 flex min-w-0 items-baseline gap-2 text-section";

/** The eggs of a category with at least two of them. */
function CategoryGroup({ category, eggs }: { category: Category; eggs: EggSummary[] }) {
  const headingId = useId();
  const label = useCategoryLabel()(category);
  const n = useNumber();
  return (
    <section aria-labelledby={headingId} data-category={category.key} className="min-w-0">
      <h2 id={headingId} className={groupHeadingClass}>
        <span
          // A category taken from a tag is as the tag was typed, so "valheim" reads "Valheim".
          className="inline-block min-w-0 break-words first-letter:uppercase"
          translate={category.kind === "other" && category.tag !== "" ? "no" : undefined}
        >
          {label}
        </span>
        <span className="text-sm font-normal text-faint-foreground tabular-nums">
          {n(eggs.length)}
        </span>
      </h2>
      <EggList eggs={eggs} labelledBy={headingId} />
    </section>
  );
}

/** The eggs that are the only one of their category: their tags name it. */
function SingleEggs({ eggs, heading }: { eggs: EggSummary[]; heading: boolean }) {
  const { t } = useLingui();
  const headingId = useId();
  if (!heading) return <EggList eggs={eggs} label={t`Eggs`} />;
  return (
    <section aria-labelledby={headingId} data-category="single" className="min-w-0">
      <h2 id={headingId} className={groupHeadingClass}>
        <Trans>More eggs</Trans>
      </h2>
      <EggList eggs={eggs} labelledBy={headingId} />
    </section>
  );
}

function EggList({
  eggs,
  label,
  labelledBy,
}: {
  eggs: EggSummary[];
  label?: string;
  labelledBy?: string;
}) {
  return (
    <div className="@container">
      <ul aria-label={label} aria-labelledby={labelledBy} className={framedListClass}>
        {eggs.map((egg) => (
          <EggRow key={egg.id} egg={egg} />
        ))}
      </ul>
    </div>
  );
}

/**
 * One egg: its name (a link stretched over the row) with the tags, and version
 * and origin under it. In a wide list the counts and the last change stand on
 * the right, in a narrow one they follow as one line of text.
 */
function EggRow({ egg }: { egg: EggSummary }) {
  const { t, i18n } = useLingui();
  const now = useMinuteNow();
  const source =
    egg.source_format !== null ? t`Imported from ${egg.source_format}` : t`Created in Halvo`;
  return (
    <li
      data-egg={egg.id}
      className={cn(
        "relative flex min-w-0 items-start gap-3 px-4 py-3 transition-colors hover:bg-secondary xl:px-[23px]",
        "has-[a[data-card-link]:focus-visible]:outline-2 has-[a[data-card-link]:focus-visible]:-outline-offset-2 has-[a[data-card-link]:focus-visible]:outline-ring has-[a[data-card-link]:focus-visible]:outline-solid",
      )}
    >
      <EggUpdateCheckbox egg={egg} />
      <EggPicture egg={egg} />
      <div className="grid min-w-0 flex-1 gap-x-6 gap-y-1 @2xl:grid-cols-[minmax(0,1fr)_10rem_8rem]">
        <div className="min-w-0">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
            <Link
              to="/admin/eggs/$eggId"
              params={{ eggId: egg.id }}
              data-card-link=""
              className="min-w-0 font-semibold break-words hyphens-manual text-foreground underline-offset-4 outline-none after:absolute after:inset-0 hover:underline"
            >
              {egg.name}
            </Link>
            <UpdateBadge available={egg.update_available} />
            {egg.tags.length > 0 && (
              <ul className="flex min-w-0 flex-wrap gap-1" aria-label={t`Tags`}>
                {egg.tags.map((tag) => (
                  <li key={tag} className="flex min-w-0">
                    <Badge className="max-w-full break-all whitespace-normal">{tag}</Badge>
                  </li>
                ))}
              </ul>
            )}
          </div>
          <p className="mt-0.5 flex flex-wrap gap-x-1.5 text-[13px] leading-5 text-muted-foreground">
            <span>{t`Version ${egg.version}`}</span>
            <span aria-hidden="true">·</span>
            <span data-source={egg.source_format ?? "halvo"}>{source}</span>
            {egg.startup_mode === "shell" && (
              <>
                <span aria-hidden="true">·</span>
                <span data-fact="startup-mode">{t`Shell mode`}</span>
              </>
            )}
          </p>
        </div>
        <div className="flex min-w-0 flex-wrap gap-x-4 @2xl:contents">
          <p className="flex min-w-0 flex-wrap gap-x-1.5 text-[13px] leading-5 text-muted-foreground tabular-nums @2xl:flex-col">
            <span
              data-fact="servers"
              className={cn(egg.server_count > 0 && "font-medium text-foreground")}
            >
              {egg.server_count === 0
                ? t`No servers`
                : t`${plural(egg.server_count, { one: "# server", other: "# servers" })}`}
            </span>
            <span aria-hidden="true" className="@2xl:hidden">
              ·
            </span>
            <span className="flex flex-wrap gap-x-1.5">
              <VariableCount eggId={egg.id} />
              <span aria-hidden="true">·</span>
              <span data-fact="images">
                {t`${plural(egg.image_count, { one: "# image", other: "# images" })}`}
              </span>
            </span>
          </p>
          <p className="text-[13px] leading-5 text-muted-foreground @2xl:text-right">
            <Trans>
              Changed{" "}
              <time dateTime={egg.updated_at} title={formatDateTime(egg.updated_at, i18n.locale)}>
                {formatListTime(egg.updated_at, i18n.locale, now)}
              </time>
            </Trans>
          </p>
        </div>
      </div>
    </li>
  );
}

/** The variable count: the summary does not carry it, so the row reads its egg. */
function VariableCount({ eggId }: { eggId: string }) {
  const { t } = useLingui();
  const egg = useQuery({ ...eggQueryOptions(eggId), staleTime: VARIABLES_STALE_MS });
  if (egg.isPending) {
    return (
      <span>
        <Skeleton aria-hidden="true" className="inline-block h-3.5 w-16 align-middle" />
        <span className="sr-only">{t`Loading…`}</span>
      </span>
    );
  }
  if (egg.isError) return <span data-fact="variables">{t`Variables unknown`}</span>;
  const count = egg.data.definition.variables.length;
  return (
    <span data-fact="variables" data-variables={count}>
      {t`${plural(count, { one: "# variable", other: "# variables" })}`}
    </span>
  );
}
