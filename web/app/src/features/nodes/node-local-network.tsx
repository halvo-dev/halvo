// TASK-0596 (F2-AO-16): a panel on a public address with a node on a private one.
// Browsers then ask once whether the page may reach devices in the local network;
// without that, the console and the files of the node fail without a reason the
// page could read. So the node page says it beforehand.
import { Trans } from "@lingui/react/macro";
import { InfoIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import { canonicalIp } from "@/features/allocations/ports";
import { comparableHost } from "@/lib/same-host";

type AddressKind = "private" | "public" | "unknown";

/** Only what the host itself tells: a name can stand for any address. */
function kindOf(host: string): AddressKind {
  if (host === "localhost" || /\.(?:local|lan|internal|home\.arpa|localhost)$/.test(host)) {
    return "private";
  }
  const ip = canonicalIp(host);
  if (ip === undefined) return "unknown";
  if (ip.includes(":"))
    return /^(?:::1$|f[cd][0-9a-f]{2}:|fe[89ab][0-9a-f]:)/.test(ip) ? "private" : "public";
  const [first = 0, second = 0] = ip.split(".").map(Number);
  const reserved =
    first === 10 ||
    first === 127 ||
    (first === 172 && second >= 16 && second <= 31) ||
    (first === 192 && second === 168) ||
    (first === 169 && second === 254) ||
    (first === 100 && second >= 64 && second <= 127);
  return reserved ? "private" : "public";
}

/**
 * Whether a browser that opened the panel from the internet will ask before it
 * reaches the node: the node is private and no panel address is. A host name
 * of the panel counts as public when it has a dot.
 */
export function asksForLocalNetwork(
  nodeUrl: string,
  panelUrls: readonly (string | null | undefined)[],
): boolean {
  const node = comparableHost(nodeUrl);
  if (node === null || kindOf(node) !== "private") return false;
  const panels = panelUrls.map((url) => comparableHost(url ?? "")).filter((host) => host !== null);
  return (
    panels.length > 0 &&
    panels.every((host) => kindOf(host) !== "private" && (host.includes(".") || host.includes(":")))
  );
}

export function LocalNetworkNotice({
  nodeUrl,
  panelUrls,
}: {
  nodeUrl: string;
  panelUrls: readonly (string | null | undefined)[];
}) {
  if (!asksForLocalNetwork(nodeUrl, panelUrls)) return null;
  return (
    <Callout
      variant="info"
      data-warning="local-network"
      icon={<InfoIcon aria-hidden="true" />}
      title={<Trans>Browsers ask for access to the local network</Trans>}
      description={
        <Trans>
          The panel has a public address, this node a private one. At the first access to the node,
          the browser asks for permission; without it, console and files do not work.
        </Trans>
      }
    />
  );
}
