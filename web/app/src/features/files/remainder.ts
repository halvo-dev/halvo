import type { Server } from "@/lib/api";

/**
 * SPEC-0014 D56 (TASK-0137): copy, search, pull, the archive download, the
 * download sessions (resumable downloads) and the install log exist only on a
 * node with contract v1.10. They are offered only when the panel says the
 * node is current (`node_outdated: false`); an outdated node, or a panel that
 * does not report the field yet, keeps the SPEC-0003 file manager and the
 * plain `downloadFile` form.
 */
export function hasParityRemainder(server: Pick<Server, "node_outdated"> | undefined): boolean {
  return server?.node_outdated === false;
}
