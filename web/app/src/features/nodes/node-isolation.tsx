// TASK-0597 (SPEC-0017 D3, D4): what lowers the separation of the servers on
// this node: servers in the network of the node, and the custom networks its
// operator allows. Nothing is shown while neither applies.
import { Trans, useLingui } from "@lingui/react/macro";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { Pill } from "@/features/resources/resource-ui";
import type { Node } from "@/lib/api";

export function NodeIsolation({ node }: { node: Node }) {
  const { t } = useLingui();
  const networks = node.custom_networks ?? [];
  const reduced = node.reduced_isolation === true;
  if (!reduced && networks.length === 0) return null;
  return (
    <PreviewSection title={t`Separation of the servers`}>
      {reduced && (
        <div className="flex min-w-0 flex-col items-start gap-1.5" data-reduced-isolation="">
          <Pill tone="warn" data-badge="reduced-isolation">
            {t`Reduced isolation`}
          </Pill>
          <p className="text-sm break-words text-muted-foreground">
            <Trans>
              At least one server uses the network of this node itself. It sees the network
              connections of the node and can take any of its free ports.
            </Trans>
          </p>
        </div>
      )}
      {networks.length > 0 && (
        <ul aria-label={t`Custom networks`} className="flex min-w-0 flex-col divide-y">
          {networks.map((network) => (
            <li
              key={network.name}
              className="flex min-w-0 flex-col gap-1 py-2.5 text-sm first:pt-0 last:pb-0"
            >
              <span className="flex min-w-0 flex-wrap items-baseline gap-x-2" translate="no">
                <code className="font-mono font-medium break-all">{network.name}</code>
                <span className="text-muted-foreground">
                  {[network.driver, network.subnet].filter(Boolean).join(" · ")}
                </span>
              </span>
              <span className="break-words text-muted-foreground">
                <Trans>Servers in this network reach every other container in it.</Trans>
              </span>
            </li>
          ))}
        </ul>
      )}
    </PreviewSection>
  );
}
