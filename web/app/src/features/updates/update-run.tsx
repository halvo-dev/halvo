// One update run (SPEC-0012 D11, D12, D16; TASK-0118): its state, the steps
// with the current one, the failed step and the rollback result, the error
// code's text and the redacted output. Every value from the panel is plain
// text (T-B07): the output is shown in a <pre>, never parsed as markup.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import {
  CircleCheckIcon,
  CircleDashedIcon,
  CircleIcon,
  CircleXIcon,
  ContainerIcon,
  ExternalLinkIcon,
  LoaderCircleIcon,
  PowerOffIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { type ReactNode, useRef } from "react";
import { Fact, Facts } from "@/components/facts";
import { PageHeader } from "@/components/layout/page-header";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Callout } from "@/components/ui/callout";
import { CopyButton } from "@/components/ui/copy-button";
import { SectionCard } from "@/features/account/account-ui";
import {
  AdminQueryFrame,
  BackLink,
  Disclosure,
  NoAccess,
  ToneState,
} from "@/features/admin/admin-ui";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import {
  ImageUpdateLink,
  ManualUpdateLink,
  runsAsImage,
} from "@/features/updates/node-self-update";
import { useHideUpdateBanner } from "@/features/updates/update-banner";
import {
  HELD_DOCS_URL,
  HELD_KEEP_COMMAND,
  HELD_RESTORE_COMMAND,
  isRunDownloading,
  isRunHeld,
  isRunOpen,
  isRunWatched,
  isSelfUpdateOffRun,
  runBadge,
  STEP_LABELS,
  type StepProgress,
  stepProgress,
} from "@/features/updates/update-model";
import { updateRunQueryOptions } from "@/features/updates/update-queries";
import type { UpdateRun } from "@/lib/api";
import { selectContents } from "@/lib/copy";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** The run's state; an applied run under the stability watch reads as updated (TASK-0291). */
export function RunStateBadge({
  run,
}: {
  run: Pick<UpdateRun, "target" | "state" | "step" | "failed_step">;
}) {
  const { i18n } = useLingui();
  const badge = runBadge(run);
  return (
    <ToneState tone={badge.tone} data-run-state={badge.key}>
      {i18n._(badge.label)}
    </ToneState>
  );
}

/**
 * What an open run means right now: downloading (no pre-staged package yet,
 * an indeterminate progress bar) or applied and watched.
 */
function RunNow({ run }: { run: UpdateRun }) {
  const { t } = useLingui();
  const to = run.to_version;
  if (isRunWatched(run)) {
    return (
      <p className="text-sm break-words" data-run-now="watched">
        {run.target === "panel" ? (
          <Trans>
            Version {to} is running and can be used. Halvo watches it for about 30 seconds and
            restores the previous version automatically if it fails.
          </Trans>
        ) : (
          <Trans>
            The node runs version {to} and is connected again; its servers kept running. Halvo
            watches it for about 30 seconds and restores the previous version automatically if it
            fails.
          </Trans>
        )}
      </p>
    );
  }
  if (isRunDownloading(run)) {
    return (
      <div className="flex min-w-0 flex-col gap-1.5" data-run-now="downloading">
        <p className="text-sm break-words">
          <Trans>
            The package is being downloaded and its signature checked. A package that was already
            downloaded in the background only needs a few seconds.
          </Trans>
        </p>
        <progress
          aria-label={t`Download and verification of the package`}
          className="h-1.5 w-full max-w-sm overflow-hidden rounded-full accent-primary"
        />
      </div>
    );
  }
  return null;
}

function StepIcon({ progress }: { progress: StepProgress }) {
  const className = "mt-0.5 size-4 shrink-0";
  switch (progress) {
    case "done":
      return <CircleCheckIcon aria-hidden="true" className={cn(className, "text-success")} />;
    case "current":
      return (
        <LoaderCircleIcon
          aria-hidden="true"
          className={cn(className, "animate-spin motion-reduce:animate-none")}
        />
      );
    case "failed":
      return <CircleXIcon aria-hidden="true" className={cn(className, "text-destructive")} />;
    case "skipped":
      return (
        <CircleDashedIcon aria-hidden="true" className={cn(className, "text-muted-foreground")} />
      );
    case "pending":
      return <CircleIcon aria-hidden="true" className={cn(className, "text-muted-foreground")} />;
  }
}

