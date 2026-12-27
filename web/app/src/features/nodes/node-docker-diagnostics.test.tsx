// TASK-0596 AC-02: the image prune says what goes and what stays, never locks the
// page and shows the space that was really freed; the diagnostics bundle names
// what it blacked out before it is downloaded.
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { diagnosticsQuery, untilBundleEnds } from "@/features/nodes/node-ops-queries";
import { NODE_POLL_MS } from "@/features/nodes/node-queries";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Node, Schemas } from "@/lib/api";
import { makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const GIB = 1024 ** 3;
const ID = "node_01jd0000000000000000000001";
const PAGE = `/admin/nodes/${ID}`;
const READER: AdminGrants["grants"] = [
  { permission: "admin.nodes.read", scope: { all: true, node_ids: [] } },
];

type Prune = Schemas["NodeImagePruneRun"];
type Disk = Schemas["NodeDockerDiskUsageRun"];
type Bundle = Schemas["NodeDiagnosticsRun"];

const measured: Disk = {
  state: "succeeded",
  error_type: null,
  created_at: "2026-12-26T09:00:00Z",
  finished_at: "2026-12-26T09:00:30Z",
  result: {
    containers_bytes: GIB,
    images_total: 9,
    images_active: 5,
    images_bytes: 8 * GIB,
    build_cache_bytes: 0,
    measured_at: "2026-12-26T09:00:30Z",
  },
};

const pending = { state: "pending", error_type: null, finished_at: null, result: null } as const;

function serve(options: { node?: Partial<Node>; disk?: Disk | null } = {}) {
  const state = {
    disk: options.disk === undefined ? measured : options.disk,
    prune: null as Prune | null,
    bundle: null as Bundle | null,
    pruneBodies: [] as Schemas["NodeImagePruneRequest"][],
    bundleBodies: [] as Schemas["NodeDiagnosticsRequest"][],
  };
  serveAdminServers([]);
  network.use(
    onGet("/api/application/nodes/{node_id}", () =>
      json(makeResourceNode({ id: ID, ...options.node })),
    ),
    onGet("/api/application/nodes/{node_id}/docker/disk-usage", () =>
      state.disk === null ? problem("not_found") : json(state.disk),
    ),
    onPost("/api/application/nodes/{node_id}/docker/disk-usage", () => {
      state.disk = { ...pending, created_at: "2026-12-27T09:00:00Z" };
      return json(state.disk, 202);
    }),
    onGet("/api/application/nodes/{node_id}/docker/image-prune", () =>
      state.prune === null ? problem("not_found") : json(state.prune),
    ),
    onPost("/api/application/nodes/{node_id}/docker/image-prune", async ({ request }) => {
      const body = await request.json();
      state.pruneBodies.push(body);
      state.prune = {
        ...pending,
        dry_run: body.dry_run ?? false,
        created_at: `2026-12-27T09:0${state.pruneBodies.length}:00Z`,
      };
      return json(state.prune, 202);
    }),
    onGet("/api/application/nodes/{node_id}/diagnostics", () =>
      state.bundle === null ? problem("not_found") : json(state.bundle),
    ),
    onPost("/api/application/nodes/{node_id}/diagnostics", async ({ request }) => {
      const body = await request.json();
      state.bundleBodies.push(body);
      state.bundle = {
        ...pending,
        include_endpoints: body.include_endpoints ?? false,
        include_logs: body.include_logs ?? true,
        log_lines: body.log_lines ?? 200,
        created_at: "2026-12-27T09:00:00Z",
      };
      return json(state.bundle, 202);
    }),
  );
  return state;
}

const finishPrune = (run: Prune | null, bytes: number, images: string[]): Prune => ({
  dry_run: run?.dry_run ?? false,
  created_at: run?.created_at ?? "",
  error_type: null,
  state: "succeeded",
  finished_at: "2026-12-27T09:05:00Z",
  result: {
    dry_run: run?.dry_run ?? false,
    images_removed: images.length,
    reclaimed_bytes: bytes,
    images,
  },
});

const card = async (name: string) => within(await screen.findByRole("region", { name }));

describe("Docker storage", () => {
  it("shows the last measurement and starts a new one without locking the page", async () => {
    signIn();
    const state = serve();
    const { user } = renderApp(PAGE);
    const docker = await card("Docker storage");
    expect(await docker.findByText("8 GiB")).toBeInTheDocument();
    expect(docker.getByText("5 of 9 in use")).toBeInTheDocument();
    await user.click(docker.getByRole("button", { name: "Measure again" }));
    expect(await docker.findByText(/The node is measuring/)).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Settings" })).toBeEnabled();
    state.disk = {
      ...measured,
      result: { ...(measured.result as NonNullable<Disk["result"]>), images_bytes: 4 * GIB },
    };
    expect(await docker.findByText("4 GiB")).toBeInTheDocument();
    expect(docker.queryByText(/The node is measuring/)).toBeNull();
  });

  // Task: TASK-0596 AC-02
  it("confirms a prune with what goes and what stays, then shows the freed space", async () => {
    signIn();
    const state = serve();
    const { user } = renderApp(PAGE);
    const docker = await card("Docker storage");
    await user.click(await docker.findByRole("button", { name: "Remove unused images" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(
      "Images pulled by hand are removed too when their name starts with an allowed prefix and no container uses them.",
    );
    expect(dialog).toHaveTextContent(
      "Every image from the allowed prefixes that no server and no container on this node uses.",
    );
    expect(dialog).toHaveTextContent(
      /Stays\s*All other images, .* and every image in use\. Also all containers, volumes, the build cache/,
    );
    expect(state.pruneBodies).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Remove images" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(state.pruneBodies).toEqual([{ dry_run: false }]);
    expect(docker.getByText(/The node is removing images/)).toBeInTheDocument();
    expect(docker.queryByText(/freed/)).toBeNull();
    state.prune = finishPrune(state.prune, 3.5 * GIB, ["yolks:java_8", "yolks:java_17"]);
    expect(await docker.findByText("3.5 GiB freed, 2 images removed.")).toBeInTheDocument();
    expect(docker.getByText("yolks:java_8")).toBeInTheDocument();
    // The measurement is older than the prune and says so.
    expect(docker.getByText(/before images were removed/)).toBeInTheDocument();
  });

  // Task: TASK-0596 AC-02
  it("counts first on request and never calls that freed space", async () => {
    signIn();
    const state = serve();
    const { user } = renderApp(PAGE);
    const docker = await card("Docker storage");
    await user.click(await docker.findByRole("button", { name: "Remove unused images" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Show what would be removed" }));
    expect(await within(dialog).findByText(/The node is counting/)).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Remove images" })).toBeDisabled();
    state.prune = finishPrune(state.prune, 2 * GIB, ["yolks:java_8"]);
    expect(
      await within(dialog).findByText("1 image would be removed, about 2 GiB."),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(state.pruneBodies).toEqual([{ dry_run: true }]);
    expect(docker.queryByText(/freed/)).toBeNull();
  });

  it("keeps the dialog open with the reason when the node is busy", async () => {
    signIn();
    serve();
    network.use(
      onPost("/api/application/nodes/{node_id}/docker/image-prune", () => problem("conflict")),
    );
    const { user } = renderApp(PAGE);
    const docker = await card("Docker storage");
    await user.click(await docker.findByRole("button", { name: "Remove unused images" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Remove images" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The node is still busy with another run.",
    );
  });

  it("says why a run failed", async () => {
    signIn();
    serve({
      disk: {
        ...measured,
        state: "failed",
        error_type: "urn:halvo:problem:command_expired",
        result: null,
      },
    });
    renderApp(PAGE);
    const docker = await card("Docker storage");
    expect(await docker.findByRole("alert")).toHaveTextContent(
      "The last measurement failed. The node did not pick up the command in time.",
    );
  });

  it("asks nothing of a node that is offline and says so", async () => {
    signIn();
    const state = serve({ node: { status: "offline" }, disk: null });
    const { user } = renderApp(PAGE);
    const docker = await card("Docker storage");
    const measure = await docker.findByRole("button", { name: "Measure" });
    expect(measure).toHaveAttribute("aria-disabled", "true");
    expect(measure).toHaveAccessibleDescription("The node has to be online for this.");
    await user.click(measure);
    await user.click(docker.getByRole("button", { name: "Remove unused images" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(state.disk).toBeNull();
  });

  it("is one sentence on a panel without it, and no bundle for a reader", async () => {
    signIn(makeUser({ root_admin: false }), READER);
    serve();
    network.use(
      onGet("/api/application/nodes/{node_id}/docker/disk-usage", () => problem("not_implemented")),
      onGet("/api/application/nodes/{node_id}/docker/image-prune", () =>
        problem("not_implemented"),
      ),
    );
    renderApp(PAGE);
    const docker = await card("Docker storage");
    expect(await docker.findByText("This is not available on this panel yet.")).toBeInTheDocument();
    expect(docker.queryByRole("alert")).toBeNull();
    expect(docker.queryAllByRole("button")).toEqual([]);
    expect(screen.queryByRole("region", { name: "Diagnostics bundle" })).toBeNull();
  });

  // Task: TASK-0596 AC-02: such a node has no runs to read, only a start is refused.
  it("asks for an update of the node instead of showing an error", async () => {
    signIn();
    serve({ disk: null });
    const tooOld = () =>
      problem("feature_unavailable", { detail: "The node needs a newer daemon for this." });
    network.use(
      onPost("/api/application/nodes/{node_id}/docker/disk-usage", tooOld),
      onPost("/api/application/nodes/{node_id}/docker/image-prune", tooOld),
      onPost("/api/application/nodes/{node_id}/diagnostics", tooOld),
    );
    const note = "The node's daemon does not support this yet. Update the node to use it.";
    const { user } = renderApp(PAGE);
    const docker = await card("Docker storage");
    await user.click(await docker.findByRole("button", { name: "Measure" }));
    expect(await docker.findByText(note)).toBeInTheDocument();

    const trigger = docker.getByRole("button", { name: "Remove unused images" });
    await user.click(trigger);
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Show what would be removed" }));
    expect(await within(dialog).findByText(note)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Remove images" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    await waitFor(() => expect(trigger).toHaveFocus());
    expect(docker.getByText(note)).toBeInTheDocument();
    expect(docker.queryByRole("alert")).toBeNull();

    const diagnostics = await card("Diagnostics bundle");
    await user.click(diagnostics.getByRole("button", { name: "Collect bundle" }));
    expect(await diagnostics.findByText(note)).toBeInTheDocument();
    expect(diagnostics.queryByRole("alert")).toBeNull();
  });

  it("shows a reader the values without actions", async () => {
    signIn(makeUser({ root_admin: false }), READER);
    serve();
    renderApp(PAGE);
    const docker = await card("Docker storage");
    expect(await docker.findByText("8 GiB")).toBeInTheDocument();
    expect(docker.queryAllByRole("button")).toEqual([]);
  });
});

describe("the diagnostics bundle", () => {
  // Task: TASK-0596 AC-02
  it("says before what is blacked out, and names it with the download", async () => {
    signIn();
    const state = serve();
    const { user } = renderApp(PAGE);
    const diagnostics = await card("Diagnostics bundle");
    expect(
      await diagnostics.findByText(/Always passwords, tokens, keys, paths and texts/),
    ).toBeInTheDocument();
    expect(diagnostics.queryByRole("link", { name: "Download bundle" })).toBeNull();
    await user.click(diagnostics.getByRole("button", { name: "Collect bundle" }));
    expect(await diagnostics.findByText(/The node is collecting the bundle/)).toBeInTheDocument();
    expect(state.bundleBodies).toEqual([
      { include_endpoints: false, include_logs: true, log_lines: 200 },
    ]);
    state.bundle = {
      include_endpoints: false,
      include_logs: true,
      log_lines: 200,
      state: "succeeded",
      error_type: null,
      created_at: "2026-12-27T09:00:00Z",
      finished_at: "2026-12-27T09:00:10Z",
      result: {
        content: "panel: [redacted]\n",
        bytes: 18,
        sha256: "0".repeat(64),
        redacted: ["trusted_proxies", "log_tokens"],
      },
    };
    const link = await diagnostics.findByRole("link", { name: "Download bundle" });
    expect(link).toHaveAttribute("href", `/api/application/nodes/${ID}/diagnostics/download`);
    expect(link).toHaveAttribute("download");
    const redacted = diagnostics.getByRole("list", { name: "Blacked out in this bundle:" });
    expect(
      within(redacted)
        .getAllByRole("listitem")
        .map((item) => item.textContent),
    ).toEqual(["trusted_proxies", "log_tokens"]);
    expect(diagnostics.getByText(/keeps the bundle for one hour/)).toBeInTheDocument();
    expect(diagnostics.getByLabelText("Text of the bundle")).toHaveValue("panel: [redacted]\n");
  });

  it("asks again when the panel no longer keeps the bundle", async () => {
    const run = (state: Bundle["state"], finished_at: string | null): Bundle => ({
      include_endpoints: false,
      include_logs: true,
      log_lines: 200,
      state,
      error_type: null,
      created_at: "2026-12-27T09:00:00Z",
      finished_at,
      result: null,
    });
    vi.useFakeTimers({ now: Date.parse("2026-12-27T09:20:00Z"), toFake: ["Date"] });
    try {
      expect(untilBundleEnds(run("pending", null))).toBe(NODE_POLL_MS);
      expect(untilBundleEnds(run("succeeded", "2026-12-27T09:00:00Z"))).toBe(40 * 60_000);
      expect(untilBundleEnds(run("succeeded", "2026-12-27T07:00:00Z"))).toBe(30_000);
      expect(untilBundleEnds(run("failed", "2026-12-27T09:00:00Z"))).toBe(false);
      expect(untilBundleEnds(null)).toBe(false);

      // The query of the page follows it: when the hour is over, it asks again.
      let asked = 0;
      network.use(
        onGet("/api/application/nodes/{node_id}/diagnostics", () => {
          asked += 1;
          return json(run("succeeded", "2026-12-27T09:00:00Z"));
        }),
      );
      const observer = new QueryObserver(new QueryClient(), diagnosticsQuery(ID));
      const stop = observer.subscribe(() => undefined);
      await waitFor(() => expect(observer.getCurrentResult().isSuccess).toBe(true));
      expect(asked).toBe(1);
      const { refetchInterval } = observer.options;
      if (typeof refetchInterval !== "function") throw new Error("no refetch by the bundle's age");
      expect(refetchInterval(observer.getCurrentQuery())).toBe(40 * 60_000);
      stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it("checks the number of log lines and leaves them out without the log", async () => {
    signIn();
    const state = serve();
    const { user } = renderApp(PAGE);
    const diagnostics = await card("Diagnostics bundle");
    const lines = await diagnostics.findByLabelText("Log lines (1 to 500)");
    await user.clear(lines);
    await user.type(lines, "501");
    await user.click(diagnostics.getByRole("button", { name: "Collect bundle" }));
    expect(lines).toHaveFocus();
    expect(lines).toHaveAccessibleDescription(
      "The log goes back to the last start of the daemon at most. Enter a whole number from 1 to 500.",
    );
    expect(state.bundleBodies).toEqual([]);
    await user.click(diagnostics.getByLabelText("Include the end of the daemon log"));
    await user.click(diagnostics.getByLabelText("Include the panel URL and the node's addresses"));
    await user.click(diagnostics.getByRole("button", { name: "Collect bundle" }));
    await waitFor(() =>
      expect(state.bundleBodies).toEqual([{ include_endpoints: true, include_logs: false }]),
    );
  });
});
