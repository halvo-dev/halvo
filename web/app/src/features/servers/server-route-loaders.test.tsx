// Audit WEB-06: the server pages start reading the server when the route
// matches or is preloaded on hover intent, not only after their code chunk
// has loaded and rendered.
import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { makeServer } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const SERVER = makeServer();

describe("server route loaders (WEB-06)", () => {
  it("every server page route has a loader", () => {
    signIn();
    server.use(onGet("/api/client/servers", () => json({ data: [], next_cursor: null })));
    const { router } = renderApp("/servers");
    const serverRoutes = Object.values(router.routesById).filter((route) =>
      route.id.startsWith("/_app/servers/$serverId/"),
    );
    expect(serverRoutes.length).toBeGreaterThan(10);
    expect(
      serverRoutes.filter((route) => route.options.loader === undefined).map((route) => route.id),
    ).toEqual([]);
  });

  it("requests the server when a server page is preloaded", async () => {
    signIn();
    let detailReads = 0;
    server.use(
      onGet("/api/client/servers", () => json({ data: [SERVER], next_cursor: null })),
      onGet("/api/client/servers/{server_id}", () => {
        detailReads += 1;
        return json(SERVER);
      }),
    );
    const { router } = renderApp("/servers");
    await screen.findByRole("link", { name: SERVER.name });
    expect(detailReads).toBe(0);
    await router.preloadRoute({
      to: "/servers/$serverId/backups",
      params: { serverId: SERVER.id },
    });
    // The loader does not wait for the read (the page shows its own states).
    await waitFor(() => expect(detailReads).toBe(1));
  });
});
