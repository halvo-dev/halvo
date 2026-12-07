// SPEC-0010 AC-06 (TASK-0095), D10, D11, D35; P-06 of the page audit
// (TASK-0287): the health page as a status board against the frozen contract
// (typed MSW handlers). Moved here from admin-pages.test.tsx (coordinator-approved
// 2026-11-30) when the page was grouped and its raw details went behind a disclosure.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState, serveSudo } from "@/test/auth";
import { server as network } from "@/test/msw";

type HealthReport = Schemas["HealthReport"];
type HealthCheck = Schemas["HealthCheck"];

const HOSTILE = '<img src=x onerror="alert(1)">';
const AT = "2026-11-25T08:00:00Z";

function check(
  id: HealthCheck["id"],
  status: HealthCheck["status"],
  state: string,
  details: HealthCheck["details"] = [],
): HealthCheck {
  return { id, status, message_key: `health.${id}.${state}`, details, checked_at: AT };
}

function makeReport(overrides: Partial<HealthReport> = {}): HealthReport {
  return {
    status: "failed",
    stale: true,
    refreshed_at: AT,
    failed_count: 2,
    warning_count: 1,
    checks: [
      check("mail", "ok", "ok"),
      check("daemons", "failed", "offline", [
        { name: "nodes", value: "3" },
        { name: "offline", value: "1" },
        { name: "outdated", value: "0" },
        { name: "offline_nodes", value: HOSTILE },
      ]),
      check("database", "failed", "future_state"),
      check("job_queue", "warning", "backlog", [
        { name: "stuck", value: "0" },
        { name: "retryable", value: "42" },
      ]),
      check("scheduler", "ok", "ok", [{ name: "last_run_age_s", value: "31" }]),
    ],
    ...overrides,
  };
}

function serveSudoDialog() {
  serveAuthState(makeAuthState());
  network.use(
    onGet("/api/client/account/mfa", () => json(makeMfaStatus())),
    onGet("/api/client/account/identities", () => json({ data: [] })),
    onPost("/api/client/auth/sudo", () => {
      serveSudo();
      return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
    }),
  );
}

async function confirmSudo(user: ReturnType<typeof renderApp>["user"]) {
  const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
  await user.type(
    await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
    "pw",
  );
  await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
}

function group(id: string): HTMLElement {
  const element = document.querySelector<HTMLElement>(`[data-group=${id}]`);
  if (element === null) throw new Error(`no group ${id}`);
  return element;
}

