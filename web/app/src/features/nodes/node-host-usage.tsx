// TASK-0596 (F2-UI-08): the host's own readings under the charts of the usage
// panel: load average, swap and every disk that holds something of Halvo. From
// the node's newest sample and latest report, in the meters of the rest of the
// app. A fact the node did not send is left out, never shown as 0; a node whose
// daemon sends none of them gets one sentence.
import { useLingui } from "@lingui/react/macro";
import { useSyncExternalStore } from "react";
import { UsageMeter, type UsageValue } from "@/components/ui/usage-meter";
import { Mono } from "@/features/admin/admin-ui";
import { hostReading, type Usage, usagePercent } from "@/features/nodes/node-usage";
import { formatNumber, formatPercent } from "@/features/resources/resource-model";
import type { Node, Schemas } from "@/lib/api";
import { formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { cn } from "@/lib/utils";

export function NodeHostUsage({
  node,
  stats,
  current,
  className,
}: {
  node: Pick<Node, "swap_accounting">;
  stats: Schemas["NodeStats"];
  /** False when the newest sample is old: the values turn quiet. */
  current: boolean;
  className?: string;
}) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const purposeLabel = useDiskPurposeLabel();
  const { load, swap, disks } = hostReading(stats);
  if (load === undefined && swap === undefined && disks === undefined) {
    // Without a sample the panel already says that there is none.
    if (stats.samples.length === 0) return null;
    return (
      <p
        className={cn("text-sm break-words text-muted-foreground", className)}
        data-host-usage="unreported"
      >
        {t`The node's daemon does not report load, swap and single disks yet; it does after an update.`}
      </p>
    );
  }
  const reading = (usage: Usage): UsageValue => {
    const share = usagePercent(usage);
    const percent = formatPercent(share, i18n.locale, 0);
    return {
      value: formatBytes(usage.used, i18n.locale, units),
      limit: `/ ${formatBytes(usage.total, i18n.locale, units)} · ${percent}`,
      share,
    };
  };
  const average = (value: number) => formatNumber(value, i18n.locale, 2);
  // Long mount points and German names wrap instead of being cut, and a value
  // without room beside its name goes under it.
  const meter =
    "flex flex-wrap [&>dt]:overflow-visible [&>dt]:wrap-anywhere [&>dt]:whitespace-normal [&>dd]:ms-auto [&>dd:last-child]:basis-full";
  return (
    <div className={cn("flex min-w-0 flex-col gap-3", className)} data-host-usage="">
      <dl className="grid min-w-0 grid-cols-1 gap-x-8 gap-y-3.5 @2xl:grid-cols-2">
        {load !== undefined && (
          <UsageMeter
            id="load"
            className={meter}
            term={t`Load average`}
            dim={!current}
            usage={{
              value: load.map(average).join(" · "),
              limit: t`(1, 5 and 15 min)`,
              share: undefined,
            }}
          />
        )}
        {swap !== undefined && (
          <UsageMeter
            id="swap"
            className={meter}
            term={t`Swap`}
            metric="memory"
            dim={!current}
            usage={swap.total === 0 ? undefined : reading(swap)}
            empty={<span className="text-muted-foreground">{t`This node has no swap`}</span>}
          />
        )}
        {(disks ?? []).map((disk) => {
          const purposes = disk.purposes.map(purposeLabel).join(", ");
          return (
            <UsageMeter
              key={disk.mount}
              id={`disk:${disk.mount}`}
              className={meter}
              term={
                <>
                  <Mono className="text-[13px] text-foreground">{disk.mount}</Mono>
                  {purposes !== "" && ` · ${purposes}`}
                </>
              }
              metric="disk"
              dim={!current}
              usage={reading(disk)}
            />
          );
        })}
      </dl>
      {node.swap_accounting === "unsupported" && (
        <p className="text-sm break-words text-muted-foreground" data-swap-accounting="unsupported">
          {t`The kernel of this node does not limit swap per server; the swap limits of its servers have no effect.`}
        </p>
      )}
    </div>
  );
}

type Purpose = Schemas["NodeDisk"]["purposes"][number];

function useDiskPurposeLabel() {
  const { t } = useLingui();
  return (purpose: Purpose): string => {
    switch (purpose) {
      case "root":
        return t`System`;
      case "data":
        return t`Server data`;
      case "backups":
        return t`Backups`;
      case "archives":
        return t`Archives`;
      case "logs":
        return t`Logs`;
      case "temp":
        return t`Temporary files`;
      case "docker":
        return t`Docker`;
    }
  };
}
