// SPEC-0014 D21, D65 (TASK-0137, P-SRV-02): automatic placement of a new
// server by node tags instead of a chosen node. The panel picks the online
// node in the caller's scope that carries every tag, passes admission and has
// a matching free allocation; if none does it answers 422 no_deployable_node
// with a reason per node in the caller's scope.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { parseTags } from "@/features/nodes/node-remainder";
import type { Schemas } from "@/lib/api";

export type DeployRejection = Schemas["DeployRejection"];
type ServerDeploy = Schemas["ServerDeploy"];

/** D21: at most 8 tags per deploy request (and at least one). */
export const MAX_DEPLOY_TAGS = 8;
const PORT = { min: 1, max: 65_535 } as const;

export type DeployErrors = Partial<Record<"deploy_tags" | "deploy_port_range", string>>;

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
    const startRaw = String(data.get("deploy_port_start") ?? "").trim();
    const endRaw = String(data.get("deploy_port_end") ?? "").trim();
    let portRange: ServerDeploy["port_range"];
    if (startRaw !== "" || endRaw !== "") {
      const start = Number(startRaw);
      const end = Number(endRaw);
      const valid = (value: number) =>
        Number.isInteger(value) && value >= PORT.min && value <= PORT.max;
      if (!valid(start) || !valid(end) || start > end) {
        errors.deploy_port_range = t`Enter both ports from 1 to 65,535, the first not above the second, or leave both empty.`;
      } else {
        portRange = { start, end };
      }
    }
    if (Object.keys(errors).length > 0) return { errors };
    return {
      errors,
      deploy: {
        tags: parsed.tags,
        ...(data.get("deploy_dedicated_ip") === "on" ? { dedicated_ip: true } : {}),
        ...(portRange !== undefined ? { port_range: portRange } : {}),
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
  const rangeId = `${formId}-deploy_port_range`;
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
      <fieldset
        className="flex flex-col gap-2"
        aria-describedby={`${rangeId}-hint${errors.deploy_port_range !== undefined ? ` ${rangeId}-error` : ""}`}
      >
        <legend className="mb-1 text-sm font-medium">{t`Port range (optional)`}</legend>
        <div className="flex flex-wrap items-end gap-3">
          <div className="flex flex-col gap-1">
            <Label htmlFor={`${rangeId}-start`}>{t`From port`}</Label>
            <Input
              id={`${rangeId}-start`}
              name="deploy_port_start"
              inputMode="numeric"
              className="h-10 w-28 tabular-nums"
              aria-invalid={errors.deploy_port_range !== undefined}
            />
          </div>
          <div className="flex flex-col gap-1">
            <Label htmlFor={`${rangeId}-end`}>{t`To port`}</Label>
            <Input
              id={`${rangeId}-end`}
              name="deploy_port_end"
              inputMode="numeric"
              className="h-10 w-28 tabular-nums"
              aria-invalid={errors.deploy_port_range !== undefined}
            />
          </div>
        </div>
        <p id={`${rangeId}-hint`} className="text-sm text-muted-foreground">
          <Trans>
            The primary port is taken from this range. Leave both empty for any free port.
          </Trans>
        </p>
        {errors.deploy_port_range !== undefined && (
          <p id={`${rangeId}-error`} className="text-sm break-words text-destructive">
            {errors.deploy_port_range}
          </p>
        )}
      </fieldset>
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
