// TASK-0593 (F2-AO-05): one power action for every server on a node
// (sendNodePowerAction, admin.nodes.power). The panel checks every target
// before it queues anything: one refusal and no server gets the command. The
// 202 answer only counts the queued commands, so the result of each server is
// its own last command, read from the server until it settles: a server whose
// last command did not change was no target of this action.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueries, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, ZapIcon } from "lucide-react";
import { useId, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { adminKeys, adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import { RuntimeState } from "@/features/admin-servers/admin-server-list-page";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { selectClass } from "@/features/eggs/form-fields";
import { problemCode } from "@/features/resources/resource-model";
import { Pill, type Tone } from "@/features/resources/resource-ui";
import { serverKeys, serverQueryOptions, useAllPages } from "@/features/servers/server-queries";
import {
  type AdminServerListItem,
  ApiError,
  api,
  type Node,
  type Schemas,
  type Server,
  unwrap,
} from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

export type PowerAction = Schemas["PowerRequest"]["action"];
const ACTIONS: readonly PowerAction[] = ["start", "restart", "stop", "kill"];

/** Slack for clock skew when a server's command was not cached before the run. */
const SKEW_MS = 60_000;

export interface PowerRun {
  action: PowerAction;
  queued: number;
  startedAt: number;
  /** Each server's last command ID before the run; absent when it was not cached. */
  before: ReadonlyMap<string, string | null>;
}

export type PowerOutcome =
  | { kind: "loading" }
  | { kind: "unknown" }
  | { kind: "untouched" }
  | { kind: "running" }
  | { kind: "succeeded" }
  | { kind: "failed"; code: string | undefined };

/** The result of one server for a run, from its last command. */
export function powerOutcome(
  run: PowerRun,
  server: Server | undefined,
  failed: boolean,
): PowerOutcome {
  if (server === undefined) return failed ? { kind: "unknown" } : { kind: "loading" };
  const command = server.last_command;
  if (command === null || command.action !== run.action) return { kind: "untouched" };
  if (run.before.has(server.id)) {
    if (run.before.get(server.id) === command.id) return { kind: "untouched" };
  } else if (Date.parse(command.created_at) < run.startedAt - SKEW_MS) {
    return { kind: "untouched" };
  }
  switch (command.status) {
    case "succeeded":
      return { kind: "succeeded" };
    case "failed":
    case "expired":
      return { kind: "failed", code: problemCode(command.error_type) };
    default:
      return { kind: "running" };
  }
}

export function NodeBulkPower({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const allowed = canPerform(user, "admin.nodes.power", { nodeId: node.id });
  const list = useAllPages(
    useInfiniteQuery({ ...adminServerListQueryOptions("", node.id), enabled: allowed }),
  );
  const servers = (list.data?.pages.flatMap((page) => page.data) ?? []).filter(
    (server) => server.deletion_state === null,
  );
  const [action, setAction] = useState<PowerAction>("restart");
  const [run, setRun] = useState<PowerRun | undefined>(undefined);
  const [status, setStatus] = useState("");

  function actionLabel(value: PowerAction): string {
    switch (value) {
      case "start":
        return t`Start`;
      case "restart":
        return t`Restart`;
      case "stop":
        return t`Stop`;
      case "kill":
        return t`Kill`;
    }
  }

  function confirmTitle(value: PowerAction): string {
    const name = node.name;
    switch (value) {
      case "start":
        return t`Start the servers on ${name}?`;
      case "restart":
        return t`Restart the servers on ${name}?`;
      case "stop":
        return t`Stop the servers on ${name}?`;
      case "kill":
        return t`Kill the servers on ${name}?`;
    }
  }

  async function send(): Promise<string | undefined> {
    const before = new Map<string, string | null>();
    for (const server of servers) {
      const cached = queryClient.getQueryData<Server>(serverKeys.detail(server.id));
      if (cached !== undefined) before.set(server.id, cached.last_command?.id ?? null);
    }
    const startedAt = Date.now();
    return await attempt(
      async () => {
        const result = await unwrap(
          api.POST("/api/application/nodes/{node_id}/power", {
            params: { path: { node_id: node.id } },
            body: { action },
          }),
        );
        setRun({ action, queued: result.queued, startedAt, before });
        setStatus(
          result.queued === 1
            ? t`The command was queued for 1 server.`
            : t`The command was queued for ${result.queued} servers.`,
        );
        await Promise.all(
          servers.map((server) =>
            queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) }),
          ),
        );
        void queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
        return undefined;
      },
      {
        onError: (error) => {
          if (error instanceof ApiError && error.code === "forbidden") {
            return t`You may not run this action on every server of this node. No server was changed.`;
          }
          if (error instanceof ApiError && error.code !== undefined) {
            return t`${problemMessage(i18n, error.code)} No server was changed.`;
          }
          return failureText(i18n, error, t`The command could not be sent. Try again.`);
        },
      },
    );
  }

  if (!allowed) return null;
  const destructive = action === "stop" || action === "kill";
  return (
    <PreviewSection title={t`Power for all servers`}>
      <p className="text-sm break-words text-muted-foreground">
        <Trans>
          Sends one power action to every server on this node it applies to. If one of them cannot
          take it, no server gets the command.
        </Trans>
      </p>
      {list.isPending ? (
        <Skeleton className="h-10 w-64" />
      ) : servers.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          <Trans>There are no servers on this node.</Trans>
        </p>
      ) : (
        <div className="flex flex-wrap items-end gap-3" data-node-power="">
          <div className="flex w-44 flex-col gap-2">
            <Label htmlFor={`${id}-action`}>{t`Action`}</Label>
            <select
              id={`${id}-action`}
              className={selectClass}
              value={action}
              onChange={(event) => setAction(event.currentTarget.value as PowerAction)}
            >
              {ACTIONS.map((value) => (
                <option key={value} value={value}>
                  {actionLabel(value)}
                </option>
              ))}
            </select>
          </div>
          <ConfirmDialog
            trigger={
              <>
                <ZapIcon aria-hidden="true" />
                <Trans>Send to all servers</Trans>
              </>
            }
            triggerVariant={destructive ? "destructive" : "outline"}
            title={confirmTitle(action)}
            description={
              servers.length === 1 ? (
                <Trans>
                  The node has 1 server. Players on it are disconnected if the server stops.
                </Trans>
              ) : (
                <Trans>
                  The node has {servers.length} servers. Players on them are disconnected if a
                  server stops.
                </Trans>
              )
            }
            confirmLabel={actionLabel(action)}
            pendingLabel={t`Sending…`}
            destructive={destructive}
            onConfirm={send}
          />
        </div>
      )}
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
      {run !== undefined && <PowerResults run={run} servers={servers} label={actionLabel} />}
    </PreviewSection>
  );
}

