// MOCK BUILDS ONLY. TASK-0692 (SPEC-0014 D78): what downloads from a URL may
// reach on a node. The real panel checks an entry in one place, on the server;
// this mock only tells the addresses of its examples apart. Registered before
// the older node handlers, which answer.
import type { HttpHandler } from "msw";
import {
  PULL_DEFAULTS,
  PULL_ENTRIES_MAX,
  PULL_PORTS_MAX,
  PULL_REDIRECTS_MAX,
  type PullEntry,
  type PullField,
} from "@/features/nodes/node-pull-model";
import type { Node } from "@/lib/api";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { onPatch, problem, type RequestBody } from "@/mocks/http";

type NodeUpdate = RequestBody<"/api/application/nodes/{node_id}", "patch">;

const PRIVATE = /^(?:10\.|192\.168\.|172\.(?:1[6-9]|2\d|3[01])\.|100\.(?:6[4-9]|[7-9]\d)\.|f[cd])/i;
const NAME = /^(?=.*[a-z])[a-z0-9-]+(?:\.[a-z0-9-]+)*$/i;

function beforeV113(node: Node): boolean {
  return node.settings?.node_outdated === true || node.name.toLowerCase().includes("legacy");
}

function refusedPointers(entries: readonly PullEntry[]): string[] {
  if (entries.length > PULL_ENTRIES_MAX) return ["/pull_private_allowlist"];
  return entries.flatMap(({ host, ports }, index) => {
    const at = `/pull_private_allowlist/${index}`;
    const portsOk =
      ports.length > 0 &&
      ports.length <= PULL_PORTS_MAX &&
      ports.every((port) => port >= 1 && port <= 65_535);
    return [
      ...(PRIVATE.test(host) || NAME.test(host) ? [] : [`${at}/host`]),
      ...(portsOk ? [] : [`${at}/ports`]),
    ];
  });
}

export function createNodePullHandlers(ctx: CoreOpsContext): HttpHandler[] {
  return [
    onPatch("/api/application/nodes/{node_id}", async ({ params, request }) => {
      const node = ctx.user().root_admin
        ? ctx.nodes().find((candidate) => candidate.id === params.node_id)
        : undefined;
      if (!ctx.signedIn() || node === undefined) return undefined;
      const body = (await request.clone().json()) as NodeUpdate;
      const fields = (Object.keys(PULL_DEFAULTS) as PullField[]).filter(
        (field) => (body[field] ?? null) !== null,
      );
      // A locked field: the handler of panel.ts refuses the whole update.
      if (
        fields.length === 0 ||
        node.remote_settings_locked_fields?.some((field) => (body[field] ?? null) !== null)
      ) {
        return undefined;
      }
      const redirects = body.pull_max_redirects ?? PULL_DEFAULTS.pull_max_redirects;
      const pointers = refusedPointers(body.pull_private_allowlist ?? []);
      if (redirects < 0 || redirects > PULL_REDIRECTS_MAX) pointers.push("/pull_max_redirects");
      if (pointers.length > 0) {
        return problem("validation_failed", {
          errors: pointers.map((pointer) => ({ pointer, code: "validation_failed" })),
        });
      }
      const custom =
        (body.pull_private_allowlist ?? []).length > 0 ||
        (body.pull_plain_http ?? PULL_DEFAULTS.pull_plain_http) !== PULL_DEFAULTS.pull_plain_http ||
        redirects !== PULL_DEFAULTS.pull_max_redirects;
      if (beforeV113(node) && custom) {
        return problem("feature_unavailable", { detail: "node_outdated" });
      }
      node.settings = {
        ...(node.settings ?? {
          disk_overallocation_percent: 0,
          memory_overallocation_percent: 0,
          reserved_shared_cores: 1,
          memory_reserve_mib: 1024,
        }),
        ...Object.fromEntries(fields.map((field) => [field, body[field]])),
      };
      ctx.save();
      return undefined;
    }),
  ];
}
