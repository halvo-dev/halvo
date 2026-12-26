import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FIXED_NOW, makeAdminServerListItem } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { pagedNodes } from "@/test/nodes";

describe("/admin/servers one layout (TASK-0278, TASK-0432)", () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["Date"] });
    vi.setSystemTime(new Date(FIXED_NOW));
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  // Task: TASK-0432 AC-06
  // Task: TASK-0278 AC-01, AC-04
  it("shows one server in the shared server table with node and owner, no detail reads", async () => {
    signIn();
    const details: string[] = [];
    network.use(
      onGet("/api/application/servers", () =>
        json({
          data: [makeAdminServerListItem({ runtime_state: "running", external_id: "shop-42" })],
          next_cursor: null,
        }),
      ),
      onGet("/api/application/servers/{server_id}", ({ params }) => {
        details.push(String(params.server_id));
        return new Response(null, { status: 500 });
      }),
      onGet("/api/application/activity", ({ request }) => {
        expect(new URL(request.url).searchParams.get("scope")).toBe("server");
        return json({ data: [], next_cursor: null });
      }),
      onGet("/api/application/dashboard", () =>
        json({
          panel_version: "1.0.0",
          help_links: [
            { label_key: "dashboard.help.documentation", url: "https://docs.example.com/" },
          ],
        }),
      ),
    );
    const { container } = renderApp("/admin/servers");
    const link = await screen.findByRole("link", { name: "Lobby" });
    expect(link).toHaveAttribute("href", "/admin/servers/srv_01jd0000000000000000000001");
    expect(container.querySelector("[data-server-card]")).toBeNull();
    const heads = [...container.querySelectorAll("thead th")].map((head) => head.textContent);
    expect(heads).toEqual(["Server", "Status", "Address", "Node", "Owner", "Actions"]);
    const row = link.closest("tr") as HTMLElement;
    expect(row).toHaveAttribute("data-server-row", "srv_01jd0000000000000000000001");
    expect(within(row).getByText("External ID: shop-42")).toBeInTheDocument();
    expect(within(row).getByRole("button", { name: "Actions for Lobby" })).toBeInTheDocument();
    expect(container.querySelector('[data-summary="memory"]')).toBeNull();
    const rail = within(screen.getByRole("complementary", { name: "About these servers" }));
    expect(await rail.findByText(/No activity yet/)).toBeInTheDocument();
    expect(await rail.findByRole("link", { name: /Documentation/ })).toHaveAttribute(
      "href",
      "https://docs.example.com/",
    );
    // No per-server detail reads: admin rows never switch shape.
    expect(details).toEqual([]);
  });

  // Task: TASK-0432 AC-04
  // Task: TASK-0278 AC-01
  it("counts the states of a longer list and keeps its table", async () => {
    signIn();
    const states = ["running", "running", "starting", "stopping", "offline"] as const;
    network.use(
      onGet("/api/application/servers", () =>
        json({
          data: states.map((runtime_state, index) =>
            makeAdminServerListItem({
              id: `srv_01jd000000000000000000000${index}`,
              name: `Server ${index}`,
              runtime_state,
            }),
          ),
          next_cursor: null,
        }),
      ),
    );
    const { container } = renderApp("/admin/servers");
    await screen.findByRole("table");
    // The admin list has no install state: no place says "0" about something it does not know.
    expect(container.querySelector('[data-summary="installing"]')).toBeNull();
    expect(container.querySelector('[data-summary="error"]')).toBeNull();
    expect(container.querySelector('[data-summary="unknown"]')).toBeNull();
    expect(container.querySelector('[data-summary="running"] dd')).toHaveTextContent("2");
    expect(container.querySelector('[data-summary="starting"] dd')).toHaveTextContent("2");
    expect(container.querySelector('[data-summary="offline"] dd')).toHaveTextContent("1");
    expect(container.querySelector('[data-summary="memory"]')).toBeNull();
  });
});

describe("/admin/servers reads the node list once", () => {
  it("asks for each page of nodes exactly once for the rows and the open filters", async () => {
    signIn();
    const cursors: (string | null)[] = [];
    const nodes = pagedNodes(cursors);
    network.use(
      nodes.handler,
      onGet("/api/application/servers", () =>
        json({
          data: ["1", "2", "3", "4"].map((id) =>
            makeAdminServerListItem({
              id: `srv_01jd000000000000000000000${id}`,
              name: `Server ${id}`,
              node_id: "node_01jd0000000000000000000003",
            }),
          ),
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin/servers");
    expect(await screen.findAllByRole("link", { name: /^Server \d$/ })).toHaveLength(4);
    await userEvent.click(screen.getByRole("button", { name: /^Filters/ }));
    // Every row and the node filter are mounted before the first page arrives.
    nodes.release();
    expect(await screen.findByRole("option", { name: "node-3" })).toBeInTheDocument();
    expect(await screen.findAllByRole("row", { name: /node-3/ })).toHaveLength(4);
    expect(cursors).toEqual([null, "page-2", "page-3"]);
  });
});
