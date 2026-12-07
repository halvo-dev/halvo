/**
 * Threat T-D10 (TASK-0258, TASK-0328): browsers scope cookies by host name,
 * not by port (RFC 6265 §8.5). A node whose public URL uses the panel's host
 * name therefore receives every panel cookie with the console WebSocket, the
 * download form and the trust probe. These helpers compare two addresses the
 * way the cookie store does: by host only.
 */

/**
 * The host of an address in the form the browser's cookie store compares:
 * lower case, IDNA names as punycode (the URL parser's domain-to-ASCII),
 * IPv4 and IPv6 literals canonical, IPv6 without brackets, trailing dots
 * removed. The port, scheme and path do not matter. An address without a
 * scheme is read as `https://`. Null when nothing host-like is left.
 */
export function comparableHost(value: string): string | null {
  const text = value.trim();
  if (text === "") return null;
  let url: URL;
  try {
    url = new URL(/^[a-z][a-z0-9+.-]*:\/\//i.test(text) ? text : `https://${text}`);
  } catch {
    return null;
  }
  let host = url.hostname;
  if (host.startsWith("[") && host.endsWith("]")) host = host.slice(1, -1);
  host = host.replace(/\.+$/, "");
  return host === "" ? null : host;
}

/**
 * Whether the node's public URL shares its host with one of the panel's
 * addresses (the configured public URL and the origin this tab uses), ports
 * ignored. An IP address and a name never match: the browser keeps their
 * cookies apart even when the name resolves to that address.
 */
export function sharesPanelHost(
  nodeUrl: string,
  panelUrls: readonly (string | null | undefined)[],
): boolean {
  const node = comparableHost(nodeUrl);
  if (node === null) return false;
  return panelUrls.some(
    (panelUrl) =>
      typeof panelUrl === "string" && panelUrl !== "" && comparableHost(panelUrl) === node,
  );
}
