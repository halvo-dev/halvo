// Small SPEC-0005 pieces shared by the client and admin server pages (TASK-0045):
// address formatting, the access marker, the suspended and pending-restart
// badges and the suspended banner. Every value is rendered as text (T-B07).
import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import {
  BanIcon,
  CircleAlertIcon,
  RefreshCwIcon,
  Trash2Icon,
  TriangleAlertIcon,
} from "lucide-react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { DropdownMenuGroup, DropdownMenuLabel } from "@/components/ui/dropdown-menu";
import type { MapState } from "@/components/ui/state-mark";
import { Pill, useRestartFieldLabel } from "@/features/resources/resource-ui";
import { useInstallStateLabel } from "@/features/servers/install-state-badge";
import { serverTone } from "@/features/servers/server-overview-model";
import type { DeletionState, Server } from "@/lib/api";
import { cn } from "@/lib/utils";

/** `ip:port`, with IPv6 addresses in brackets (`[2001:db8::5]:25565`). */
export function formatAddress(ip: string, port: number): string {
  return ip.includes(":") ? `[${ip}]:${port}` : `${ip}:${port}`;
}

/**
 * The state of a server from the client API as display values for
 * `ServerStateCell`: install and provisioning first, then the runtime.
 */
export function useServerState(): (server: Server) => {
  state: MapState;
  label: string;
  value: string;
} {
  const { t } = useLingui();
  const installLabel = useInstallStateLabel();
  const label = (server: Server): string => {
    if (server.provisioning === "pending") return t`Setting up`;
    if (server.provisioning === "failed") return t`Setup failed`;
    if (server.install_state === "pending" || server.install_state === "running") {
      return installLabel(server.install_state);
    }
    if (server.install_state === "failed") return installLabel("failed");
    switch (server.runtime_state) {
      case "running":
        return t`Running`;
      case "starting":
        return t`Starting`;
      case "stopping":
        return t`Stopping`;
      case "offline":
        return t`Offline`;
      case "unknown":
        return t`State unknown`;
    }
  };
  return (server) => ({
    state: serverTone(server),
    label: label(server),
    value: server.provisioning === "ready" ? server.runtime_state : server.provisioning,
  });
}

/**
 * SPEC-0013 D3, D31(1) (TASK-0125): a macvlan allocation is the server's own
 * LAN address; its port is the one the game binds there, nothing is
 * published on the node.
 */
export function MacvlanBadge({ kind }: { kind?: "port" | "macvlan" | undefined }) {
  const { t } = useLingui();
  if (kind !== "macvlan") return null;
  return (
    <Pill tone="neutral" data-badge="macvlan">
      {t`Own LAN address (macvlan)`}
    </Pill>
  );
}

/** How the caller reaches the server (D22): owner, subuser or admin. */
export function AccessBadge({ access }: { access: Server["access"] }) {
  const { t } = useLingui();
  if (access === undefined) return null;
  const label = access === "owner" ? t`Owner` : access === "subuser" ? t`Subuser` : t`Admin`;
  return (
    <Pill tone="neutral" data-badge={`access-${access}`}>
      {label}
    </Pill>
  );
}

/**
 * TASK-0432 AC-03: how the caller reaches a server (D22), as muted text in
 * the server list instead of a boxed tag.
 */
export function useAccessText(): (access: Server["access"]) => string | undefined {
  const { t } = useLingui();
  return (access) => {
    switch (access) {
      case "owner":
        return t`Owner`;
      case "subuser":
        return t`Subuser`;
      case "admin":
        return t`Admin access`;
      default:
        return undefined;
    }
  };
}

/** One advisory of a server row: a reason that needs attention, in words. */
export interface ServerAdvisory {
  key: string;
  tone: "bad" | "warn";
  text: string;
  /** The reason in one or two words, for the one line of a narrow row. */
  short: string;
}

/**
 * TASK-0432 AC-03: the advisories of a server row (patterns.md "Table rows
 * and row actions", row flags), most severe first. The unlimited warnings
 * address whoever sets limits, so a subuser does not get them.
 */