/** The steps of a run as a list; the state of each step is in its text, not only the icon. */
export function RunSteps({ run }: { run: UpdateRun }) {
  const { t, i18n } = useLingui();
  const progressText = (progress: StepProgress): string => {
    switch (progress) {
      case "done":
        return t`done`;
      case "current":
        return t`in progress`;
      case "failed":
        return t`failed`;
      case "skipped":
        return t`not run`;
      case "pending":
        return t`waiting`;
    }
  };
  return (
    <ol aria-label={t`Steps`} className="flex min-w-0 flex-col gap-1.5" data-run-steps={run.id}>
      {stepProgress(run).map(({ step, progress }) => (
        <li
          key={step}
          className={cn(
            "flex min-w-0 items-start gap-2 text-sm",
            progress === "current" && "font-medium",
            (progress === "pending" || progress === "skipped") && "text-muted-foreground",
          )}
          data-step={step}
          data-step-progress={progress}
          aria-current={progress === "current" ? "step" : undefined}
        >
          <StepIcon progress={progress} />
          <span className="min-w-0 break-words">
            {i18n._(STEP_LABELS[step])}
            <span className="sr-only">: </span>
            <span className="text-muted-foreground"> · {progressText(progress)}</span>
          </span>
        </li>
      ))}
    </ol>
  );
}

/** One way out of a held run: what it does, the command and its copy button. */
function HeldCommand({
  title,
  hint,
  command,
  copyLabel,
  testId,
}: {
  title: ReactNode;
  hint: ReactNode;
  command: string;
  copyLabel: string;
  testId: string;
}) {
  const commandRef = useRef<HTMLPreElement>(null);
  return (
    <div
      className="flex min-w-0 flex-col items-start gap-1.5 self-stretch"
      data-held-command={testId}
    >
      <p className="font-medium break-words">{title}</p>
      <p className="break-words text-muted-foreground">{hint}</p>
      <pre
        ref={commandRef}
        translate="no"
        className="max-w-full self-stretch overflow-x-auto rounded-md bg-muted px-3 py-2 font-mono text-xs break-all whitespace-pre-wrap"
      >
        <code>{command}</code>
      </pre>
      <CopyButton
        value={command}
        label={copyLabel}
        onFailed={() => selectContents(commandRef.current)}
      />
    </div>
  );
}

/**
 * A held panel run (TASK-0317, TASK-0329): the stability watch failed after
 * the panel was in use and the update changed the schema, so Halvo kept the
 * new version instead of restoring the dump. Not a failure of the rollback:
 * a warning with the operator's two ways out (density rule 10: the commands
 * sit behind the disclosure). `link` adds a link to the run (update page).
 */
export function HeldRunCallout({
  run,
  link,
  ...props
}: {
  run: UpdateRun;
  link?: ReactNode;
  "data-notice"?: string;
  "data-outcome"?: string;
}) {
  const { t } = useLingui();
  const to = run.to_version;
  const previous = run.from_version ?? "?";
  return (
    <Callout
      variant="warning"
      {...props}
      icon={<TriangleAlertIcon aria-hidden="true" />}
      title={<Trans>Update held: needs your decision</Trans>}
      description={
        <Trans>
          The stability watch of version {to} failed. To keep the data changed since, Halvo did not
          roll back: maintenance mode is on until you decide on the server.
        </Trans>
      }
      {...(link !== undefined ? { actions: link } : {})}
      detailsLabel={<Trans>Show the two ways out</Trans>}
      details={
        <>
          <p className="break-words">
            <Trans>
              This update changed the database. Going back means restoring the database backup made
              before the update. Check the panel log with journalctl -u halvo.service first, then
              run one of these commands as root:
            </Trans>
          </p>
          <HeldCommand
            testId="keep"
            title={<Trans>Keep version {to}</Trans>}
            hint={
              <Trans>Ends maintenance mode. Install a fixed release afterwards if needed.</Trans>
            }
            command={HELD_KEEP_COMMAND}
            copyLabel={t`Copy the command to keep version ${to}`}
          />
          <HeldCommand
            testId="restore"
            title={<Trans>Go back to version {previous}</Trans>}
            hint={
              <Trans>
                Restores the database backup and drops every change made since the update.
              </Trans>
            }
            command={HELD_RESTORE_COMMAND}
            copyLabel={t`Copy the command to go back to version ${previous}`}
          />
          <a
            href={HELD_DOCS_URL}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex max-w-full items-center gap-1.5 rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4"
          >
            {t`Held updates in the operator guide`}
            <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
            <span className="sr-only">{t`(opens in a new tab)`}</span>
          </a>
        </>
      }
    />
  );
}

