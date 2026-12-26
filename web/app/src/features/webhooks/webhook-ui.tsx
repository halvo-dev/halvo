// Labels and badges shared by the webhook pages. Every value from the panel
// (names, endpoints, payloads) is rendered as a React text node (T-B07).
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleCheckIcon, CircleOffIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Facts } from "@/components/facts";
import { Badge } from "@/components/ui/badge";
import { Disclosure } from "@/features/admin/admin-ui";
import { Pill, type Tone, toneToBadge } from "@/features/resources/resource-ui";
import type {
  EndpointProblem,
  HeaderProblem,
  TemplateProblem,
  Webhook,
  WebhookDelivery,
  WebhookType,
} from "@/features/webhooks/webhook-model";
import { cn } from "@/lib/utils";

export function useWebhookTypeLabel(): (type: WebhookType) => string {
  const { t } = useLingui();
  return (type) => (type === "discord" ? t`Discord message` : t`JSON (regular)`);
}

export function useDeactivatedReasonText(): (
  reason: NonNullable<Webhook["deactivated_reason"]>,
) => string {
  const { t } = useLingui();
  return (reason) => {
    switch (reason) {
      case "consecutive_failures":
        return t`Turned off after 50 failed deliveries in a row. Check the endpoint, then turn the webhook on again.`;
      case "owner_changed":
        return t`Turned off because the server has a new owner. Someone who manages the server's webhooks can turn it on again.`;
      case "permission_lost":
        return t`Turned off because its creator lost the permission to manage webhooks.`;
      default:
        return String(reason);
    }
  };
}

/** The state beside a webhook's name; its format is a fact below ({@link WebhookFormat}). */
export function WebhookStateBadge({ webhook }: { webhook: Webhook }) {
  const { t } = useLingui();
  return (
    <span className="flex flex-wrap items-center gap-2">
      {webhook.active ? (
        <Pill
          tone="good"
          data-badge="active"
          icon={<CircleCheckIcon aria-hidden="true" className="size-3" />}
        >
          {t`Active`}
        </Pill>
      ) : (
        <Pill
          tone="warn"
          data-badge="inactive"
          icon={<CircleOffIcon aria-hidden="true" className="size-3" />}
        >
          {t`Off`}
        </Pill>
      )}
    </span>
  );
}

const deliveryTone: Record<WebhookDelivery["state"], Tone> = {
  pending: "busy",
  sending: "busy",
  sent: "good",
  failed: "bad",
  canceled: "neutral",
};

export function DeliveryStatePill({ state }: { state: WebhookDelivery["state"] }) {
  const { t } = useLingui();
  const labels: Record<WebhookDelivery["state"], string> = {
    pending: t`Waiting`,
    sending: t`Sending`,
    sent: t`Delivered`,
    failed: t`Failed`,
    canceled: t`Canceled`,
  };
  return (
    // A state leads with its map symbol, as in the list of webhooks (DESIGN.md).
    <Badge dot tone={toneToBadge[deliveryTone[state] ?? "neutral"]} data-delivery-state={state}>
      {labels[state] ?? state}
    </Badge>
  );
}

export function useEndpointProblemText(): (problem: EndpointProblem, global: boolean) => string {
  const { t } = useLingui();
  return (problem, global) => {
    switch (problem) {
      case "empty":
        return t`Enter the URL that receives the events.`;
      case "too_long":
        return t`The URL is longer than 2,048 bytes.`;
      case "not_url":
        return t`Enter a full URL such as https://example.com/hooks/halvo.`;
      case "scheme":
        return global
          ? t`The URL must start with https://. http:// works only when private networks are allowed in the settings.`
          : t`The URL must start with https://.`;
      case "credentials":
        return t`The URL must not contain a user name, a password or a # fragment. Use a header for credentials.`;
    }
  };
}

export function useHeaderProblemText(): (problem: HeaderProblem, global: boolean) => string {
  const { t } = useLingui();
  return (problem, global) => {
    switch (problem) {
      case "name_invalid":
        return t`Use 1 to 64 letters, digits and hyphens.`;
      case "name_protected":
        return global
          ? t`Halvo sets this header itself; it cannot be changed.`
          : t`Halvo sets this header itself; it cannot be changed. Authorization is available only on global webhooks.`;
      case "name_duplicate":
        return t`This header already exists. Replace its value instead.`;
      case "value_missing":
        return t`Enter a value.`;
      case "value_invalid":
        return t`The value may have at most 1,024 bytes and no line breaks.`;
    }
  };
}

export function useTemplateProblemText(): (problem: TemplateProblem) => string {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (problem) => {
    switch (problem.kind) {
      case "too_large": {
        const bytes = new Intl.NumberFormat(i18n.locale).format(problem.bytes);
        return t`The template has ${bytes} bytes; at most 16,384 are allowed.`;
      }
      case "nul":
        return t`The template contains a null character.`;
      case "syntax": {
        if (problem.line === undefined || problem.column === undefined) {
          return t`The template is not valid JSON.`;
        }
        const line = n(problem.line);
        const column = n(problem.column);
        return t`The template is not valid JSON near line ${line}, column ${column}.`;
      }
      case "too_deep":
        return t`The template is nested more than 32 levels deep.`;
      case "too_many_nodes":
        return t`The template has more than 4,096 values.`;
      case "no_events":
        return t`Choose the events first: the placeholders depend on them.`;
      case "unknown_placeholders": {
        const list = problem.paths.map((path) => `{{${path}}}`).join(", ");
        return t`None of the chosen events offers these placeholders: ${list}`;
      }
    }
  };
}

/**
 * Raw machine data (event keys, IDs, key versions) behind a native
 * disclosure (audit §3.2; MWG `content-first-noise-reduction`).
 */
export function TechnicalDetails({
  children,
  className,
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <Disclosure
      className={className}
      data-slot="technical-details"
      label={<Trans>Technical details</Trans>}
    >
      <div className="pt-2 pl-5.5">
        <Facts>{children}</Facts>
      </div>
    </Disclosure>
  );
}

/** The format of the messages, and whether an own template replaces the standard one. */
export function WebhookFormat({ webhook }: { webhook: Webhook }) {
  const { t } = useLingui();
  const typeLabel = useWebhookTypeLabel();
  return (
    <>
      <span className="block">{typeLabel(webhook.type)}</span>
      {webhook.payload_template !== null && (
        <span className="block text-xs font-normal text-muted-foreground">{t`Custom template`}</span>
      )}
    </>
  );
}

/** A label above its value, for a grid of facts. */
export function SummaryFact({
  label,
  children,
  className,
}: {
  label: string;
  children: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("flex min-w-0 flex-col gap-0.5", className)}>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="min-w-0 font-medium break-words">{children}</dd>
    </div>
  );
}
