// TASK-0595 AC-02: the update marker of an egg, and updating several eggs from
// their source at once (applyEggUpdates). The panel handles every egg on its
// own, so the result is one line per egg. Nothing of it shows until the panel
// reports `update_available`, which it sets once its update check has run.
import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleArrowUpIcon, XIcon } from "lucide-react";
import {
  type CSSProperties,
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { eggKeys } from "@/features/eggs/egg-queries";
import { RefreshEggButton } from "@/features/eggs/egg-refresh-button";
import { checkboxClass } from "@/features/eggs/form-fields";
import { Pill, type Tone } from "@/features/resources/resource-ui";
import { useFocusTarget } from "@/lib/action-focus";
import { ApiError, api, type EggSummary, type Schemas, unwrap } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { cn } from "@/lib/utils";

/**
 * The contract takes 50 eggs per request, but the panel handles them one after
 * another: one source may take 20 s to answer and the panel ends a request
 * after 30 s. Only a request with a single egg is sure to get its answer, and
 * it gives a result per egg while the rest still runs.
 */
const EGGS_PER_REQUEST = 1;

type UpdateItem = Schemas["EggBulkUpdateItem"];

/**
 * One egg of a run. `unknown`: its request got no answer, so the panel may have
 * saved it. `not_started`: the run ended before it.
 */
interface EggResult {
  id: string;
  name: string;
  item: UpdateItem | "unknown" | "not_started";
}

interface Run {
  results: readonly EggResult[];
  /** Why the run ended early. */
  failure?: string;
}

function outcomeOf(result: EggResult): UpdateItem["outcome"] | "unknown" | "not_started" {
  return typeof result.item === "string" ? result.item : result.item.outcome;
}

/** The panel refused the request before it looked at an egg. */
function isRefusal(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    (error.status < 500 || error.code === "not_implemented" || error.code === "feature_unavailable")
  );
}

/**
 * Whether a request of a run is still open, also one of a page that was left: it
 * lives in the query client, so the page can find it when it comes back.
 */
function isUpdateOpen(queryClient: QueryClient): boolean {
  return queryClient.isMutating({ mutationKey: eggKeys.updates(), exact: true }) > 0;
}

function sendUpdate(queryClient: QueryClient, eggIds: string[]) {
  return queryClient
    .getMutationCache()
    .build(queryClient, {
      mutationKey: eggKeys.updates(),
      mutationFn: (egg_ids: string[]) =>
        unwrap(api.POST("/api/application/egg-updates", { body: { egg_ids } })),
      // Offline it fails at once instead of waiting for the network.
      networkMode: "always",
      retry: false,
    })
    .execute(eggIds);
}

/**
 * Updates the eggs request by request; `onProgress` gets the results so far.
 * A request that fails ends the run, and so does `stopped`.
 */
async function runUpdates(
  eggs: readonly EggSummary[],
  options: {
    send: (eggIds: string[]) => ReturnType<typeof sendUpdate>;
    text: (error: unknown) => string;
    stopped: () => boolean;
    onProgress: (results: readonly EggResult[]) => void;
  },
): Promise<Run> {
  const results: EggResult[] = [];
  const rest = (from: number): EggResult[] =>
    eggs.slice(from).map(({ id, name }) => ({ id, name, item: "not_started" }));
  for (let start = 0; start < eggs.length; start += EGGS_PER_REQUEST) {
    if (options.stopped()) return { results: [...results, ...rest(start)] };
    const batch = eggs.slice(start, start + EGGS_PER_REQUEST);
    try {
      const answer = await options.send(batch.map((egg) => egg.id));
      for (const { id, name } of batch) {
        const item = answer.results.find((entry) => entry.egg_id === id);
        results.push({ id, name, item: item ?? "unknown" });
      }
      options.onProgress([...results]);
    } catch (error) {
      const open = isRefusal(error)
        ? rest(start)
        : [
            ...batch.map(({ id, name }): EggResult => ({ id, name, item: "unknown" })),
            ...rest(start + batch.length),
          ];
      return { results: [...results, ...open], failure: options.text(error) };
    }
  }
  return { results };
}

/** The marker in lists and on the egg page; absent or false shows nothing. */
export function UpdateBadge({ available }: { available: boolean | undefined }) {
  if (available !== true) return null;
  return (
    <Badge tone="info" data-egg-update="">
      <CircleArrowUpIcon aria-hidden="true" />
      <Trans>Update available</Trans>
    </Badge>
  );
}

const SelectionContext = createContext<
  { selected: ReadonlySet<string>; toggle: (id: string, on: boolean) => void } | undefined