/** The node refused the run: by its own switch, or because it runs as a Docker image (TASK-0685). */
function SelfUpdateOffOutcome({ nodeId }: { nodeId: string | null }) {
  const user = useCurrentUser();
  const node = useQuery({
    ...nodeQueryOptions(nodeId ?? ""),
    enabled: nodeId !== null && canPerform(user, "admin.nodes.read"),
    refetchInterval: false,
  });
  if (node.data !== undefined && runsAsImage(node.data)) {
    return (
      <Callout
        data-outcome="deployment-image"
        icon={<ContainerIcon aria-hidden="true" />}
        title={<Trans>This node runs as a Docker image</Trans>}
        description={
          <Trans>Nothing was changed. Update the node with Docker Compose on its host.</Trans>
        }
        actions={<ImageUpdateLink />}
      />
    );
  }
  return (
    <Callout
      data-outcome="self-update-off"
      icon={<PowerOffIcon aria-hidden="true" />}
      title={<Trans>Self-update turned off on this node</Trans>}
      description={
        <Trans>Nothing was changed. Update the node's packages on the node itself.</Trans>
      }
      actions={<ManualUpdateLink />}
    />
  );
}

/** What a finished run means for the operator (D12). */
function RunOutcome({ run }: { run: UpdateRun }) {
  const { i18n } = useLingui();
  const failedStep = run.failed_step === null ? undefined : i18n._(STEP_LABELS[run.failed_step]);
  const reason = run.error_code === null ? undefined : problemMessage(i18n, run.error_code);
  const previous = run.from_version ?? "?";
  if (isRunHeld(run)) return <HeldRunCallout run={run} data-outcome="held" />;
  // TASK-0327: the daemon refused the run because self-update is off on the
  // node; that is a setting, not an error, and the next step is the manual update.
  if (isSelfUpdateOffRun(run)) return <SelfUpdateOffOutcome nodeId={run.node_id} />;
  switch (run.state) {
    case "succeeded":
      return (
        <p className="text-sm" data-outcome="succeeded">
          <Trans>The update to {run.to_version} succeeded.</Trans>
        </p>
      );
    case "failed":
      return (
        <Alert data-outcome="failed">
          <TriangleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>The update did not start: nothing was changed.</Trans>
          </AlertTitle>
          <AlertDescription className="flex flex-col gap-1 break-words">
            {failedStep !== undefined && (
              <p>
                <Trans>Failed step: {failedStep}</Trans>
              </p>
            )}
            {reason !== undefined && <p>{reason}</p>}
          </AlertDescription>
        </Alert>
      );
    // TASK-0309 (density rule 10): the state and the next step stay
    // visible; the failed step and the reason sit behind "Details". The run
    // page loads a finished run: no live region.
    case "rolled_back":
      return (
        <Callout
          data-outcome="rolled_back"
          icon={<TriangleAlertIcon aria-hidden="true" />}
          title={<Trans>The update failed and was rolled back.</Trans>}
          description={<Trans>Version {previous} runs again.</Trans>}
          detailsLabel={<Trans>Details</Trans>}
          details={
            <>
              <p>
                <Trans>
                  Data changed since the update started is kept unless the database had to be
                  restored from the backup.
                </Trans>
              </p>
              {failedStep !== undefined && (
                <p>
                  <Trans>Failed step: {failedStep}</Trans>
                </p>
              )}
              {reason !== undefined && <p>{reason}</p>}
            </>
          }
        />
      );
    case "rollback_failed":
      return (
        <Callout
          variant="destructive"
          data-outcome="rollback_failed"
          icon={<CircleXIcon aria-hidden="true" />}
          title={<Trans>The update and its rollback failed.</Trans>}
          description={
            run.target === "panel" ? (
              <Trans>
                Maintenance mode stays on. Run sudo halvo doctor on the server: it prints the steps
                to restore the previous version by hand.
              </Trans>
            ) : (
              <Trans>
                Run sudo halvod doctor on the node: it prints the steps to restore the previous
                version by hand.
              </Trans>
            )
          }
          {...(failedStep !== undefined || reason !== undefined
            ? {
                detailsLabel: <Trans>Details</Trans>,
                details: (
                  <>
                    {failedStep !== undefined && (
                      <p>
                        <Trans>Failed step: {failedStep}</Trans>
                      </p>
                    )}
                    {reason !== undefined && <p>{reason}</p>}
                  </>
                ),
              }
            : {})}
        />
      );
    default:
      return null;
  }
}

