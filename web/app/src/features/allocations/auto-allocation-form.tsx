// The node's auto-allocation range (SPEC-0005 D8, § Setup): off by default; the
// form offers 25565–25664 when nothing is set. Disabling never touches assigned
// allocations. Sent through PATCH /api/application/nodes/{node_id} with every
// SPEC-0004 setting null (null keeps it). P-09: the side card of the node ports
// page shows the saved range as a bar (taken, created and free, still unused).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useId, useState } from "react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { type RangeUsage, rangeUsage } from "@/features/allocations/ports";
import { checkboxClass } from "@/features/eggs/form-fields";
import { nodeKeys } from "@/features/nodes/node-queries";
import { type Allocation, api, type Node, unwrap } from "@/lib/api";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

export const DEFAULT_RANGE = { port_start: 25565, port_end: 25664 } as const;
export const RANGE_SPAN_MAX = 10_000;

export function checkRange(start: number, end: number): "start" | "end" | undefined {
  if (!Number.isInteger(start) || start < 1024 || start > 65535) return "start";
  if (!Number.isInteger(end) || end < 1024 || end > 65535 || end < start) return "end";
  if (end - start + 1 > RANGE_SPAN_MAX) return "end";
  return undefined;
}

export function AutoAllocationForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const formId = useId();
  const current = node.auto_allocation ?? null;
  const [enabled, setEnabled] = useState(current?.enabled ?? false);
  const [start, setStart] = useState(String(current?.port_start ?? DEFAULT_RANGE.port_start));
  const [end, setEnd] = useState(String(current?.port_end ?? DEFAULT_RANGE.port_end));
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const startText = t`Enter a port from 1024 to 65535.`;
  const dirty =
    enabled !== (current?.enabled ?? false) ||
    start !== String(current?.port_start ?? DEFAULT_RANGE.port_start) ||
    end !== String(current?.port_end ?? DEFAULT_RANGE.port_end);
  useUnsavedChangesGuard(dirty && !pending);
  const endText = t`Enter a port from the first port to 65535; the range may span at most 10,000 ports.`;

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setFormError(undefined);
    const problem = checkRange(Number(start), Number(end));
    if (problem !== undefined) {
      setErrors(
        new Map([
          problem === "start"
            ? ["/auto_allocation/port_start", startText]
            : ["/auto_allocation/port_end", endText],
        ]),
      );
      document.getElementById(`${formId}-${problem}`)?.focus();
      return;
    }
    setErrors(new Map());
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/application/nodes/{node_id}", {
          params: { path: { node_id: node.id } },
          body: {
            disk_overallocation_percent: null,
            memory_overallocation_percent: null,
            reserved_shared_cores: null,
            memory_reserve_mib: null,
            auto_allocation: { enabled, port_start: Number(start), port_end: Number(end) },
          },
        }),
      );
      setStatus(enabled ? t`The automatic range is on.` : t`The automatic range is off.`);
      await queryClient.invalidateQueries({ queryKey: nodeKeys.detail(node.id) });
    } catch (error) {
      const mapped = pointerErrors(error, (pointer) =>
        pointer === "/auto_allocation/port_start"
          ? startText
          : pointer === "/auto_allocation/port_end" || pointer === "/auto_allocation"
            ? endText
            : undefined,
      );
      setErrors(mapped.errors);
      if (mapped.errors.size === 0 || mapped.unmapped) {
        setFormError(failureText(i18n, error, t`The range could not be saved. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  const startError = errors.get("/auto_allocation/port_start");
  const endError = errors.get("/auto_allocation/port_end") ?? errors.get("/auto_allocation");
  return (
    <form className="flex flex-col gap-4" onSubmit={(event) => void submit(event)} noValidate>
      <p className="text-sm text-muted-foreground">
        <Trans>
          Owners and subusers with permission can add ports themselves from this range, up to their
          server's port limit. Turning it off keeps the ports already assigned.
        </Trans>
      </p>
      <Label htmlFor={`${formId}-enabled`} className="w-fit cursor-pointer leading-snug">
        <input
          id={`${formId}-enabled`}
          name="enabled"
          type="checkbox"
          className={checkboxClass}
          checked={enabled}
          onChange={(event) => setEnabled(event.currentTarget.checked)}
        />
        {t`Let owners add ports from this range`}
      </Label>
      <div className="grid grid-cols-2 gap-3">
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${formId}-start`}>{t`First port`}</Label>
          <Input
            id={`${formId}-start`}
            name="port_start"
            inputMode="numeric"
            value={start}
            onChange={(event) => setStart(event.currentTarget.value)}
            className="h-10 font-mono"
            aria-invalid={startError !== undefined}
            aria-describedby={startError !== undefined ? `${formId}-start-error` : undefined}
          />
          {startError !== undefined && (
            <p id={`${formId}-start-error`} className="text-sm text-destructive">
              {startError}
            </p>
          )}
        </div>
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${formId}-end`}>{t`Last port`}</Label>
          <Input
            id={`${formId}-end`}
            name="port_end"
            inputMode="numeric"
            value={end}
            onChange={(event) => setEnd(event.currentTarget.value)}
            className="h-10 font-mono"
            aria-invalid={endError !== undefined}
            aria-describedby={endError !== undefined ? `${formId}-end-error` : undefined}
          />
          {endError !== undefined && (
            <p id={`${formId}-end-error`} className="text-sm break-words text-destructive">
              {endError}
            </p>
          )}
        </div>
      </div>
      {formError !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {formError}
        </p>
      )}
      <div className="flex flex-wrap items-center gap-3">
        <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
          {pending ? <Trans>Saving…</Trans> : <Trans>Save range</Trans>}
        </Button>
        <p role="status" className="text-sm">
          {status}
        </p>
      </div>
    </form>
  );
}

/**
 * The saved range at a glance: on or off, the port span and a bar of how much
 * of it is taken. The numbers are the content; the bar repeats them and is
 * hidden from assistive technology.
 */
export function RangeSummary({
  node,
  allocations,
  partial,
}: {
  node: Node;
  /** The node's allocations the page has loaded, unfiltered; undefined when they could not be loaded. */
  allocations: readonly Allocation[] | undefined;
  /** More allocations exist than are loaded. */
  partial: boolean;
}) {
  const { t, i18n } = useLingui();
  const current = node.auto_allocation ?? null;
  if (current === null) {
    return (
      <p className="text-sm text-muted-foreground" data-range="unset">
        <Trans>No range is set yet. Owners cannot add ports on this node.</Trans>
      </p>
    );
  }
  const usage = allocations === undefined ? undefined : rangeUsage(current, allocations);
  const number = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (
    <div className="flex min-w-0 flex-col gap-3" data-range={current.enabled ? "on" : "off"}>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
        <span translate="no" className="text-sm font-medium tabular-nums">
          {current.port_start}–{current.port_end}
        </span>
        {current.enabled ? (
          <Badge dot tone="success">
            {t`Owners can add ports`}
          </Badge>
        ) : (
          <Badge dot tone="neutral">
            {t`Off`}
          </Badge>
        )}
      </div>
      {usage === undefined ? (
        // Unknown is not zero: no bar and no counts.
        <p className="text-sm text-muted-foreground" data-range-usage="unknown">
          <Trans>
            How many of these ports are taken is unknown, because the ports could not be loaded.
          </Trans>
        </p>
      ) : (
        <>
          <RangeBar usage={usage} />
          <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-sm">
            <dt className="flex items-center gap-2 text-muted-foreground">
              <span aria-hidden="true" className="size-2.5 rounded-full bg-primary" />
              {t`Assigned`}
            </dt>
            <dd className="text-right tabular-nums">{number(usage.assigned)}</dd>
            <dt className="flex items-center gap-2 text-muted-foreground">
              <span aria-hidden="true" className="size-2.5 rounded-full bg-primary/35" />
              {t`Created, free`}
            </dt>
            <dd className="text-right tabular-nums">{number(usage.free)}</dd>
            <dt className="flex items-center gap-2 text-muted-foreground">
              <span aria-hidden="true" className="size-2.5 rounded-full border border-input" />
              {t`Not created yet`}
            </dt>
            <dd className="text-right tabular-nums">
              {number(Math.max(0, usage.span - usage.assigned - usage.free))}
            </dd>
          </dl>
          <p className="text-sm text-muted-foreground">
            {t`${number(usage.assigned)} of ${number(usage.span)} port numbers in the range are taken.`}{" "}
            {partial && t`Counted from the ports loaded on this page.`}
          </p>
        </>
      )}
    </div>
  );
}

function RangeBar({ usage }: { usage: RangeUsage }) {
  const pct = (value: number) =>
    `${usage.span === 0 ? 0 : Math.min(100, (value / usage.span) * 100)}%`;
  return (
    <div
      aria-hidden="true"
      className="flex h-2.5 w-full overflow-hidden rounded-full bg-track forced-color-adjust-none"
    >
      <div className="h-full bg-primary" style={{ width: pct(usage.assigned) }} />
      <div className="h-full bg-primary/35" style={{ width: pct(usage.free) }} />
    </div>
  );
}
