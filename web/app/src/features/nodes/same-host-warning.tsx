// TASK-0328 (threat T-D10): a node whose public URL uses the panel's host
// name receives every panel cookie, the session included, because browsers
// scope cookies by host name, not by port. A compact, non-blocking Callout
// (density rule 10) on the node page and in the add-node form; the why and
// the fix sit behind "How to fix this".
import { Trans, useLingui } from "@lingui/react/macro";
import { ExternalLinkIcon, InfoIcon, TriangleAlertIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import {
  currentValue,
  findSetting,
  type SettingsList,
  useInstanceSettings,
} from "@/features/admin-settings/settings-model";
import { NodeAddress } from "@/features/nodes/node-address";
import { canPerform } from "@/lib/permissions";
import { comparableHost, sharesPanelHost } from "@/lib/same-host";
import { useCurrentUser } from "@/lib/session";

/** The operator guide's section on separate host names (docs/operator/tls-and-domains.md). */
export const SEPARATE_HOST_NAMES_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/tls-and-domains.md#panel-and-nodes-on-different-host-names";

/** The panel's addresses a node's host is compared with; see `panelUrlsFrom`. */
export type PanelUrls = readonly (string | null | undefined)[];

/**
 * The panel's addresses whose host a node must not share: the configured
 * public URL (`app.public_url`, when the settings could be read) and the
 * origin this tab uses, which is the host the browser keeps the session
 * cookie for.
 */
export function panelUrlsFrom(settings: SettingsList | undefined): PanelUrls {
  const configured =
    settings === undefined ? null : currentValue(findSetting(settings, "app.public_url"));
  return [typeof configured === "string" ? configured : null, window.location.origin];
}

/** `panelUrlsFrom` for a signed-in admin: the settings only with admin.settings.read. */
export function usePanelUrls(): PanelUrls {
  const user = useCurrentUser();
  const settings = useInstanceSettings(canPerform(user, "admin.settings.read"));
  return panelUrlsFrom(settings.data);
}

/**
 * Renders the notice when `nodeUrl` shares its host with one of `panelUrls`,
 * nothing otherwise. `local` is the setup wizard's node step (node.sh
 * --local): panel and node are the same machine there, so the notice says
 * this is expected.
 */
export function SameHostWarning({
  nodeUrl,
  panelUrls,
  local,
  id,
}: {
  nodeUrl: string;
  panelUrls: PanelUrls;
  local?: boolean;
  id?: string;
}) {
  if (!sharesPanelHost(nodeUrl, panelUrls)) return null;
  return <SameHostCallout host={comparableHost(nodeUrl) ?? ""} local={local === true} id={id} />;
}

function SameHostCallout({
  host,
  local,
  id,
}: {
  host: string;
  local: boolean;
  id: string | undefined;
}) {
  const { t } = useLingui();
  const code = (
    <code>
      <NodeAddress address={host} />
    </code>
  );
  return (
    <Callout
      id={id}
      variant={local ? "info" : "warning"}
      data-same-host-warning={local ? "local" : "remote"}
      icon={local ? <InfoIcon aria-hidden="true" /> : <TriangleAlertIcon aria-hidden="true" />}
      title={
        local ? (
          <Trans>Panel and node share the host name {code}</Trans>
        ) : (
          <Trans>This node uses the panel's host name {code}</Trans>
        )
      }
      description={
        local ? (
          <Trans>
            The node receives your panel session. That is expected when both run on this server,
            which you trust.
          </Trans>
        ) : (
          <Trans>The node receives your panel session with every console and file request.</Trans>
        )
      }
      detailsLabel={<Trans>How to fix this</Trans>}
      details={
        <>
          <p>
            <Trans>
              Browsers send cookies to every port of a host name. A node on {code} therefore
              receives the panel's session cookie. A compromised node could use it to act as you in
              the panel until the session ends.
            </Trans>
          </p>
          <p>
            <Trans>
              Give the node its own host name, for example node1.example.com, issue its certificate
              for that name and change its public URL to it. A second DNS name for the same address
              is enough.
            </Trans>
          </p>
          {!local && (
            <p>
              <Trans>
                On a single-server install (node.sh --local), panel and node are the same machine
                that you already trust; there you can keep the shared host name.
              </Trans>
            </p>
          )}
          <a
            href={SEPARATE_HOST_NAMES_URL}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex max-w-full items-center gap-1.5 rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4"
          >
            {t`Panel and nodes on different host names`}
            <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
            <span className="sr-only">{t`(opens in a new tab)`}</span>
          </a>
        </>
      }
    />
  );
}
