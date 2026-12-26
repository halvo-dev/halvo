// TASK-0293 (page audit P-10): the summary column of /admin/servers/new. It
// shows what the chosen node has left after this server (memory, disk and
// free ports against what the node allows, as on the node page), what the
// chosen egg brings (description, number of variables) and the limits the
// server gets. The create button lives here. Bars repeat the numbers next to
// them and are hidden from assistive technology (the app's Meter pattern).
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { Skeleton } from "@/components/ui/skeleton";
import {
  formatNumber,
  formatPercent,
  mibToBytes,
  share,
} from "@/features/resources/resource-model";
import { Meter } from "@/features/servers/server-usage";
import type { EggDefinition, Node } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import { cn } from "@/lib/utils";

/** The live values of the form the summary reflects (NaN for an unreadable field). */
export interface CreateServerDraft {
  memoryMib: number;
  diskMib: number;
  cpuPercent: number;
  unlimitedDisk: boolean;
  unlimitedCpu: boolean;
  backupLimit: number;
  databaseLimit: number;
}

export type SummaryNode =
  | { kind: "deploy" }
  | { kind: "none" }
  | { kind: "forbidden" }
  | { kind: "loading" }
  | { kind: "error" }
  | { kind: "ready"; node: Node };

export interface SummaryPorts {
  /** Free host ports before this server, or undefined when unknown. */
  free: number | undefined;
  /** Whether this server takes one (automatic or a chosen port). */
  takesOne: boolean;
}

function CapacityRow({
  term,
  after,
  allowed,
  format,
}: {
  term: string;
  /** Allocated on the node once this server exists. */
  after: number;
  /** What the node allows, or null without a limit. */
  allowed: number | null;
  format: (value: number) => string;
}) {
  const { t } = useLingui();
  const over = allowed !== null && after > allowed;
  const free = allowed !== null ? Math.max(0, allowed - after) : undefined;
  return (
    <div
      className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-3 gap-y-1.5"
      data-capacity={term}
    >
      <dt className="text-sm font-medium">{term}</dt>
      <dd
        className={cn(
          "min-w-0 text-right text-sm tabular-nums",
          over ? "font-medium text-destructive" : "text-muted-foreground",
        )}
      >
        {allowed === null
          ? t`No limit on the node`
          : over
            ? t`${format(after - allowed)} over the limit`
            : t`${format(free ?? 0)} free`}
      </dd>
      <dd aria-hidden="true" className="col-span-2">
        <Meter
          value={allowed !== null ? share(after, allowed) : undefined}
          className="h-1.5 w-full"
        />
      </dd>
      <dd className="col-span-2 text-xs text-muted-foreground tabular-nums">
        {allowed !== null
          ? t`${format(after)} of ${format(allowed)} allocated after creation`
          : t`${format(after)} allocated after creation`}
      </dd>
    </div>
  );
}

function Limit({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 items-baseline justify-between gap-3">
      <dt className="text-sm text-muted-foreground">{term}</dt>
      <dd className="min-w-0 text-right text-sm break-words tabular-nums">{children}</dd>
    </div>
  );
}

