// TASK-0675 AC-04: what became of the saved MTU of a node's server network.
// Docker cannot change the MTU of a network, so the node recreates its own one
// as soon as no server uses it. Until then the former MTU is in force, and the
// notice says so and how to have the new one sooner.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { HourglassIcon, UnplugIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import { Mono } from "@/features/admin/admin-ui";
import { outdatedMtu } from "@/features/nodes/node-container-model";
import { daemonSettingsQuery } from "@/features/nodes/node-ops-queries";
import { NODE_DETAIL_POLL_MS } from "@/features/nodes/node-queries";
import type { Node } from "@/lib/api";

export function BridgeMtuNotice({ node }: { node: Node }) {
  // The daemon section of the page reads the same answer.
  const { data } = useQuery({
    ...daemonSettingsQuery(node.id),
    refetchInterval: (query) =>
      outdatedMtu(node.settings, query.state.data) === undefined ? false : NODE_DETAIL_POLL_MS,
  });
  const inForce = outdatedMtu(node.settings, data);
  return (
    // Mounted as long as the field, so the notice is announced when it appears.
    <div role="status" className="empty:sr-only">
      {inForce !== undefined &&
        (node.status === "online" ? (
          <Callout
            data-mtu-state="waiting"
            icon={<HourglassIcon aria-hidden="true" />}
            title={<Trans>Waits for the network to be recreated</Trans>}
            description={<FormerMtu value={inForce} />}
            detailsLabel={<Trans>How to have it sooner</Trans>}
            details={
              <>
                <p>
                  <Trans>
                    You do not have to do anything: the node recreates the network by itself as soon
                    as no server uses it. Until then, servers run and start as usual.
                  </Trans>
                </p>
                <p>
                  <Trans>
                    To have the new value sooner, stop all servers of this node at a quiet time and
                    start them again after 10 seconds.
                  </Trans>
                </p>
                <p>
                  <Trans>
                    If the value still waits after that, run{" "}
                    <Mono className="break-normal">halvod doctor</Mono> on the node. It names the
                    reason.
                  </Trans>
                </p>
              </>
            }
          />
        ) : (
          <Callout
            data-mtu-state="disconnected"
            icon={<UnplugIcon aria-hidden="true" />}
            title={<Trans>The node gets the value when it is connected again</Trans>}
            description={<FormerMtu value={inForce} />}
          />
        ))}
    </div>
  );
}

function FormerMtu({ value }: { value: number }) {
  const { i18n } = useLingui();
  const mtu = new Intl.NumberFormat(i18n.locale).format(value);
  return value === 0 ? (
    <Trans>Until then, the servers keep Docker's default MTU.</Trans>
  ) : (
    <Trans>Until then, the servers keep the MTU {mtu}.</Trans>
  );
}
