// Audit J-10: the node page checks on request whether this browser reaches
// the node's data path, with the TASK-0215 probe (any HTTP answer counts).
// A failure has three usual causes the browser cannot tell apart: an
// untrusted certificate, a firewall that blocks the port, or a switched-off
// node; the hint names all three and the doctor command that prints the
// exact firewall commands.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleCheckIcon, ExternalLinkIcon, RotateCwIcon, ShieldAlertIcon } from "lucide-react";
import { useState } from "react";
import { NodeMovedHint, useNewNodeOrigin } from "@/components/node-moved-hint";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { NodeAddress } from "@/features/nodes/node-address";
import { DetailGroup } from "@/features/nodes/node-detail-group";
import type { Node } from "@/lib/api";
import { nodeTrustOrigin, probeNodeTrust } from "@/lib/node-trust";

type Reachability = "idle" | "checking" | "reachable" | "unreachable";

const DOCTOR_COMMAND = "sudo halvod doctor";

export function NodeReachability({ node }: { node: Node }) {
  const { t } = useLingui();
  const [state, setState] = useState<Reachability>("idle");
  const origin = nodeTrustOrigin(node.public_url);
  // The panel's policy names a node's address once the node is enrolled.
  const moved = useNewNodeOrigin(origin) && node.status !== "pending_enrollment";
  if (origin === undefined) return null;
  const url = new URL(origin);
  const host = <NodeAddress address={url.host} />;
  const port = url.port === "" ? "443" : url.port;
  const checking = state === "checking";

  const check = async () => {
    if (checking) return;
    setState("checking");
    setState((await probeNodeTrust(origin)) ? "reachable" : "unreachable");
  };

  return (
    <DetailGroup title={t`Reachability from this browser`}>
      <div className="flex flex-col items-start gap-3" data-node-reachability={state}>
        <p className="text-sm text-muted-foreground">
          <Trans>
            The console and the file manager connect from the browser straight to the node at{" "}
            <code>{host}</code>. Check whether this browser reaches it.
          </Trans>
        </p>
        {/* Stays mounted and focusable while it checks, so focus is never lost. */}
        <Button
          variant="outline"
          onClick={() => void check()}
          aria-busy={checking}
          aria-disabled={checking}
          data-node-reachability-check=""
        >
          {state !== "idle" && <RotateCwIcon aria-hidden="true" />}
          {checking ? (
            <Trans>Checking…</Trans>
          ) : state === "idle" ? (
            <Trans>Check reachability</Trans>
          ) : (
            <Trans>Check again</Trans>
          )}
        </Button>
        <div aria-live="polite" className="w-full min-w-0">
          {state === "reachable" && (
            <p className="flex items-center gap-2 text-sm">
              <CircleCheckIcon aria-hidden="true" className="size-4 shrink-0" />
              <Trans>This browser reaches the node.</Trans>
            </p>
          )}
        </div>
        {state === "unreachable" && moved && <NodeMovedHint />}
        {state === "unreachable" && !moved && (
          // TASK-0309 (density rule 10): a failed check after the user's
          // action, so role="alert"; the three causes and the doctor hint sit
          // behind "How to fix this".
          <Callout
            variant="destructive"
            role="alert"
            icon={<ShieldAlertIcon aria-hidden="true" />}
            title={<Trans>This browser cannot reach the node</Trans>}
            description={
              <Trans>
                Usually the certificate is not accepted yet, a firewall blocks port {port}, or the
                node is not running.
              </Trans>
            }
            actions={
              <a
                href={origin}
                target="_blank"
                rel="noopener noreferrer"
                className={buttonVariants({
                  variant: "outline",
                  size: "wrap",
                  className: "max-w-full shrink",
                })}
              >
                <ExternalLinkIcon aria-hidden="true" />
                {/* Short visible label: the section is a narrow column and the
                    host is named in the sentence above. */}
                <Trans>
                  Open the node <span className="sr-only">in a new tab</span>
                </Trans>
              </a>
            }
            detailsLabel={<Trans>How to fix this</Trans>}
            details={
              <>
                <p>
                  <Trans>The browser cannot tell the usual causes apart:</Trans>
                </p>
                <ul className="list-disc space-y-1 ps-5">
                  <li>
                    <Trans>
                      The node uses a self-signed certificate that this browser has not accepted
                      yet. Open the node in a new tab and accept the certificate.
                    </Trans>
                  </li>
                  <li>
                    <Trans>
                      A firewall on the node or in front of it blocks port {port}. If ufw or
                      firewalld is active, <code translate="no">{DOCTOR_COMMAND}</code> on the node
                      prints the exact command that allows the port.
                    </Trans>
                  </li>
                  <li>
                    <Trans>The node or halvod is not running.</Trans>
                  </li>
                </ul>
              </>
            }
          />
        )}
      </div>
    </DetailGroup>
  );
}
