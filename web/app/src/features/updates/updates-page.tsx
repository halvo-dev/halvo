// `/admin/updates` (SPEC-0012 AC-08; P-BASE-07, D-SYS-10; D9–D17, D41,
// D49): the installed version, the stored result of the last channel index
// check with "check now", the available release with its plain-text
// changelog and the preflight, the panel update with its progress and
// rollback result, the node updates and the latest runs. Reading needs
// admin.updates.read, starting admin.updates.manage in sudo mode; the panel
// and the root helper decide every request (S-01). Changelog, preflight and
// run details are plain text (T-B07).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  CircleCheckIcon,
  CircleXIcon,
  InfoIcon,
  RefreshCwIcon,
  TriangleAlertIcon,
  WrenchIcon,
} from "lucide-react";
import { type ReactNode, useId, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { Fact, Facts } from "@/components/facts";
import { PageHeader } from "@/components/layout/page-header";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import {
  AdminQueryFrame,
  Disclosure,
  NoAccess,
  ToneState,
  touchAreaClass,
} from "@/features/admin/admin-ui";
import { checkboxClass } from "@/features/eggs/form-fields";
import { useAllNodes } from "@/features/nodes/node-queries";
import { Pill } from "@/features/resources/resource-ui";
import { ManualUpdateLink, runsAsImage } from "@/features/updates/node-self-update";
import { useHideUpdateBanner } from "@/features/updates/update-banner";
import {
  COMPATIBILITY_LABELS,
  COMPOSE_UPDATE_COMMAND,
  compatibilityTone,
  heldRun,
  INDEX_STATE_LABELS,
  isRunWatched,
  isSelfUpdateOffRun,
  nodeSelfUpdateOff,
  nodeUpdatable,
  openPanelRun,
  PREFLIGHT_LABELS,
  rollbackFailedRun,
} from "@/features/updates/update-model";
import { updateKeys, updatesQueryOptions } from "@/features/updates/update-queries";
import { HeldRunCallout, RunStateBadge, RunView } from "@/features/updates/update-run";
import {
  api,
  type NodeUpdateState,
  type UpdateOverview,
  type UpdateRelease,
  type UpdateRun,
  unwrap,
} from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export function UpdatesPage() {
  useHideUpdateBanner();
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.updates.read");
  const overview = useQuery({ ...updatesQueryOptions, enabled: allowed });
  return (
    <>
      <PageHeader
        title={t`Updates`}
        description={<Trans>New Halvo versions for the panel and the nodes.</Trans>}
        info={<Trans>Every release is signed and checked before it is installed.</Trans>}
      />
      {!allowed ? (
        <NoAccess>
          <Trans>You do not have permission to see updates.</Trans>
        </NoAccess>
      ) : (
        <div className="flex min-w-0 flex-col gap-5">
          <AdminQueryFrame
            query={overview}
            loadingLabel={t`Loading updates…`}
            errorTitle={t`The update information could not be loaded`}
            noAccess={<Trans>You do not have permission to see updates.</Trans>}
          >
            {(data) => <UpdatesBody overview={data} />}
          </AdminQueryFrame>
        </div>
      )}
    </>
  );
}

function UpdatesBody({ overview }: { overview: UpdateOverview }) {
  const user = useCurrentUser();
  const canManage = canPerform(user, "admin.updates.manage");
  const panelRun = openPanelRun(overview);
  return (
    <>
      <UpdateNotices overview={overview} />
      {/* TASK-0304 (density rule 3): from 1280 px the new version and
          the nodes fill the main column; the installed version and the latest
          updates are the rail beside them. */}
      <div className="grid min-w-0 gap-5 xl:grid-cols-[minmax(0,1fr)_minmax(20rem,26rem)] xl:items-start">
        <div className="flex min-w-0 flex-col gap-5">
          <AvailableSection overview={overview} canManage={canManage} panelRun={panelRun} />
          <NodesSection overview={overview} canManage={canManage} />
        </div>
        <div className="flex min-w-0 flex-col gap-5">
          <InstalledSection overview={overview} canManage={canManage} />
          <HistorySection overview={overview} />
        </div>
      </div>
    </>
  );
}

/** Notices that block or explain updating (D9, D12, D13, D14, D32). */
function UpdateNotices({ overview }: { overview: UpdateOverview }) {
  const failedRollback = rollbackFailedRun(overview);
  const held = heldRun(overview);
  const notices: ReactNode[] = [];
  if (held !== undefined) {
    notices.push(
      <HeldRunCallout
        key="held"
        run={held}
        data-notice="update-held"
        link={
          <Link
            to="/admin/updates/runs/$runId"
            params={{ runId: held.id }}
            className="inline-flex min-h-6 items-center font-medium underline underline-offset-3"
          >
            <Trans>Open the update run</Trans>
          </Link>
        }
      />,
    );
  }
  if (failedRollback !== undefined) {
    notices.push(
      <Alert key="rollback" variant="destructive" data-notice="rollback-failed">
        <CircleXIcon aria-hidden="true" />
        <AlertTitle>
          <Trans>An update and its rollback failed</Trans>
        </AlertTitle>
        <AlertDescription className="break-words">
          <Trans>
            The previous version could not be restored automatically. Run sudo halvo doctor on the
            server: it prints the steps to restore it by hand.
          </Trans>
        </AlertDescription>
      </Alert>,
    );
  }
  if (overview.maintenance) {
    notices.push(
      <Alert key="maintenance" data-notice="maintenance-on">
        <WrenchIcon aria-hidden="true" />
        <AlertTitle>
          <Trans>Maintenance mode is on</Trans>
        </AlertTitle>
        <AlertDescription className="break-words">
          <Trans>
            Users see a maintenance notice and cannot use the panel. Admins who may manage updates
            keep working. Running game servers are not affected.
          </Trans>
        </AlertDescription>
      </Alert>,
    );
  }
  if (overview.self_update !== "enabled") {
    notices.push(
      // TASK-0309 (density rule 10): with Compose, the command sits behind
      // "Show the command"; the HALVO_SELF_UPDATE case is one short line.
      <Callout
        key="self-update"
        data-notice={`self-update-${overview.self_update}`}
        icon={<InfoIcon aria-hidden="true" />}
        title={<Trans>Updating from the panel is turned off</Trans>}
        description={
          overview.self_update === "disabled_compose" ? (
            <Trans>This panel runs with Docker Compose; update it on the server.</Trans>
          ) : (
            <Trans>
              The server configuration sets HALVO_SELF_UPDATE=disabled. New versions are still shown
              here; install them on the server.
            </Trans>
          )
        }
        {...(overview.self_update === "disabled_compose"
          ? {
              detailsLabel: <Trans>Show the command</Trans>,
              details: (
                <>
                  <p>
                    <Trans>
                      This panel runs with Docker Compose. Update it on the server in the Compose
                      directory:
                    </Trans>
                  </p>
                  <pre
                    translate="no"
                    className="max-w-full self-stretch overflow-x-auto rounded-md bg-muted px-3 py-2 font-mono text-xs whitespace-pre-wrap"
                  >
                    {COMPOSE_UPDATE_COMMAND}
                  </pre>
                </>
              ),
            }
          : {})}
      />,
    );
  }
  if (!overview.release_keys.present) {
    notices.push(
      <Alert key="keys" variant="destructive" data-notice="release-keys-missing">
        <CircleXIcon aria-hidden="true" />
        <AlertTitle>
          <Trans>This build has no release keys</Trans>
        </AlertTitle>
        <AlertDescription className="break-words">
          <Trans>
            Without release keys Halvo cannot check signed releases, so it cannot update itself.
            Install an official build.
          </Trans>
        </AlertDescription>
      </Alert>,
    );
  }
  if (notices.length === 0) return null;
  return <div className="flex min-w-0 flex-col gap-3">{notices}</div>;
}

function IndexStatePill({ overview }: { overview: UpdateOverview }) {
  const { i18n } = useLingui();
  const { state } = overview.index;
  const tone =
    state === "fresh"
      ? "good"
      : state === "never_checked"
        ? "neutral"
        : state === "unreachable" || state === "expired"
          ? "warn"
          : "bad";
  return (
    <ToneState tone={tone} data-index-state={state}>
      {i18n._(INDEX_STATE_LABELS[state])}
    </ToneState>
  );
}

function InstalledSection({
  overview,
  canManage,
}: {
  overview: UpdateOverview;
  canManage: boolean;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const [pending, setPending] = useState(false);
  const [message, setMessage] = useState<{ ok: boolean; text: string } | undefined>(undefined);
  const { index } = overview;
  const checkedAt = index.checked_at === null ? "" : formatDateTime(index.checked_at, i18n.locale);

  async function check() {
    if (pending) return;
    setPending(true);
    setMessage(undefined);
    try {
      await unwrap(api.POST("/api/application/updates/check"));
      setMessage({
        ok: true,
        text: t`The check was started. The result appears here in a moment.`,
      });
      // The job runs in the background (202); read the stored result again shortly.
      setTimeout(() => {
        void queryClient.invalidateQueries({ queryKey: updateKeys.overview() });
      }, 3_000);
    } catch (error) {
      setMessage({
        ok: false,
        text: failureText(i18n, error, t`The check could not be started.`),
      });
    } finally {
      setPending(false);
    }
  }

  return (
    <SectionCard title={t`Installed version`}>
      <Facts>
        <Fact label={t`Panel version`}>
          <span data-installed-version>{overview.current.version}</span>
        </Fact>
        <Fact label={t`Node protocol`}>{overview.current.contract_version}</Fact>
        <Fact label={t`Update channel`}>
          <span className="flex min-w-0 flex-wrap items-center gap-x-3">
            {overview.channel === "beta" ? t`Beta` : t`Stable`}
            <Link
              to="/admin/settings"
              className={cn(
                touchAreaClass,
                "inline-flex min-h-6 items-center rounded-sm text-primary hover:underline hover:underline-offset-4",
              )}
            >
              <Trans>Change in the settings</Trans>
            </Link>
          </span>
        </Fact>
        <Fact label={t`Update information`}>
          <span className="flex min-w-0 flex-wrap items-center gap-2">
            <IndexStatePill overview={overview} />
            {index.checked_at !== null && (
              <span className="text-muted-foreground">{t`Checked ${checkedAt}`}</span>
            )}
          </span>
        </Fact>
        {index.expires_at !== null && (
          <Fact label={t`Valid until`}>{formatDateTime(index.expires_at, i18n.locale)}</Fact>
        )}
        {overview.release_keys.key_ids.length > 0 && (
          <Fact label={t`Release keys`}>
            <span className="font-mono text-xs break-all">
              {overview.release_keys.key_ids.join(", ")}
            </span>
          </Fact>
        )}
      </Facts>
      <IndexExplanation overview={overview} />
      {canManage && (
        <Button
          variant="outline"
          className="self-start"
          aria-busy={pending}
          aria-disabled={pending}
          onClick={() => void check()}
        >
          <RefreshCwIcon aria-hidden="true" />
          {pending ? t`Checking…` : t`Check for updates now`}
        </Button>
      )}
      <div role="status" aria-live="polite" className="text-sm empty:sr-only">
        {message !== undefined && (
          <p className={message.ok ? undefined : "text-destructive"}>{message.text}</p>
        )}
      </div>
    </SectionCard>
  );
}

/** What a non-fresh index means (D2, D48, D49(4)): the reason, with the code's text. */
function IndexExplanation({ overview }: { overview: UpdateOverview }) {
  const { i18n } = useLingui();
  const { state, error_code: code } = overview.index;
  if (state === "fresh") return null;
  const reason = code === null ? undefined : problemMessage(i18n, code);
  return (
    <p className="text-sm break-words text-muted-foreground" data-index-explanation={state}>
      {state === "never_checked" ? (
        <Trans>Halvo has not looked for new versions yet. It checks once a day.</Trans>
      ) : state === "expired" ? (
        <Trans>
          The update information is outdated, so no update can be installed. Check again; if this
          stays, the release server may be down.
        </Trans>
      ) : state === "unreachable" ? (
        <Trans>
          The release server could not be reached at the last check. The information shown is from
          the check before.
        </Trans>
      ) : (
        <Trans>
          The update information was not trusted, so no update can be installed. Nothing was
          changed.
        </Trans>
      )}
      {reason !== undefined && ` ${reason}`}
    </p>
  );
}

function PreflightList({ overview }: { overview: UpdateOverview }) {
  const { t, i18n } = useLingui();
  const preflight = overview.preflight;
  if (preflight === null) return null;
  const checkedAt = formatDateTime(preflight.checked_at, i18n.locale);
  const list = (
    <>
      <ul className="flex min-w-0 flex-col gap-1.5">
        {preflight.checks.map((check) => (
          <li
            key={check.check}
            className="flex min-w-0 items-start gap-2 text-sm"
            data-preflight-check={check.check}
            data-preflight-status={check.status}
          >
            {check.status === "ok" ? (
              <CircleCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-success" />
            ) : (
              <CircleXIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-destructive" />
            )}
            <span className="min-w-0 break-words">
              {i18n._(PREFLIGHT_LABELS[check.check])}
              <span className="sr-only">: </span>
              <span className="text-muted-foreground">
                {" · "}
                {check.status === "ok" ? t`passed` : t`failed`}
              </span>
              {check.detail !== "" && (
                <span className="block text-muted-foreground">{check.detail}</span>
              )}
            </span>
          </li>
        ))}
      </ul>
      <p className="text-xs text-muted-foreground">{t`Checked ${checkedAt}`}</p>
    </>
  );
  // Nothing to decide while all pass: one line that opens. A failure stands open.
  return preflight.ok ? (
    <Disclosure
      data-preflight="ok"
      label={
        <span className="flex items-center gap-1.5 text-foreground">
          <CircleCheckIcon aria-hidden="true" className="size-4 shrink-0 text-success" />
          {t`Checks before the update: all passed`}
        </span>
      }
    >
      <div className="mt-1 flex min-w-0 flex-col gap-2">{list}</div>
    </Disclosure>
  ) : (
    <div className="flex min-w-0 flex-col gap-2" data-preflight="failed">
      <h3 className="text-sm font-medium">{t`Checks before the update`}</h3>
      {list}
    </div>
  );
}

/** Why the panel update cannot start right now, or undefined when it can be offered. */
function panelBlocker(overview: UpdateOverview, panelRun: UpdateRun | undefined) {
  if (panelRun !== undefined) return "running" as const;
  if (overview.self_update !== "enabled") return "disabled" as const;
  if (overview.index.state !== "fresh") return "index" as const;
  if (overview.preflight !== null && !overview.preflight.ok) return "preflight" as const;
  return undefined;
}

function AvailableSection({
  overview,
  canManage,
  panelRun,
}: {
  overview: UpdateOverview;
  canManage: boolean;
  panelRun: UpdateRun | undefined;
}) {
  const { t, i18n } = useLingui();
  const release = overview.available;
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [confirming, setConfirming] = useState(false);
  const [started, setStarted] = useState<string | undefined>(undefined);
  const startedRef = useRef(false);
  const queryClient = useQueryClient();
  const reasonId = useId();

  if (release === null) {
    return (
      <SectionCard title={t`New version`}>
        {panelRun !== undefined ? (
          <PanelRunProgress run={panelRun} />
        ) : (
          <p className="text-sm text-muted-foreground" data-empty="available">
            {overview.index.state === "fresh" ? (
              <Trans>Halvo is up to date.</Trans>
            ) : (
              <Trans>No new version is known. Check for updates to look again.</Trans>
            )}
          </p>
        )}
      </SectionCard>
    );
  }
  const blocker = panelBlocker(overview, panelRun);
  const version = release.version;
  const released = formatDateTime(release.released_at, i18n.locale);
  const minimum = release.min_upgrade_from;

  async function start(target: UpdateRelease) {
    await unwrap(api.POST("/api/application/updates/panel", { body: { version: target.version } }));
    startedRef.current = true;
    setStarted(t`The update to ${target.version} was started.`);
    await queryClient.invalidateQueries({ queryKey: updateKeys.overview() });
  }

  return (
    <SectionCard
      title={t`New version ${version}`}
      description={
        <Trans>
          Released {released} · updates from version {minimum} or newer
        </Trans>
      }
    >
      <div className="flex min-w-0 flex-col gap-4" data-available={version}>
        <div className="flex min-w-0 flex-col gap-2">
          <h3 className="text-sm font-medium">
            <Trans>What is new</Trans>
          </h3>
          {/* D1, D9: the changelog is plain text from the signed manifest, never markup. */}
          <pre
            className="max-h-96 overflow-auto rounded-md border bg-muted/40 px-3 py-2 font-sans text-sm break-words whitespace-pre-wrap"
            data-changelog
          >
            {release.changelog === "" ? t`No changes listed.` : release.changelog}
          </pre>
        </div>
        <PreflightList overview={overview} />
        {panelRun !== undefined ? (
          <PanelRunProgress run={panelRun} />
        ) : (
          canManage && (
            <div className="flex min-w-0 flex-col items-start gap-2">
              <Button
                size="wrap"
                disabled={blocker !== undefined}
                aria-describedby={blocker !== undefined ? reasonId : undefined}
                onClick={() => setConfirming(true)}
              >
                {t`Update the panel to ${version}`}
              </Button>
              {blocker !== undefined && (
                <p id={reasonId} className="text-sm text-muted-foreground" data-reason={blocker}>
                  {blocker === "disabled" ? (
                    <Trans>Updating from the panel is turned off on this server.</Trans>
                  ) : blocker === "index" ? (
                    <Trans>The update information must be up to date first.</Trans>
                  ) : blocker === "preflight" ? (
                    <Trans>Fix the failed checks first.</Trans>
                  ) : (
                    <Trans>An update is running.</Trans>
                  )}
                </p>
              )}
            </div>
          )
        )}
        <div role="status" aria-live="polite" className="text-sm empty:sr-only">
          {started !== undefined && <p>{started}</p>}
        </div>
      </div>
      <h3 ref={headingRef} tabIndex={-1} className="sr-only">
        {t`Panel update`}
      </h3>
      <SudoConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        destructive={false}
        title={t`Update the panel to ${version}?`}
        description={
          <Trans>
            Halvo backs up the database, switches to maintenance mode, installs the new version and
            checks that it starts, then watches it for about 30 seconds. If anything fails, the
            previous version is restored. Users cannot use the panel for a short time, usually a few
            seconds; running game servers keep running.
          </Trans>
        }
        confirmLabel={t`Start the update`}
        pendingLabel={t`Starting…`}
        // The trigger after Escape; the section heading once the run started (the trigger is gone).
        finalFocus={() => (startedRef.current ? headingRef.current : true) ?? true}
        onConfirm={() => start(release)}
      />
    </SectionCard>
  );
}

function PanelRunProgress({ run }: { run: UpdateRun }) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-2" data-panel-run={run.id}>
      <h3 className="text-sm font-medium">
        {isRunWatched(run) ? t`Panel updated, being watched` : t`Panel update in progress`}
      </h3>
      <RunView run={run} />
    </div>
  );
}