export function useServerAdvisories(): (server: Server) => ServerAdvisory[] {
  const { t } = useLingui();
  const fieldLabel = useRestartFieldLabel();
  return (server) => {
    const items: ServerAdvisory[] = [];
    if (server.suspended === true)
      items.push({
        key: "suspended",
        tone: "bad",
        text: t`Suspended`,
        short: t`Suspended`,
      });
    if (server.provisioning === "ready" && !server.node_online) {
      items.push({
        key: "node-offline",
        tone: "bad",
        text: t`Node not reachable`,
        short: t`Node offline`,
      });
    }
    if (server.restart_required === true) {
      const fields = (server.restart_required_fields ?? []).map(fieldLabel).join(", ");
      items.push({
        key: "restart-required",
        tone: "warn",
        text: fields === "" ? t`Restart required` : t`Restart required: ${fields}`,
        short: t({ message: "Restart required", context: "short, narrow table column" }),
      });
    } else if (server.config_pending_restart === true) {
      items.push({
        key: "config-pending-restart",
        tone: "warn",
        text: t`Restart to apply changes`,
        short: t`Restart pending`,
      });
    }
    if (server.access !== "subuser") {
      if (server.limits.unlimited?.disk === true) {
        items.push({
          key: "unlimited-disk",
          tone: "warn",
          text: t`Unlimited disk — only the node reserve protects the host`,
          short: t`No disk limit`,
        });
      }
      if (server.limits.unlimited?.cpu === true) {
        items.push({
          key: "unlimited-cpu",
          tone: "warn",
          text: t`Unlimited CPU — the server can use every shared core`,
          short: t`No CPU limit`,
        });
      }
    }
    return items;
  };
}

const flagIcon = { bad: CircleAlertIcon, warn: TriangleAlertIcon } as const;
const flagColor = { bad: "text-destructive", warn: "text-warning-foreground" } as const;

/**
 * The row flag: one small icon by the name for the most severe advisory, with
 * its meaning for screen readers; the reasons follow as one muted line.
 */
export function RowFlag({ tone }: { tone: ServerAdvisory["tone"] }) {
  const { t } = useLingui();
  const Icon = flagIcon[tone];
  return (
    <span data-row-flag={tone} className={flagColor[tone]}>
      <Icon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="sr-only">{tone === "bad" ? t`Needs attention:` : t`Note:`}</span>
    </span>
  );
}

/**
 * The advisories of a server row or card: one flag for the most severe, then
 * every reason in one muted line (TASK-0432; shared with the cards, TASK-0587).
 *
 * `collapse` (table rows): a narrow table or a low row shows one short line
 * instead. The reasons stay in the row for screen readers, and in its menu for everyone
 * (`AdvisoryMenuGroup`).
 */
export function AdvisoryLine({
  advisories,
  collapse,
}: {
  advisories: readonly ServerAdvisory[];
  /** Table rows: `narrow` shows the short line on a phone, `always` at every width. */
  collapse?: "narrow" | "always" | undefined;
}) {
  const { t } = useLingui();
  const flag = advisories[0];
  if (flag === undefined) return null;
  const color = flag.tone === "bad" ? "text-destructive" : "text-muted-foreground";
  const more = advisories.length - 1;
  // A severe reason keeps its name; several notes are counted.
  const short =
    more === 0
      ? flag.short
      : flag.tone === "bad"
        ? `${flag.short} +${more}`
        : t`${plural(advisories.length, { one: "# notice", other: "# notices" })}`;
  // A single reason that is short already needs no second wording.
  const collapses = collapse !== undefined && short !== flag.text;
  const Icon = flagIcon[flag.tone];
  return (
    <>
      <span
        className={cn(
          "flex min-w-0 items-start gap-1.5 text-xs break-words",
          collapses && (collapse === "always" ? "sr-only" : "@max-[40rem]/servers:sr-only"),
          color,
        )}
        data-advisories={advisories.map((entry) => entry.key).join(" ")}
      >
        <span className="mt-0.5 flex">
          <RowFlag tone={flag.tone} />
        </span>
        <span className="min-w-0">
          {advisories.map((entry, index) => (
            <span key={entry.key}>
              {index > 0 && <span aria-hidden="true"> · </span>}
              <span>{entry.text}</span>
            </span>
          ))}
        </span>
      </span>
      {collapses && (
        <span
          aria-hidden="true"
          data-advisories-short=""
          className={cn(
            "min-w-0 items-start gap-1 text-xs leading-[1.125rem]",
            collapse === "always" ? "flex" : "hidden @max-[40rem]/servers:flex",
            color,
          )}
          title={advisories.map((entry) => entry.text).join(" · ")}
        >
          <Icon className={cn("mt-px size-3.5 shrink-0", flagColor[flag.tone])} />
          <span className="min-w-0">{short}</span>
        </span>
      )}
    </>
  );
}

