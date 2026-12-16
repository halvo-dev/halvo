// TASK-0216 (audit J-05, SPEC-0012 D20(8)): the wizard's node step creates the
// local node itself, prefilled from the panel's address, shows the ready
// command with --local and completes only once the node has connected; the
// skip says the panel will have no node.

import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { suggestedNodeUrl } from "@/features/nodes/create-node-form";
import type { Node, SetupState } from "@/lib/api";
import { makeEnrollment, makeNode } from "@/mocks/fixtures";
import { json, onGet, onPost, onPut, problem, type RequestBody } from "@/mocks/http";
import { makeSetupState } from "@/mocks/update-fixtures";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, serveAuthState } from "@/test/auth";
import { server as network } from "@/test/msw";

type StepBody = RequestBody<"/api/setup/steps/{step}", "put">;

const TOKEN = "halvo_enroll_EXAMPLE-WIZARD-TOKEN_7777";
const FINGERPRINT = Array.from({ length: 32 }, (_, i) =>
  (i * 7 + 16).toString(16).toUpperCase().padStart(2, "0"),
).join(":");

function serveSettings(values: { name?: string; publicUrl?: string } = {}) {
  network.use(
    onGet("/api/application/settings", () =>
      json({
        data: [
          {
            key: "app.name",
            type: "string",
            value: values.name ?? "Spielwiese",
            has_value: true,
            source: "database",
            locked: false,
          } as const,
          {
            key: "app.public_url",
            type: "string",
            value: values.publicUrl ?? "https://panel.example.com",
            has_value: true,
            source: "database",
            locked: false,
          } as const,
        ],
      }),
    ),
  );
}

/** The wizard at the node step; PUTs of the step are recorded and move on to the eggs step. */
function serveWizard(nodes: () => Node[]) {
  const bodies: StepBody[] = [];
  let state: SetupState = makeSetupState("node");
  serveAuthState(makeAuthState());
  signIn();
  network.use(
    onGet("/api/setup/state", () => json(state)),
    onGet("/api/application/nodes", () => json({ data: nodes(), next_cursor: null })),
    onPut("/api/setup/steps/{step}", async ({ params, request }) => {
      expect(params.step).toBe("node");
      bodies.push(await request.json());
      state = makeSetupState("eggs");
      return json(state);
    }),
  );
  return bodies;
}

describe("suggestedNodeUrl", () => {
  it("takes the host of the panel's address with the daemon's port 8443", () => {
    expect(suggestedNodeUrl("https://panel.example.com")).toBe("https://panel.example.com:8443");
    expect(suggestedNodeUrl("https://203.0.113.7:9000/setup")).toBe("https://203.0.113.7:8443");
    expect(suggestedNodeUrl("https://[2001:db8::7]")).toBe("https://[2001:db8::7]:8443");
    expect(suggestedNodeUrl("not a url")).toBe("");
  });
});

