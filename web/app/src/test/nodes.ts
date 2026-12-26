import { makeNode } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";

/**
 * Three pages with one node each ("node-1" to "node-3"). The first page waits
 * for `release()`, so a test can mount every reader of the list before; the
 * requested cursors land in `cursors`.
 */
export function pagedNodes(cursors: (string | null)[]) {
  let release = () => {};
  const released = new Promise<void>((resolve) => {
    release = resolve;
  });
  const handler = onGet("/api/application/nodes", async ({ request }) => {
    const cursor = new URL(request.url).searchParams.get("cursor");
    cursors.push(cursor);
    if (cursor === null) await released;
    const page = cursor === null ? 1 : Number(cursor.slice("page-".length));
    return json({
      data: [makeNode({ id: `node_01jd000000000000000000000${page}`, name: `node-${page}` })],
      next_cursor: page < 3 ? `page-${page + 1}` : null,
    });
  });
  return { handler, release: () => release() };
}
