// SPEC-0005 D43: a server-scoped 403 or a revoked console session refetches the
// server, so its `effective_permissions` hide revoked actions at once, also for
// an offline server that is not polled.

import type { Permission } from "@halvo/permissions";
import { act, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import {
  makeConsoleToken,
  makeServer,
  makeServerStartup,
  OWNER_PERMISSIONS,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

/** Serves the server with `grants()` at the time of each request; counts the requests. */
function serveServer(grants: () => readonly Permission[], runtime: "offline" | "running") {
  let requests = 0;
  network.use(
    onGet("/api/client/servers/{server_id}", () => {
      requests += 1;
      return json(makeServer({ runtime_state: runtime, effective_permissions: [...grants()] }));
    }),
  );
  return () => requests;
}

describe("server access refresh (D43)", () => {
  it("refetches an offline server after a 403 and hides the revoked save action", async () => {
    signIn();
    let grants: readonly Permission[] = OWNER_PERMISSIONS;
    const requests = serveServer(() => grants, "offline");
    network.use(
      onGet("/api/client/servers/{server_id}/startup", () => json(makeServerStartup())),
      onPatch("/api/client/servers/{server_id}/startup", () => {
        grants = ["server.details.read", "server.startup.read"];
        return problem("forbidden");
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    await user.click(await screen.findByRole("switch", { name: "Accept EULA" }));
    const before = requests();
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(requests()).toBeGreaterThan(before));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Save startup settings" })).toBeNull(),
    );
    expect(screen.getByRole("switch", { name: "Accept EULA" })).toBeDisabled();
  });

  it("refetches the server after a revoked console session and hides revoked power actions", async () => {
    signIn();
    let grants: readonly Permission[] = OWNER_PERMISSIONS;
    const requests = serveServer(() => grants, "running");
    network.use(
      onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
    );
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByRole("button", { name: "Stop" })).toBeInTheDocument();
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const ws = FakeWebSocket.latest();
    const before = requests();
    grants = ["server.details.read", "server.console.read"];
    act(() => {
      ws.open();
      ws.receive({ type: "error", code: "session_revoked", message: "session revoked" });
      ws.serverClose(4401);
    });
    await waitFor(() => expect(requests()).toBeGreaterThan(before));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Stop" })).toBeNull());
  });

  it("refetches the server after a console close for a missing permission (4403)", async () => {
    signIn();
    const requests = serveServer(() => OWNER_PERMISSIONS, "running");
    network.use(
      onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
    );
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("button", { name: "Stop" });
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const before = requests();
    act(() => {
      FakeWebSocket.latest().open();
      FakeWebSocket.latest().serverClose(4403);
    });
    await waitFor(() => expect(requests()).toBeGreaterThan(before));
  });
});