>(undefined);

/** The checkbox of a row; it stands above the row's stretched link. */
export function EggUpdateCheckbox({ egg }: { egg: EggSummary }) {
  const { t } = useLingui();
  const selection = useContext(SelectionContext);
  if (selection === undefined) return null;
  // Eggs without an update keep the space, so the names stay in line.
  if (egg.update_available !== true) return <span aria-hidden="true" className="size-4 shrink-0" />;
  return (
    <label className="relative z-10 -m-2 flex shrink-0 cursor-pointer p-2 pt-3.5">
      <input
        type="checkbox"
        className={checkboxClass}
        checked={selection.selected.has(egg.id)}
        onChange={(event) => selection.toggle(egg.id, event.currentTarget.checked)}
        aria-label={t`Select ${egg.name} for the update`}
      />
    </label>
  );
}

/** Around the egg lists: the notice, the selection with its bar, and the results. */
export function EggUpdates({
  eggs,
  more,
  children,
}: {
  eggs: readonly EggSummary[];
  /** Further pages are not loaded, so they are not counted here. */
  more: boolean;
  children: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [confirming, setConfirming] = useState(false);
  // What the dialog is about. The list below loads again while it is open, so the
  // selection of that moment is kept.
  const [batch, setBatch] = useState<readonly EggSummary[]>([]);
  const [done, setDone] = useState<number | undefined>(undefined);
  const [stopping, setStopping] = useState(false);
  const stopRef = useRef(false);
  const leftRef = useRef(false);
  useEffect(() => {
    leftRef.current = false;
    // Nobody would see the results, so the run ends after the request that is open.
    return () => {
      leftRef.current = true;
    };
  }, []);
  const ranRef = useRef(false);
  const [run, setRun] = useState<Run | undefined>(undefined);
  const [status, setStatus] = useState("");
  // WCAG 2.2 SC 2.4.11: rows reached with Tab scroll clear of the sticky bar
  // (measured, it wraps on phones), as in the list of ports.
  const [barSpace, setBarSpace] = useState(0);
  const barObserver = useRef<ResizeObserver | null>(null);
  const barRef = useCallback((element: HTMLDivElement | null) => {
    barObserver.current?.disconnect();
    barObserver.current = null;
    if (element === null) {
      setBarSpace(0);
      return;
    }
    const measure = () => setBarSpace(Math.ceil(element.getBoundingClientRect().height) + 24);
    measure();
    if (typeof ResizeObserver !== "undefined") {
      barObserver.current = new ResizeObserver(measure);
      barObserver.current.observe(element);
    }
  }, []);
  const selectAllRef = useRef<HTMLButtonElement>(null);
  const updateRef = useRef<HTMLButtonElement>(null);
  const resultsRef = useRef<HTMLHeadingElement>(null);
  // After a run the results take the focus; after a cancel, the button of the bar.
  const finalFocus = useFocusTarget(() =>
    ranRef.current ? resultsRef.current : updateRef.current,
  );

  const updatable = eggs.filter((egg) => egg.update_available === true);
  const chosen = updatable.filter((egg) => selected.has(egg.id));
  const count = chosen.length;
  const available = updatable.length;

  function toggle(id: string, on: boolean) {
    setSelected((current) => {
      const next = new Set(current);
      if (on) next.add(id);
      else next.delete(id);
      return next;
    });
  }

  function ask() {
    setBatch(chosen);
    setDone(undefined);
    ranRef.current = false;
    setConfirming(true);
  }

  async function update(): Promise<string | undefined> {
    if (isUpdateOpen(queryClient)) {
      return t`Another update is still running. Try again in a moment.`;
    }
    stopRef.current = false;
    setStopping(false);
    setDone(0);
    const next = await runUpdates(batch, {
      send: (eggIds) => sendUpdate(queryClient, eggIds),
      text: (error) => failureText(i18n, error, t`The connection failed.`),
      stopped: () => stopRef.current || leftRef.current,
      onProgress: (results) => {
        setDone(results.length);
        setRun({ results });
      },
    });
    setDone(undefined);
    const started = next.results.filter((result) => result.item !== "not_started");
    // Nothing ran: the dialog shows the reason and can try again.
    if (started.length === 0 && next.failure !== undefined) return next.failure;
    ranRef.current = true;
    setRun(next);
    // What is still open stays selected; an egg without an update drops out by itself.
    setSelected(
      new Set(next.results.filter((result) => typeof result.item === "string").map(({ id }) => id)),
    );
    const updated = next.results.filter((result) => outcomeOf(result) === "updated").length;
    setStatus(
      t`The update has finished. ${updated} of ${plural(next.results.length, {
        one: "# egg was",
        other: "# eggs were",
      })} updated.`,
    );
    // Also after a failure: the panel may have saved an egg whose answer was lost.
    void queryClient.invalidateQueries({ queryKey: eggKeys.all });
    return undefined;
  }

  return (
    <SelectionContext value={available > 0 ? { selected, toggle } : undefined}>
      <p role="status" className="sr-only">
        {status}
      </p>
      {run !== undefined && <UpdateResults run={run} headingRef={resultsRef} />}
      {available > 0 && (
        <Callout
          data-egg-updates=""
          icon={<CircleArrowUpIcon aria-hidden="true" />}
          title={t`${plural(available, {
            one: "An update is available for # egg",
            other: "Updates are available for # eggs",
          })}`}
          description={
            more ? (
              <Trans>
                Select the eggs you want to update. This counts the loaded eggs; load more for the
                rest.
              </Trans>
            ) : (
              <Trans>Select the eggs you want to update.</Trans>
            )
          }
          actions={
            <Button
              ref={selectAllRef}
              variant="outline"
              // Not `disabled`: that would drop the keyboard focus on the press.
              aria-disabled={count === available}
              onClick={() => {
                setSelected(new Set(updatable.map((egg) => egg.id)));
              }}
            >
              <Trans>Select all with an update</Trans>
            </Button>
          }
        />
      )}
      <div
        className="flex min-w-0 flex-col gap-5 [&_:is(a,button,input,select,[tabindex])]:scroll-mb-(--bulk-bar-space)"
        style={{ "--bulk-bar-space": `${barSpace}px` } as CSSProperties}
      >
        {children}
      </div>
      {count > 0 && (
        <div
          ref={barRef}
          data-bulk-bar=""
          className="sticky bottom-4 z-20 flex flex-wrap items-center gap-x-4 gap-y-2 rounded-xl border border-border-strong bg-popover px-4 py-3 shadow-lg"
        >
          <p className="text-sm font-medium">
            {t`${plural(count, { one: "# egg selected", other: "# eggs selected" })}`}
          </p>
          <div className="ms-auto flex flex-wrap gap-2">
            <Button
              variant="ghost"
              onClick={() => {
                setSelected(new Set());
                // The bar goes away with its buttons; the notice stays.
                requestAnimationFrame(() => selectAllRef.current?.focus());
              }}
            >
              <XIcon aria-hidden="true" />
              <Trans>Clear selection</Trans>
            </Button>
            <Button ref={updateRef} onClick={ask}>
              <CircleArrowUpIcon aria-hidden="true" />
              {t`${plural(count, { one: "Update # egg", other: "Update # eggs" })}`}
            </Button>
          </div>
        </div>
      )}
      {/* Outside the bar, which goes away with the selection while this closes. */}
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        finalFocus={finalFocus}
        title={t`${plural(batch.length, { one: "Update # egg?", other: "Update # eggs?" })}`}
        description={
          <Trans>
            Halvo fetches the source of each egg and saves its new version. Your own changes to
            these eggs are replaced. An egg stays as it is if the update has errors, if it needs its
            parent egg again, or if it would change the startup mode or the file system of the
            installer; you can review it afterwards.
          </Trans>
        }
        confirmLabel={t`Update`}
        pendingLabel={t`Updating…`}
        onConfirm={update}
      >
        {done !== undefined && batch.length > 1 && (
          <p className="text-sm text-muted-foreground">
            <Trans>The update stops after the current egg if you leave the page.</Trans>
          </p>
        )}
        {done !== undefined && (
          <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-2">
            <p
              role="status"
              className="text-sm font-medium tabular-nums"
              data-egg-update-progress=""
            >
              {t`${done} of ${plural(batch.length, { one: "# egg", other: "# eggs" })} done`}
            </p>
            {batch.length > 1 && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                aria-disabled={stopping}
                onClick={() => {
                  stopRef.current = true;
                  setStopping(true);
                }}
              >
                {stopping ? <Trans>Stopping…</Trans> : <Trans>Stop after this egg</Trans>}
              </Button>
            )}
          </div>
        )}
      </ConfirmDialog>
    </SelectionContext>
  );
}

