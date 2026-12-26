// SPEC-0014 D2, D7, D20, D22, D37, D49, D57, D59 (TASK-0137, P-INFRA-01,
// P-INFRA-03): the node page's tags, its runtime report (orphan containers,
// remote settings, IO weight support) and its live charts from the panel's
// in-memory samples of the last hour (GET …/nodes/{node_id}/stats).

import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { TagIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState, useSyncExternalStore } from "react";
import { type ChartPoint, periodMs } from "@/components/charts/chart-model";
import { LiveChart } from "@/components/charts/live-chart";
import { Button } from "@/components/ui/button";
import { InfoPopover } from "@/components/ui/info-popover";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { TableFrame } from "@/components/ui/table";
import { useGraphPeriodMinutes } from "@/features/account/applied-preferences";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { nodeKeys } from "@/features/nodes/node-queries";
import { formatPercent } from "@/features/resources/resource-model";
import { api, type Node, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** D20: a tag is lowercase `[a-z0-9-]{1,32}`, at most 16 per node. */
export const TAG_PATTERN = /^[a-z0-9-]{1,32}$/;
export const MAX_TAGS = 16;

export type TagProblem = "invalid" | "too_many";

/** Splits a tag list typed with commas or spaces; duplicates collapse. */
export function parseTags(value: string): { tags: string[]; problem?: TagProblem; bad?: string } {
  const tags: string[] = [];
  for (const part of value.split(/[\s,]+/u)) {
    if (part === "") continue;
    if (!TAG_PATTERN.test(part)) return { tags, problem: "invalid", bad: part };
    if (!tags.includes(part)) tags.push(part);
  }
  if (tags.length > MAX_TAGS) return { tags, problem: "too_many" };
  return { tags };
}

export function TagList({ tags }: { tags: readonly string[] }) {
  const { t } = useLingui();
  if (tags.length === 0) return <span className="text-muted-foreground">{t`No tags`}</span>;
  return (
    <ul className="flex flex-wrap gap-1.5" aria-label={t`Tags`}>
      {tags.map((tag) => (
        <li
          key={tag}
          className="inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-xs break-all"
        >
          <TagIcon aria-hidden="true" className="size-3 shrink-0" />
          {tag}
        </li>
      ))}
    </ul>
  );
}

export function NodeTagsForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const current = node.tags ?? [];
  const [value, setValue] = useState(current.join(", "));
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const editable = canPerform(user, "admin.nodes.manage", { nodeId: node.id });

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setFormError(undefined);
    const parsed = parseTags(value);
    if (parsed.problem !== undefined) {
      const bad = parsed.bad ?? "";
      setFieldError(
        parsed.problem === "too_many"
          ? t`A node can have at most 16 tags.`
          : t`"${bad}" is not a valid tag. Use 1 to 32 lowercase letters, digits or dashes.`,
      );
      inputRef.current?.focus();
      return;
    }
    setFieldError(undefined);
    const sorted = parsed.tags.toSorted();
    if (sorted.join(",") === current.toSorted().join(",")) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      const updated = await unwrap(
        api.PATCH("/api/application/nodes/{node_id}", {
          params: { path: { node_id: node.id } },
          body: {
            disk_overallocation_percent: null,
            memory_overallocation_percent: null,
            reserved_shared_cores: null,
            memory_reserve_mib: null,
            tags: sorted,
          },
        }),
      );
      queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
      void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
      setValue((updated.tags ?? sorted).join(", "));
      setStatus(t`Tags saved.`);
    } catch (error) {
      setFormError(failureText(i18n, error, t`The tags could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <PreviewSection title={t`Tags`}>
      <p className="text-sm text-muted-foreground">
        <Trans>
          Tags group nodes, for example by location or hardware. New servers can be placed on a node
          that carries all the tags you choose.
        </Trans>
      </p>
      <TagList tags={current} />
      {editable && (
        <form
          className="flex max-w-2xl flex-col gap-2"
          onSubmit={(event) => void submit(event)}
          noValidate
          data-node-tags=""
        >
          <Label htmlFor={`${id}-tags`}>{t`Tags (separated by commas)`}</Label>
          <div className="flex flex-wrap gap-2">
            <Input
              ref={inputRef}
              id={`${id}-tags`}
              value={value}
              onChange={(event) => setValue(event.currentTarget.value)}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              className="h-10 min-w-0 flex-1 basis-56 font-mono"
              aria-invalid={fieldError !== undefined}
              aria-describedby={fieldError !== undefined ? `${id}-error` : `${id}-hint`}
            />
            <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Saving…</Trans> : <Trans>Save tags</Trans>}
            </Button>
          </div>
          {fieldError !== undefined ? (
            <p id={`${id}-error`} className="text-sm break-words text-destructive">
              {fieldError}
            </p>
          ) : (
            <p id={`${id}-hint`} className="text-xs text-muted-foreground">
              <Trans>
                Lowercase letters, digits and dashes, up to 32 characters each, at most 16 tags.
                Leave it empty to remove all tags.
              </Trans>
            </p>
          )}
          {formError !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {formError}
            </p>
          )}
          <p role="status" className="text-sm">
            {status}
          </p>
        </form>
      )}
    </PreviewSection>
  );
}

/** D2, D7, D37, D49, D59: what the node reported about itself. */
export function NodeRuntimeSection({ node }: { node: Node }) {
  const { t } = useLingui();
  const orphans = node.orphan_containers;
  const yesNo = (value: boolean | null | undefined) =>
    value === true ? t`Yes` : value === false ? t`No` : t`Not reported yet`;
  return (
    <PreviewSection title={t`Runtime report`}>
      <Facts>
        <Fact label={t`Remote settings`}>
          {node.remote_settings_disabled === true
            ? t`Turned off on the node (--no-remote-settings)`
            : node.remote_settings_disabled === false
              ? t`Accepted from the panel`
              : t`Not reported yet`}
        </Fact>
        <Fact label={t`IO weight supported`}>
          {node.io_weight_supported === false
            ? t`No: IO weight not supported on this node`
            : yesNo(node.io_weight_supported)}
        </Fact>
      </Facts>
      <div className="flex flex-col gap-2" data-orphans={orphans?.length ?? ""}>
        <h3 className="text-sm font-medium">{t`Unknown Halvo containers`}</h3>
        {orphans === null || orphans === undefined ? (
          <p className="text-sm text-muted-foreground">
            <Trans>The node has not reported its containers yet.</Trans>
          </p>
        ) : orphans.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            <Trans>None. Every container with Halvo labels belongs to a known server.</Trans>
          </p>
        ) : (
          <>
            <p className="text-sm">
              <Trans>
                These containers carry Halvo labels, but the node knows no server for them. Halvo
                never stops or deletes them; check them on the node, for example with docker ps.
              </Trans>
            </p>
            <TableFrame
              aria-label={t`Unknown Halvo containers`}
              className="rounded-none border-0 bg-transparent shadow-none"
            >
              <table className="w-full min-w-md border-collapse text-sm">
                <caption className="sr-only">{t`Unknown Halvo containers`}</caption>
                <thead>
                  <tr className="border-b text-left text-muted-foreground">
                    <th scope="col" className="py-2 pe-2 font-medium">
                      {t`Container`}
                    </th>
                    <th scope="col" className="py-2 pe-2 font-medium">
                      {t`Name`}
                    </th>
                    <th scope="col" className="py-2 pe-2 font-medium">
                      {t`Server label`}
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {orphans.map((orphan) => (
                    <tr key={orphan.container_id} className="border-b last:border-b-0">
                      <td className="py-2 pe-2 font-mono text-xs break-all">
                        {orphan.container_id.slice(0, 12)}
                      </td>
                      <td className="py-2 pe-2 break-all">{orphan.name}</td>
                      <td className="py-2 pe-2 font-mono text-xs break-all">{orphan.server_id}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </TableFrame>
          </>
        )}
      </div>
    </PreviewSection>
  );
}

/** The node samples refresh every 10 s, as often as the daemon reports (D57). */
export const NODE_STATS_POLL_MS = 10_000;

type NodeSample = Schemas["NodeStatsSample"];

function points(samples: readonly NodeSample[], read: (sample: NodeSample) => number) {
  return samples
    .map((sample): ChartPoint => ({ at: Date.parse(sample.sampled_at), value: read(sample) }))
    .filter((point) => !Number.isNaN(point.at));
}

export function NodeCharts({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.nodes.read", { nodeId: node.id });
  const windowMs = periodMs(useGraphPeriodMinutes());
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const query = useQuery({
    queryKey: [...nodeKeys.detail(node.id), "stats"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/nodes/{node_id}/stats", {
          params: { path: { node_id: node.id } },
        }),
      ),
    enabled: allowed,
    refetchInterval: NODE_STATS_POLL_MS,
    retry: false,
  });
  if (!allowed) return null;

  const samples = query.data?.samples ?? [];
  const last = samples[samples.length - 1];
  const end = last !== undefined ? Date.parse(last.sampled_at) : Date.now();
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const percent = (value: number) => formatPercent(value, i18n.locale);

  // TASK-0304 (density rule 8): the three chart cards sit on the page under a
  // plain heading instead of inside one more card (no nested cards).
  return (
    <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-3">
      <div className="flex min-w-0 items-center gap-1">
        <h2 id={headingId} className="text-section">
          {t`Live usage`}
        </h2>
        <InfoPopover label={t`About the live usage`}>
          <Trans>
            The panel keeps the node's samples of the last hour in memory; they start again after a
            panel restart.
          </Trans>
        </InfoPopover>
      </div>
      {/* A failed refresh keeps the charts (marked stale); only no data at all is an error. */}
      {query.isError && query.data !== undefined && (
        <p role="status" className="text-sm text-muted-foreground" data-stats-refresh-failed="">
          {t`The usage could not be refreshed; the charts show the last samples.`}
        </p>
      )}
      {query.isError && query.data === undefined ? (
        <p role="alert" className="text-sm text-destructive">
          {failureText(i18n, query.error, t`The node's usage could not be loaded.`)}
        </p>
      ) : query.isPending ? (
        <p role="status" className="text-sm text-muted-foreground">
          {t`Loading the node's usage…`}
        </p>
      ) : (
        <div className="grid min-w-0 grid-cols-1 gap-5 md:grid-cols-3" data-live-charts="">
          <LiveChart
            id="node-cpu"
            title={t`CPU`}
            series={[
              {
                key: "cpu",
                metric: "cpu",
                label: t`CPU (100 % = one core)`,
                points: points(samples, (sample) => sample.cpu_usage_permille / 10),
              },
            ]}
            end={end}
            windowMs={windowMs}
            stale={query.isError}
            format={percent}
          />
          <LiveChart
            id="node-memory"
            title={t`Memory`}
            series={[
              {
                key: "memory",
                metric: "memory",
                label: t`Memory in use`,
                points: points(samples, (sample) =>
                  Math.max(0, sample.memory_total_bytes - sample.memory_available_bytes),
                ),
              },
            ]}
            end={end}
            windowMs={windowMs}
            stale={query.isError}
            format={bytes}
            max={last?.memory_total_bytes}
          />
          <LiveChart
            id="node-disk"
            title={t`Data disk`}
            series={[
              {
                key: "disk",
                metric: "disk",
                label: t`Disk used`,
                points: points(samples, (sample) =>
                  Math.max(0, sample.data_capacity_bytes - sample.data_free_bytes),
                ),
              },
            ]}
            end={end}
            windowMs={windowMs}
            stale={query.isError}
            format={bytes}
            max={last?.data_capacity_bytes}
          />
        </div>
      )}
    </section>
  );
}
