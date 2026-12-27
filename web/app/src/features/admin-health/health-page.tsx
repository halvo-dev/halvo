import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ActivityIcon,
  ChevronRightIcon,
  KeyRoundIcon,
  RefreshCwIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel, StateMark } from "@/components/ui/state-mark";
import { SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import { AdminQueryFrame, Disclosure, isForbidden } from "@/features/admin/admin-ui";
import {
  checkLines,
  checkLink,
  checkTitle,
  formatAgo,
  groupChecks,
  groupTitle,
  type HealthCheck,
  type HealthGroup,
  type HealthReport,
  type HealthStatus,
  healthKeys,
  healthQueryOptions,
  statusLabel,
  summarySentence,
} from "@/features/admin-health/health-model";
import { api, type Schemas, unwrap } from "@/lib/api";
import { headingFocusClass, useDeferredHeadingFocus, useFocusReturn } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** A check state as a map symbol (DESIGN.md "Status"): ok = filled dot, warning = half circle, failed = crossed square. */
const STATE: Record<HealthStatus, MapState> = {
  ok: "running",
  warning: "starting",
  failed: "error",
};

export function StatusPill({ status }: { status: HealthStatus }) {
  const { i18n } = useLingui();
  return (
    <StateLabel state={STATE[status]} pulse={false} data-status={status}>
      {statusLabel(i18n, status)}
    </StateLabel>
  );
}

/** The current time, renewed every 30 s, for "last run 2 minutes ago". */
function useNow(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 30_000);
    return () => window.clearInterval(timer);
  }, []);
  return now;
}

/** The text link to the page where a finding is acted on (DESIGN.md: links in widgets). */
const actionLinkClass =
  "group/link inline-flex min-h-6 items-center gap-1 rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4 pointer-coarse:min-h-11";

/** A disclosure summary: a 40 px target with a chevron that turns when open. */
const summaryClass =
  "flex min-h-10 cursor-pointer list-none items-start gap-2 rounded-md text-sm pointer-coarse:min-h-11 [&::-webkit-details-marker]:hidden";

function DisclosureChevron() {
  return (
    <ChevronRightIcon
      aria-hidden="true"
      className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-open/disclosure:rotate-90 motion-reduce:transition-none"
    />
  );
}

// `/admin/health` (SPEC-0010 AC-06, D10, D11, D35; P-BASE-05; P-06 of the
// page audit, TASK-0287): a status board. A hero with one state mark and a
// sentence, the checks grouped by area with failed and warning checks first
// and spelled out from their details, OK checks folded into one line per
// group, raw details behind a disclosure; the refresh on demand (one per
// minute per admin; 429 with Retry-After, coalesced for the instance) and,
// in the right rail, the monitoring token of `GET /health`, rotated by a root
// admin in sudo mode and shown exactly once. The token lives only in this
// component's state, never in the query cache, storage or a URL (S-13).
export function HealthPage() {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const user = useCurrentUser();
  const report = useQuery(healthQueryOptions);
  const [refreshing, setRefreshing] = useState(false);
  const [refreshError, setRefreshError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const forbidden = report.isError && isForbidden(report.error);

  async function refresh() {
    if (refreshing) return;
    setRefreshing(true);
    setRefreshError(undefined);
    setStatus(t`Running every check…`);
    try {
      const next = await unwrap(api.POST("/api/application/health/refresh"));
      queryClient.setQueryData(healthKeys.report, next);
      setStatus(t`The checks were run again.`);
    } catch (error) {
      setStatus("");
      setRefreshError(failureText(i18n, error, t`The checks could not be run. Try again.`));
    } finally {
      setRefreshing(false);
    }
  }

  const runButton = (
    <Button
      variant="outline"
      className="shrink-0"
      aria-busy={refreshing || undefined}
      aria-disabled={refreshing || undefined}
      onClick={() => void refresh()}
    >
      <RefreshCwIcon aria-hidden="true" className={cn(refreshing && "motion-safe:animate-spin")} />
      {refreshing ? t`Running checks…` : t`Run checks now`}
    </Button>
  );

  return (
    <>
      <PageHeader
        title={t`Health`}
        description={<Trans>The state of the panel, its nodes and its background work.</Trans>}
      />
      <div className="grid min-w-0 grid-cols-1 gap-5 xl:grid-cols-[minmax(0,1fr)_minmax(17rem,21rem)] xl:items-start">
        <div className="flex min-w-0 flex-col gap-5">
          {/* One polite live region for the page (MWG accessible-error-announcement, progress). */}
          <p role="status" className="text-sm break-words empty:sr-only" data-run-status="">
            {status}
          </p>
          {refreshError !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {refreshError}
            </p>
          )}
          <AdminQueryFrame
            query={report}
            loadingLabel={t`Loading the health checks…`}
            errorTitle={t`The health checks could not be loaded`}
            noAccess={<Trans>You do not have permission to see the health checks.</Trans>}
            skeleton={<HealthSkeleton />}
          >
            {(data) => <Report report={data} runButton={runButton} />}
          </AdminQueryFrame>
        </div>
        {!forbidden && (
          // On a phone it follows the report: shown with it, or it would be pushed away.
          <aside
            aria-label={t`About the checks`}
            className={cn("flex min-w-0 flex-col gap-5", report.isPending && "max-xl:hidden")}
          >
            {user?.root_admin === true && <MonitoringToken />}
            <AboutChecks />
          </aside>
        )}
      </div>
    </>
  );
}