function NodeRow({
  node,
  selectable,
  blocked,
  selfUpdateOff,
  image,
  selected,
  onSelect,
  onOfferAgain,
}: {
  node: NodeUpdateState;
  selectable: boolean;
  /** It would be offered, but self-update is off on it: a disabled box with the reason (TASK-0327). */
  blocked: boolean;
  selfUpdateOff: boolean;
  /** The daemon runs as a Docker image: the panel offers no update (TASK-0685). */
  image: boolean;
  selected: boolean;
  onSelect: (selected: boolean) => void;
  /** The admin says self-update is on again: offer this node until its next run (TASK-0327). */
  onOfferAgain?: (() => void) | undefined;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const reasonId = useId();
  const boxRef = useRef<HTMLInputElement>(null);
  const version = node.version ?? t`unknown`;
  const contract = node.contract_version ?? t`unknown`;
  const labelled = selectable || blocked;

  function offerAgain() {
    if (onOfferAgain === undefined) return;
    // The box turns enabled in this render; focus it so the keyboard stays in the row.
    flushSync(onOfferAgain);
    boxRef.current?.focus();
  }

  return (
    <li
      className="flex min-w-0 items-start gap-3 py-3 first:pt-0 last:pb-0"
      data-node-update={node.node_id}
    >
      {labelled ? (
        <input
          ref={boxRef}
          id={id}
          type="checkbox"
          className={checkboxClass}
          checked={selectable && selected}
          disabled={!selectable}
          aria-describedby={blocked ? reasonId : undefined}
          onChange={(event) => onSelect(event.currentTarget.checked)}
        />
      ) : (
        <span aria-hidden="true" className="size-4 shrink-0" />
      )}
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <p className="flex min-w-0 flex-wrap items-center gap-2">
          {labelled ? (
            <label htmlFor={id} className="min-w-0 font-medium break-all">
              {node.name}
            </label>
          ) : (
            <span className="min-w-0 font-medium break-all">{node.name}</span>
          )}
          <Pill
            tone={compatibilityTone(node.compatibility)}
            data-compatibility={node.compatibility}
          >
            {i18n._(COMPATIBILITY_LABELS[node.compatibility])}
          </Pill>
          {!node.online && (
            <Pill tone="warn" data-badge="offline">
              {t`Offline`}
            </Pill>
          )}
          {image ? (
            <ToneState tone="neutral" data-deployment="image">
              {t`Docker image`}
            </ToneState>
          ) : selfUpdateOff ? (
            <ToneState tone="neutral" data-self-update="off">
              {t`Self-update off`}
            </ToneState>
          ) : (
            node.run !== null && <RunStateBadge run={node.run} />
          )}
        </p>
        <p className="text-sm break-words text-muted-foreground">
          {t`Daemon ${version} · protocol ${contract}`}
        </p>
        {node.compatibility === "outdated" && (
          <p className="text-sm break-words" data-hint="outdated">
            <Trans>
              This node is too old to be updated from the panel. Run the node install script on the
              node again; it installs the current daemon and keeps the servers.
            </Trans>
          </p>
        )}
        {image && (
          <div
            className="flex min-w-0 flex-col items-start gap-1.5 text-sm"
            data-hint="deployment-image"
          >
            <p className="break-words">
              <Trans>This node runs as a Docker image. Update it on its host.</Trans>
            </p>
            <Link
              to="/admin/nodes/$nodeId"
              params={{ nodeId: node.node_id }}
              className="inline-flex min-h-6 max-w-full items-center rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4 pointer-coarse:min-h-11"
            >
              {t`Commands for ${node.name}`}
            </Link>
          </div>
        )}
        {selfUpdateOff && (
          <div
            className="flex min-w-0 flex-col items-start gap-1.5 text-sm"
            data-hint="self-update-off"
          >
            <p id={reasonId} className="break-words">
              <Trans>
                Self-update turned off on this node. Update its packages on the node itself.
              </Trans>
            </p>
            <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
              <ManualUpdateLink />
              {onOfferAgain !== undefined && (
                <Button variant="outline" size="sm" onClick={offerAgain}>
                  <Trans>Offer the update again</Trans>
                </Button>
              )}
            </div>
          </div>
        )}
        {node.run !== null && (
          <Link
            to="/admin/updates/runs/$runId"
            params={{ runId: node.run.id }}
            className="inline-flex min-h-6 items-center self-start rounded-sm text-sm text-primary hover:underline hover:underline-offset-4 pointer-coarse:min-h-11"
          >
            {t`Details of the last update of ${node.name}`}
          </Link>
        )}
      </div>
    </li>
  );
}

function NodesSection({ overview, canManage }: { overview: UpdateOverview; canManage: boolean }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  // TASK-0327: refused runs the admin chose to look past (self-update is on
  // again); a newer refused run has a new ID and shows the state again.
  const [overridden, setOverridden] = useState<ReadonlySet<string>>(new Set());
  const [confirming, setConfirming] = useState(false);
  const [message, setMessage] = useState<string | undefined>(undefined);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const startedRef = useRef(false);
  const release = overview.available;
  const target = release?.version ?? overview.current.version;
  // TASK-0685: the update overview does not say how a daemon is installed. If
  // the nodes cannot be read, the panel still refuses such an update.
  const { nodes } = useAllNodes(overview.nodes.length > 0);
  const images = new Set(nodes.filter(runsAsImage).map((node) => node.id));
  const inImage = (node: NodeUpdateState) => images.has(node.node_id);
  const selfUpdateOff = (node: NodeUpdateState) =>
    !inImage(node) && nodeSelfUpdateOff(node) && node.run !== null && !overridden.has(node.run.id);
  const offerable = (node: NodeUpdateState) =>
    offer && nodeUpdatable(node) && node.version !== target && !inImage(node);
  const updatable = overview.nodes.filter(
    (node) => nodeUpdatable(node) && !selfUpdateOff(node) && !inImage(node),
  );
  const chosen = updatable.filter((node) => selected.has(node.node_id));
  const count = chosen.length;
  const countText = new Intl.NumberFormat(i18n.locale).format(count);
  const offer = canManage && overview.self_update === "enabled" && overview.index.state === "fresh";

  function toggle(nodeId: string, on: boolean) {
    setSelected((current) => {
      const next = new Set(current);
      if (on) next.add(nodeId);
      else next.delete(nodeId);
      return next;
    });
  }

  async function start() {
    const runs = await unwrap(
      api.POST("/api/application/updates/nodes", {
        body: { node_ids: chosen.map((node) => node.node_id), version: target },
      }),
    );
    startedRef.current = true;
    setSelected(new Set());
    const started = runs.data.length;
    setMessage(
      started === 1
        ? t`The update of 1 node was started.`
        : t`The update of ${started} nodes was started.`,
    );
    await queryClient.invalidateQueries({ queryKey: updateKeys.overview() });
  }

  return (
    <SectionCard
      title={t`Nodes`}
      description={
        <Trans>
          Update the panel first, then the nodes. Each node installs the daemon itself and restores
          the previous one if the new daemon does not come back.
        </Trans>
      }
    >
      <h3 ref={headingRef} tabIndex={-1} className="sr-only">
        {t`Node updates`}
      </h3>
      {overview.nodes.length === 0 ? (
        <p className="text-sm text-muted-foreground" data-empty="nodes">
          <Trans>There are no nodes you can see.</Trans>
        </p>
      ) : (
        <ul aria-label={t`Nodes`} className="flex min-w-0 flex-col divide-y">
          {overview.nodes.map((node) => (
            <NodeRow
              key={node.node_id}
              node={node}
              selectable={offerable(node) && !selfUpdateOff(node)}
              blocked={offerable(node) && selfUpdateOff(node)}
              selfUpdateOff={selfUpdateOff(node)}
              image={inImage(node)}
              selected={selected.has(node.node_id)}
              onSelect={(on) => toggle(node.node_id, on)}
              onOfferAgain={
                offerable(node) && selfUpdateOff(node)
                  ? () => {
                      const runId = node.run?.id;
                      if (runId === undefined) return;
                      setOverridden((current) => new Set(current).add(runId));
                    }
                  : undefined
              }
            />
          ))}
        </ul>
      )}
      {offer && updatable.length > 0 && (
        <div className="flex min-w-0 flex-wrap items-center gap-3">
          <Button size="wrap" disabled={chosen.length === 0} onClick={() => setConfirming(true)}>
            {t`Update the chosen nodes to ${target}`}
          </Button>
          <span className="text-sm text-muted-foreground">{t`${countText} chosen`}</span>
        </div>
      )}
      <div role="status" aria-live="polite" className="text-sm empty:sr-only">
        {message !== undefined && <p>{message}</p>}
      </div>
      <SudoConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        destructive={false}
        title={
          count === 1 ? t`Update 1 node to ${target}?` : t`Update ${count} nodes to ${target}?`
        }
        description={
          <Trans>
            The daemon restarts on each node; running game servers keep running. At most three nodes
            update at the same time, the others wait.
          </Trans>
        }
        confirmLabel={t`Update the nodes`}
        pendingLabel={t`Starting…`}
        // The trigger after Escape; the section heading once the run started (the trigger is gone).
        finalFocus={() => (startedRef.current ? headingRef.current : true) ?? true}
        onConfirm={start}
      >
        <ul className="flex flex-col gap-1 text-sm">
          {chosen.map((node) => (
            <li key={node.node_id} className="break-all">
              {node.name}
            </li>
          ))}
        </ul>
      </SudoConfirmDialog>
    </SectionCard>
  );
}

function HistorySection({ overview }: { overview: UpdateOverview }) {
  const { t, i18n } = useLingui();
  const nodeNames = new Map(overview.nodes.map((node) => [node.node_id, node.name]));
  return (
    <SectionCard title={t`Latest updates`}>
      {overview.runs.length === 0 ? (
        <p className="text-sm text-muted-foreground" data-empty="runs">
          <Trans>No update has run yet.</Trans>
        </p>
      ) : (
        <ul aria-label={t`Latest updates`} className="flex min-w-0 flex-col divide-y">
          {overview.runs.map((run) => {
            const node = run.node_id === null ? "" : (nodeNames.get(run.node_id) ?? run.node_id);
            const what = run.target === "panel" ? t`Panel` : t`Node ${node}`;
            const to = run.to_version;
            return (
              <li
                key={run.id}
                className="flex min-w-0 flex-col gap-1 py-3 first:pt-0 last:pb-0"
                data-history={run.id}
              >
                <p className="flex min-w-0 flex-wrap items-center gap-2">
                  <Link
                    to="/admin/updates/runs/$runId"
                    params={{ runId: run.id }}
                    className={cn(
                      touchAreaClass,
                      "inline-flex min-h-6 max-w-full min-w-0 items-center rounded-sm text-primary break-words hover:underline hover:underline-offset-4",
                    )}
                  >
                    {t`${what} to ${to}`}
                  </Link>
                  <RunStateBadge run={run} />
                </p>
                <p className="text-sm text-muted-foreground">
                  {formatDateTime(run.created_at, i18n.locale)}
                  {run.error_code !== null && (
                    <span
                      className="block break-words"
                      data-self-update={isSelfUpdateOffRun(run) ? "off" : undefined}
                    >
                      {isSelfUpdateOffRun(run)
                        ? t`Self-update turned off on this node.`
                        : problemMessage(i18n, run.error_code)}
                    </span>
                  )}
                </p>
              </li>
            );
          })}
        </ul>
      )}
      {overview.runs.some((run) => run.state === "rolled_back") && (
        <p className="flex items-start gap-2 text-sm text-muted-foreground">
          <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <Trans>After a rollback the previous version runs again.</Trans>
        </p>
      )}
    </SectionCard>
  );
}