describe("setup wizard: node step (J-05)", () => {
  // TASK-0216 AC-01
  it("creates the node from prefilled values and offers no self-attestation", async () => {
    const nodes: Node[] = [];
    let created: unknown;
    serveSettings();
    serveWizard(() => nodes);
    const node = makeNode({
      id: "node_01jd0000000000000000000042",
      name: "Spielwiese",
      public_url: "https://panel.example.com:8443",
      status: "pending_enrollment",
      enrolled_at: null,
      last_seen_at: null,
    });
    network.use(
      onPost("/api/application/nodes", async ({ request }) => {
        created = await request.json();
        nodes.push(node);
        return json(
          {
            node,
            enrollment: makeEnrollment({
              token: TOKEN,
              panel_fingerprint: FINGERPRINT,
              command: `halvod enroll --panel https://panel.example.com --fingerprint ${FINGERPRINT} --token ${TOKEN}`,
            }),
          },
          201,
        );
      }),
      onGet("/api/application/nodes/{node_id}", () => json(node)),
    );
    const { user } = renderApp("/setup");

    expect(await screen.findByLabelText("Name")).toHaveValue("Spielwiese");
    expect(screen.getByLabelText("Public URL")).toHaveValue("https://panel.example.com:8443");
    // The old detour is gone: no literal command, no self-attestation.
    expect(screen.queryByText(/curl … \| sudo bash/)).toBeNull();
    expect(screen.queryByRole("button", { name: "The node is set up" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "Create the node" }));
    const panel = await screen.findByRole("region", { name: "Enroll Spielwiese" });
    expect(created).toEqual({ name: "Spielwiese", public_url: "https://panel.example.com:8443" });
    const install = await within(panel).findByTestId("install-command");
    expect(install).toHaveTextContent(
      `curl -fsSL https://get.halvo.dev/releases/1.0.0/node.sh | sudo bash -s -- --channel stable --version 1.0.0 --panel https://panel.example.com --fingerprint ${FINGERPRINT} --public-host panel.example.com --local`,
    );
    expect(install.textContent).not.toContain(TOKEN);
    expect(within(panel).getByTestId("panel-fingerprint")).toHaveTextContent(FINGERPRINT);
    expect(within(panel).getByTestId("enrollment-token")).toHaveTextContent(TOKEN);
  });

  // TASK-0216 AC-01
  it("completes only after the node connected, then marks the step done", async () => {
    const nodes: Node[] = [];
    let polls = 0;
    serveSettings();
    const bodies = serveWizard(() => nodes);
    const node = makeNode({
      id: "node_01jd0000000000000000000042",
      name: "Spielwiese",
      public_url: "https://panel.example.com:8443",
      status: "pending_enrollment",
      enrolled_at: null,
      last_seen_at: null,
    });
    network.use(
      onPost("/api/application/nodes", () => {
        nodes.push(node);
        return json({ node, enrollment: makeEnrollment({ token: TOKEN }) }, 201);
      }),
      onGet("/api/application/nodes/{node_id}", () => {
        polls += 1;
        return json(
          polls < 2
            ? node
            : { ...node, status: "online" as const, enrolled_at: "2026-11-28T10:01:00Z" },
        );
      }),
    );
    const { user, queryClient } = renderApp("/setup");
    await user.click(await screen.findByRole("button", { name: "Create the node" }));
    const panel = await screen.findByRole("region", { name: "Enroll Spielwiese" });

    const next = screen.getByRole("button", { name: "Continue" });
    expect(next).toBeDisabled();
    expect(next).toHaveAccessibleDescription(/waits until the node has connected/);
    expect(bodies).toEqual([]);

    await within(panel).findByText("Connected", {}, { timeout: 6000 });
    await waitFor(() => expect(screen.getByRole("button", { name: "Continue" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("heading", { name: "Eggs", level: 2 })).toBeVisible();
    expect(bodies).toEqual([{ action: "complete" }]);
    // The token never reaches the query cache.
    expect(serializedQueryCache(queryClient)).not.toContain(TOKEN);
  }, 15_000);

  // TASK-0216 AC-01
  it("says the panel will have no node when the step is skipped", async () => {
    serveSettings();
    const bodies = serveWizard(() => []);
    const { user } = renderApp("/setup");
    await screen.findByLabelText("Name");
    expect(screen.getByText(/Without a node the panel cannot run any game server/)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Skip for now" }));
    expect(await screen.findByRole("heading", { name: "Eggs", level: 2 })).toBeVisible();
    expect(bodies).toEqual([{ action: "skip" }]);
  });

  // TASK-0216 AC-03
  it("shows a connected node and lets the operator continue", async () => {
    serveSettings();
    const bodies = serveWizard(() => [makeNode({ name: "main" })]);
    const { user } = renderApp("/setup");
    expect(await screen.findByText(/A node is connected: main/)).toBeVisible();
    expect(screen.queryByLabelText("Public URL")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("heading", { name: "Eggs", level: 2 })).toBeVisible();
    expect(bodies).toEqual([{ action: "complete" }]);
  });

  // TASK-0216 AC-03
  it("says so when the panel refuses the step because no node has connected", async () => {
    serveSettings();
    serveWizard(() => [makeNode({ name: "main" })]);
    network.use(onPut("/api/setup/steps/{step}", () => problem("conflict")));
    const { user } = renderApp("/setup");
    await user.click(await screen.findByRole("button", { name: "Continue" }));
    expect(await screen.findByText(/Halvo does not see a connected node yet/)).toBeVisible();
    expect(screen.getByRole("heading", { name: "This server as a node", level: 2 })).toBeVisible();
  });

  // TASK-0216 AC-03
  it("issues a new command for a node that exists but has not connected", async () => {
    const node = makeNode({
      id: "node_01jd0000000000000000000042",
      name: "main",
      status: "pending_enrollment",
      enrolled_at: null,
      last_seen_at: null,
    });
    serveSettings();
    serveWizard(() => [node]);
    network.use(
      onPost("/api/application/nodes/{node_id}/enrollment-token", () =>
        json(makeEnrollment({ token: TOKEN })),
      ),
      onGet("/api/application/nodes/{node_id}", () => json(node)),
    );
    const { user } = renderApp("/setup");
    expect(await screen.findByText(/has not connected yet/)).toBeVisible();
    expect(screen.getByRole("button", { name: "Continue" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Show the command for main" }));
    const panel = await screen.findByRole("region", { name: "Enroll main" });
    expect(await within(panel).findByTestId("install-command")).toHaveTextContent(/ --local$/);
  });

  // TASK-0216 AC-03
  it("shows loading, then an error with a retry, and still allows skipping", async () => {
    let attempts = 0;
    serveSettings();
    const bodies = serveWizard(() => []);
    network.use(
      onGet("/api/application/nodes", () => {
        attempts += 1;
        return attempts === 1 ? problem("internal") : json({ data: [], next_cursor: null });
      }),
    );
    const { user } = renderApp("/setup");
    expect(await screen.findByText("Loading the nodes…")).toBeVisible();
    // The step also shows the terminal notice, so the alert is found by its text.
    const failure = await screen.findByText(/nodes could not be loaded/);
    expect(failure.closest("[role=alert]")).not.toBeNull();
    expect(screen.getByRole("button", { name: "Skip for now" })).toBeEnabled();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByLabelText("Public URL")).toBeVisible();
    expect(bodies).toEqual([]);
  });

  // TASK-0216 AC-03
  it("says when the node name is taken and when the address is refused", async () => {
    serveSettings();
    serveWizard(() => []);
    let attempt = 0;
    network.use(
      onPost("/api/application/nodes", () => {
        attempt += 1;
        return attempt === 1
          ? problem("conflict")
          : problem("validation_failed", {
              errors: [{ pointer: "/public_url", code: "validation_failed" }],
            });
      }),
    );
    const { user } = renderApp("/setup");
    await user.click(await screen.findByRole("button", { name: "Create the node" }));
    const name = screen.getByLabelText("Name");
    expect(await screen.findByText("A node with this name already exists.")).toBeVisible();
    expect(name).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Create the node" }));
    expect(await screen.findByText(/Enter an https address of at most 255 bytes/)).toBeVisible();
    expect(screen.getByLabelText("Public URL")).toHaveFocus();
  });

  // TASK-0216 AC-03
  it("falls back to the browser's host and a plain name when the settings cannot be read", async () => {
    network.use(onGet("/api/application/settings", () => problem("forbidden")));
    serveWizard(() => []);
    renderApp("/setup");
    expect(await screen.findByLabelText("Name")).toHaveValue("Local node");
    expect((screen.getByLabelText("Public URL") as HTMLInputElement).value).toBe(
      `https://${window.location.hostname}:8443`,
    );
  });

  // TASK-0216 AC-03
  it("renders the German step with Sie", async () => {
    serveSettings();
    serveWizard(() => []);
    const { container } = renderApp("/setup", { locale: "de" });
    await screen.findByRole("button", { name: "Den Knoten anlegen" });
    const text = container.textContent ?? "";
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
    expect(text).toContain("Ohne Knoten");
  });
});