/** The loading state in the page's shape: the hero and two groups. */
function HealthSkeleton() {
  return (
    <div className="flex min-w-0 flex-col gap-5" data-health="loading">
      <div className="flex items-start gap-4 rounded-xl border bg-panel px-4 py-4 sm:px-[23px] sm:py-5">
        <Skeleton className="size-9 shrink-0 rounded-md" />
        <div className="flex min-w-0 flex-1 flex-col gap-2.5">
          <Skeleton className="h-6 w-64 max-w-full" />
          <Skeleton className="h-4 w-48 max-w-full" />
        </div>
      </div>
      <div className="flex flex-col divide-y overflow-hidden rounded-xl border bg-card">
        {["a", "b", "c"].map((key) => (
          <div key={key} className="flex flex-col gap-4 px-4 py-4 sm:px-[23px]">
            <Skeleton className="h-4 w-36" />
            <div className="flex flex-col gap-2 sm:flex-row sm:gap-6">
              <div className="flex w-52 flex-col gap-1.5">
                <Skeleton className="h-4 w-32" />
                <Skeleton className="h-3.5 w-16" />
              </div>
              <Skeleton className="h-4 w-full max-w-md" />
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}

function Report({ report, runButton }: { report: HealthReport; runButton: ReactNode }) {
  if (report.refreshed_at === null && report.checks.length === 0) {
    return (
      <EmptyState
        data-empty="health"
        icon={<ActivityIcon />}
        title={<Trans>No checks have run yet</Trans>}
        description={
          <Trans>
            The first run starts within 5 minutes of the panel start. Run the checks now to see them
            at once.
          </Trans>
        }
        action={runButton}
      />
    );
  }
  const groups = groupChecks(report.checks);
  return (
    <>
      <Summary report={report} runButton={runButton} />
      {/* One list with the areas as its sections, not a frame per area. */}
      <div className="flex min-w-0 flex-col divide-y overflow-hidden rounded-xl border bg-card">
        {groups.map((group) => (
          <GroupSection key={group.id} group={group} />
        ))}
      </div>
    </>
  );
}

/** The hero (P-06): one big state mark, the sentence, when it ran, and the run button. */
function Summary({ report, runButton }: { report: HealthReport; runButton: ReactNode }) {
  const { t, i18n } = useLingui();
  const now = useNow();
  const id = useId();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const passed = report.checks.filter((check) => check.status === "ok").length;
  const refreshed = report.refreshed_at;
  const ago =
    refreshed === null
      ? undefined
      : formatAgo((now - new Date(refreshed).getTime()) / 1000, i18n.locale);
  return (
    <section
      aria-labelledby={`${id}-title`}
      className={cn(
        "flex min-w-0 flex-col gap-5 rounded-xl border bg-panel px-4 py-4 sm:px-[23px] sm:py-5",
        report.status === "failed" && "border-destructive/40",
      )}
      data-fact="summary"
      data-status={report.status}
    >
      <div className="flex min-w-0 flex-col gap-4 sm:flex-row sm:items-start">
        <div className="flex min-w-0 flex-1 items-start gap-3 sm:gap-4">
          <StateMark state={STATE[report.status]} className="mt-0.5 size-7 sm:size-9" />
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <h2
              id={`${id}-title`}
              className="text-[1.375rem] leading-7 font-[650] text-balance break-words"
            >
              {summarySentence(i18n, report)}
            </h2>
            {refreshed !== null && ago !== undefined && (
              <p className="text-sm break-words text-muted-foreground">
                <Trans>
                  Last run <time dateTime={refreshed}>{ago}</time> (
                  {formatDateTime(refreshed, i18n.locale)}). The checks run every 5 minutes.
                </Trans>
              </p>
            )}
          </div>
        </div>
        <div className="sm:ms-auto">{runButton}</div>
      </div>
      <dl className="grid grid-cols-3 gap-4 border-t pt-4 sm:max-w-md">
        <SummaryCount
          kind="failed"
          label={t`Failed`}
          value={n(report.failed_count)}
          tone={report.failed_count > 0 ? "text-destructive" : "text-faint-foreground"}
        />
        <SummaryCount
          kind="warnings"
          label={t`Warnings`}
          value={n(report.warning_count)}
          tone={report.warning_count > 0 ? undefined : "text-faint-foreground"}
        />
        <SummaryCount kind="passed" label={t`Passed`} value={n(passed)} />
      </dl>
      {report.stale && (
        <p className="flex items-start gap-2 text-sm break-words" data-warning="stale">
          <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
          <span className="min-w-0">
            <Trans>
              The results are older than 15 minutes: the periodic run did not happen. The monitoring
              endpoint reports this as stale.
            </Trans>
          </span>
        </p>
      )}
    </section>
  );
}

function SummaryCount({
  kind,
  label,
  value,
  tone,
}: {
  kind: string;
  label: string;
  value: string;
  tone?: string | undefined;
}) {
  return (
    <div className="flex min-w-0 flex-col justify-between gap-1" data-count={kind}>
      <dt className="text-sm break-words text-muted-foreground">{label}</dt>
      <dd className={cn("text-[1.375rem] leading-7 font-[650] tabular-nums", tone)}>{value}</dd>
    </div>
  );
}

/** One area: its findings as rows, its OK checks folded into one line with the count. */
function GroupSection({ group }: { group: HealthGroup }) {
  const { i18n } = useLingui();
  const id = useId();
  const title = groupTitle(i18n, group.id);
  return (
    <section
      aria-labelledby={`${id}-title`}
      className="flex min-w-0 flex-col pb-1.5"
      data-group={group.id}
      data-status={group.status}
    >
      <h2
        id={`${id}-title`}
        className="px-4 pt-4 pb-1 text-[13px] leading-5 font-medium break-words text-muted-foreground sm:px-[23px]"
      >
        {title}
      </h2>
      <div className="flex min-w-0 flex-col">
        {group.attention.length > 0 && (
          <ul aria-label={title} className="flex min-w-0 flex-col">
            {group.attention.map((check) => (
              <CheckRow key={check.id} check={check} />
            ))}
          </ul>
        )}
        {group.ok.length > 0 && <PassedChecks checks={group.ok} />}
      </div>
    </section>
  );
}

function PassedChecks({ checks }: { checks: HealthCheck[] }) {
  const { t, i18n } = useLingui();
  const names = checks.map((check) => checkTitle(i18n, check.id)).join(", ");
  const count = new Intl.NumberFormat(i18n.locale).format(checks.length);
  return (
    <details className="group/disclosure min-w-0" data-passed="">
      <summary
        className={cn(
          summaryClass,
          "rounded-none px-4 py-2.5 pointer-coarse:py-3 sm:px-[23px] hover:bg-accent/50 focus-visible:outline-solid focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring",
        )}
      >
        {/* Marks beside the first line, also when the names wrap. */}
        <span className="flex h-5 shrink-0 items-center gap-2">
          <DisclosureChevron />
          <StateMark state="running" />
        </span>
        <span className="min-w-0 break-words">
          <span className="font-medium hyphens-none">
            {checks.length === 1 ? t`1 check passed` : t`${count} checks passed`}
          </span>
          <span className="text-muted-foreground">
            <span aria-hidden="true" className="mx-1.5">
              ·
            </span>
            <span className="sr-only">: </span>
            {names}
          </span>
        </span>
      </summary>
      <ul aria-label={t`Passed checks`} className="flex min-w-0 flex-col divide-y border-t">
        {checks.map((check) => (
          <CheckRow key={check.id} check={check} />
        ))}
      </ul>
    </details>
  );
}

function CheckRow({ check }: { check: HealthCheck }) {
  const { i18n } = useLingui();
  const user = useCurrentUser();
  const { message, facts } = checkLines(i18n, check);
  const link = check.status === "ok" ? undefined : checkLink(check);
  const showLink = link !== undefined && canPerform(user, link.permission);
  return (
    <li
      className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-1.5 px-4 py-2.5 sm:px-[23px] sm:grid-cols-[minmax(0,13rem)_minmax(0,1fr)]"
      data-check={check.id}
    >
      <div className="flex min-w-0 flex-col gap-1">
        <h3 className="min-w-0 font-medium break-words">{checkTitle(i18n, check.id)}</h3>
        <StatusPill status={check.status} />
      </div>
      <div className="flex min-w-0 flex-col gap-1.5">
        {message !== undefined && <p className="text-sm break-words">{message}</p>}
        {facts.map((sentence) => (
          <p
            key={sentence}
            className={cn(
              "text-sm break-words tabular-nums",
              message === undefined ? "text-foreground" : "font-medium",
            )}
            data-detail-sentence=""
          >
            {sentence}
          </p>
        ))}
        <div className="flex min-w-0 flex-wrap items-start gap-x-5 gap-y-1">
          {showLink && (
            <Link to={link.to} className={cn(actionLinkClass, "min-h-8 pointer-coarse:min-h-11")}>
              {i18n._(link.label)}
              <ChevronRightIcon
                aria-hidden="true"
                className="size-3.5 transition-transform group-hover/link:translate-x-0.5 rtl:group-hover/link:-translate-x-0.5 motion-reduce:transition-none"
              />
            </Link>
          )}
          <RawDetails check={check} />
        </div>
      </div>
    </li>
  );
}

/** The check as the panel sent it (§3.2: raw values only behind a disclosure). */
function RawDetails({ check }: { check: HealthCheck }) {
  const { t, i18n } = useLingui();
  // `raw`: a name sent by the panel (mono, never translated); the first three are the SPA's labels.
  const rows: { key: string; name: string; value: string; raw: boolean; mono: boolean }[] = [
    { key: "id", name: t`Check`, value: check.id, raw: false, mono: true },
    { key: "key", name: t`Message`, value: check.message_key, raw: false, mono: true },
    {
      key: "at",
      name: t`Checked`,
      value: formatDateTime(check.checked_at, i18n.locale),
      raw: false,
      mono: false,
    },
    ...check.details.map((detail) => ({
      key: `detail:${detail.name}`,
      name: detail.name,
      value: detail.value,
      raw: true,
      mono: true,
    })),
  ];
  return (
    // Beside the link while closed; open, the values take the whole row.
    <Disclosure className="open:basis-full" data-raw="" label={<Trans>Raw data</Trans>}>
      <dl className="mt-1 grid grid-cols-1 gap-x-4 [font-variant-ligatures:none] gap-y-0.5 rounded-md bg-subtle px-3 py-2 text-sm sm:grid-cols-[minmax(0,12rem)_minmax(0,1fr)]">
        {rows.map((row) => (
          <div key={row.key} className="contents">
            <dt
              className={cn(
                "break-all text-muted-foreground",
                row.raw ? "font-mono text-xs" : "text-xs",
              )}
              translate={row.raw ? "no" : undefined}
            >
              {row.name}
            </dt>
            <dd
              className={cn("mb-1 min-w-0 break-all sm:mb-0", row.mono && "font-mono text-xs")}
              translate={row.mono ? "no" : undefined}
            >
              {row.value}
            </dd>
          </div>
        ))}
      </dl>
    </Disclosure>
  );
}

/** The rail's short explanation of the cadence and the limits (D10, D11, D35). */
function AboutChecks() {
  const { t } = useLingui();
  return (
    <SectionCard title={t`How the checks run`}>
      <ul className="flex min-w-0 list-disc flex-col gap-2 ps-5 text-sm break-words text-muted-foreground marker:text-faint-foreground">
        <li>
          <Trans>The panel runs every check every 5 minutes and keeps the last result.</Trans>
        </li>
        <li>
          <Trans>Results older than 15 minutes count as stale.</Trans>
        </li>
        <li>
          <Trans>Each admin can run the checks by hand once a minute.</Trans>
        </li>
        <li>
          <Trans>A failed check shows as a badge in the navigation.</Trans>
        </li>
      </ul>
    </SectionCard>
  );
}

// Passed as values: angle brackets in a message would be parsed as tags.
const TOKEN_HEADER = "X-Halvo-Health-Token";
const CLI_COMMAND = "halvo health token rotate";

function MonitoringToken() {
  const { t } = useLingui();
  const [confirming, setConfirming] = useState(false);
  const [created, setCreated] = useState<Schemas["HealthTokenCreated"] | undefined>(undefined);
  const createRef = useRef<HTMLButtonElement>(null);
  const returnFocus = useFocusReturn();
  return (
    <SectionCard
      title={t`Monitoring endpoint`}
      description={
        <Trans>
          Monitoring tools call{" "}
          <code translate="no" className="font-mono text-xs">
            GET /health
          </code>{" "}
          with the header{" "}
          <code translate="no" className="font-mono text-xs whitespace-nowrap">
            {TOKEN_HEADER}
          </code>
          . It answers 200 when every check passes and 503 otherwise, with only the IDs of failed
          checks. Without the right token it answers 404.
        </Trans>
      }
    >
      {created !== undefined ? (
        <TokenPanel
          token={created.token}
          onDone={() => {
            setCreated(undefined);
            // WCAG 2.4.3: the panel disappears; the focus goes to the button that replaced it.
            returnFocus(createRef);
          }}
        />
      ) : (
        <div className="flex min-w-0 flex-col gap-3">
          <p className="text-sm break-words">
            <Trans>
              A new token replaces the current one at once; monitoring with the old token then gets
              404. On the server,{" "}
              <code translate="no" className="font-mono text-xs whitespace-nowrap">
                {CLI_COMMAND}
              </code>{" "}
              does the same.
            </Trans>
          </p>
          <Button
            ref={createRef}
            variant="outline"
            className="keeps-label self-start"
            onClick={() => setConfirming(true)}
          >
            <KeyRoundIcon aria-hidden="true" />
            <Trans>Create a new token</Trans>
          </Button>
        </div>
      )}
      <SudoConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={t`Create a new monitoring token?`}
        description={t`The current token stops working at once. Only root admins can do this, after confirming their identity.`}
        confirmLabel={t`Create token`}
        pendingLabel={t`Creating…`}
        destructive={false}
        onConfirm={async () => {
          setCreated(await unwrap(api.POST("/api/application/health/token")));
        }}
      />
    </SectionCard>
  );
}

function TokenPanel({ token, onDone }: { token: string; onDone: () => void }) {
  const { t } = useLingui();
  const id = useId();
  const panelRef = useRef<HTMLElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  useDeferredHeadingFocus(headingRef, panelRef);

  return (
    <section
      ref={panelRef}
      aria-labelledby={`${id}-heading`}
      className="flex min-w-0 flex-col gap-4 rounded-xl border border-warning-solid/50 bg-warning-soft p-4"
      data-secret-panel=""
    >
      <h3
        id={`${id}-heading`}
        ref={headingRef}
        tabIndex={-1}
        className={cn("flex items-center gap-2 text-base font-semibold", headingFocusClass)}
      >
        <KeyRoundIcon aria-hidden="true" className="size-5 shrink-0" />
        {t`New monitoring token`}
      </h3>
      <p className="text-sm break-words">
        <Trans>
          Copy the token now and store it in your monitoring tool. It is shown only this once; Halvo
          keeps only a hash of it.
        </Trans>
      </p>
      <div className="flex min-w-0 flex-col gap-1.5">
        <Label htmlFor={`${id}-token`}>{t`Token`}</Label>
        <div className="flex min-w-0 flex-col gap-2">
          <Input
            ref={inputRef}
            id={`${id}-token`}
            readOnly
            value={token}
            autoComplete="off"
            spellCheck={false}
            translate="no"
            className="h-10 min-w-0 font-mono"
            onFocus={(event) => event.currentTarget.select()}
          />
          <CopyButton
            value={token}
            className="shrink-0"
            onFailed={() => inputRef.current?.select()}
          />
        </div>
      </div>
      <Button
        size="wrap"
        type="button"
        className="max-w-full self-start text-start"
        onClick={onDone}
      >
        {t`I have stored the token`}
      </Button>
    </section>
  );
}

/**
 * The health badge of the navigation (D10: it counts failed checks). Only for
 * a session that may read the health checks; absent while everything passes.
 */
export function HealthNavBadge({ enabled }: { enabled: boolean }) {
  const { t, i18n } = useLingui();
  const report = useQuery({ ...healthQueryOptions, enabled });
  const failed = report.data?.failed_count ?? 0;
  if (!enabled || failed === 0) return null;
  const count = new Intl.NumberFormat(i18n.locale).format(failed);
  return (
    <span
      className="ms-auto inline-flex min-w-6 items-center justify-center rounded-full bg-destructive px-1.5 text-xs font-semibold text-destructive-foreground"
      data-badge="health"
    >
      <span aria-hidden="true">{count}</span>
      <span className="sr-only">
        {failed === 1 ? t`(1 check failed)` : t`(${count} checks failed)`}
      </span>
    </span>
  );
}
