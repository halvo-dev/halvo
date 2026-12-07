// SPEC-0012 AC-08 (TASK-0118 AC-1, negative case 1): the update page (notice,
// plain-text changelog and preflight, panel update with progress and the
// rollback result, node updates, the blocked states), the banner, the
// global maintenance handling with Retry-After, the egg index leading into
// the import preview and the read-only release source in the settings.

import { settingsCatalog } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { ApiError, api, type Schemas, unwrap } from "@/lib/api";
import { boundedRetrySeconds, maintenanceState, reportMaintenance } from "@/lib/maintenance";
import { shouldRetry } from "@/lib/query-client";

type Setting = Schemas["Setting"];

import { makeImportPreview, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem, type RequestBody } from "@/mocks/http";
import {
  CHANGELOG,
  makeEggIndexSource,
  makeIndexEgg,
  makeNodeUpdateState,
  makeRelease,
  makeUpdateOverview,
  makeUpdateRun,
  THIRD_PARTY_SOURCE_ID,
} from "@/mocks/update-fixtures";
import { renderApp, signIn } from "@/test/app";
import { makeAuthState, serveAuthState } from "@/test/auth";
import { server as network } from "@/test/msw";

const READY = makeUpdateOverview({
  available: makeRelease(),
  preflight: {
    ok: true,
    checked_at: "2026-11-25T06:00:00Z",
    checks: [
      { check: "artifact", status: "ok", detail: "halvo_1.1.0_amd64.deb" },
      { check: "disk_space", status: "ok", detail: "" },
    ],
  },
  nodes: [
    makeNodeUpdateState(),
    makeNodeUpdateState({
      node_id: "node_01jd0000000000000000000002",
      name: "alt-node",
      version: "0.9.0",
      contract_version: "v1.7",
      compatibility: "outdated",
    }),
  ],
});

