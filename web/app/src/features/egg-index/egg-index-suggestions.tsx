// TASK-0279 AC-02: "Popular in the egg index" on the eggs page while an
// instance has few eggs. It suggests eggs of the configured index (the
// existing egg-index API, first page, signed entries first) that are not
// installed yet, by name. "Import" leads into the SPEC-0002 preview like the
// egg index page (D24: nothing installs without it). When the index cannot be
// reached the row is replaced by one quiet line; the eggs page stays usable.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  ArrowRightIcon,
  BoxIcon,
  CloudOffIcon,
  ShieldAlertIcon,
  ShieldCheckIcon,
} from "lucide-react";
import { useId } from "react";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { isForbidden } from "@/features/admin/admin-ui";
import {
  eggIndexSourcesQueryOptions,
  indexEggsQueryOptions,
  useIndexEggImport,
} from "@/features/egg-index/egg-index";
import { Pill } from "@/features/resources/resource-ui";
import type { EggIndexSource, IndexEgg } from "@/lib/api";

/** At most this many suggestions; one row of cards on a wide screen. */
export const SUGGESTION_COUNT = 3;

/** Index states whose eggs are listed (the last accepted index stays listed). */
const LISTING_STATES = new Set(["signed", "unsigned", "expired"]);

/**
 * The suggestions: index eggs whose name is not installed yet, signed ones
 * first, each name once, in the index's order otherwise.
 */
export function pickSuggestions(
  indexEggs: readonly IndexEgg[],
  installedNames: readonly string[],
  count = SUGGESTION_COUNT,
): IndexEgg[] {
  const taken = new Set(installedNames.map((name) => name.trim().toLowerCase()));
  const picked: IndexEgg[] = [];
  const ordered = [
    ...indexEggs.filter((egg) => egg.signed),
    ...indexEggs.filter((egg) => !egg.signed),
  ];
  for (const egg of ordered) {
    const key = egg.name.trim().toLowerCase();
    if (taken.has(key)) continue;
    taken.add(key);
    picked.push(egg);
    if (picked.length === count) break;
  }
  return picked;
}

/** Whether no enabled source can list eggs (never fetched, unreachable or invalid). */
export function indexUnreachable(sources: readonly EggIndexSource[]): boolean {
  const enabled = sources.filter((source) => source.enabled);
  return enabled.length > 0 && !enabled.some((source) => LISTING_STATES.has(source.state.state));
}

export function EggIndexSuggestions({ installedNames }: { installedNames: readonly string[] }) {
  const { t } = useLingui();
  const headingId = useId();
  const navigate = useNavigate();
  const sources = useQuery(eggIndexSourcesQueryOptions);
  const eggs = useInfiniteQuery(indexEggsQueryOptions(""));
  const { importing, failure, importEgg } = useIndexEggImport(async (_egg, previewId) => {
    await navigate({ to: "/admin/eggs/import", search: { preview: previewId } });
  });

  if (
    (sources.isError && isForbidden(sources.error)) ||
    (eggs.isError && isForbidden(eggs.error))
  ) {
    return null;
  }

  const listed = eggs.data?.pages[0]?.data ?? [];
  const unreachable =
    eggs.isError ||
    (sources.isSuccess && listed.length === 0 && indexUnreachable(sources.data.data));
  if (unreachable) {
    return (
      <p
        data-suggestions="unreachable"
        className="flex items-start gap-2 text-sm break-words text-muted-foreground"
      >
        <CloudOffIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        <span>
          <Trans>
            Suggestions from the egg index are not available: the index cannot be reached right now.
            You can still import an egg file.
          </Trans>
        </span>
      </p>
    );
  }

  const pending = eggs.isPending || sources.isPending;
  const picked = pending ? [] : pickSuggestions(listed, installedNames);
  if (!pending && picked.length === 0) return null;

  return (
    <section aria-labelledby={headingId} data-suggestions="index" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h2 id={headingId} className="text-section break-words">
            <Trans>Popular in the egg index</Trans>
          </h2>
          <p className="max-w-prose text-sm text-muted-foreground">
            <Trans>
              Ready-made templates. Import opens a preview; nothing is added before you confirm it.
            </Trans>
          </p>
        </div>
        <Link
          to="/admin/egg-index"
          className="group/link inline-flex items-center gap-1 rounded-sm py-0.5 text-sm font-medium pointer-coarse:py-3 text-primary hover:underline hover:underline-offset-4"
        >
          <Trans>All eggs in the index</Trans>
          <ArrowRightIcon
            aria-hidden="true"
            className="size-3.5 transition-transform group-hover/link:translate-x-0.5 rtl:group-hover/link:-translate-x-0.5 motion-reduce:transition-none"
          />
        </Link>
      </div>
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      {pending ? (
        <div aria-busy="true" className="@container">
          <p role="status" className="sr-only">
            {t`Loading suggestions from the egg index…`}
          </p>
          <ul aria-hidden="true" className="grid gap-5 @2xl:grid-cols-2 @5xl:grid-cols-3">
            {Array.from({ length: SUGGESTION_COUNT }, (_, index) => `s-${index}`).map((key) => (
              <li
                key={key}
                className="flex flex-col gap-2.5 rounded-xl border border-dashed border-border-strong bg-subtle px-4 py-4 sm:px-[23px] sm:py-5"
              >
                <Skeleton className="h-4 w-32" />
                <Skeleton className="h-3 w-full max-w-60" />
                <Skeleton className="mt-1 h-8 w-24" />
              </li>
            ))}
          </ul>
        </div>
      ) : (
        <div className="@container">
          <ul aria-labelledby={headingId} className="grid gap-5 @2xl:grid-cols-2 @5xl:grid-cols-3">
            {picked.map((egg) => (
              <SuggestionCard
                key={`${egg.source_id}/${egg.id}`}
                egg={egg}
                importing={importing === egg.id}
                busy={importing !== undefined}
                onImport={() => void importEgg(egg)}
              />
            ))}
          </ul>
        </div>
      )}
    </section>
  );
}

function SuggestionCard({
  egg,
  importing,
  busy,
  onImport,
}: {
  egg: IndexEgg;
  importing: boolean;
  busy: boolean;
  onImport: () => void;
}) {
  const { t } = useLingui();
  // D24: the description is plain text; the card shows its first line.
  const firstLine = egg.description.split("\n")[0]?.trim() ?? "";
  return (
    <li className="flex min-w-0" data-suggestion={egg.id}>
      <article className="flex min-w-0 flex-1 flex-col gap-3 rounded-xl border border-dashed border-border-strong bg-subtle px-4 py-4 sm:px-[23px] sm:py-5">
        <header className="flex min-w-0 items-start gap-3">
          <span
            aria-hidden="true"
            className="mt-0.5 grid size-[34px] shrink-0 place-items-center rounded-lg bg-primary/10 text-primary"
          >
            <BoxIcon className="size-4" />
          </span>
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <h3 className="font-semibold break-words hyphens-manual">{egg.name}</h3>
            <p className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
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
              <span translate="no" className="font-mono break-all">
                {egg.format}
              </span>
            </p>
          </div>
        </header>
        {firstLine !== "" && (
          <p className="text-sm break-words text-muted-foreground">{firstLine}</p>
        )}
        <div className="mt-auto">
          <Button
            variant="outline"
            aria-busy={busy}
            aria-disabled={busy}
            aria-label={t`Import ${egg.name}`}
            onClick={onImport}
          >
            {importing ? t`Fetching…` : t`Import`}
          </Button>
        </div>
      </article>
    </li>
  );
}
