// TASK-0596 (F2-AO-14): the diagnostics bundle of a node, one text for a bug
// report or for support. What is in it and what is always blacked out stands
// before the button; what was really blacked out, the text itself and the
// download stand under the result. The panel keeps only the latest bundle, and
// nothing leaves it unless an admin uploads it (SPEC-0010 D58).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { DownloadIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { useMinuteNow } from "@/components/incident-callout";
import { LoadError } from "@/components/load-error";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { Disclosure, Mono } from "@/features/admin/admin-ui";
import { PasteUpload } from "@/features/admin/paste-upload";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { CodeBlock, PreviewSection } from "@/features/eggs/egg-preview";
import { checkboxClass } from "@/features/eggs/form-fields";
import {
  bundleKept,
  type DiagnosticsRun,
  diagnosticsDownloadHref,
  diagnosticsQuery,
  type Unavailable,
  unavailableReason,
  useLastKnown,
} from "@/features/nodes/node-ops-queries";
import { requestFailure, runFailure, UnavailableNote } from "@/features/nodes/node-ops-ui";
import { redactionName } from "@/features/nodes/node-redactions";
import { api, isApiError, type Node, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { formatBytes, formatDateTime } from "@/lib/format";
import { cn } from "@/lib/utils";

const LOG_LINES = { min: 1, max: 500, standard: 200 } as const;

/** Only for a viewer with `admin.nodes.manage` on the node: the panel refuses the rest. */
export function NodeDiagnostics({ node }: { node: Node }) {
  const { t } = useLingui();
  const query = useQuery(diagnosticsQuery(node.id));
  const missing = unavailableReason(query.error);
  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading the diagnostics…`}
        </p>
        <Skeleton className="h-5 w-full" />
        <Skeleton className="h-5 w-2/3" />
      </div>
    );
  } else if (missing !== undefined) {
    body = <UnavailableNote reason={missing} />;
  } else if (query.data === undefined) {
    body = (
      <LoadError
        compact
        title={t`The diagnostics could not be loaded.`}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  } else {
    body = <Bundle node={node} run={query.data} />;
  }
  return (
    <PreviewSection title={t`Diagnostics bundle`}>
      <div className="flex min-w-0 flex-col gap-4" data-diagnostics="">
        {body}
      </div>
    </PreviewSection>
  );
}

function Bundle({ node, run }: { node: Node; run: DiagnosticsRun | null }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const id = useId();
  const linesRef = useRef<HTMLInputElement>(null);
  const [withLogs, setWithLogs] = useState(true);
  const [lines, setLines] = useState(String(LOG_LINES.standard));
  const [withEndpoints, setWithEndpoints] = useState(false);
  const [linesError, setLinesError] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  /** A node with an older daemon has no bundle to read; only a start tells. */
  const [refused, setRefused] = useState<Unavailable | undefined>(undefined);
  const [starting, setStarting] = useState(false);
  const collecting = run?.state === "pending";
  // While a new run is pending, and when it failed, the panel still has the
  // bundle before it: summary, text and download stay until its hour is over.
  const now = useMinuteNow();
  const last = useLastKnown(run?.state === "succeeded" ? run : null);
  const bundle =
    run !== null && last !== null && (run === last || bundleKept(last, now)) ? last : null;
  const offline = node.status !== "online";
  const busy = starting || collecting;

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (busy || offline) return;
    setFailure(undefined);
    const count = Number(lines);
    if (
      withLogs &&
      (!/^\d+$/.test(lines.trim()) || count < LOG_LINES.min || count > LOG_LINES.max)
    ) {
      setLinesError(t`Enter a whole number from ${LOG_LINES.min} to ${LOG_LINES.max}.`);
      linesRef.current?.focus();
      return;
    }
    setLinesError(undefined);
    setRefused(undefined);
    setStarting(true);
    await attempt(
      async () => {
        const started = await sudo.run(() =>
          unwrap(
            api.POST("/api/application/nodes/{node_id}/diagnostics", {
              params: { path: { node_id: node.id } },
              body: {
                include_endpoints: withEndpoints,
                include_logs: withLogs,
                ...(withLogs ? { log_lines: count } : {}),
              },
            }),
          ),
        );
        const { queryKey } = diagnosticsQuery(node.id);
        await queryClient.cancelQueries({ queryKey });
        queryClient.setQueryData(queryKey, started);
      },
      {
        onError: (error) => {
          if (error instanceof SudoCancelled) return;
          const reason = unavailableReason(error);
          setRefused(reason);
          if (reason !== undefined) return;
          setFailure(
            isApiError(error, "conflict")
              ? t`The node is already collecting a bundle with other options. Wait until it has finished.`
              : requestFailure(i18n, error, t`The request did not reach the panel. Try again.`),
          );
        },
        onSettled: () => setStarting(false),
      },
    );
  }

  return (
    <>
      <dl className="flex min-w-0 flex-col gap-3 text-sm">
        <div>
          <dt className="font-medium">{t`Contains`}</dt>
          <dd className="mt-0.5 text-pretty break-words text-muted-foreground">
            <Trans>
              Versions, the checks, the settings in force, the list of containers and, if you want,
              the end of the daemon log.
            </Trans>
          </dd>
        </div>
        <div>
          <dt className="font-medium">{t`Blacked out`}</dt>
          <dd className="mt-0.5 text-pretty break-words text-muted-foreground">
            <Trans>
              Always passwords, tokens, keys, paths and texts of the node that could contain them.
              Also the panel URL and the node's addresses, unless you include them below.
            </Trans>
          </dd>
        </div>
        <div>
          <dt className="font-medium">{t`Who can read it`}</dt>
          <dd className="mt-0.5 text-pretty break-words text-muted-foreground">
            <Trans>
              The panel sends the bundle nowhere by itself. Every admin who may manage this node can
              read and download it here. Names of images stay readable, also with the address of a
              private registry. So check the text before you share it.
            </Trans>
          </dd>
        </div>
      </dl>
      <form
        noValidate
        aria-label={t`Collect a diagnostics bundle`}
        onSubmit={(event) => void submit(event)}
        className="flex min-w-0 flex-col gap-3"
      >
        <CheckRow
          id={`${id}-logs`}
          checked={withLogs}
          onChange={setWithLogs}
          label={t`Include the end of the daemon log`}
        />
        {withLogs && (
          <div className="flex min-w-0 flex-col gap-2 ps-6.5">
            <Label
              htmlFor={`${id}-lines`}
            >{t`Log lines (${LOG_LINES.min} to ${LOG_LINES.max})`}</Label>
            <Input
              ref={linesRef}
              id={`${id}-lines`}
              name="log_lines"
              type="number"
              inputMode="numeric"
              min={LOG_LINES.min}
              max={LOG_LINES.max}
              step={1}
              value={lines}
              onChange={(event) => setLines(event.currentTarget.value)}
              autoComplete="off"
              className="h-10 max-w-40 tabular-nums"
              aria-invalid={linesError !== undefined}
              aria-describedby={
                linesError !== undefined ? `${id}-lines-hint ${id}-lines-error` : `${id}-lines-hint`
              }
            />
            <p id={`${id}-lines-hint`} className="text-sm break-words text-muted-foreground">
              <Trans>The log goes back to the last start of the daemon at most.</Trans>
            </p>
            {linesError !== undefined && (
              <p id={`${id}-lines-error`} className="text-sm break-words text-destructive">
                {linesError}
              </p>
            )}
          </div>
        )}
        <CheckRow
          id={`${id}-endpoints`}
          checked={withEndpoints}
          onChange={setWithEndpoints}
          label={t`Include the panel URL and the node's addresses`}
        />
        <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
          <Button
            type="submit"
            variant="outline"
            aria-busy={busy}
            aria-disabled={busy || offline}
            aria-describedby={offline ? `${id}-offline` : undefined}
          >
            {run === null ? <Trans>Collect bundle</Trans> : <Trans>Collect a new bundle</Trans>}
          </Button>
          {offline && (
            <p id={`${id}-offline`} className="text-sm text-muted-foreground">
              <Trans>The node has to be online for this.</Trans>
            </p>
          )}
        </div>
      </form>
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      {/* Mounted from the start, so the result is announced. */}
      <div role="status" className="min-w-0 text-sm empty:sr-only">
        {collecting && t`The node is collecting the bundle. You can keep using this page.`}
        {refused !== undefined && <UnavailableNote reason={refused} />}
        {bundle !== null && <BundleSummary run={bundle} />}
      </div>
      {run?.state === "failed" && (
        <p role="alert" className="text-sm break-words text-destructive">
          <Trans>The last bundle could not be collected.</Trans> {runFailure(i18n, run.error_type)}
        </p>
      )}
      {bundle !== null && bundle.result !== null && (
        <BundleText nodeId={node.id} result={bundle.result} />
      )}
    </>
  );
}