function PowerResults({
  run,
  servers,
  label,
}: {
  run: PowerRun;
  servers: readonly AdminServerListItem[];
  label: (action: PowerAction) => string;
}) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  const details = useQueries({
    queries: servers.map((server) => serverQueryOptions(server.id)),
  });
  const outcomes = servers.map((server, index) => {
    const detail = details[index];
    return {
      server,
      outcome: powerOutcome(run, detail?.data, detail?.isError ?? false),
      state: detail?.data?.runtime_state ?? server.runtime_state,
    };
  });
  const done = outcomes.filter((entry) => entry.outcome.kind === "succeeded").length;
  const failed = outcomes.filter((entry) => entry.outcome.kind === "failed").length;
  const running = outcomes.filter(
    (entry) => entry.outcome.kind === "running" || entry.outcome.kind === "loading",
  ).length;
  const action = label(run.action);

  function outcomeView(outcome: PowerOutcome): { tone: Tone; text: string } {
    switch (outcome.kind) {
      case "loading":
        return { tone: "neutral", text: t`Checking…` };
      case "unknown":
        return { tone: "neutral", text: t`Result unknown` };
      case "untouched":
        return { tone: "neutral", text: t`Not affected` };
      case "running":
        return { tone: "busy", text: t`In progress` };
      case "succeeded":
        return { tone: "good", text: t`Done` };
      case "failed":
        return {
          tone: "bad",
          text:
            outcome.code !== undefined
              ? t`Failed: ${problemMessage(i18n, outcome.code)}`
              : t`Failed`,
        };
    }
  }

  return (
    <section aria-labelledby={headingId} className="flex flex-col gap-2" data-power-results="">
      <h3 id={headingId} className="font-medium">
        {t`Results: ${action}`}
      </h3>
      <p className="text-sm text-muted-foreground" data-power-summary="">
        {t`${done} done, ${failed} failed, ${running} in progress.`}
      </p>
      <ul className="flex flex-col divide-y" aria-labelledby={headingId}>
        {outcomes.map(({ server, outcome, state }) => {
          const view = outcomeView(outcome);
          return (
            <li
              key={server.id}
              className="flex flex-col gap-1.5 py-2 first:pt-0 sm:flex-row sm:items-center sm:gap-4"
              data-power-result={outcome.kind}
              data-server={server.id}
            >
              <Link
                to="/admin/servers/$serverId"
                params={{ serverId: server.id }}
                className="min-w-0 rounded-sm font-medium break-words underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring sm:w-56 sm:shrink-0"
              >
                {server.name}
              </Link>
              <span className="flex min-w-0 flex-wrap items-center gap-2">
                <Pill
                  tone={view.tone}
                  icon={
                    outcome.kind === "failed" ? (
                      <CircleAlertIcon aria-hidden="true" className="size-3.5 shrink-0" />
                    ) : undefined
                  }
                >
                  <span className="break-words">{view.text}</span>
                </Pill>
                <RuntimeState state={state} />
              </span>
            </li>
          );
        })}
      </ul>
      {failed > 0 && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>
              Some servers did not complete the action. Open a server to see its console and try
              again there.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
    </section>
  );
}
