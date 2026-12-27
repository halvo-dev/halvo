// TASK-0596 AC-01 (F2-AO-07, F2-AO-15 to F2-AO-17): the settings of the node's
// daemon that the panel can change, and what the node did with the last change.
// The node checks a change against its host and applies all of it or nothing, so
// the state stands once above the groups: waiting, connection lost, refused with
// the reason per field, taken back, in force. Every value in force, also those
// only the operator can set on the node, is behind one disclosure.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, LoaderCircleIcon, LockIcon, Undo2Icon, UnplugIcon } from "lucide-react";
import { type ReactNode, useEffect, useRef } from "react";
import { useMinuteNow } from "@/components/incident-callout";
import { SettingsPanel, SettingsSection } from "@/components/layout/settings-layout";
import { LoadError } from "@/components/load-error";
import { Callout } from "@/components/ui/callout";
import { Skeleton } from "@/components/ui/skeleton";
import { Disclosure, Mono } from "@/features/admin/admin-ui";
import { nodeAddressSuggestions } from "@/features/allocations/node-addresses";
import { useMayManageNode } from "@/features/nodes/node-access";
import { NodeDaemonForm } from "@/features/nodes/node-daemon-form";
import {
  type DaemonRow,
  type DaemonState,
  daemonState,
  isDaemonField,
  notInForce,
  shownValue,
} from "@/features/nodes/node-daemon-model";
import { useDaemonText } from "@/features/nodes/node-daemon-text";
import {
  type DaemonSettings,
  daemonSettingsQuery,
  unavailableReason,
} from "@/features/nodes/node-ops-queries";
import { UnavailableNote } from "@/features/nodes/node-ops-ui";
import {
  NODE_DETAIL_POLL_MS,
  NODE_POLL_MS,
  nodeKeys,
  nodeQueryOptions,
} from "@/features/nodes/node-queries";
import { plainRowClass } from "@/features/nodes/node-settings-ui";
import { Pill } from "@/features/resources/resource-ui";
import type { Node } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

export const NODE_DAEMON_SECTION = "node-daemon";

export function NodeDaemonSettings({ node }: { node: Node }) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const query = useQuery(daemonSettingsQuery(node.id));
  const settings = query.data;
  const waiting = settings?.status === "pending";
  // A change can cut the node off: while one is applied, its connection is
  // asked for as often as the change itself.
  const live = useQuery({
    ...nodeQueryOptions(node.id),
    refetchInterval: waiting ? NODE_POLL_MS : NODE_DETAIL_POLL_MS,
  });
  const status = settings?.status;
  const before = useRef(status);
  useEffect(() => {
    if (before.current === "pending" && status !== undefined && status !== "pending") {
      // A refused or reverted port also restores the node's address.
      void queryClient.invalidateQueries({ queryKey: [...nodeKeys.detail(node.id), "resources"] });
    }
    before.current = status;
  }, [status, queryClient, node.id]);

  const missing = settings === undefined ? unavailableReason(query.error) : undefined;
  let body: ReactNode;
  if (query.isPending) {
    body = (
      <SettingsPanel aria-busy="true">
        <div className={`${plainRowClass} flex flex-col gap-3`}>
          <p role="status" className="sr-only">
            {t`Loading the daemon settings…`}
          </p>
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-10 w-full" />
        </div>
      </SettingsPanel>
    );
  } else if (missing !== undefined) {
    body = (
      <SettingsPanel>
        <div className={plainRowClass}>
          <UnavailableNote reason={missing} />
        </div>
      </SettingsPanel>
    );
  } else if (settings === undefined) {
    body = (
      <LoadError
        title={t`The daemon settings could not be loaded`}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  } else if (settings.effective === null) {
    body = (
      <SettingsPanel>
        <p className={`${plainRowClass} text-sm text-muted-foreground`} data-daemon-unreported="">
          <Trans>
            The node has not reported its settings yet. They appear after it has connected with a
            current daemon.
          </Trans>
        </p>
      </SettingsPanel>
    );
  } else {
    const online = (live.data ?? node).status === "online";
    body = (
      <Loaded
        node={live.data ?? node}
        settings={settings}
        rows={settings.effective}
        state={daemonState(settings.status, online)}
        stale={query.isError}
      />
    );
  }
  return (
    <SettingsSection
      id={NODE_DAEMON_SECTION}
      title={t`Daemon`}
      description={
        <Trans>
          The node checks a change against its host and applies all of it or nothing. Servers keep
          running.
        </Trans>
      }
      framed={false}
    >
      {body}
    </SettingsSection>
  );
}

