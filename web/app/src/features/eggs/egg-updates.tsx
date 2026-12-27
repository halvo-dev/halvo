// TASK-0595 AC-02: the update marker of an egg, and updating several eggs from
// their source at once (applyEggUpdates). The panel handles every egg on its
// own, so the result is one line per egg. Nothing of it shows until the panel
// reports `update_available`, which it sets once its update check has run.
import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleArrowUpIcon, XIcon } from "lucide-react";
import {
  type CSSProperties,
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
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
import { api, type EggSummary, type Schemas, unwrap } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { cn } from "@/lib/utils";

/** EggBulkUpdateRequest.egg_ids takes at most this many. */
export const EGGS_PER_REQUEST = 50;

type UpdateItem = Schemas["EggBulkUpdateItem"];

/** One egg of a run; without an item the request that held it failed. */
interface EggResult {
  id: string;
  name: string;
  item: UpdateItem | undefined;
  /** Why there is no item. */
  failure?: string;
}

/**
 * Sends the eggs in requests of at most 50. A request that fails ends the run:
 * the eggs before it have their results, the rest is listed without one.
 */
async function runUpdates(
  eggs: readonly EggSummary[],
  text: (error: unknown) => string,
): Promise<{ done: EggResult[]; failure?: string }> {
  const done: EggResult[] = [];
  for (let start = 0; start < eggs.length; start += EGGS_PER_REQUEST) {
    const batch = eggs.slice(start, start + EGGS_PER_REQUEST);
    try {
      const { results } = await unwrap(
        api.POST("/api/application/egg-updates", {
          body: { egg_ids: batch.map((egg) => egg.id) },
        }),
      );
      for (const { id, name } of batch) {
        done.push({ id, name, item: results.find((item) => item.egg_id === id) });
      }
    } catch (error) {
      const failure = text(error);
      if (done.length === 0) return { done, failure };
      for (const { id, name } of eggs.slice(start)) {
        done.push({ id, name, item: undefined, failure });
      }
      return { done, failure };
    }
  }
  return { done };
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
  const [results, setResults] = useState<readonly EggResult[] | undefined>(undefined);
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
  // After a run the bar is gone: the results take the focus. After a cancel, its button.
  const finalFocus = useFocusTarget(() => updateRef.current ?? resultsRef.current);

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

  async function update(): Promise<string | undefined> {
    const { done, failure } = await runUpdates(chosen, (error) =>
      failureText(i18n, error, t`The connection failed.`),
    );
    // Nothing ran yet: the dialog shows the reason and can try again.
    if (done.length === 0) return failure;
    const updated = done.filter((result) => result.item?.outcome === "updated").length;
    setResults(done);
    setSelected(new Set());
    setStatus(t`The update has finished. ${updated} of ${done.length} eggs were updated.`);
    await queryClient.invalidateQueries({ queryKey: eggKeys.all });
    return undefined;
  }

  return (
    <SelectionContext value={available > 0 ? { selected, toggle } : undefined}>
      <p role="status" className="sr-only">
        {status}
      </p>
      {results !== undefined && <UpdateResults results={results} headingRef={resultsRef} />}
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
          <div className="ml-auto flex flex-wrap gap-2">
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
            <Button ref={updateRef} onClick={() => setConfirming(true)}>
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
        title={t`${plural(count, { one: "Update # egg?", other: "Update # eggs?" })}`}
        description={
          <Trans>
            Halvo fetches the source of each egg and saves its new version. Your own changes to
            these eggs are replaced. An egg stays as it is if the update has errors or would change
            the startup mode or the file system of the installer; you can review it afterwards.
          </Trans>
        }
        confirmLabel={t`Update`}
        pendingLabel={t`Updating…`}
        onConfirm={update}
      />
    </SelectionContext>
  );
}

const ORDER: Record<UpdateItem["outcome"], number> = {
  needs_review: 0,
  failed: 1,
  updated: 2,
  unchanged: 3,
};

function UpdateResults({
  results,
  headingRef,
}: {
  results: readonly EggResult[];
  headingRef: RefObject<HTMLHeadingElement | null>;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const errorText = useUpdateErrorText();
  const number = (outcome: UpdateItem["outcome"]) =>
    results.filter((result) => result.item?.outcome === outcome).length;
  const updated = number("updated");
  const unchanged = number("unchanged");
  const review = number("needs_review");
  const failed = results.length - updated - unchanged - review;

  function view(result: EggResult): { tone: Tone; label: string; detail?: string } {
    const item = result.item;
    switch (item?.outcome) {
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
          detail: t`The update has errors, or it changes the startup mode or the file system of the installer. Nothing was saved.`,
        };
      case "failed":
        return { tone: "bad", label: t`Not updated`, detail: errorText(item.error_code) };
      default:
        return {
          tone: "bad",
          label: t`No result`,
          detail:
            `${result.failure ?? ""} ${t`Check the version of this egg before you try again.`}`.trim(),
        };
    }
  }

  // What needs a decision comes first; otherwise the order of the request.
  const sorted = results.toSorted(
    (a, b) => ORDER[a.item?.outcome ?? "failed"] - ORDER[b.item?.outcome ?? "failed"],
  );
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
      </div>
      <ul aria-labelledby={headingId} className="flex min-w-0 flex-col divide-y">
        {sorted.map((result) => {
          const { tone, label, detail } = view(result);
          const name = result.name;
          return (
            <li
              key={result.id}
              data-egg-result={result.item?.outcome ?? "no_result"}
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
              {result.item?.outcome === "needs_review" && (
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
