import { Trans } from "@lingui/react/macro";
import { ExternalLinkIcon, RotateCwIcon, ShieldAlertIcon } from "lucide-react";
import { useState } from "react";
import { NodeMovedHint, useNewNodeOrigin } from "@/components/node-moved-hint";
import { RetryButton } from "@/components/retry-button";
import { buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import {
  type NodeTrustBrowser,
  nodeTrustBrowser,
  nodeTrustSplit,
  nodeTrustStepsOpen,
  rememberNodeTrustSteps,
} from "@/lib/node-trust";
import type { ConnectionState } from "@/lib/ws";

const KEYCHAIN_COMMAND =
  "security add-trusted-cert -r trustRoot -k ~/Library/Keychains/login.keychain-db <file>";

/**
 * Shown when the browser cannot reach a node over TLS: with the default
 * self-signed data-path certificate (SPEC-0012 D52) the browser shows no
 * interstitial for WebSocket or fetch requests, so the user has to open the
 * node once and accept the certificate (audit J-03). `origin` is an HTTPS
 * origin from `nodeTrustOrigin`, never free text.
 *
 * Safari (TASK-0255) applies an accepted exception to the console socket but
 * not to the File API, so there the hint asks to trust the certificate in the
 * keychain instead, and says so when the console already reached the node.
 * `browser` and `split` exist for tests; by default they come from the user
 * agent and from what this tab saw.
 *
 * TASK-0308 (density rule 10): one compact banner by default; the why, the
 * browser steps (with the fingerprint check), the Terminal command and the
 * Let's Encrypt hint sit behind "How to fix this".
 *
 * TASK-0704: a node that moved since the page was loaded fails the same way;
 * then the hint asks for a reload instead.
 */
export function NodeTrustHint({
  origin,
  onRetry,
  retrying = false,
  browser = nodeTrustBrowser(),
  split = nodeTrustSplit(origin),
}: {
  origin: string;
  onRetry: () => void;
  retrying?: boolean;
  browser?: NodeTrustBrowser;
  split?: boolean;
}) {
  const host = new URL(origin).host;
  // TASK-0308: compact by default; the steps open by themselves only when the
  // user already accepted the certificate and files still fail (split).
  const [stepsOpen, setStepsOpen] = useState(() => nodeTrustStepsOpen(split));
  const moved = useNewNodeOrigin(origin);
  if (moved) return <NodeMovedHint />;
  return (
    <Callout
      variant="destructive"
      role="alert"
      data-node-trust-hint=""
      data-node-trust-browser={browser}
      data-node-trust-split={split ? "" : undefined}
      icon={<ShieldAlertIcon aria-hidden="true" />}
      title={<Trans>Your browser does not trust this node yet</Trans>}
      description={<Summary browser={browser} split={split} />}
      actions={
        <>
          <a
            href={origin}
            target="_blank"
            rel="noopener noreferrer"
            // Primary by position, not colour: the page toolbar already holds
            // the view's one accent button (density rule 8).
            className={buttonVariants({
              variant: "outline",
              size: "wrap",
              className: "max-w-full shrink",
            })}
          >
            <ExternalLinkIcon aria-hidden="true" />
            <span className="min-w-0 break-all">
              <Trans>
                Open {host} <span className="sr-only">in a new tab</span>
              </Trans>
            </span>
          </a>
          <RetryButton
            icon={<RotateCwIcon aria-hidden="true" />}
            onRetry={onRetry}
            retrying={retrying}
          />
        </>
      }
      detailsLabel={<Trans>How to fix this</Trans>}
      detailsOpen={stepsOpen}
      onDetailsOpenChange={(open) => {
        setStepsOpen(open);
        rememberNodeTrustSteps(open);
      }}
      details={
        <>
          {split ? (
            <p>
              <Trans>
                In this tab the console has reached the node{" "}
                <code translate="no" className="break-all">
                  {host}
                </code>
                , but file requests to it fail. Some browsers, Safari in particular, apply a
                certificate you accepted only to the console connection.
              </Trans>
            </p>
          ) : (
            <p>
              <Trans>
                The console and the files of this server come straight from the node{" "}
                <code translate="no" className="break-all">
                  {host}
                </code>
                , and your browser cannot reach it over a secure connection. Most often the node
                uses a self-signed certificate that you have not accepted yet. The node may also be
                switched off, or a firewall may block its port.
              </Trans>
            </p>
          )}
          {browser === "safari-macos" ? (
            <SafariSteps />
          ) : browser === "apple-mobile" ? (
            <AppleMobileSteps />
          ) : (
            <ol className="list-decimal space-y-1 ps-5" data-node-trust-steps="other">
              <li>
                <Trans>Open the node in a new tab with the button above.</Trans>
              </li>
              <li>
                <Trans>
                  Accept the certificate there. If your administrator gave you the certificate's
                  fingerprint, compare it before you accept.
                </Trans>
              </li>
              <li>
                <Trans>Come back to this tab and select "Try again".</Trans>
              </li>
            </ol>
          )}
          {browser !== "other" && (
            <p>
              <Trans>
                With a domain name and a Let's Encrypt certificate for the node, this step is not
                needed. Ask your administrator.
              </Trans>
            </p>
          )}
        </>
      }
    />
  );
}

/**
 * The same for a console socket. "Try again" connects anew; the hint stays
 * until the browser has reached the node or failed again.
 */
export function ConnectionTrustHint({
  connection,
  onRetry,
}: {
  connection: ConnectionState;
  onRetry: () => void;
}) {
  const [shown, setShown] = useState<string | undefined>(undefined);
  const trying =
    connection.kind === "connecting" ||
    (connection.kind === "reconnecting" &&
      connection.cause === undefined &&
      connection.nodeAnswered !== true);
  const untrusted = connection.kind === "closed" ? connection.untrustedNode?.origin : undefined;
  const origin = trying ? shown : untrusted;
  if (origin !== shown) setShown(origin);
  if (origin === undefined) return null;
  return <NodeTrustHint origin={origin} onRetry={onRetry} retrying={trying} />;
}

/** The one sentence that stays visible: the next step, or the split cause. */
function Summary({ browser, split }: { browser: NodeTrustBrowser; split: boolean }) {
  if (split) return <Trans>The console reaches this node, but file requests to it fail.</Trans>;
  if (browser === "safari-macos") {
    return <Trans>In Safari, trust its certificate in your Mac's keychain once.</Trans>;
  }
  if (browser === "apple-mobile") {
    return <Trans>On iPhone and iPad, install and trust its certificate once.</Trans>;
  }
  return <Trans>Accept its certificate once in a new tab, then try again.</Trans>;
}

function SafariSteps() {
  return (
    <>
      <p>
        <Trans>
          In Safari, accepting the certificate in a new tab is not enough for files. Trust the
          node's certificate in your Mac's keychain once:
        </Trans>
      </p>
      <ol className="list-decimal space-y-1 ps-5" data-node-trust-steps="safari">
        <li>
          <Trans>
            Open the node in a new tab with the button above, select "Show Details", then "view the
            certificate". If Safari opens the page without a warning, click "Not Secure" in the
            address bar, then "Show Certificate".
          </Trans>
        </li>
        <li>
          <Trans>
            Compare the SHA-256 fingerprint with the one your administrator gave you. Continue only
            if they match.
          </Trans>
        </li>
        <li>
          <Trans>
            Drag the certificate icon to your desktop and open the file. Keychain Access adds it to
            your login keychain.
          </Trans>
        </li>
        <li>
          <Trans>
            In Keychain Access, double-click the certificate, open "Trust" and set "When using this
            certificate" to "Always Trust". Confirm with your Mac password.
          </Trans>
        </li>
        <li>
          <Trans>Quit and reopen Safari, then select "Try again".</Trans>
        </li>
      </ol>
      <p>
        <Trans>Instead of steps 3 and 4 you can run this command in Terminal:</Trans>
      </p>
      <code
        translate="no"
        className="block w-full min-w-0 break-all rounded-md bg-muted px-2 py-1 text-xs text-foreground"
      >
        {KEYCHAIN_COMMAND}
      </code>
    </>
  );
}

function AppleMobileSteps() {
  return (
    <>
      <p>
        <Trans>
          On iPhone and iPad, accepting the certificate in a new tab is not enough for files. Your
          administrator can give you the node's certificate as a file:
        </Trans>
      </p>
      <ol className="list-decimal space-y-1 ps-5" data-node-trust-steps="apple-mobile">
        <li>
          <Trans>
            Open the certificate file and install the profile under Settings › General › VPN &
            Device Management.
          </Trans>
        </li>
        <li>
          <Trans>
            Turn on full trust for it under Settings › General › About › Certificate Trust Settings.
          </Trans>
        </li>
        <li>
          <Trans>Come back to this tab and select "Try again".</Trans>
        </li>
      </ol>
    </>
  );
}