function Loaded({
  node,
  settings,
  rows,
  state,
  stale,
}: {
  node: Node;
  settings: DaemonSettings;
  rows: readonly DaemonRow[];
  state: DaemonState;
  /** The last refresh failed; the values are from the one before. */
  stale: boolean;
}) {
  const { t, i18n } = useLingui();
  const mayManage = useMayManageNode(node.id);
  const root = useCurrentUser()?.root_admin === true;
  const addresses = nodeAddressSuggestions(node, i18n);
  const groups = [
    { group: "listeners", title: t`Addresses` },
    { group: "containers", title: t`Containers and logs` },
    { group: "files", title: t`Files and downloads` },
    { group: "browser", title: t`Proxies and browser access` },
  ] as const;
  return (
    <div className="flex min-w-0 flex-col gap-5">
      <div className="flex min-w-0 flex-col gap-2">
        {/* Mounted as long as the section, so every change of the state is announced. */}
        <div role="status" data-daemon-state={state}>
          <StateNotice state={state} settings={settings} />
        </div>
        {stale && (
          <p className="text-sm text-muted-foreground" data-daemon-stale="">
            {t`The state could not be refreshed; this is the last known one.`}
          </p>
        )}
        <OpenListeners settings={settings} />
      </div>
      {groups.map(({ group, title }) => {
        const rootOnly = group === "browser" && mayManage && !root;
        return (
          <section key={group} aria-label={title} className="flex min-w-0 flex-col gap-2">
            <h3 className="text-[15px] leading-5 font-semibold">{title}</h3>
            <SettingsPanel>
              {rootOnly && (
                <p
                  className={`${plainRowClass} flex items-start gap-1.5 text-sm`}
                  data-root-only=""
                >
                  <LockIcon aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                  <Trans>Only a root admin can change these settings.</Trans>
                </p>
              )}
              <NodeDaemonForm
                nodeId={node.id}
                settings={settings}
                group={group}
                editable={group === "browser" ? mayManage && root : mayManage}
                addresses={addresses}
              />
            </SettingsPanel>
          </section>
        );
      })}
      <EffectiveValues rows={rows} />
    </div>
  );
}

function StateNotice({ state, settings }: { state: DaemonState; settings: DaemonSettings }) {
  switch (state) {
    case "pending":
      return (
        <Callout
          icon={
            <LoaderCircleIcon
              aria-hidden="true"
              className="animate-spin motion-reduce:animate-none"
            />
          }
          title={<Trans>The node is applying the change</Trans>}
          description={<Trans>This page shows the result by itself. You can keep working.</Trans>}
        />
      );
    case "disconnected":
      return (
        <Callout
          variant="warning"
          icon={<UnplugIcon aria-hidden="true" />}
          title={<Trans>The node is not connected; the result of the change is open</Trans>}
          description={
            <Trans>
              It answers when it is back. If the change itself cut the connection, the node returns
              to its previous values after five minutes.
            </Trans>
          }
        />
      );
    case "rejected":
      return (
        <Callout
          variant="destructive"
          icon={<CircleAlertIcon aria-hidden="true" />}
          title={<Trans>The node refused the change</Trans>}
          description={
            <>
              <Trans>
                It keeps all its previous values. Correct these values below and save again:
              </Trans>
              <RejectedFields settings={settings} />
            </>
          }
        />
      );
    case "rolled_back":
      return (
        <Callout
          variant="warning"
          icon={<Undo2Icon aria-hidden="true" />}
          title={<Trans>The change was taken back</Trans>}
          description={
            <>
              <Trans>
                After it, the node could not reach the panel for five minutes and returned to its
                previous values.
              </Trans>
              <NotApplied settings={settings} />
              <RejectedFields settings={settings} />
            </>
          }
        />
      );
    case "applied":
      return (
        <>
          <p className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1 text-sm">
            <Pill tone="good">
              <Trans>In force</Trans>
            </Pill>
            <span className="min-w-0 break-words text-muted-foreground">
              <Trans>The node works with these settings.</Trans>
            </span>
          </p>
          {settings.rejected_fields.length > 0 && (
            <Callout
              className="mt-2"
              variant="warning"
              icon={<CircleAlertIcon aria-hidden="true" />}
              title={<Trans>The node refused other settings of this page</Trans>}
              description={<RejectedFields settings={settings} />}
            />
          )}
        </>
      );
  }
}

