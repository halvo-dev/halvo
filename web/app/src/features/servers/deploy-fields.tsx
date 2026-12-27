// SPEC-0014 D21, D65 (TASK-0137, P-SRV-02): automatic placement of a new
// server by node tags instead of a chosen node. The panel picks the online
// node in the caller's scope that carries every tag, passes admission and has
// a matching free allocation; if none does it answers 422 no_deployable_node
// with a reason per node in the caller's scope.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { MAX_PORT_RANGES } from "@/features/admin-servers/lifecycle-model";
import { lifecycleSupported } from "@/features/admin-servers/lifecycle-support";
import { parseTags } from "@/features/nodes/node-remainder";
import type { Schemas } from "@/lib/api";

export type DeployRejection = Schemas["DeployRejection"];
type ServerDeploy = Schemas["ServerDeploy"];

/** D21: at most 8 tags per deploy request (and at least one). */
export const MAX_DEPLOY_TAGS = 8;
const PORT = { min: 1, max: 65_535 } as const;

/** By field; a further port range (TASK-0597) is `deploy_port_range:<row>`. */
export type DeployErrors = Partial<Record<string, string>>;
type PortRange = NonNullable<ServerDeploy["port_range"]>;

const START = "deploy_port_start";
const END = "deploy_port_end";
/** The names of the first row have no suffix; the others carry their row ID. */
const suffix = (row: string) => (row === "0" ? "" : `:${row}`);

/** Reads the deploy fields of the create form; errors name the field they belong to. */
export function useReadDeploy() {
  const { t } = useLingui();
  return (data: FormData): { deploy?: ServerDeploy; errors: DeployErrors } => {
    const errors: DeployErrors = {};
    const parsed = parseTags(String(data.get("deploy_tags") ?? ""));
    if (parsed.problem === "invalid") {
      const bad = parsed.bad ?? "";
      errors.deploy_tags = t`"${bad}" is not a valid tag. Use 1 to 32 lowercase letters, digits or dashes.`;
    } else if (parsed.tags.length === 0) {
      errors.deploy_tags = t`Enter at least one tag.`;
    } else if (parsed.tags.length > MAX_DEPLOY_TAGS) {
      errors.deploy_tags = t`Enter at most 8 tags.`;
    }
    const ranges: PortRange[] = [];
    const valid = (value: number) =>
      Number.isInteger(value) && value >= PORT.min && value <= PORT.max;
    for (const name of data.keys()) {
      if (!name.startsWith(START)) continue;
      const row = name.slice(START.length);
      const startRaw = String(data.get(name) ?? "").trim();
      const endRaw = String(data.get(`${END}${row}`) ?? "").trim();
      if (startRaw === "" && endRaw === "") continue;
      const start = Number(startRaw);
      const end = Number(endRaw);
      if (!valid(start) || !valid(end) || start > end) {
        errors[`deploy_port_range${row}`] =
          t`Enter both ports from 1 to 65,535, the first not above the second, or leave both empty.`;
      } else ranges.push({ start, end });
    }
    const [first] = ranges;
    if (Object.keys(errors).length > 0) return { errors };
    return {
      errors,
      deploy: {
        tags: parsed.tags,
        ...(data.get("deploy_dedicated_ip") === "on" ? { dedicated_ip: true } : {}),
        // One range travels as it always did; port_ranges is for more of them.
        ...(ranges.length > 1
          ? { port_ranges: ranges }
          : first !== undefined
            ? { port_range: first }
            : {}),
      },
    };
  };
}

export function DeployFields({
  formId,
  errors,
}: {
  formId: string;
  errors: Readonly<Record<string, string | undefined>>;
}) {
  const { t } = useLingui();
  const tagsId = `${formId}-deploy_tags`;
  return (
    <fieldset className="flex flex-col gap-4 rounded-lg border p-3" data-deploy-fields="">
      <legend className="px-1 text-sm font-medium">{t`Automatic placement`}</legend>
      <div className="flex flex-col gap-2">
        <Label htmlFor={tagsId}>{t`Node tags (separated by commas)`}</Label>
        <Input
          id={tagsId}
          name="deploy_tags"
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          className="h-10 font-mono"
          aria-invalid={errors.deploy_tags !== undefined}
          aria-describedby={`${tagsId}-hint${errors.deploy_tags !== undefined ? ` ${tagsId}-error` : ""}`}
        />
        <p id={`${tagsId}-hint`} className="text-sm text-muted-foreground">
          <Trans>
            1 to 8 tags. The server goes to the online node with the most free memory that carries
            all of them and has room for it.
          </Trans>
        </p>
        {errors.deploy_tags !== undefined && (
          <p id={`${tagsId}-error`} className="text-sm break-words text-destructive">
            {errors.deploy_tags}
          </p>
        )}
      </div>
      <label className="flex min-h-10 items-start gap-2 text-sm">
        <input
          type="checkbox"
          name="deploy_dedicated_ip"
          className="mt-0.5 size-4 accent-primary"
        />
        <span>
          <Trans>Give the server an IP address that no other server uses</Trans>
        </span>
      </label>
      <PortRanges formId={formId} errors={errors} />
    </fieldset>
  );
}

