// TASK-0725 (SPEC-0017 D15): a node whose Docker runs rootless
// (`Node.docker_mode`). Its page says so and names what its servers cannot use;
// the operator guide has the other differences.
import { Trans, useLingui } from "@lingui/react/macro";
import { ContainerIcon, ExternalLinkIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import type { Node } from "@/lib/api";

/** The operator guide's table of the differences (docs/operator/rootless.md). */
export const NODE_ROOTLESS_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/rootless.md#differences";

/** Whether the node's Docker runs rootless; false until a node says so. */
export function runsRootless(node: Pick<Node, "docker_mode">): boolean {
  return node.docker_mode === "rootless";
}

export function NodeRootlessCallout() {
  const { t } = useLingui();
  return (
    <Callout
      data-docker-mode="rootless"
      icon={<ContainerIcon aria-hidden="true" />}
      title={<Trans>Docker runs without root rights on this node (rootless)</Trans>}
      description={
        <Trans>
          Servers on this node cannot use macvlan, the host network, custom networks or a forced
          outgoing IP.
        </Trans>
      }
      actions={
        <a
          href={NODE_ROOTLESS_URL}
          target="_blank"
          rel="noopener noreferrer"
          data-link="rootless-differences"
          className="inline-flex max-w-full items-center gap-1.5 rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4"
        >
          {t`What is different with rootless Docker`}
          <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
          <span className="sr-only">{t`(opens in a new tab)`}</span>
        </a>
      }
    />
  );
}