/** Which fields the node refused, and why. */
function RejectedFields({ settings }: { settings: DaemonSettings }) {
  const { i18n } = useLingui();
  const text = useDaemonText();
  if (settings.rejected_fields.length === 0) return null;
  return (
    <ul className="mt-1.5 flex min-w-0 list-disc flex-col gap-1 pl-4.5">
      {settings.rejected_fields.map(({ field, code }) => (
        <li key={field} className="break-words" data-rejected-field={field}>
          {/* A field of the other node settings has no name here, only its key. */}
          {isDaemonField(field) ? (
            <span className="font-medium text-foreground">{text.label(field)}</span>
          ) : (
            <Mono className="text-foreground">{field}</Mono>
          )}
          {": "}
          {problemMessage(i18n, code)}
        </li>
      ))}
    </ul>
  );
}

/**
 * After a change was taken back: the values that are saved but not in force.
 * The panel sends all its values with every save, so they come first.
 */
function NotApplied({ settings }: { settings: DaemonSettings }) {
  const text = useDaemonText();
  const fields = notInForce(settings.configured, settings.effective ?? []);
  return (
    <>
      <p className="mt-1.5">
        <Trans>
          First correct the values that were not applied. Every save in this section sends them
          again, and the node could lose its connection once more.
        </Trans>
      </p>
      {fields.length > 0 && (
        <ul className="mt-1.5 flex min-w-0 list-disc flex-col gap-1 pl-4.5">
          {fields.map((field) => (
            <li key={field} className="break-words" data-not-applied={field}>
              <span className="font-medium text-foreground">{text.label(field)}</span>
              {": "}
              <Mono className="text-foreground">{text.configured(field, settings.configured)}</Mono>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

function OpenListeners({ settings }: { settings: DaemonSettings }) {
  const { i18n } = useLingui();
  const now = useMinuteNow();
  // The panel reports them with the last change; afterwards nobody asks again.
  const open = settings.open_listeners.filter(({ closes_at: closes }) => Date.parse(closes) > now);
  if (open.length === 0) return null;
  return (
    <ul className="flex min-w-0 flex-col gap-1 text-sm text-muted-foreground">
      {open.map(({ field, address, closes_at: closes }) => (
        <li key={`${field} ${address}`} className="break-words" data-open-listener={field}>
          <Trans>
            The previous address <Mono>{address}</Mono> stays open until{" "}
            {formatDateTime(closes, i18n.locale)}.
          </Trans>
        </li>
      ))}
    </ul>
  );
}

/** The whole table the node reported, with who can change what. */
function EffectiveValues({ rows }: { rows: readonly DaemonRow[] }) {
  const { t, i18n } = useLingui();
  const text = useDaemonText();
  const count = new Intl.NumberFormat(i18n.locale).format(rows.length);
  return (
    <SettingsPanel>
      <Disclosure
        className={plainRowClass}
        label={t`All values in force on the node (${count})`}
        data-daemon-values=""
      >
        <p className="pt-1 pb-3 text-sm text-pretty break-words text-muted-foreground">
          <Trans>
            Values with a lock are set on the node, in its env file under the name shown, and need a
            restart of the daemon. Among them are the certificate settings, for example ACME over
            HTTP.
          </Trans>
        </p>
        <ul className="flex min-w-0 flex-col divide-y border-t">
          {rows.map((row) => (
            <li
              key={row.name}
              className="grid min-w-0 gap-x-5 gap-y-0.5 py-2 text-sm @2xl/settings:grid-cols-[minmax(0,5fr)_minmax(0,5fr)_minmax(0,6fr)]"
              data-daemon-value={row.name}
            >
              <span className="min-w-0 break-words">
                {isDaemonField(row.name) ? text.label(row.name) : <Mono>{row.name}</Mono>}
              </span>
              <span className="min-w-0">
                {row.value === null ? (
                  <span className="text-muted-foreground">{t`secret, not shown`}</span>
                ) : row.value === "" ? (
                  <span className="text-muted-foreground">{t`empty`}</span>
                ) : (
                  <Mono>{shownValue(row.name, row.value)}</Mono>
                )}
              </span>
              <span className="flex min-w-0 items-start gap-1.5 text-muted-foreground">
                {row.locked && (
                  <LockIcon
                    role="img"
                    aria-label={t`Set on the node`}
                    className="mt-0.5 size-3.5 shrink-0"
                  />
                )}
                <span className="min-w-0 break-words">
                  {text.source(row)}
                  {row.locked && row.env_key !== null && (
                    <>
                      {" · "}
                      <Mono>{row.env_key}</Mono>
                    </>
                  )}
                </span>
              </span>
            </li>
          ))}
        </ul>
      </Disclosure>
    </SettingsPanel>
  );
}