/** The redacted output of the failing step: plain text in a collapsed box. */
export function RunDetail({ detail }: { detail: string | null }) {
  if (detail === null || detail === "") return null;
  return (
    <Disclosure label={<Trans>Output of the failing step</Trans>}>
      <pre
        className="mt-1.5 max-h-80 overflow-auto rounded-md bg-subtle px-3 py-2 font-mono text-xs break-words whitespace-pre-wrap"
        data-run-detail
      >
        {detail}
      </pre>
    </Disclosure>
  );
}

/** A run with its facts, outcome, steps and output. */
export function RunView({ run, nodeName }: { run: UpdateRun; nodeName?: string }) {
  const { t, i18n } = useLingui();
  const node = nodeName ?? run.node_id ?? "";
  const from = run.from_version;
  const to = run.to_version;
  return (
    <div className="flex min-w-0 flex-col gap-4" data-run={run.id}>
      <p className="flex min-w-0 flex-wrap items-center gap-2">
        <RunStateBadge run={run} />
        <span className="min-w-0 text-sm break-words">
          {run.target === "panel" ? t`Panel` : t`Node ${node}`}
          {" · "}
          {from === null ? t`to ${to}` : t`${from} to ${to}`}
        </span>
      </p>
      <Facts>
        <Fact label={t`Started`}>{formatDateTime(run.created_at, i18n.locale)}</Fact>
        <Fact label={t`Last change`}>{formatDateTime(run.updated_at, i18n.locale)}</Fact>
        {run.finished_at !== null && (
          <Fact label={t`Finished`}>{formatDateTime(run.finished_at, i18n.locale)}</Fact>
        )}
        <Fact label={t`Channel`}>{run.channel === "beta" ? t`Beta` : t`Stable`}</Fact>
      </Facts>
      {!isRunOpen(run) && <RunOutcome run={run} />}
      {isRunOpen(run) && <RunNow run={run} />}
      <RunSteps run={run} />
      <RunDetail detail={run.detail} />
    </div>
  );
}

/** `/admin/updates/runs/$runId`: one run, followed while it is open. */
export function UpdateRunPage({ runId }: { runId: string }) {
  useHideUpdateBanner();
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.updates.read");
  const run = useQuery({ ...updateRunQueryOptions(runId), enabled: allowed });
  return (
    <>
      <BackLink to="/admin/updates">
        <Trans>Back to updates</Trans>
      </BackLink>
      <PageHeader title={t`Update run`} />
      {!allowed ? (
        <NoAccess>
          <Trans>You do not have permission to see updates.</Trans>
        </NoAccess>
      ) : (
        <div className="flex min-w-0 flex-col gap-4">
          <SectionCard title={t`Progress`}>
            <AdminQueryFrame
              query={run}
              loadingLabel={t`Loading the update run…`}
              errorTitle={t`The update run could not be loaded`}
              noAccess={<Trans>You do not have permission to see updates.</Trans>}
              notFound={<Trans>This update run does not exist or you cannot see it.</Trans>}
            >
              {(data) => <RunView run={data} />}
            </AdminQueryFrame>
          </SectionCard>
        </div>
      )}
    </>
  );
}