function CheckRow({
  id,
  checked,
  onChange,
  label,
}: {
  id: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  label: string;
}) {
  return (
    <div className="flex min-w-0 items-start gap-2.5">
      <input
        id={id}
        type="checkbox"
        checked={checked}
        onChange={(event) => onChange(event.currentTarget.checked)}
        className={cn(checkboxClass, "mt-0.5")}
      />
      <Label htmlFor={id} className="min-w-0 leading-5 font-normal">
        {label}
      </Label>
    </div>
  );
}

/** When, how large and with what options. */
function BundleSummary({ run }: { run: DiagnosticsRun }) {
  const { t, i18n } = useLingui();
  const size = formatBytes(run.result?.bytes ?? 0, i18n.locale);
  const time = formatDateTime(run.finished_at ?? run.created_at, i18n.locale);
  const parts = [
    run.include_logs ? t`with ${run.log_lines} log lines` : t`without the log`,
    run.include_endpoints ? t`with addresses` : t`without addresses`,
  ];
  return (
    <p className="break-words tabular-nums" data-bundle="ready">
      <span className="font-medium">{t`Bundle of ${time}`}</span>
      <span className="text-muted-foreground">{` · ${size} · ${parts.join(", ")}`}</span>
    </p>
  );
}

function BundleText({
  nodeId,
  result,
}: {
  nodeId: string;
  result: NonNullable<DiagnosticsRun["result"]>;
}) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  const uploadOf = { params: { path: { node_id: nodeId } } } as const;
  return (
    <div className="flex min-w-0 flex-col gap-3 text-sm">
      {result.redacted.length === 0 ? (
        <p className="text-muted-foreground" data-redacted="none">
          <Trans>Nothing had to be blacked out.</Trans>
        </p>
      ) : (
        <div className="min-w-0" data-redacted="">
          <p id={headingId}>
            <Trans>Blacked out in this bundle:</Trans>
          </p>
          <ul aria-labelledby={headingId} className="mt-1.5 flex min-w-0 flex-wrap gap-1.5">
            {result.redacted.map((name) => (
              <li key={name} className="max-w-full rounded-md bg-muted px-2 py-0.5">
                {redactionName(i18n, name) ?? <Mono>{name}</Mono>}
              </li>
            ))}
          </ul>
        </div>
      )}
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <a
          href={diagnosticsDownloadHref(nodeId)}
          download
          className={buttonVariants({ variant: "outline" })}
        >
          <DownloadIcon aria-hidden="true" />
          <Trans>Download bundle</Trans>
        </a>
        <PasteUpload
          key={result.sha256}
          name={["diagnostics", nodeId]}
          title={t`Upload the diagnostics bundle?`}
          note={
            <Trans>
              Email addresses and names in log lines stay readable, as do names of images, also with
              the address of a private registry: read the text before you upload it.
            </Trans>
          }
          load={() =>
            unwrap(api.GET("/api/application/nodes/{node_id}/diagnostics/upload-preview", uploadOf))
          }
          send={(body) =>
            unwrap(
              api.POST("/api/application/nodes/{node_id}/diagnostics/upload", {
                ...uploadOf,
                body,
              }),
            )
          }
        />
      </div>
      <p className="text-muted-foreground">
        <Trans>The panel keeps the bundle for one hour, or until the panel restarts.</Trans>
      </p>
      <Disclosure label={t`Show the text`}>
        <div className="mt-1">
          <CodeBlock label={t`Text of the bundle`} value={result.content} />
        </div>
      </Disclosure>
    </div>
  );
}