export function CreateServerSummary({
  node,
  ports,
  draft,
  egg,
  eggLoading,
  actions,
}: {
  node: SummaryNode;
  ports: SummaryPorts;
  draft: CreateServerDraft;
  egg: EggDefinition | undefined;
  eggLoading: boolean;
  actions: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  const mib = (value: number) => formatBytes(mibToBytes(value), i18n.locale);
  const valid = (value: number) => Number.isFinite(value) && value >= 0;
  const amount = (value: number, format: (value: number) => string) =>
    valid(value) ? format(value) : "–";
  const count = (value: number) =>
    !valid(value) ? "–" : value === 0 ? t`Off` : formatNumber(value, i18n.locale);
  const newMemory = valid(draft.memoryMib) ? draft.memoryMib : 0;
  const newDisk = draft.unlimitedDisk || !valid(draft.diskMib) ? 0 : mibToBytes(draft.diskMib);

  let capacity: ReactNode;
  switch (node.kind) {
    case "deploy":
      capacity = (
        <p className="text-sm text-muted-foreground">
          <Trans>The panel picks a node with matching tags when the server is created.</Trans>
        </p>
      );
      break;
    case "none":
      capacity = (
        <p className="text-sm text-muted-foreground">
          <Trans>Select a node to see what it has left after this server.</Trans>
        </p>
      );
      break;
    case "forbidden":
      capacity = (
        <p className="text-sm text-muted-foreground">
          <Trans>The free capacity of nodes is shown with permission to manage nodes.</Trans>
        </p>
      );
      break;
    case "loading":
      capacity = (
        <div className="flex flex-col gap-3">
          <p role="status" className="sr-only">
            {t`Loading the node's capacity…`}
          </p>
          <Skeleton className="h-9 w-full" />
          <Skeleton className="h-9 w-full" />
        </div>
      );
      break;
    case "error":
      capacity = (
        <p className="text-sm text-destructive">
          <Trans>The node's capacity could not be loaded.</Trans>
        </p>
      );
      break;
    case "ready": {
      const allocation = node.node.allocation;
      capacity =
        allocation === null || allocation === undefined ? (
          <p className="text-sm text-muted-foreground">
            <Trans>Unknown until the node's daemon connects.</Trans>
          </p>
        ) : (
          <dl className="flex flex-col gap-4">
            <CapacityRow
              term={t`Memory`}
              after={allocation.memory_allocated_mib + newMemory}
              allowed={allocation.memory_allowed_mib}
              format={mib}
            />
            <CapacityRow
              term={t`Disk`}
              after={allocation.disk_allocated_bytes + newDisk}
              allowed={allocation.disk_allowed_bytes}
              format={bytes}
            />
            {ports.free !== undefined && (
              <div className="flex min-w-0 items-baseline justify-between gap-3">
                <dt className="text-sm font-medium">{t`Free ports`}</dt>
                <dd className="text-sm text-muted-foreground tabular-nums">
                  <Plural
                    value={Math.max(0, ports.free - (ports.takesOne ? 1 : 0))}
                    one="# left after creation"
                    other="# left after creation"
                  />
                </dd>
              </div>
            )}
          </dl>
        );
      break;
    }
  }

  return (
    <aside
      aria-labelledby="create-server-summary-title"
      // From 1280 px one sticky panel beside the form. Below, the summary is the
      // form's last panel and the actions stay at the bottom of the screen.
      className="max-xl:contents xl:sticky xl:top-[calc(var(--shell-top,3.5rem)+1.5rem)] xl:flex xl:min-w-0 xl:flex-col xl:gap-5 xl:self-start xl:rounded-xl xl:border xl:bg-card xl:px-[1.4375rem] xl:py-5"
      data-create-summary=""
    >
      <div className="flex min-w-0 flex-col gap-5 max-xl:rounded-xl max-xl:border max-xl:bg-card max-xl:p-4 max-xl:sm:px-[1.4375rem] max-xl:sm:py-5">
        <h2 id="create-server-summary-title" className="text-section">
          <Trans>Summary</Trans>
        </h2>
        <div className="flex flex-col gap-3">
          <h3 className="text-xs font-semibold text-muted-foreground">
            <Trans>Node after creation</Trans>
          </h3>
          {capacity}
        </div>
        <div className="flex flex-col gap-2 border-t pt-4">
          <h3 className="text-xs font-semibold text-muted-foreground">
            <Trans>Egg</Trans>
          </h3>
          {egg !== undefined ? (
            <>
              <p className="text-sm font-medium break-words">{egg.name}</p>
              {egg.description.trim() !== "" && (
                <p className="line-clamp-4 text-sm break-words text-muted-foreground">
                  {egg.description}
                </p>
              )}
              <p className="text-sm text-muted-foreground">
                <Plural
                  value={egg.variables.length}
                  _0="No variables"
                  one="# variable"
                  other="# variables"
                />
              </p>
            </>
          ) : eggLoading ? (
            <Skeleton className="h-10 w-full" />
          ) : (
            <p className="text-sm text-muted-foreground">
              <Trans>No egg selected.</Trans>
            </p>
          )}
        </div>
        <div className="flex flex-col gap-2 border-t pt-4">
          <h3 className="text-xs font-semibold text-muted-foreground">
            <Trans>Resulting limits</Trans>
          </h3>
          <dl className="grid min-w-0 grid-cols-1 gap-x-10 gap-y-1.5 sm:max-xl:grid-cols-2 lg:max-xl:grid-cols-3">
            <Limit term={t`RAM`}>{amount(draft.memoryMib, mib)}</Limit>
            <Limit term={t`CPU`}>
              {draft.unlimitedCpu
                ? t`No ceiling`
                : valid(draft.cpuPercent)
                  ? formatPercent(draft.cpuPercent, i18n.locale, 0)
                  : "–"}
            </Limit>
            <Limit term={t`Disk`}>
              {draft.unlimitedDisk ? t`Unlimited` : amount(draft.diskMib, mib)}
            </Limit>
            <Limit term={t`Backups`}>{count(draft.backupLimit)}</Limit>
            <Limit term={t`Databases`}>{count(draft.databaseLimit)}</Limit>
          </dl>
        </div>
      </div>
      <div
        className="flex flex-wrap gap-2 border-t pt-4 max-xl:sticky max-xl:bottom-0 max-xl:z-20 max-xl:bg-background max-xl:py-3 max-sm:[&>*]:flex-1"
        data-create-actions=""
      >
        {actions}
      </div>
    </aside>
  );
}
