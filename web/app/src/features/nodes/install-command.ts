/**
 * The one-command node install line (SPEC-0012 D22, D52) the enrollment panel
 * shows next to the panel's `halvod enroll` command. It passes
 * `--public-host` = the host of the node's public URL, so node.sh's
 * self-signed data-path certificate names the host browsers use (review M2),
 * and `--fingerprint` while the panel serves its self-signed certificate
 * (TASK-0186, audit J-02). It never carries the token: node.sh asks for it
 * on the terminal, so it stays out of the process list (audit J-11).
 */

import type { UpdateOverview } from "@/lib/api";

const releaseHost = "https://get.halvo.dev";
const releaseVersion = /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$/;

const enrollCommand = /^halvod enroll --panel (\S+)(?: --fingerprint (\S+))? --token \S+$/;

/** A SHA-256 fingerprint as the panel shows it (contract `panel_fingerprint`). */
const fingerprintPattern = /^[0-9A-F]{2}(:[0-9A-F]{2}){31}$/;

/** Quotes a value for a POSIX shell unless it only holds safe characters. */
export function shellQuote(value: string): string {
  if (/^[A-Za-z0-9._:/@%+=-]+$/.test(value)) {
    return value;
  }
  return `'${value.replaceAll("'", `'"'"'`)}'`;
}

/**
 * The host of a node's public URL as node.sh's --public-host takes it: a DNS
 * name or an IP address, an IPv6 literal without brackets; null for a URL
 * that does not parse.
 */
export function publicHost(publicUrl: string): string | null {
  try {
    const host = new URL(publicUrl).hostname;
    if (host === "") {
      return null;
    }
    return host.startsWith("[") && host.endsWith("]") ? host.slice(1, -1) : host;
  } catch {
    return null;
  }
}

/**
 * The install line for a new server, without the token (node.sh prompts for
 * it), or null when the panel URL cannot be read from the enroll command (the
 * contract's exact `halvod enroll --panel URL [--fingerprint FP] --token
 * TOKEN` form), the pin is malformed or differs from the command's, or the
 * node's public URL has no host, or the panel version cannot be installed.
 * `local` appends `--local` for the panel's
 * own server, so node.sh skips the reachability check over the public
 * address (D22; the setup wizard's node step, D20(8)).
 */
export function installCommand(
  enroll: { command: string; panel_fingerprint?: string | undefined },
  publicUrl: string,
  release: Pick<UpdateOverview, "current">,
  { local = false }: { local?: boolean } = {},
): string | null {
  const match = enrollCommand.exec(enroll.command);
  const panel = match?.[1];
  const pinned = match?.[2];
  const fingerprint = enroll.panel_fingerprint;
  const host = publicHost(publicUrl);
  if (panel === undefined || host === null || pinned !== fingerprint) {
    return null;
  }
  if (fingerprint !== undefined && !fingerprintPattern.test(fingerprint)) {
    return null;
  }
  const { version } = release.current;
  if (version === "0.0.0-dev" || !releaseVersion.test(version)) return null;
  // Match tools/release channelOf: the version belongs to its publishing channel.
  const channel = version.includes("-") ? "beta" : "stable";

  return [
    `curl -fsSL ${shellQuote(`${releaseHost}/releases/${version}/node.sh`)} | sudo bash -s --`,
    `--channel ${channel}`,
    `--version ${shellQuote(version)}`,
    `--panel ${shellQuote(panel)}`,
    ...(fingerprint === undefined ? [] : [`--fingerprint ${shellQuote(fingerprint)}`]),
    `--public-host ${shellQuote(host)}`,
    ...(local ? ["--local"] : []),
  ].join(" ");
}
