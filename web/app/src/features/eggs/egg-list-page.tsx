// `/admin/eggs` (SPEC-0002 AC-35; TASK-0279): every egg with cursor paging,
// as cards grouped by category (read from the egg's tags, drawn as terrain
// glyphs), a quiet summary strip under the title, import suggestions from
// the egg index while there are few eggs, and a rail of recent changes and
// tips on wide screens. Existing APIs only: the list gives the summary, each
// card reads its egg for the variable count.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, EggIcon, FileUpIcon, PlusIcon } from "lucide-react";
import { type ReactNode, useId } from "react";
import { CategoryGlyph } from "@/components/category-glyph";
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
import { LoadingFrame, useNumber } from "@/features/admin/admin-ui";
import { EggIndexSuggestions } from "@/features/egg-index/egg-index-suggestions";
import { eggListQueryOptions, eggQueryOptions } from "@/features/eggs/egg-queries";
import { type EggSummary, isApiError } from "@/lib/api";
import { formatDateTime, formatListTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** Below this many eggs the page suggests eggs from the index (AC-02). */
export const FEW_EGGS = 6;
/** The variable count of a card may be a minute old. */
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
        // SPEC-0012 D24 (TASK-0118): the link to the signed index and other sources.
        description={
          <Trans>
            Templates that servers are created from.{" "}
            <Link to="/admin/egg-index" className="underline underline-offset-3">
              Browse the egg index
            </Link>
          </Trans>
        }
        action={canManage ? <EggActions /> : undefined}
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
    <div className="flex flex-wrap gap-2">
      <Link to="/admin/eggs/import" className={buttonVariants()}>
        <FileUpIcon aria-hidden="true" />
        <Trans>Import egg</Trans>
      </Link>
      <Link to="/admin/eggs/new" className={buttonVariants({ variant: "outline" })}>
        <PlusIcon aria-hidden="true" />
        <Trans>New egg</Trans>
      </Link>
    </div>
  );
}

/** The grid of cards: one column in a narrow container, up to three in a wide one. */
// TASK-0304: two columns from a 36rem container, so 1280 px shows two cards per row.
const gridClass = "grid gap-3 @xl:grid-cols-2 @5xl:grid-cols-3";

