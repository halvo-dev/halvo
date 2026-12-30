// MOCK BUILDS ONLY. TASK-0704: the name and the address of a node, and the check
// of an address before it is saved. The host of the address decides the answer:
// - "cdn." or "proxy.": another certificate, "gone.": nothing answers
// - "wrong-name.": the node with a certificate for another host
// - "expired." or "early.": the node with a certificate that is over or not valid yet
// - "private-ca.": the node with a certificate of an unknown authority
// - localhost or plain http: the panel does not connect there
// - a node that waits for its enrollment: the panel does not know its key
// - any other host: the node with a self-signed certificate that fits
import { getResponse, HttpHandler, type HttpResponse, type WebSocketHandler } from "msw";
import { isNodeName, isNodeUrl, sameNodeUrl } from "@/features/nodes/node-identity-model";
import type { Node, Schemas } from "@/lib/api";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { json, onPatch, onPost, problem } from "@/mocks/http";

const DAY = 86_400_000;

function checkOf(node: Node, publicUrl: string): Schemas["NodeAddressCheck"] {
  if (node.status === "pending_enrollment") return { result: "unknown_key" };
  const url = new URL(publicUrl);
  const host = url.hostname;
  if (url.protocol === "http:" || host === "localhost") return { result: "blocked" };
  if (/^(cdn|proxy)\./.test(host)) return { result: "other_certificate" };
  if (host.startsWith("gone.")) return { result: "unreachable" };
  const inDays = (days: number) =>
    new Date(Date.now() + days * DAY).toISOString().replace(/\.\d+Z$/, "Z");
  return {
    result: "node",
    certificate: {
      names_host: !host.startsWith("wrong-name."),
      self_signed: !host.startsWith("private-ca."),
      trusted: false,
      valid_from: inDays(host.startsWith("early.") ? 1 : -90),
      expires_at: inDays(host.startsWith("expired.") ? -1 : 900),
    },
  };
}

const wrong = (pointer: string) =>
  problem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] });
const taken = (pointer: string) => problem("conflict", { errors: [{ pointer, code: "conflict" }] });

export function createNodeIdentityHandlers(
  ctx: CoreOpsContext,
  all: () => readonly (HttpHandler | WebSocketHandler)[],
  sudoActive: () => boolean,
): HttpHandler[] {
  function access(nodeId: string) {
    if (!ctx.signedIn()) return { refusal: problem("unauthorized") };
    if (!ctx.user().root_admin && ctx.adminOn?.("admin.nodes.manage", nodeId) !== true) {
      return { refusal: problem("forbidden") };
    }
    const node = ctx.nodes().find((candidate) => candidate.id === nodeId);
    if (node === undefined) return { refusal: problem("not_found") };
    return { node };
  }
  /** The address belongs to a root admin's session in sudo mode. */
  function mayMove() {
    if (!ctx.user().root_admin) return problem("root_session_required");
    return sudoActive() ? undefined : problem("sudo_required");
  }

  return [
    onPatch("/api/application/nodes/{node_id}/identity", async ({ params, request }) => {
      const { refusal, node } = access(params.node_id);
      if (refusal !== undefined) return refusal;
      const { name, public_url: publicUrl } = await request.json();
      const refused = publicUrl === undefined ? undefined : mayMove();
      if (refused !== undefined) return refused;
      const others = ctx.nodes().filter((other) => other.id !== node.id);
      if (name !== undefined) {
        if (!isNodeName(name)) return wrong("/name");
        if (others.some((other) => other.name === name)) return taken("/name");
      }
      if (publicUrl !== undefined) {
        if (!isNodeUrl(publicUrl)) return wrong("/public_url");
        if (others.some((other) => sameNodeUrl(other.public_url, publicUrl))) {
          return taken("/public_url");
        }
      }
      node.name = name ?? node.name;
      node.public_url = publicUrl?.toLowerCase().replace(/\/$/, "") ?? node.public_url;
      ctx.save();
      // The node as the other handlers read it.
      const read = new Request(request.url.replace(/\/identity$/, ""));
      const rest = all().filter((handler) => handler instanceof HttpHandler);
      const response = (await getResponse(rest, read)) ?? problem("not_found");
      return response as HttpResponse<never>;
    }),
    onPost("/api/application/nodes/{node_id}/identity/check", async ({ params, request }) => {
      const { refusal, node } = access(params.node_id);
      if (refusal !== undefined) return refusal;
      const refused = mayMove();
      if (refused !== undefined) return refused;
      const { public_url: publicUrl } = await request.json();
      if (!isNodeUrl(publicUrl)) return wrong("/public_url");
      return json(checkOf(node, publicUrl));
    }),
  ];
}