/** SPEC-0017 D8: up to 16 ranges; the first free port of any of them becomes the primary. */
function PortRanges({
  formId,
  errors,
}: {
  formId: string;
  errors: Readonly<Record<string, string | undefined>>;
}) {
  const { t } = useLingui();
  const id = `${formId}-deploy_port_range`;
  const several = lifecycleSupported();
  const [rows, setRows] = useState(["0"]);
  const next = useRef(1);
  const addRef = useRef<HTMLButtonElement>(null);
  const full = rows.length >= MAX_PORT_RANGES;

  function add() {
    if (full) return;
    const row = String(next.current);
    next.current += 1;
    setRows((current) => [...current, row]);
    // Focus the new field once it is rendered.
    requestAnimationFrame(() => document.getElementById(`${id}-start${suffix(row)}`)?.focus());
  }

  return (
    <fieldset className="flex min-w-0 flex-col gap-3" aria-describedby={`${id}-hint`}>
      <legend className="mb-1 text-sm font-medium">
        {several ? t`Port ranges (optional)` : t`Port range (optional)`}
      </legend>
      {rows.map((row, index) => {
        const error = errors[`deploy_port_range${suffix(row)}`];
        const errorId = `${id}-error${suffix(row)}`;
        const position = index + 1;
        const port = (name: string, part: "start" | "end", label: string) => (
          <div className="flex flex-col gap-1">
            <Label htmlFor={`${id}-${part}${suffix(row)}`}>
              {label}
              {index > 0 && <span className="sr-only">{t`: range ${position}`}</span>}
            </Label>
            <Input
              id={`${id}-${part}${suffix(row)}`}
              name={`${name}${suffix(row)}`}
              inputMode="numeric"
              autoComplete="off"
              className="h-10 w-28 tabular-nums"
              aria-invalid={error !== undefined}
              aria-describedby={error !== undefined ? errorId : undefined}
            />
          </div>
        );
        return (
          <div key={row} className="flex min-w-0 flex-col gap-2">
            <div className="flex flex-wrap items-end gap-3">
              {port(START, "start", t`From port`)}
              {port(END, "end", t`To port`)}
              {index > 0 && (
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => {
                    setRows((current) => current.filter((other) => other !== row));
                    addRef.current?.focus();
                  }}
                >
                  <Trash2Icon aria-hidden="true" />
                  <span>{t`Remove`}</span>
                  <span className="sr-only">{t`: range ${position}`}</span>
                </Button>
              )}
            </div>
            {error !== undefined && (
              <p id={errorId} className="text-sm break-words text-destructive">
                {error}
              </p>
            )}
          </div>
        );
      })}
      {several && (
        <Button
          ref={addRef}
          type="button"
          variant="outline"
          className="self-start"
          aria-disabled={full}
          onClick={add}
        >
          <PlusIcon aria-hidden="true" />
          <Trans>Add port range</Trans>
        </Button>
      )}
      <p id={`${id}-hint`} className="text-sm text-muted-foreground">
        {several ? (
          <Trans>
            The primary port is taken from one of these ranges, at most {MAX_PORT_RANGES}. Leave
            them empty for any free port.
          </Trans>
        ) : (
          <Trans>
            The primary port is taken from this range. Leave both empty for any free port.
          </Trans>
        )}
      </p>
    </fieldset>
  );
}

function useRejectionText() {
  const { t } = useLingui();
  return (reason: DeployRejection["reason"]): string => {
    switch (reason) {
      case "node_offline":
        return t`offline`;
      case "node_capacity_exceeded":
        return t`not enough free memory`;
      case "disk_allocation_exceeded":
        return t`not enough free disk space`;
      case "cpu_cores_unavailable":
        return t`not enough free CPU cores`;
      case "allocation_unavailable":
        return t`no free port or address that matches`;
      case "macvlan_unavailable":
        return t`no macvlan pool`;
      case "network_mode_unavailable":
        return t`network mode not allowed on this node`;
    }
  };
}

/** D21, D65: the per-node reasons; only nodes in the caller's scope are ever listed. */
export function DeployRejections({
  rejections,
  nodeName,
}: {
  rejections: readonly DeployRejection[];
  nodeName: (nodeId: string) => string;
}) {
  const { t } = useLingui();
  const reasonText = useRejectionText();
  // TASK-0309 (density rule 10): this blocks the create action, so the
  // cause stays visible: the per-node reasons are the cause, one short line
  // each. Shown after the user submits, so role="alert".
  return (
    <Callout
      variant="destructive"
      role="alert"
      data-deploy-rejections={rejections.length}
      icon={<CircleAlertIcon aria-hidden="true" />}
      title={t`No node can take the server`}
      description={
        rejections.length === 0 ? (
          <Trans>None of the nodes you can place servers on carries all of these tags.</Trans>
        ) : (
          <div className="flex flex-col gap-1">
            <p>
              <Trans>These nodes carry all of the tags but cannot take the server:</Trans>
            </p>
            <ul className="flex list-disc flex-col gap-1 ps-5">
              {rejections.map((rejection) => {
                const name = nodeName(rejection.node_id);
                const reason = reasonText(rejection.reason);
                return (
                  <li key={`${rejection.node_id}:${rejection.reason}`} className="break-words">
                    {t`${name}: ${reason}`}
                  </li>
                );
              })}
            </ul>
          </div>
        )
      }
      {...(rejections.length === 0
        ? {
            detailsLabel: <Trans>What you can do</Trans>,
            details: (
              <p>
                <Trans>Check the tags on the node pages or choose a node yourself.</Trans>
              </p>
            ),
          }
        : {})}
    />
  );
}