const ORDER: Record<ReturnType<typeof outcomeOf>, number> = {
  needs_review: 0,
  failed: 1,
  unknown: 2,
  not_started: 3,
  updated: 4,
  unchanged: 5,
};

function UpdateResults({
  run,
  headingRef,
}: {
  run: Run;
  headingRef: RefObject<HTMLHeadingElement | null>;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const errorText = useUpdateErrorText();
  const { results, failure } = run;
  const number = (outcome: UpdateItem["outcome"]) =>
    results.filter((result) => outcomeOf(result) === outcome).length;
  const updated = number("updated");
  const unchanged = number("unchanged");
  const review = number("needs_review");
  const failed = results.length - updated - unchanged - review;
  const lost = results.some((result) => result.item === "unknown");

  function view({ item }: EggResult): { tone: Tone; label: string; detail?: string } {
    if (item === "unknown") {
      return {
        tone: "bad",
        label: t`No result`,
        detail: t`Check the version of this egg before you try again.`,
      };
    }
    if (item === "not_started") {
      return { tone: "neutral", label: t`Not started`, detail: t`The egg is unchanged.` };
    }
    switch (item.outcome) {
      case "updated":
        return {
          tone: "good",
          label: item.version !== null ? t`Updated to version ${item.version}` : t`Updated`,
        };
      case "unchanged":
        return { tone: "neutral", label: t`Already up to date` };
      case "needs_review":
        return {
          tone: "warn",
          label: t`Needs a review`,
          detail: t`The update has errors, needs the parent of this egg, or changes the startup mode or the file system of the installer. Nothing was saved.`,
        };
      case "failed":
        return { tone: "bad", label: t`Not updated`, detail: errorText(item.error_code) };
    }
  }

  // What needs a decision comes first; otherwise the order of the request.
  const sorted = results.toSorted((a, b) => ORDER[outcomeOf(a)] - ORDER[outcomeOf(b)]);
  return (
    <section
      aria-labelledby={headingId}
      data-egg-update-results=""
      className="flex min-w-0 flex-col gap-3 rounded-xl border bg-card px-4 py-4 sm:px-[23px]"
    >
      <div className="flex min-w-0 flex-col gap-1">
        <h2
          id={headingId}
          ref={headingRef}
          tabIndex={-1}
          className={cn("text-section", headingFocusClass)}
        >
          <Trans>Results of the update</Trans>
        </h2>
        <p className="text-sm text-muted-foreground" data-egg-update-summary="">
          {t`${updated} updated, ${unchanged} already up to date, ${review} to review, ${failed} not updated.`}
        </p>
        {failure !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}{" "}
            {lost ? (
              <Trans>The update stopped. Eggs without a result may already be updated.</Trans>
            ) : (
              <Trans>The update stopped.</Trans>
            )}
          </p>
        )}
      </div>
      <ul aria-labelledby={headingId} className="flex min-w-0 flex-col divide-y">
        {sorted.map((result) => {
          const { tone, label, detail } = view(result);
          const name = result.name;
          return (
            <li
              key={result.id}
              data-egg-result={outcomeOf(result)}
              className="flex min-w-0 flex-wrap items-start justify-between gap-x-4 gap-y-2 py-3 last:pb-0"
            >
              <div className="flex min-w-0 flex-1 basis-60 flex-col gap-1">
                <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
                  <Link
                    to="/admin/eggs/$eggId"
                    params={{ eggId: result.id }}
                    className="min-w-0 rounded-sm font-medium break-words underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid"
                  >
                    {name}
                  </Link>
                  <Pill tone={tone}>{label}</Pill>
                </div>
                {detail !== undefined && (
                  <p className="text-sm break-words text-muted-foreground">{detail}</p>
                )}
              </div>
              {outcomeOf(result) === "needs_review" && (
                <RefreshEggButton eggId={result.id} label={t`Review update: ${name}`}>
                  <Trans>Review update</Trans>
                </RefreshEggButton>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/** The reasons applyEggUpdates names for one egg; the catalog texts speak of servers. */
function useUpdateErrorText(): (code: string | null) => string {
  const { t } = useLingui();
  return (code) => {
    switch (code) {
      case "egg_fetch_failed":
        return t`The source could not be downloaded. The egg is unchanged.`;
      case "egg_source_invalid":
        return t`The source is not an egg that can be imported. The egg is unchanged.`;
      case "egg_update_incompatible":
        return t`The update would make existing servers of this egg invalid. The egg is unchanged.`;
      case "server_busy":
        return t`A server of this egg is busy. Try again later; the egg is unchanged.`;
      case "conflict":
        return t`Someone else changed the egg in the meantime. The update was not saved.`;
      case "not_found":
        return t`The egg no longer exists.`;
      case "validation_failed":
        return t`The egg has no source URL.`;
      default:
        return t`The egg could not be updated and is unchanged.`;
    }
  };
}
