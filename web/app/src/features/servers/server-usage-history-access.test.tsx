// TASK-0342 AC-07: the usage history needs server.console.read (TASK-0343's
// contract), like the live values: a subuser with server.details.read only
// sees neither the block nor causes the request.
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { describe, expect, it } from "vitest";
import type { Server } from "@/lib/api";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

function serve(server: Server, requests: string[]) {
  network.use(
    onGet("/api/client/servers/{server_id}", () => json(server)),
    onGet("/api/client/servers", () => json({ data: [server], next_cursor: null })),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    http.get("*/api/client/servers/:server_id/resources/history", ({ request }) => {
      requests.push(request.url);
      return HttpResponse.json({
        interval_seconds: 60,
        from: new Date(0).toISOString(),
        to: new Date(60_000).toISOString(),
        points: [],
        limits: { cpu_percent: null, memory_bytes: null, disk_bytes: null },
      });
    }),
  );
}

describe("usage history access (Task: TASK-0342 AC-07)", () => {
  it("hides the history and sends no request without server.console.read", async () => {
    const requests: string[] = [];
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    serve(
      makeServer({
        owner_id: "usr_01jd0000000000000000000002",
        access: "subuser",
        effective_permissions: ["server.details.read"],
      }),
      requests,
    );
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { level: 1, name: "Lobby" });
    expect(await screen.findByRole("heading", { name: "Live usage" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "History" })).not.toBeInTheDocument();
    expect(screen.queryByText("History (24 h)")).not.toBeInTheDocument();
    expect(requests).toEqual([]);
  });

  it("shows the history with server.console.read", async () => {
    const requests: string[] = [];
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    serve(
      makeServer({
        owner_id: "usr_01jd0000000000000000000002",
        access: "subuser",
        effective_permissions: ["server.details.read", "server.console.read"],
      }),
      requests,
    );
    renderApp(`/servers/${SERVER_ID}`);
    // TASK-0433: the history sits behind "History (24 h)" and loads when first opened.
    const summary = await screen.findByText("History (24 h)");
    expect(requests).toEqual([]);
    fireEvent.click(summary);
    expect(await screen.findByRole("heading", { name: "History" })).toBeInTheDocument();
    // The heading renders before the request reaches the mock handler.
    await waitFor(() => expect(requests.length).toBeGreaterThan(0));
  });
});