function EggOverview({ canManage }: { canManage: boolean }) {
  const { t, i18n } = useLingui();
  const query = useInfiniteQuery(eggListQueryOptions);

  if (query.isPending) {
    return (
      <LoadingFrame label={t`Loading eggs…`}>
        <OverviewSkeleton />
      </LoadingFrame>
    );
  }

  if (query.isError) {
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

  const eggs = query.data.pages.flatMap((page) => page.data);
  const names = eggs.map((egg) => egg.name);
  const suggest = canManage && !query.hasNextPage && eggs.length < FEW_EGGS;

  if (eggs.length === 0) {
    return (
      <div className="flex max-w-[90rem] min-w-0 flex-col gap-8">
        <EmptyState
          icon={<EggIcon />}
          title={<Trans>No eggs yet</Trans>}
          description={
            <Trans>
              Import an egg from Pterodactyl or Pelican, or write a new one, before you create
              servers.
            </Trans>
          }
          action={canManage ? <EggActions /> : undefined}
        />
        {suggest && <EggIndexSuggestions installedNames={names} />}
      </div>
    );
  }

  const groups = groupByCategory(eggs, (egg) => egg.tags);
  return (
    <div className="grid max-w-[90rem] min-w-0 gap-5 xl:grid-cols-[minmax(0,1fr)_19rem] xl:items-start">
      <div className="flex min-w-0 flex-col gap-5">
        <SummaryStrip eggs={eggs} more={query.hasNextPage} />
        {/* Groups share one grid: a group of one egg takes one column, so small
            categories sit side by side; larger groups span the row. */}
        <div className="@container">
          <div className="grid min-w-0 grid-flow-row-dense gap-x-3 gap-y-6 @xl:grid-cols-2 @5xl:grid-cols-3">
            {groups.map((group) => (
              <CategoryGroup
                key={group.category.key}
                category={group.category}
                eggs={group.items}
              />
            ))}
          </div>
        </div>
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
      <EggRail eggs={eggs} />
    </div>
  );
}

/**
 * AC-03: the quiet strip under the title. "Updates available" is left out:
 * no egg API tells whether a newer version of an imported egg exists.
 */
function SummaryStrip({ eggs, more }: { eggs: EggSummary[]; more: boolean }) {
  const { t } = useLingui();
  const n = useNumber();
  const servers = eggs.reduce((sum, egg) => sum + egg.server_count, 0);
  const unused = eggs.filter((egg) => egg.server_count === 0).length;
  const imported = eggs.filter((egg) => egg.source_format !== null).length;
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

function CategoryGroup({ category, eggs }: { category: Category; eggs: EggSummary[] }) {
  const headingId = useId();
  const label = useCategoryLabel()(category);
  const n = useNumber();
  return (
    <section
      aria-labelledby={headingId}
      data-category={category.key}
      className={cn("flex min-w-0 flex-col", eggs.length > 1 && "col-span-full")}
    >
      <h2 id={headingId} className="mb-3 flex min-w-0 items-baseline gap-2 text-section">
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
      <ul aria-labelledby={headingId} className={eggs.length > 1 ? gridClass : "grid flex-1 gap-3"}>
        {eggs.map((egg) => (
          <EggCard key={egg.id} egg={egg} category={category} />
        ))}
      </ul>
    </section>
  );
}

/**
 * One egg (the modern-web-guidance "card" pattern): an article whose heading
 * link is stretched over the card, then version and origin in one line, the
 * tags, and the facts with the last change at the bottom edge.
 */
function EggCard({ egg, category }: { egg: EggSummary; category: Category }) {
  const { t, i18n } = useLingui();
  const n = useNumber();
  const now = useMinuteNow();
  const source =
    egg.source_format !== null ? t`Imported from ${egg.source_format}` : t`Created in Halvo`;
  return (
    <li className="flex min-w-0" data-egg={egg.id}>
      <article
        className={cn(
          "relative flex min-w-0 flex-1 flex-col gap-3 rounded-xl border bg-card p-4",
          "transition-colors duration-200 ease-(--ease-out) motion-reduce:transition-none",
          "has-[a[data-card-link]:hover]:border-border-strong",
          "has-[a[data-card-link]:focus-visible]:outline-2 has-[a[data-card-link]:focus-visible]:outline-offset-2 has-[a[data-card-link]:focus-visible]:outline-ring",
        )}
      >
        <header className="flex min-w-0 items-start gap-3">
          <CategoryGlyph kind={category.kind} className="mt-0.5" />
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <h3 className="min-w-0">
              <Link
                to="/admin/eggs/$eggId"
                params={{ eggId: egg.id }}
                data-card-link=""
                className="font-semibold break-words hyphens-manual text-foreground underline-offset-4 outline-none after:absolute after:inset-0 after:rounded-xl hover:underline"
              >
                {egg.name}
              </Link>
            </h3>
            <p className="flex flex-wrap gap-x-1.5 text-xs text-muted-foreground">
              <span>{t`Version ${egg.version}`}</span>
              <span aria-hidden="true">·</span>
              <span data-source={egg.source_format ?? "halvo"}>{source}</span>
            </p>
          </div>
        </header>
        {egg.tags.length > 0 && (
          <ul className="flex flex-wrap gap-1" aria-label={t`Tags`}>
            {egg.tags.map((tag) => (
              <li key={tag} className="flex min-w-0">
                <Badge className="max-w-full break-all whitespace-normal">{tag}</Badge>
              </li>
            ))}
          </ul>
        )}
        <div className="mt-auto flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 border-t pt-3 text-xs text-muted-foreground">
          <dl className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
            <CardFact label={t`Variables`}>
              <VariableCount eggId={egg.id} />
            </CardFact>
            <CardFact label={t`Images`}>{n(egg.image_count)}</CardFact>
            <CardFact label={t`Servers`} quiet={egg.server_count === 0}>
              {n(egg.server_count)}
            </CardFact>
          </dl>
          <span>
            <Trans>
              Changed{" "}
              <time dateTime={egg.updated_at} title={formatDateTime(egg.updated_at, i18n.locale)}>
                {formatListTime(egg.updated_at, i18n.locale, now)}
              </time>
            </Trans>
          </span>
        </div>
      </article>
    </li>
  );
}

/** One count of a card. */
function CardFact({
  label,
  quiet,
  children,
}: {
  label: string;
  quiet?: boolean;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 items-baseline gap-1.5">
      <dt className="break-words">{label}</dt>
      <dd
        className={cn(
          "text-sm font-semibold text-foreground tabular-nums",
          quiet && "text-faint-foreground",
        )}
      >
        {children}
      </dd>
    </div>
  );
}

/** The variable count: the summary does not carry it, so the card reads its egg. */
function VariableCount({ eggId }: { eggId: string }) {
  const { t } = useLingui();
  const n = useNumber();
  const egg = useQuery({ ...eggQueryOptions(eggId), staleTime: VARIABLES_STALE_MS });
  if (egg.isPending) {
    return (
      <>
        <Skeleton aria-hidden="true" className="inline-block h-3.5 w-4 align-middle" />
        <span className="sr-only">{t`Loading…`}</span>
      </>
    );
  }
  if (egg.isError) {
    return (
      <>
        <span aria-hidden="true">–</span>
        <span className="sr-only">{t`Not available`}</span>
      </>
    );
  }
  return (
    <span data-variables={egg.data.definition.variables.length}>
      {n(egg.data.definition.variables.length)}
    </span>
  );
}

/** The rail on wide screens: the latest changes and two tips. Hidden below `xl`. */
function EggRail({ eggs }: { eggs: EggSummary[] }) {
  const { t, i18n } = useLingui();
  const now = useMinuteNow();
  const recent = eggs
    .toSorted((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at))
    .slice(0, 3);
  return (
    <aside
      aria-label={t`About eggs`}
      data-rail="eggs"
      className="hidden min-w-0 flex-col divide-y rounded-xl border bg-card xl:flex"
    >
      <section className="flex flex-col gap-3 px-[23px] py-5">
        <h2 className="text-section">
          <Trans>Recently changed</Trans>
        </h2>
        <ul className="flex flex-col gap-2.5">
          {recent.map((egg) => (
            <li key={egg.id} className="flex min-w-0 flex-col">
              <Link
                to="/admin/eggs/$eggId"
                params={{ eggId: egg.id }}
                className="self-start rounded-sm py-0.5 text-sm font-medium break-words hyphens-manual underline-offset-4 hover:underline"
              >
                {egg.name}
              </Link>
              <time
                dateTime={egg.updated_at}
                title={formatDateTime(egg.updated_at, i18n.locale)}
                className="text-xs text-muted-foreground"
              >
                {formatListTime(egg.updated_at, i18n.locale, now)}
              </time>
            </li>
          ))}
        </ul>
      </section>
      <section className="flex flex-col gap-2 px-[23px] py-5">
        <h2 className="text-section">
          <Trans>Tips</Trans>
        </h2>
        <p className="text-sm text-muted-foreground">
          <Trans>
            Eggs from Pterodactyl or Pelican import as they are. The preview shows what Halvo
            rewrites before anything is saved.
          </Trans>
        </p>
        <p className="text-sm text-muted-foreground">
          <Trans>
            The Halvo egg index is signed. Eggs from other sources are marked as unsigned; check
            them in the preview.
          </Trans>
        </p>
      </section>
    </aside>
  );
}

/** The loading placeholder: the strip, one group of cards and the rail, so nothing jumps. */
function OverviewSkeleton() {
  return (
    <div
      aria-hidden="true"
      className="grid max-w-[90rem] min-w-0 gap-5 xl:grid-cols-[minmax(0,1fr)_19rem] xl:items-start"
    >
      <div className="flex min-w-0 flex-col gap-5">
        <div className="grid grid-cols-2 gap-x-6 gap-y-4 rounded-xl border bg-card px-4 py-4 sm:flex sm:gap-x-10 sm:px-[23px]">
          {["a", "b", "c", "d"].map((key) => (
            <div key={key} className="flex flex-col gap-2">
              <Skeleton className="h-3 w-20" />
              <Skeleton className="h-6 w-10" />
            </div>
          ))}
        </div>
        <div className="@container flex flex-col gap-3">
          <Skeleton className="h-5 w-36" />
          <div className={gridClass}>
            {["a", "b", "c"].map((key) => (
              <div key={key} className="flex flex-col gap-3 rounded-xl border bg-card p-4">
                <Skeleton className="h-4 w-40 max-w-full" />
                <Skeleton className="h-3 w-24" />
                <div className="border-t pt-3">
                  <Skeleton className="h-4 w-44 max-w-full" />
                </div>
              </div>
            ))}
          </div>
        </div>
      </div>
      <div className="hidden flex-col gap-3 rounded-xl border bg-card px-[23px] py-5 xl:flex">
        <Skeleton className="h-5 w-32" />
        <Skeleton className="h-8 w-full" />
        <Skeleton className="h-8 w-full" />
        <Skeleton className="h-8 w-full" />
      </div>
    </div>
  );
}
