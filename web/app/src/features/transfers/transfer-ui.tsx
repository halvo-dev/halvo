// Shared pieces of the SPEC-0011 transfer views (TASK-0109): the state badge,
// the "transferring" badge of a server (P-SRV-04), the progress of one
// transfer and the node names. Every value is rendered as text (T-B07).
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { ArrowRightLeftIcon } from "lucide-react";
import { ToneState } from "@/features/admin/admin-ui";
import { Fact, Facts } from "@/features/eggs/egg-preview";
import { useAllNodes } from "@/features/nodes/node-queries";
import { Pill, Progress } from "@/features/resources/resource-ui";
import { ErrorCodeDisclosure } from "@/features/servers/power-controls";
import {
  PHASE_LABELS,
  progressPercent,
  STATE_LABELS,
  stateTone,
  type Transfer,
  type TransferState,
} from "@/features/transfers/transfer-model";
import { formatBytes, formatDateTime } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

export function TransferStateBadge({ state }: { state: TransferState }) {
  const { i18n } = useLingui();
  return (
    <ToneState tone={stateTone(state)} data-transfer-state={state}>
      {i18n._(STATE_LABELS[state])}
    </ToneState>
  );
}

/** The server is in the transfer conflict state (D1, D29); absent before TASK-0105. */
export function TransferringBadge({ transferring }: { transferring: boolean | undefined }) {
  const { t } = useLingui();
  if (transferring !== true) return null;
  return (
    <Pill
      tone="busy"
      icon={<ArrowRightLeftIcon aria-hidden="true" className="size-3" />}
      data-badge="transferring"
    >
      {t`Moving to another node`}
    </Pill>
  );
}

/**
 * The names of the nodes the caller may list (admin.nodes.read, every page);
 * an unlisted node shows its ID, and without the permission the end of the ID
 * tells the nodes apart (`NodeNamesHint` says why).
 */
export function useNodeName(): (nodeId: string) => string {
  const { t } = useLingui();
  const { nodes, allowed } = useAllNodes();
  const names = new Map(nodes.map((node) => [node.id, node.name]));
  return (nodeId) => names.get(nodeId) ?? (allowed ? nodeId : t`Node …${nodeId.slice(-6)}`);
}

/** Says why the nodes have no names, on a page that shows them. */
export function NodeNamesHint() {
  const { allowed } = useAllNodes();
  if (allowed) return null;
  return (
    <p className="text-sm text-muted-foreground" data-hint="node-names">
      <Trans>You do not have permission to see the names of the nodes.</Trans>
    </p>
  );
}

/** Progress of the bytes of the current attempt: text plus a decorative bar. */
export function TransferProgress({ transfer }: { transfer: Transfer }) {
  const { t, i18n } = useLingui();
  const percent = progressPercent(transfer);
  if (percent === undefined) {
    return (
      <p className="text-sm text-muted-foreground" data-progress="unmeasured">
        <Trans>The size is measured once the server is stopped on the source node.</Trans>
      </p>
    );
  }
  const done = formatBytes(transfer.bytes_done, i18n.locale);
  const total = formatBytes(transfer.bytes_total, i18n.locale);
  return (
    <div className="flex min-w-0 flex-col gap-1" data-progress={percent}>
      <p className="text-sm break-words tabular-nums">{t`${done} of ${total} copied`}</p>
      <Progress label={t`Transfer progress`} permille={percent * 10} />
    </div>
  );
}

/** The facts of one transfer: nodes, state, phase, attempt, failure, skipped entries, times. */
export function TransferFacts({ transfer }: { transfer: Transfer }) {
  const { t, i18n } = useLingui();
  const nodeName = useNodeName();
  const at = (value: string | null) => (value !== null ? formatDateTime(value, i18n.locale) : "–");
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const source = nodeName(transfer.source_node_id);
  const target = nodeName(transfer.target_node_id);
  return (
    // Where it is on the left, its options and times on the right once there is room.
    <div className="@container">
      <div className="grid min-w-0 items-start gap-x-10 gap-y-2 @4xl:grid-cols-2">
        <Facts>
          <Fact label={t`From`}>
            <span className="break-words">{source}</span>
          </Fact>
          <Fact label={t`To`}>
            <span className="break-words">{target}</span>
          </Fact>
          <Fact label={t`State`}>
            <TransferStateBadge state={transfer.state} />
          </Fact>
          {transfer.phase !== null && (
            <Fact label={t`Step`}>{i18n._(PHASE_LABELS[transfer.phase])}</Fact>
          )}
          {transfer.attempt > 0 && (
            <Fact label={t`Attempt`}>{t`${n(transfer.attempt)} of ${n(4)}`}</Fact>
          )}
          {transfer.error_code !== null && (
            <Fact label={t`Failure`}>
              <span className="break-words">
                {problemMessage(i18n, transfer.error_code)}{" "}
                <ErrorCodeDisclosure code={transfer.error_code} />
              </span>
            </Fact>
          )}
        </Facts>
        <Facts>
          <Fact label={t`Backups`}>
            {transfer.take_backup_ids !== undefined ? (
              <Plural
                value={transfer.take_backup_ids.length}
                one="# selected node-local backup moves along, the others are deleted"
                other="# selected node-local backups move along, the others are deleted"
              />
            ) : transfer.take_node_local_repository ? (
              t`Node-local backups move along`
            ) : (
              t`Node-local backups are deleted with the source`
            )}
          </Fact>
          <Fact label={t`After success`}>
            {transfer.start_on_completion ? t`Start on the target node` : t`Stay stopped`}
          </Fact>
          {(transfer.skipped_special_files > 0 || transfer.skipped_symlinks > 0) && (
            <Fact label={t`Skipped`}>
              {t`${n(transfer.skipped_special_files)} special files, ${n(transfer.skipped_symlinks)} unsafe symbolic links`}
            </Fact>
          )}
          <Fact label={t`Requested`}>{at(transfer.created_at)}</Fact>
          <Fact label={t`Started`}>{at(transfer.started_at)}</Fact>
          <Fact label={t`Finished`}>{at(transfer.finished_at)}</Fact>
        </Facts>
      </div>
    </div>
  );
}