describe("/admin/health (D10, D11, D35; P-06)", () => {
  // AC: SPEC-0010 AC-06
  it("groups the checks, failed first, in sentences, with raw data behind a disclosure", async () => {
    signIn();
    network.use(onGet("/api/application/health", () => json(makeReport())));
    const { user } = renderApp("/admin/health");
    // The hero: one sentence for the whole report.
    expect(
      await screen.findByRole("heading", { name: "2 checks failed, 1 warning", level: 2 }),
    ).toBeVisible();
    expect(document.querySelector("[data-warning=stale]")).not.toBeNull();
    // Groups with a failed check first, then warnings, then the rest.
    const groups = [...document.querySelectorAll("[data-group]")].map((element) =>
      element.getAttribute("data-group"),
    );
    expect(groups).toEqual(["nodes", "data", "background", "services"]);
    // Details become sentences; the node link is offered to an admin who may read nodes.
    const nodes = group("nodes");
    expect(
      within(nodes).getByText("1 of 3 nodes has been offline for more than 5 minutes."),
    ).toBeVisible();
    expect(within(nodes).getByRole("link", { name: "Open the nodes" })).toHaveAttribute(
      "href",
      "/admin/nodes",
    );
    expect(within(group("background")).getByText("42 jobs are waiting for a retry.")).toBeVisible();
    // An unknown message key falls back to the status text, never the raw key.
    const database = group("data").querySelector<HTMLElement>("[data-check=database]");
    expect(database).not.toBeNull();
    expect(within(database as HTMLElement).getByText("Failed.")).toBeVisible();
    // The raw key exists only in the closed raw-data disclosure.
    expect(screen.getByText("health.database.future_state")).not.toBeVisible();
    // §3.2: raw names and values only inside the closed disclosure, and as text (T-B07).
    const hostile = within(nodes).getByText(HOSTILE);
    expect(hostile).not.toBeVisible();
    expect(within(nodes).getByText("offline_nodes")).not.toBeVisible();
    await user.click(within(nodes).getByText("Raw data"));
    expect(hostile).toBeVisible();
    expect(document.querySelector("img")).toBeNull();
    // OK checks fold into one line per group with the count.
    const background = group("background");
    const passed = within(background).getByText("1 check passed");
    expect(within(background).getByText("Last run 31 seconds ago.")).not.toBeVisible();
    await user.click(passed);
    expect(within(background).getByText("Last run 31 seconds ago.")).toBeVisible();
    const services = group("services");
    expect(within(services).queryByRole("list", { name: "Services" })).toBeNull();
    expect(within(services).getByText("1 check passed")).toBeVisible();
    // The navigation badge counts failed checks.
    const nav = screen.getByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: "Health (2 checks failed)" })).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  it("offers the action link only to an admin who may open its page", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.health.read", scope: { all: true, node_ids: [] } },
    ]);
    network.use(onGet("/api/application/health", () => json(makeReport())));
    renderApp("/admin/health");
    await screen.findByText("1 of 3 nodes has been offline for more than 5 minutes.");
    expect(screen.queryByRole("link", { name: "Open the nodes" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Create a new token" })).toBeNull();
  });

  // AC: SPEC-0010 AC-06
  it("says when every check passed and when a check itself could not run", async () => {
    signIn();
    network.use(
      onGet("/api/application/health", () =>
        json(
          makeReport({
            status: "ok",
            stale: false,
            failed_count: 0,
            warning_count: 0,
            checks: [check("mail", "ok", "ok"), check("scheduler", "ok", "ok")],
          }),
        ),
      ),
    );
    const { unmount } = renderApp("/admin/health");
    expect(await screen.findByRole("heading", { name: "All 2 checks passed" })).toBeVisible();
    expect(document.querySelector("[data-warning=stale]")).toBeNull();
    unmount();
    network.use(
      onGet("/api/application/health", () =>
        json(
          makeReport({
            failed_count: 1,
            warning_count: 0,
            checks: [check("disk_space", "failed", "error", [{ name: "error", value: "timeout" }])],
          }),
        ),
      ),
    );
    renderApp("/admin/health");
    expect(await screen.findByText("The check itself could not run.")).toBeVisible();
    expect(screen.getByText("It did not finish within 5 seconds.")).toBeVisible();
    expect(screen.getByRole("link", { name: "Open the panel log" })).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  it("shows an error with a retry when the report cannot be loaded", async () => {
    signIn();
    network.use(onGet("/api/application/health", () => problem("internal")));
    renderApp("/admin/health");
    expect(await screen.findByText("The health checks could not be loaded")).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  it("explains the per-admin refresh limit and an empty first run", async () => {
    signIn();
    network.use(
      onGet("/api/application/health", () =>
        json(
          makeReport({
            refreshed_at: null,
            checks: [],
            failed_count: 0,
            warning_count: 0,
            status: "ok",
            stale: false,
          }),
        ),
      ),
      onPost("/api/application/health/refresh", () =>
        problem("rate_limited", { retryAfterSeconds: 42 }),
      ),
    );
    const { user } = renderApp("/admin/health");
    expect(await screen.findByText("No checks have run yet")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Run checks now" }));
    expect(await screen.findByText("Too many requests. Try again in 42 seconds.")).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  it("runs the checks again and announces it", async () => {
    signIn();
    network.use(
      onGet("/api/application/health", () => json(makeReport())),
      onPost("/api/application/health/refresh", () =>
        json(makeReport({ stale: false, status: "ok", failed_count: 0, warning_count: 0 })),
      ),
    );
    const { user } = renderApp("/admin/health");
    await user.click(await screen.findByRole("button", { name: "Run checks now" }));
    expect(await screen.findByText("The checks were run again.")).toBeVisible();
    expect(document.querySelector("[data-warning=stale]")).toBeNull();
  });

  // AC: SPEC-0010 AC-06
  it("shows a rotated monitoring token once, only to root, and keeps it out of the cache", async () => {
    signIn();
    serveSudoDialog();
    const TOKEN = "hlv-monitoring-token-shown-once-9f2";
    let rotations = 0;
    network.use(
      onGet("/api/application/health", () => json(makeReport())),
      onPost("/api/application/health/token", () => {
        rotations += 1;
        if (rotations === 1) return problem("sudo_required");
        return json({ token: TOKEN, created_at: AT }, 201);
      }),
    );
    const { user, queryClient, unmount } = renderApp("/admin/health");
    await user.click(await screen.findByRole("button", { name: "Create a new token" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Create token" }));
    await confirmSudo(user);
    expect(await screen.findByDisplayValue(TOKEN)).toBeVisible();
    expect(serializedQueryCache(queryClient)).not.toContain(TOKEN);
    await user.click(screen.getByRole("button", { name: "I have stored the token" }));
    expect(screen.queryByDisplayValue(TOKEN)).toBeNull();
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Create a new token" })).toHaveFocus(),
    );
    unmount();
    signIn(makeUser({ root_admin: false }));
    renderApp("/admin/health");
    await screen.findByRole("heading", { name: "2 checks failed, 1 warning" });
    expect(screen.queryByRole("button", { name: "Create a new token" })).toBeNull();
  });
});
