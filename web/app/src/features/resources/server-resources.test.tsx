import { screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  argvToLine,
  isStale,
  parseExtraFlags,
  STALE_AFTER_MS,
} from "@/features/resources/resource-model";
import { RESOURCE_REFRESH_MS, serverPollInterval } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { makeResourceNode, makeResourceServer, makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const subuser = makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false });
const owner = makeUser({ id: "usr_01jd0000000000000000000001", root_admin: false });

/** A change that the node confirmed late and that no longer fits (SPEC-0004 D87). */
function drift(code: string): NonNullable<Server["pending_resource_update"]> {
  return {
    command_id: "cmd_01jd0000000000000000000009",
    state: "drift",
    error_type: `urn:halvo:problem:${code}`,
    requested_at: "2026-11-23T09:58:00Z",
    finished_at: "2026-11-23T10:58:00Z",
  };
}

function serveServer(value: Server | (() => ReturnType<typeof problem>)) {
  server.use(
    onGet("/api/client/servers/{server_id}", () =>
      typeof value === "function" ? value() : json(value),
    ),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
  );
}

async function resources() {
  return screen.findByRole("region", { name: "Resources" });
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("server page resources (SPEC-0004 AC-35)", () => {
  // AC: SPEC-0004 AC-35
  it("shows RAM with the heap from the API, CPU, memory, OOM kills and disk", async () => {
    signIn(owner);
    serveServer(makeResourceServer());
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    // heap_mib from the API: 6963 MiB = 6.8 GiB (no formula in the SPA, D22).
    expect(region).toHaveTextContent("RAM 8 GiB · heap 6.8 GiB");
    expect(region).toHaveTextContent("182.4%");
    expect(region).toHaveTextContent("0% of periods (0 ms)");
    expect(region).toHaveTextContent(
      "A high throttled share means the server reached its CPU limit.",
    );
    expect(region).toHaveTextContent(
      "If the server is slow without being throttled, the node is busy.",
    );
    expect(region).toHaveTextContent("5 GiB of 8 GiB");
    expect(region).toHaveTextContent("None since the start");
    expect(region).toHaveTextContent("6 GiB of 20 GiB");
    expect(within(region).getByText("OK").closest("[data-disk-state]")).toHaveAttribute(
      "data-disk-state",
      "ok",
    );
  });

  // AC: SPEC-0004 AC-35
  it("explains throttling and node pressure as two different causes", async () => {
    signIn();
    serveServer(
      makeResourceServer({
        resources: {
          ...(makeResourceServer().resources as NonNullable<Server["resources"]>),
          cpu_throttled_percent: 37.5,
          cpu_throttled_ms: 4200,
        },
      }),
    );
    server.use(
      onGet("/api/application/nodes/{node_id}", () =>
        json(
          makeResourceNode({
            usage: {
              ...(makeResourceNode().usage as NonNullable<
                ReturnType<typeof makeResourceNode>["usage"]
              >),
              cpu_pressure_avg10: 42,
            },
          }),
        ),
      ),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(region).toHaveTextContent("37.5% of periods (4,200 ms)");
    expect(within(region).getByText("The server reached its CPU limit.")).toBeInTheDocument();
    expect(
      await within(region).findByText("The node is busy (CPU pressure 42%)."),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0004 AC-35
  it("shows the last exit as Out of memory, never as a crash", async () => {
    signIn(owner);
    serveServer(
      makeResourceServer({
        runtime_state: "offline",
        resources: null,
        last_exit: { reason: "out_of_memory", exit_code: 137, occurred_at: "2026-11-23T09:50:00Z" },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(within(region).getByText("Out of memory")).toHaveAttribute(
      "data-exit-reason",
      "out_of_memory",
    );
    expect(region).not.toHaveTextContent(/crash/i);
    expect(region).toHaveTextContent("137");
    expect(region).toHaveTextContent("No current values: the server is not running.");
  });

  // Review G3 finding 6: a later normal stop is the newest event, but the last
  // crash stays on the page for whoever reads the details.
  it("keeps the last crash on the page after a later normal stop", async () => {
    signIn(subuser);
    serveServer(
      makeResourceServer({
        access: "subuser",
        effective_permissions: ["server.details.read"],
        runtime_state: "offline",
        resources: null,
        last_exit: { reason: "stopped", exit_code: 0, occurred_at: "2026-11-23T09:50:00Z" },
        last_crash: {
          at: "2026-11-23T09:20:00Z",
          exit_code: 137,
          oom: false,
          decision: "restarted",
        },
      }),
    );
    const { container } = renderApp(`/servers/${SERVER_ID}`);
    await resources();
    const history = container.querySelector("[data-exit-history]");
    expect(history).toHaveTextContent(/Last exit: Stopped.*Exit code 0/);
    const crash = container.querySelector('[data-last-crash="restarted"]');
    expect(crash).toHaveTextContent(/Last crash.*Exit code 137.*automatic restart/i);
    expect(crash?.querySelector("time")).toHaveAttribute("datetime", "2026-11-23T09:20:00Z");
    // It ran again and was stopped on purpose: no restart is pending any more.
    expect(history).not.toHaveTextContent("Automatic restart scheduled");
    // One crash is named once.
    expect(container.querySelectorAll("[data-last-crash]")).toHaveLength(1);
  });

  // AC: SPEC-0004 AC-35
  it("shows the effective command line as text with copy, wrapping long elements (T-B07)", async () => {
    signIn(owner);
    const hostile = `-Dmotd=<img src=x onerror="alert(1)">${"x".repeat(300)}`;
    const base = makeResourceServer();
    serveServer(
      makeResourceServer({
        effective_startup: {
          ...(base.effective_startup as NonNullable<Server["effective_startup"]>),
          argv: ["java", hostile, "-jar", "server.jar"],
          argv_truncated: true,
        },
      }),
    );
    const { user, container } = renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    const argv = within(region).getByRole("list", { name: "Arguments" });
    const element = within(argv).getByText(hostile);
    expect(element.tagName).toBe("CODE");
    expect(element.className).toContain("break-all");
    expect(element.className).toContain("font-mono");
    // The header's own picture is the only image: the text made none.
    expect(container.querySelector("img:not([data-slot=server-thumb])")).toBeNull();
    expect(container.querySelector("[onerror]")).toBeNull();
    expect(region).toHaveTextContent("The command line was cut off at 16 KiB.");
    expect(region).toHaveTextContent("g1-aikar");

    const writeText = vi.spyOn(navigator.clipboard, "writeText");
    await user.click(within(region).getByRole("button", { name: "Copy the command line" }));
    expect(writeText).toHaveBeenCalledWith(
      `java '${hostile.replaceAll("'", "'\\''")}' -jar server.jar`,
    );
    expect(within(region).getAllByText("Copied")[0]).toBeInTheDocument();
  });

  // AC: SPEC-0004 AC-35
  it("shows the bridge address with its same-node hint", async () => {
    signIn(owner);
    serveServer(makeResourceServer());
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(within(region).getByText("srv-01jd0000000000000000000001:25565")).toBeInTheDocument();
    expect(region).toHaveTextContent("Works only from other servers on the same node");
    const writeText = vi.spyOn(navigator.clipboard, "writeText");
    await user.click(within(region).getByRole("button", { name: "Copy the bridge address" }));
    expect(writeText).toHaveBeenCalledWith("srv-01jd0000000000000000000001:25565");
  });

  // AC: SPEC-0004 AC-35
  it("shows the empty state of a running server without a sample", async () => {
    signIn(owner);
    serveServer(
      makeResourceServer({ resources: null, effective_startup: null, bridge_address: null }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(region).toHaveTextContent(
      "No sample yet. Values appear about 30 seconds after the start.",
    );
    expect(region).toHaveTextContent("Shown after the first successful start.");
    expect(region).toHaveTextContent("The server has not exited since it was created.");
  });

  // AC: SPEC-0004 AC-35
  it("marks a sample older than 90 s as stale", async () => {
    signIn(owner);
    serveServer(
      makeResourceServer({
        resources: {
          ...(makeResourceServer().resources as NonNullable<Server["resources"]>),
          sampled_at: "2020-01-01T00:00:00Z",
        },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(within(region).getByText(/Stale: last sample/)).toBeInTheDocument();
  });

  // AC: SPEC-0004 AC-35
  it("shows loading and error states of the page", async () => {
    signIn(owner);
    serveServer(() => problem("internal"));
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByText("The server could not be loaded")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Resources" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0004 AC-35
  it("keeps an M2 panel's server without resource fields readable", async () => {
    signIn(owner);
    serveServer(makeServer());
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(region).toHaveTextContent("1 GiB");
    expect(region).toHaveTextContent("No current values: the server is not running.");
  });
});

describe("server page desired vs running (SPEC-0004 AC-53)", () => {
  // AC: SPEC-0004 AC-53
  it("shows restart required with fields, the running values and cpu_burst unsupported", async () => {
    signIn(owner);
    const base = makeResourceServer();
    serveServer(
      makeResourceServer({
        limits: { memory_mib: 4096, cpu_percent: 400, disk_mib: 20_480 },
        heap_mib: 3328,
        restart_required: true,
        restart_required_fields: ["memory", "jvm"],
        resources: {
          ...(base.resources as NonNullable<Server["resources"]>),
          cpu_burst: "unsupported",
        },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(screen.getAllByText("Restart required: RAM, JVM settings")).toHaveLength(2);
    expect(region).toHaveTextContent("RAM 4 GiB · heap 3.3 GiB");
    expect(region).toHaveTextContent("Running with 8 GiB");
    expect(region).toHaveTextContent("Not supported by the node's kernel");
  });

  // AC: SPEC-0004 AC-53
  it("shows quota_repair_pending, a migration and a failed update", async () => {
    signIn(owner);
    serveServer(
      makeResourceServer({
        quota_repair_pending: true,
        storage_migration: {
          server_id: SERVER_ID,
          phase: "copying",
          progress_permille: 250,
          bytes_done: 1,
          bytes_total: 4,
          error_type: null,
          updated_at: "2026-11-23T09:59:00Z",
        },
        pending_resource_update: {
          command_id: "cmd_01jd0000000000000000000009",
          state: "failed",
          error_type: "urn:halvo:problem:disk_usage_above_limit",
          requested_at: "2026-11-23T09:58:00Z",
          finished_at: "2026-11-23T09:58:10Z",
        },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(region).toHaveTextContent("The disk quota of this server differs from its limit.");
    expect(
      within(region).getByRole("progressbar", { name: "Storage migration progress" }),
    ).toHaveAttribute("value", "250");
    expect(region).toHaveTextContent("The last resource change failed");
    expect(region).toHaveTextContent("The server already uses more disk space than the new limit.");
  });

  // Task: TASK-0748 AC-03
  it.each([
    [
      "en",
      "Resources",
      "The last resource change does not fit on the node",
      "The node does not have enough memory left to allocate.",
      "it keeps the new values until its next start. Then it gets the limits shown here.",
      "A new change resolves this: one with lower values, or the same one again once the node has enough free resources.",
      "Running with 16 GiB",
    ],
    [
      "de",
      "Ressourcen",
      "Die letzte Ressourcenänderung passt nicht auf den Knoten",
      "Der Knoten hat nicht mehr genug Arbeitsspeicher zum Zuteilen.",
      "behält er die neuen Werte bis zu seinem nächsten Start. Danach gelten die hier angezeigten Limits.",
      "Eine neue Änderung behebt das: eine mit niedrigeren Werten oder dieselbe noch einmal, sobald der Knoten genug freie Ressourcen hat.",
      "Läuft mit 16 GiB",
    ],
  ] as const)(
    "shows a late change that does not fit, why, and what to do (%s)",
    async (locale, name, title, reason, meanwhile, todo, running) => {
      signIn(owner);
      const value = makeResourceServer({
        pending_resource_update: drift("node_capacity_exceeded"),
      });
      if (value.applied_resources == null) throw new Error("the fixture has a container");
      serveServer({
        ...value,
        applied_resources: { ...value.applied_resources, memory_mib: 16384 },
      });
      renderApp(`/servers/${SERVER_ID}`, { locale });
      const region = await screen.findByRole("region", { name });
      for (const text of [title, reason, meanwhile, todo, running]) {
        expect(region).toHaveTextContent(text);
      }
      // The diagnostics are open, so that the message is seen.
      expect(region.closest("details")).toHaveAttribute("open");
    },
  );

  // AC: SPEC-0004 AC-53
  it("shows unlimited badges with the warning text", async () => {
    signIn(owner);
    serveServer(
      makeResourceServer({
        limits: {
          memory_mib: 2048,
          cpu_percent: 200,
          disk_mib: 4096,
          unlimited: { disk: true, cpu: true },
        },
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const region = await resources();
    expect(region).toHaveTextContent("Unlimited disk — only the node reserve protects the host");
    expect(region).toHaveTextContent("Unlimited CPU — the server can use every shared core");
    expect(region).toHaveTextContent("Unlimited (weight 200)");
  });
});

describe("server list badges (SPEC-0004 AC-53)", () => {
  // AC: SPEC-0004 AC-53
  it("shows restart required and unlimited in the list", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () =>
        json({
          data: [
            makeResourceServer({
              restart_required: true,
              restart_required_fields: ["cpuset"],
              limits: {
                memory_mib: 1024,
                cpu_percent: 100,
                disk_mib: 2048,
                unlimited: { disk: true, cpu: false },
              },
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/servers");
    expect(await screen.findByText("Restart required: CPU cores")).toBeInTheDocument();
    expect(
      screen.getByText("Unlimited disk — only the node reserve protects the host"),
    ).toBeInTheDocument();
  });
});

describe("resource helpers", () => {
  it("treats samples older than 90 s as stale", () => {
    const at = Date.parse("2026-11-23T10:00:00Z");
    expect(isStale("2026-11-23T09:58:31Z", at)).toBe(false);
    expect(isStale(new Date(at - STALE_AFTER_MS - 1).toISOString(), at)).toBe(true);
    expect(isStale("not a date", at)).toBe(true);
  });

  it("quotes argv elements for the clipboard without changing them", () => {
    expect(argvToLine(["java", "-Xmx1G", "-jar", "server.jar"])).toBe(
      "java -Xmx1G -jar server.jar",
    );
    expect(argvToLine(["echo", "a b", "it's", ""])).toBe("echo 'a b' 'it'\\''s' ''");
  });

  it("checks the shape of extra JVM flags only", () => {
    expect(parseExtraFlags("-Dfile.encoding=UTF-8\n\n  -XX:+AlwaysPreTouch  ")).toEqual({
      flags: ["-Dfile.encoding=UTF-8", "-XX:+AlwaysPreTouch"],
    });
    expect(parseExtraFlags("--add-opens").problem).toEqual({ kind: "pattern", line: 1 });
    expect(parseExtraFlags(`-D${"a".repeat(255)}`).problem).toEqual({ kind: "length", line: 1 });
    expect(parseExtraFlags(Array.from({ length: 33 }, () => "-Dx=1").join("\n")).problem).toEqual({
      kind: "too_many",
    });
  });

  it("refreshes a running SPEC-0004 server at the report pace and a pending update fast", () => {
    const at = Date.now();
    expect(serverPollInterval(makeResourceServer(), at)).toBe(RESOURCE_REFRESH_MS);
    expect(serverPollInterval(makeServer({ runtime_state: "running" }), at)).toBe(false);
    const pending = makeResourceServer({
      runtime_state: "offline",
      pending_resource_update: {
        command_id: "cmd_01jd0000000000000000000009",
        state: "pending",
        error_type: null,
        requested_at: "2026-11-23T09:58:00Z",
        finished_at: null,
      },
    });
    expect(serverPollInterval(pending, at)).toBe(1_500);
  });
});
