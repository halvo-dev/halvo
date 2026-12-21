// TASK-0593 AC-03: the databases of one host page with "Load more" and link to
// the owning server; an orphan is marked; empty and error states.
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { json, onGet, problem } from "@/mocks/http";
import { makeDatabase, makeDatabaseHost } from "@/mocks/schedule-db-fixtures";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const host = makeDatabaseHost({ database_count: 3 });

function serveHost(pages: Schemas["HostedDatabase"][][] | "error") {
  const cursors: (string | null)[] = [];
  network.use(
    onGet("/api/application/database-hosts", () => json({ data: [host], next_cursor: null })),
    onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/database-hosts/{host_id}/databases", ({ request }) => {
      if (pages === "error") return problem("internal");
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      const index = Number(cursor ?? 0);
      return json({
        data: pages[index] ?? [],
        next_cursor: index + 1 < pages.length ? String(index + 1) : null,
      });
    }),
  );
  return cursors;
}

async function openHost() {
  const { user } = renderApp("/admin/database-hosts");
  await user.click(await screen.findByRole("button", { name: `Details of ${host.name}` }));
  return {
    user,
    section: await screen.findByRole("region", { name: `Databases on ${host.name}` }),
  };
}

describe("databases of a host (TASK-0593 AC-03)", () => {
  it("pages through the databases and links each to its server", async () => {
    signIn();
    const first = makeDatabase({ id: "db_01jd0000000000000000000011", schema: "s1_luckperms" });
    const second = makeDatabase({ id: "db_01jd0000000000000000000012", schema: "s2_plan" });
    const orphan = makeDatabase({
      id: "db_01jd0000000000000000000013",
      schema: "s9_old",
      state: "orphaned",
    });
    const cursors = serveHost([
      [
        { database: first, server_id: "srv_01jd0000000000000000000001" },
        { database: second, server_id: "srv_01jd0000000000000000000002" },
      ],
      [{ database: orphan, server_id: null }],
    ]);
    const { user, section } = await openHost();
    expect(await within(section).findByText("s1_luckperms")).toBeInTheDocument();
    expect(within(section).getAllByRole("listitem")).toHaveLength(2);
    expect(
      within(section).getByRole("link", { name: "srv_01jd0000000000000000000002" }),
    ).toHaveAttribute("href", "/admin/servers/srv_01jd0000000000000000000002");
    await user.click(within(section).getByRole("button", { name: "Load more databases" }));
    expect(await within(section).findByText("s9_old")).toBeInTheDocument();
    expect(within(section).getAllByRole("listitem")).toHaveLength(3);
    expect(within(section).getByText("Orphaned: the server was removed")).toBeInTheDocument();
    expect(within(section).queryByRole("button", { name: "Load more databases" })).toBeNull();
    expect(cursors).toEqual([null, "1"]);
  });

  it("says when the host has no visible database", async () => {
    signIn();
    serveHost([[]]);
    const { section } = await openHost();
    expect(
      await within(section).findByText("No database on this host that you can see."),
    ).toBeInTheDocument();
  });

  it("shows a load error with a retry", async () => {
    signIn();
    serveHost("error");
    const { section } = await openHost();
    expect(
      await within(section).findByText("The databases could not be loaded"),
    ).toBeInTheDocument();
    expect(within(section).getByRole("button", { name: /Try again/ })).toBeInTheDocument();
  });
});
