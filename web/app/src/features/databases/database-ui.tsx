// Shared pieces of the SPEC-0007 database views (TASK-0065): state and phase
// labels, the operation progress (D53) and the connection facts. Schema
// names, user names and addresses are rendered as text (T-B07).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DATABASE_POLL_MS,
  type Database,
  type DatabaseOperation,
  type DatabaseState,
  databaseKeys,
  hostPort,
  isOperationOpen,
  jdbcUrl,
} from "@/features/databases/database-model";
import { type Tone, toneToBadge } from "@/features/resources/resource-ui";
import { api, problemCodeFromType, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

export function useDatabaseStateLabel() {
  const { t } = useLingui();
  return (state: DatabaseState): { label: string; tone: Tone } => {
    switch (state) {
      case "creating":
        return { label: t`Being created`, tone: "busy" };
      case "ready":
        return { label: t`Ready`, tone: "good" };
      case "rotating":
        return { label: t`Changing the password`, tone: "busy" };
      case "deleting":
        return { label: t`Being deleted`, tone: "busy" };
      case "failed":
        return { label: t`Failed`, tone: "bad" };
      case "orphaned":
        return { label: t`Orphaned`, tone: "warn" };
    }
  };
}

export function DatabaseStatePill({ state }: { state: DatabaseState }) {
  const stateLabel = useDatabaseStateLabel();
  const { label, tone } = stateLabel(state);
  return (
    <Badge dot tone={toneToBadge[tone]} data-database-state={state}>
      {label}
    </Badge>
  );
}

function usePhaseLabel() {
  const { t } = useLingui();
  return (phase: DatabaseOperation["phase"]): string | undefined => {
    switch (phase) {
      case "none":
        return undefined;
      case "user_created":
        return t`user created`;
      case "schema_created":
        return t`database created`;
      case "granted":
        return t`access granted`;
      case "verified":
        return t`checked`;
      case "altered":
        return t`password changed`;
      case "revoked":
        return t`access removed`;
      case "user_dropped":
        return t`user removed`;
      case "schema_dropped":
        return t`database removed`;
    }
  };
}

export function useOperationKindLabel() {
  const { t } = useLingui();
  return (kind: DatabaseOperation["kind"]): string => {
    switch (kind) {
      case "create":
        return t`Creating`;
      case "rotate":
        return t`Changing the password`;
      case "delete":
        return t`Deleting`;
    }
  };
}

/** The progress line of one operation (D53): phase, retries of `unknown`, failures. */
export function OperationLine({
  operation,
  named: namedProp,
}: {
  operation: DatabaseOperation;
  /** False beside the database's state, which already says what is being done. */
  named?: boolean;
}) {
  const named = namedProp ?? true;
  const { t, i18n } = useLingui();
  const phaseLabel = usePhaseLabel();
  const kindLabel = useOperationKindLabel();
  const kind = kindLabel(operation.kind);
  const phase = phaseLabel(operation.phase);
  const code =
    operation.error_type !== null ? problemCodeFromType(operation.error_type) : undefined;
  const attempt = operation.attempt;
  switch (operation.state) {
    case "pending":
      return (
        <p className="text-sm text-muted-foreground">
          {named ? t`${kind}: waiting to start…` : t`Waiting to start…`}
        </p>
      );
    case "running":
      if (!named) {
        return phase === undefined ? null : (
          <p className="text-sm text-muted-foreground">{t`Last step: ${phase}`}</p>
        );
      }
      return (
        <p className="text-sm text-muted-foreground">
          {phase !== undefined ? t`${kind}: ${phase}…` : t`${kind}…`}
        </p>
      );
    case "unknown": {
      const next =
        operation.next_attempt_at !== null
          ? formatDateTime(operation.next_attempt_at, i18n.locale)
          : undefined;
      if (!named) {
        return (
          <p className="text-sm break-words" data-operation-state="unknown">
            {next !== undefined
              ? t`The database host did not confirm the last step. Attempt ${attempt}; the panel tries again at ${next}.`
              : t`The database host did not confirm the last step. Attempt ${attempt}; the panel tries again.`}
          </p>
        );
      }
      return (
        <p className="text-sm break-words" data-operation-state="unknown">
          {next !== undefined
            ? t`${kind}: the database host did not confirm the last step. Attempt ${attempt}; the panel tries again at ${next}.`
            : t`${kind}: the database host did not confirm the last step. Attempt ${attempt}; the panel tries again.`}
        </p>
      );
    }
    case "failed":
      return (
        <p className="text-sm break-words text-destructive" data-operation-state="failed">
          {code !== undefined
            ? t`${kind} failed: ${problemMessage(i18n, code)}`
            : t`${kind} failed.`}
        </p>
      );
    case "canceled":
      return (
        <p className="text-sm text-muted-foreground">{t`${kind} was canceled by a deletion.`}</p>
      );
    case "succeeded":
      return null;
  }
}

/** Polls the database's current operation until it settles, then refreshes `listKey`. */
export function CurrentOperation({
  scope,
  serverId,
  database,
  listKey,
}: {
  scope: "client" | "admin";
  serverId: string;
  database: Database;
  listKey: readonly unknown[];
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const operationId = database.current_operation_id;
  const query = useQuery({
    queryKey: databaseKeys.operation(scope, serverId, operationId ?? "none"),
    queryFn: () => {
      const params = {
        path: { server_id: serverId, database_id: database.id, operation_id: operationId ?? "" },
      };
      return unwrap(
        scope === "client"
          ? api.GET(
              "/api/client/servers/{server_id}/databases/{database_id}/operations/{operation_id}",
              { params },
            )
          : api.GET(
              "/api/application/servers/{server_id}/databases/{database_id}/operations/{operation_id}",
              { params },
            ),
      );
    },
    enabled: operationId !== null,
    retry: false,
    refetchInterval: (state) =>
      state.state.data === undefined || isOperationOpen(state.state.data)
        ? DATABASE_POLL_MS
        : false,
  });
  const settled = query.data !== undefined && !isOperationOpen(query.data);
  useEffect(() => {
    if (settled) void queryClient.invalidateQueries({ queryKey: listKey });
  }, [settled, queryClient, listKey]);
  if (operationId === null) return null;
  // F8: without the operation the badge alone cannot explain the progress or
  // its error; say so and offer a retry (the database state stays as listed).
  if (query.isError && query.data === undefined) {
    return (
      <div className="flex flex-col items-start gap-2 text-sm" data-operation-error="">
        <p role="alert" className="break-words text-destructive">
          {t`The progress of this change could not be loaded: ${failureText(
            i18n,
            query.error,
            t`Check your connection.`,
          )}`}
        </p>
        <Button
          variant="outline"
          aria-busy={query.isFetching}
          aria-disabled={query.isFetching}
          onClick={() => {
            if (!query.isFetching) void query.refetch();
          }}
        >
          {query.isFetching ? <Trans>Loading…</Trans> : <Trans>Load the progress again</Trans>}
        </Button>
      </div>
    );
  }
  if (query.data === undefined) return null;
  return (
    <div role="status" data-operation={query.data.id}>
      <OperationLine operation={query.data} named={false} />
    </div>
  );
}

/** Address, database, user, remote and limit, plus the JDBC URL (no password). */
export function ConnectionFacts({ database }: { database: Database }) {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (
    <dl className="grid grid-cols-1 gap-x-6 gap-y-2.5 text-sm sm:grid-cols-2 xl:grid-cols-4">
      <div className="flex min-w-0 flex-col gap-0.5">
        <dt className="text-xs text-muted-foreground">{t`Address`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          <code translate="no" className="font-mono text-xs break-all" data-fact="address">
            {hostPort(database.host_address, database.port)}
          </code>
        </dd>
      </div>
      <div className="flex min-w-0 flex-col gap-0.5">
        <dt className="text-xs text-muted-foreground">{t`Database`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          <code translate="no" className="font-mono text-xs break-all">
            {database.schema}
          </code>
        </dd>
      </div>
      <div className="flex min-w-0 flex-col gap-0.5">
        <dt className="text-xs text-muted-foreground">{t`Username`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          <code translate="no" className="font-mono text-xs break-all">
            {database.username}
          </code>
        </dd>
      </div>
      <div className="flex min-w-0 flex-col gap-0.5">
        <dt className="text-xs text-muted-foreground">{t`Connections from`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          <code translate="no" className="font-mono text-xs break-all">
            {database.remote}
          </code>{" "}
          {database.remote === "%" && (
            <span className="text-muted-foreground">{t`(any address)`}</span>
          )}
        </dd>
      </div>
      <div className="flex min-w-0 flex-col gap-0.5">
        <dt className="text-xs text-muted-foreground">{t`Maximum connections`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          {database.max_connections === 0 ? t`Host default` : n(database.max_connections)}
        </dd>
      </div>
      <div className="flex min-w-0 flex-col gap-0.5">
        <dt className="text-xs text-muted-foreground">{t`Database host`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          <span className="break-words">{database.host_name}</span>
        </dd>
      </div>
      <div className="flex min-w-0 flex-col gap-0.5 sm:col-span-2">
        <dt className="text-xs text-muted-foreground">{t`JDBC URL`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          <code translate="no" className="font-mono text-xs break-all">
            {jdbcUrl(database)}
          </code>
        </dd>
      </div>
    </dl>
  );
}