describe("update page", () => {
  // AC: SPEC-0012 AC-08
  it("shows the changelog, the preflight and every check detail as plain text", async () => {
    signIn();
    network.use(onGet("/api/application/updates", () => json(READY)));
    const { container } = renderApp("/admin/updates");
    const changelog = await screen.findByText(/Server transfers between nodes/);
    expect(changelog.tagName).toBe("PRE");
    expect(changelog.textContent).toBe(CHANGELOG);
    // Markup in the changelog is text (D1, D9, T-B07): no element is created from it.
    expect(container.querySelector("[data-changelog] img")).toBeNull();
    expect(container.querySelector("[data-changelog] strong")).toBeNull();
    expect(screen.getByText("halvo_1.1.0_amd64.deb")).toBeInTheDocument();
    expect(screen.getByText("Checks before the update: all passed")).toBeInTheDocument();
    // The outdated node cannot be chosen and names the fix (D41).
    const outdated = container.querySelector(
      '[data-node-update="node_01jd0000000000000000000002"]',
    );
    expect(outdated).not.toBeNull();
    expect(within(outdated as HTMLElement).queryByRole("checkbox")).toBeNull();
    expect(within(outdated as HTMLElement).getByText(/Run the node install script/)).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  it("starts the panel update in sudo mode and follows its progress", async () => {
    signIn();
    serveAuthState(makeAuthState({ sudo_until: new Date(Date.now() + 600_000).toISOString() }));
    let started: RequestBody<"/api/application/updates/panel", "post"> | undefined;
    const run = makeUpdateRun({
      state: "running",
      step: "migrate",
      finished_at: null,
    });
    network.use(
      onGet("/api/application/updates", () =>
        json(started === undefined ? READY : { ...READY, maintenance: true, runs: [run] }),
      ),
      onPost("/api/application/updates/panel", async ({ request }) => {
        started = await request.json();
        return json(makeUpdateRun({ ...run, state: "requested", step: null }), 202);
      }),
    );
    const { user, container } = renderApp("/admin/updates");
    await user.click(await screen.findByRole("button", { name: "Update the panel to 1.1.0" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Update the panel to 1.1.0?" });
    await user.click(within(dialog).getByRole("button", { name: "Start the update" }));
    await waitFor(() => expect(started).toEqual({ version: "1.1.0" }));
    expect(await screen.findByText("The update to 1.1.0 was started.")).toBeInTheDocument();
    const steps = await waitFor(() => {
      const list = container.querySelector(`[data-run-steps="${run.id}"]`);
      expect(list).not.toBeNull();
      return list as HTMLElement;
    });
    expect(steps.querySelector('[data-step="install"]')).toHaveAttribute(
      "data-step-progress",
      "done",
    );
    expect(steps.querySelector('[data-step="migrate"]')).toHaveAttribute("aria-current", "step");
    expect(screen.getByText("Maintenance mode is on")).toBeInTheDocument();
  });

  // AC: SPEC-0012 AC-08
  it("shows the download, the watched update and the stable or rolled-back result (TASK-0291)", async () => {
    signIn();
    let current = makeUpdateRun({ state: "running", step: "preflight", finished_at: null });
    network.use(onGet("/api/application/updates/runs/{run_id}", () => json(current)));
    const { container, unmount } = renderApp("/admin/updates/runs/upd_01jd0000000000000000000001");
    // Not pre-staged yet: the package is downloading (indeterminate progress).
    expect(
      await screen.findByRole("progressbar", { name: "Download and verification of the package" }),
    ).toBeInTheDocument();
    expect(container.querySelector('[data-run-now="downloading"]')).not.toBeNull();
    unmount();

    // Applied and answering: updated, being watched; the watch is the current step.
    current = makeUpdateRun({ state: "running", step: "check", finished_at: null });
    const watched = renderApp("/admin/updates/runs/upd_01jd0000000000000000000001");
    expect(await screen.findByText("Updated, being watched")).toBeInTheDocument();
    expect(
      screen.getByText(/is running and can be used\. Halvo watches it for about 30 seconds/),
    ).toBeInTheDocument();
    expect(watched.container.querySelector('[data-step="maintenance_off"]')).toHaveAttribute(
      "data-step-progress",
      "done",
    );
    expect(watched.container.querySelector('[data-step="check"]')).toHaveAttribute(
      "aria-current",
      "step",
    );
    expect(screen.queryByRole("progressbar")).toBeNull();
    watched.unmount();

    // The watch passed: stable.
    current = makeUpdateRun({ state: "succeeded", step: "check" });
    const stable = renderApp("/admin/updates/runs/upd_01jd0000000000000000000001");
    expect(await screen.findByText("Updated, stable")).toBeInTheDocument();
    expect(stable.container.querySelector('[data-run-state="succeeded"]')).not.toBeNull();
    stable.unmount();

    // A crash during the watch: rolled back, failed step is the watch.
    current = makeUpdateRun({
      state: "rolled_back",
      step: "rollback",
      failed_step: "check",
      error_code: "internal",
      detail: "check: the panel service restarted during the stability watch",
    });
    renderApp("/admin/updates/runs/upd_01jd0000000000000000000001");
    expect(await screen.findByText("The update failed and was rolled back.")).toBeInTheDocument();
    expect(screen.getByText("Failed step: Stability watch (about 30 seconds)")).toBeInTheDocument();
  });

  // AC: SPEC-0012 AC-08
  it("shows a reconnected node as updated while it is watched", async () => {
    signIn();
    const nodeRun = makeUpdateRun({
      target: "node",
      node_id: "node_01jd0000000000000000000001",
      state: "running",
      step: "check",
      finished_at: null,
    });
    network.use(
      onGet("/api/application/updates", () =>
        json({ ...READY, nodes: [makeNodeUpdateState({ version: "1.1.0", run: nodeRun })] }),
      ),
    );
    const { container } = renderApp("/admin/updates");
    const row = await waitFor(() => {
      const el = container.querySelector("[data-node-update]");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    expect(await within(row).findByText("Updated, being watched")).toBeInTheDocument();
    expect(row.querySelector('[data-run-state="watched"]')).not.toBeNull();
  });

  // AC: SPEC-0012 AC-08
  it("shows a rollback with its failed step, reason and redacted output", async () => {
    signIn();
    network.use(
      onGet("/api/application/updates/runs/{run_id}", () =>
        json(
          makeUpdateRun({
            state: "rolled_back",
            step: "rollback",
            failed_step: "health",
            error_code: "update_index_expired",
            detail: "<script>alert(1)</script>\nhealth timeout",
          }),
        ),
      ),
    );
    const { container } = renderApp("/admin/updates/runs/upd_01jd0000000000000000000001");
    expect(await screen.findByText("The update failed and was rolled back.")).toBeInTheDocument();
    expect(screen.getByText("Failed step: Health check")).toBeInTheDocument();
    expect(
      screen.getByText("The update information is outdated. Check for updates again."),
    ).toBeInTheDocument();
    const detail = container.querySelector("[data-run-detail]");
    expect(detail?.textContent).toContain("<script>alert(1)</script>");
    expect(container.querySelector("[data-run-detail] script")).toBeNull();
    expect(container.querySelector('[data-step="rollback"]')).toHaveAttribute(
      "data-step-progress",
      "done",
    );
  });

  // AC: SPEC-0012 AC-08
  it("explains why the panel update cannot start (Compose, failed preflight, rejected index)", async () => {
    signIn();
    network.use(
      onGet("/api/application/updates", () =>
        json(
          makeUpdateOverview({
            ...READY,
            self_update: "disabled_compose",
            deployment: "compose",
            index: { ...READY.index, state: "invalid", error_code: "update_index_rollback" },
            preflight: {
              ok: false,
              checked_at: "2026-11-25T06:00:00Z",
              checks: [{ check: "disk_space", status: "failed", detail: "1.1 GiB free" }],
            },
          }),
        ),
      ),
    );
    const { user } = renderApp("/admin/updates");
    // Task: TASK-0309 AC-01
    // Compact notice (density rule 10): the command sits behind the disclosure.
    const command = await screen.findByText("docker compose pull && docker compose up -d");
    expect(command).not.toBeVisible();
    await user.click(screen.getByText("Show the command"));
    expect(command).toBeVisible();
    expect(screen.getByText(/older than the information already accepted/)).toBeVisible();
    expect(screen.getByRole("button", { name: "Update the panel to 1.1.0" })).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Update the panel to 1.1.0" }),
    ).toHaveAccessibleDescription("Updating from the panel is turned off on this server.");
  });

  // AC: SPEC-0012 AC-08
  it("updates the chosen nodes and names the panel-first refusal", async () => {
    signIn();
    serveAuthState(makeAuthState({ sudo_until: new Date(Date.now() + 600_000).toISOString() }));
    network.use(
      onGet("/api/application/updates", () => json(READY)),
      onPost("/api/application/updates/nodes", () => problem("update_panel_first")),
    );
    const { user } = renderApp("/admin/updates");
    await user.click(await screen.findByRole("checkbox", { name: "node-1" }));
    await user.click(screen.getByRole("button", { name: "Update the chosen nodes to 1.1.0" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Update 1 node to 1.1.0?" });
    await user.click(within(dialog).getByRole("button", { name: "Update the nodes" }));
    expect(
      await within(dialog).findByText(
        "This release needs a newer panel. Update the panel first, then the nodes.",
      ),
    ).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  it("hides the page and the navigation entry without admin.updates.read", async () => {
    signIn(makeUser({ root_admin: false }), []);
    renderApp("/admin/updates");
    expect(await screen.findByText("You do not have permission to see updates.")).toBeVisible();
    expect(screen.queryByRole("link", { name: "Updates" })).toBeNull();
  });

  // AC: SPEC-0012 AC-08
  it("shows the update banner on other pages", async () => {
    signIn();
    network.use(
      onGet("/api/application/updates", () => json(READY)),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin/eggs");
    const banner = await screen.findByRole("complementary", { name: "Update notice" });
    expect(within(banner).getByText("Halvo 1.1.0 is available.")).toBeVisible();
    expect(within(banner).getByRole("link", { name: "Open updates" })).toHaveAttribute(
      "href",
      "/admin/updates",
    );
  });
});

describe("maintenance (D13)", () => {
  // TASK-0279: /admin/eggs with few eggs reads the egg index for suggestions.
  beforeEach(() => {
    network.use(
      onGet("/api/application/egg-index/sources", () => json({ data: [] })),
      onGet("/api/application/egg-index/eggs", () => json({ data: [], next_cursor: null })),
    );
  });

  // AC: SPEC-0012 AC-08
  it("keeps the first retry time: later maintenance answers do not push it out (finding 1)", () => {
    reportMaintenance(5, 1_000);
    reportMaintenance(300, 3_000);
    expect(maintenanceState()).toEqual({ retryAfterSeconds: 5, retryAt: 6_000 });
  });

  // AC: SPEC-0012 AC-08
  it("pauses the page's polling during maintenance and retries after Retry-After (finding 1)", async () => {
    signIn();
    const busy = makeUpdateOverview({
      ...READY,
      runs: [makeUpdateRun({ state: "running", step: "dump", finished_at: null })],
    });
    let calls = 0;
    network.use(
      onGet("/api/application/updates", () => {
        calls += 1;
        // The first read is busy (polled every 2 s), the second meets maintenance.
        return calls === 2 ? problem("maintenance", { retryAfterSeconds: 5 }) : json(busy);
      }),
    );
    const { container } = renderApp("/admin/updates");
    await waitFor(() => expect(calls).toBe(2), { timeout: 4_000 });
    expect(await screen.findByText(/tries again in 5 seconds/)).toBeVisible();
    // No 2 s poll while maintenance is reported: only the timed retry after 5 s.
    await new Promise((resolve) => setTimeout(resolve, 3_500));
    expect(calls).toBe(2);
    await waitFor(() => expect(calls).toBe(3), { timeout: 4_000 });
    await waitFor(() => expect(container.querySelector("[data-notice=maintenance]")).toBeNull());
  }, 20_000);

  // AC: SPEC-0012 AC-08
  it("ends the notice on the first normal answer and refetches what failed (finding 1)", async () => {
    signIn();
    serveAuthState(makeAuthState());
    let calls = 0;
    network.use(
      onGet("/api/application/eggs", () => {
        calls += 1;
        return calls === 1
          ? problem("maintenance", { retryAfterSeconds: 300 })
          : json({ data: [], next_cursor: null });
      }),
    );
    const { container } = renderApp("/admin/eggs");
    expect(await screen.findByText(/tries again in 5 minutes/)).toBeVisible();
    // An answer of the sign-in state probe says nothing about maintenance.
    await api.GET("/api/client/auth/state");
    expect(container.querySelector("[data-notice=maintenance]")).not.toBeNull();
    // A gated operation answered normally: the update is over.
    await unwrap(api.GET("/api/application/updates"));
    await waitFor(() => expect(container.querySelector("[data-notice=maintenance]")).toBeNull());
    expect(await screen.findByText("No eggs yet")).toBeVisible();
    expect(calls).toBe(2);
  });

  // AC: SPEC-0012 AC-08
  it("bounds the wait and never retries a maintenance answer right away", () => {
    expect(boundedRetrySeconds(undefined)).toBe(30);
    expect(boundedRetrySeconds(1)).toBe(5);
    expect(boundedRetrySeconds(100_000)).toBe(600);
    const maintenance = new ApiError(503, {
      type: "urn:halvo:problem:maintenance",
      title: "Maintenance",
      status: 503,
      code: "maintenance",
    });
    expect(shouldRetry(0, maintenance)).toBe(false);
    expect(shouldRetry(0, new ApiError(503, undefined))).toBe(true);
  });

  // AC: SPEC-0012 AC-08
  // Task: TASK-0439 AC-04
  it("shows one notice with the Retry-After wait and refetches after it", async () => {
    signIn();
    let calls = 0;
    network.use(
      onGet("/api/application/eggs", () => {
        calls += 1;
        return calls === 1
          ? problem("maintenance", { retryAfterSeconds: 5 })
          : json({ data: [], next_cursor: null });
      }),
    );
    const { container } = renderApp("/admin/eggs");
    expect(await screen.findByText("Halvo is being updated.")).toBeVisible();
    expect(
      screen.getByText(
        "Some actions are not available right now. This page tries again in 5 seconds.",
      ),
    ).toBeVisible();
    expect(container.querySelectorAll("[data-notice=maintenance]")).toHaveLength(1);
    expect(maintenanceState()?.retryAfterSeconds).toBe(5);
    // After the wait the active queries are fetched again and the notice goes away.
    await waitFor(() => expect(calls).toBe(2), { timeout: 8_000 });
    await waitFor(() => expect(container.querySelector("[data-notice=maintenance]")).toBeNull());
    expect(await screen.findByText("No eggs yet")).toBeVisible();
  }, 15_000);

  // AC: SPEC-0012 AC-08
  it("retries on request", async () => {
    signIn();
    let calls = 0;
    network.use(
      onGet("/api/application/eggs", () => {
        calls += 1;
        return calls === 1
          ? problem("maintenance", { retryAfterSeconds: 300 })
          : json({ data: [], next_cursor: null });
      }),
    );
    const { user } = renderApp("/admin/eggs");
    expect(await screen.findByText(/tries again in 5 minutes/)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Try again now" }));
    expect(await screen.findByText("No eggs yet")).toBeVisible();
    expect(calls).toBe(2);
  });
});

describe("egg index (D24)", () => {
  // AC: SPEC-0012 AC-08
  it("lists sources and eggs as text and leads an import into the preview", async () => {
    signIn();
    let imported: unknown;
    network.use(
      onGet("/api/application/egg-index/sources", () =>
        json({
          data: [
            makeEggIndexSource(),
            makeEggIndexSource({
              id: THIRD_PARTY_SOURCE_ID,
              name: "Community",
              default: false,
              url: "https://eggs.example.org/index.json",
              state: { ...makeEggIndexSource().state, state: "unsigned" },
            }),
          ],
        }),
      ),
      onGet("/api/application/egg-index/eggs", () =>
        json({
          data: [
            makeIndexEgg(),
            makeIndexEgg({
              id: "x",
              source_id: THIRD_PARTY_SOURCE_ID,
              name: "Unsigned egg",
              description: "Community egg",
              signed: false,
            }),
          ],
          next_cursor: null,
        }),
      ),
      onPost(
        "/api/application/egg-index/eggs/{index_egg_id}/import",
        async ({ params, request }) => {
          imported = { id: params.index_egg_id, body: await request.json() };
          return json(makeImportPreview(), 201);
        },
      ),
      onGet("/api/application/egg-imports/{import_id}", () => json(makeImportPreview())),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
    );
    const { user, router, container } = renderApp("/admin/egg-index");
    const description = await screen.findByText(/High-performance Minecraft server/);
    expect(description.textContent).toContain("<b>Plain text</b>");
    expect(container.querySelector("[data-index-egg] b")).toBeNull();
    expect(container.querySelector('[data-warning="unsigned"]')).not.toBeNull();
    await user.click(screen.getByRole("button", { name: "Import Paper" }));
    await waitFor(() =>
      expect(router.state.location.search).toEqual({ preview: makeImportPreview().id }),
    );
    expect(router.state.location.pathname).toBe("/admin/eggs/import");
    expect(imported).toEqual({ id: "paper", body: { source_id: makeIndexEgg().source_id } });
  });
});

describe("settings", () => {
  // AC: SPEC-0012 AC-08
  it("shows the release download address read-only, even to a root admin (D49(2))", async () => {
    signIn();
    network.use(
      onGet("/api/application/settings", () =>
        json({
          data: settingsCatalog.map((entry): Setting => {
            const rootOnly = "root_only" in entry ? { root_only: entry.root_only } : {};
            return entry.secret
              ? {
                  key: entry.key,
                  type: "string",
                  value: null,
                  has_value: false,
                  source: "default",
                  locked: false,
                  ...rootOnly,
                }
              : {
                  key: entry.key,
                  type: entry.type,
                  value: entry.default,
                  has_value: entry.default !== "",
                  source: "default",
                  locked: false,
                  ...rootOnly,
                };
          }),
        }),
      ),
    );
    renderApp("/admin/settings");
    const field = await screen.findByLabelText("Release download address");
    expect(field).toHaveAttribute("readonly");
    expect(field).toHaveAccessibleDescription(/update configuration on the server/);
    // The channel stays editable for a root admin.
    expect(screen.getByLabelText("Update channel")).not.toHaveAttribute("aria-disabled");
  });
});