/**
 * The reasons in full in a row menu, on the screens whose table shows only the
 * short line. Text, not an item: it has no action.
 */
export function AdvisoryMenuGroup({
  advisories,
  everywhere,
}: {
  advisories: readonly ServerAdvisory[];
  /** The rows are short at every width, not only on a phone. */
  everywhere?: boolean | undefined;
}) {
  if (advisories.length === 0) return null;
  return (
    <DropdownMenuGroup className={everywhere === true ? undefined : "md:hidden"}>
      <DropdownMenuLabel
        className="flex max-w-64 flex-col gap-1 break-words"
        data-menu-advisories=""
      >
        {advisories.map((entry) => {
          const Icon = flagIcon[entry.tone];
          return (
            <span key={entry.key} className="flex items-start gap-1.5">
              <Icon
                aria-hidden="true"
                className={cn("mt-px size-3.5 shrink-0", flagColor[entry.tone])}
              />
              <span className="min-w-0">{entry.text}</span>
            </span>
          );
        })}
      </DropdownMenuLabel>
    </DropdownMenuGroup>
  );
}

/** `config_pending_restart` (D7): a change applies at the next start or restart. */
export function ConfigPendingBadge({ server }: { server: Pick<Server, "config_pending_restart"> }) {
  const { t } = useLingui();
  if (server.config_pending_restart !== true) return null;
  return (
    <Pill
      tone="warn"
      data-badge="config-pending-restart"
      icon={<RefreshCwIcon aria-hidden="true" className="size-3 shrink-0" />}
    >
      {t`Restart to apply changes`}
    </Pill>
  );
}

export function SuspendedBadge({ suspended }: { suspended: boolean | undefined }) {
  const { t } = useLingui();
  if (suspended !== true) return null;
  return (
    <Pill
      tone="bad"
      data-badge="suspended"
      icon={<BanIcon aria-hidden="true" className="size-3 shrink-0" />}
    >
      {t`Suspended`}
    </Pill>
  );
}

export function useDeletionStateLabel() {
  const { t } = useLingui();
  return (state: DeletionState): string => {
    switch (state) {
      case "pending":
        return t`Being deleted`;
      case "failed":
        return t`Deletion failed`;
      case "forced":
        return t`Force-deleted, node cleanup pending`;
    }
  };
}

export function DeletionBadge({ state }: { state: DeletionState | null | undefined }) {
  const label = useDeletionStateLabel();
  if (state === null || state === undefined) return null;
  return (
    <Pill
      tone="bad"
      data-badge={`deletion-${state}`}
      icon={<Trash2Icon aria-hidden="true" className="size-3 shrink-0" />}
    >
      {label(state)}
    </Pill>
  );
}

/**
 * P-UI-03: a suspended server can be looked at, nothing else. The panel already
 * leaves only `server.details.read` in the grant set (D15), so the actions are
 * hidden; the banner says why.
 */
export function SuspendedBanner({ server }: { server: Pick<Server, "suspended"> }) {
  if (server.suspended !== true) return null;
  return (
    <Alert variant="destructive" className="mb-6" data-banner="suspended">
      <BanIcon aria-hidden="true" />
      <AlertTitle>
        <Trans>This server is suspended</Trans>
      </AlertTitle>
      <AlertDescription>
        <Trans>
          You can still see it, but it cannot be started and nothing can be changed until an admin
          unsuspends it.
        </Trans>
      </AlertDescription>
    </Alert>
  );
}
