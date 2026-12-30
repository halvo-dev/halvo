// TASK-0592: the container limits of a server on its startup tab. The rules of
// the fields, the edit sheet and what a running server shows after a change.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  containerCreate,
  containerFieldForPointer,
  containerUpdate,
  containerValues,
  labelProblem,
  NEW_CONTAINER,
  nodeDefaults,
  readContainer,
} from "@/features/admin-servers/container-model";
import type { AdminServer, Node, NodeSettings, Schemas, Server } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import { makeAdminServer, makeResourceNode, makeResourceServer } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const STARTUP = "/servers/srv_01jd0000000000000000000001/startup";
const LIMITS = { memory_mib: 8192, cpu_percent: 400, disk_mib: 20_480 };
const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
};
const OWN = {
  tmpfs_size_mib: 256,
  tmpfs_exec: true,
  docker_labels: [{ key: "traefik.enable", value: "true" }],
};

function admin(
  overrides: Partial<Server> = {},
  settings?: AdminServer["container_settings"],
): AdminServer {
  return makeAdminServer({
    server: makeResourceServer(overrides),
    jvm: { mode: "auto", profile: null, extra_flags: [] },
    ...(settings !== undefined ? { container_settings: settings } : {}),
  });
}

/** Serves `first`, and `after` once a change was sent. */
function serve(
  first: AdminServer,
  {
    after = first,
    node = makeResourceNode({ settings: SETTINGS }),
    answer,
  }: { after?: AdminServer; node?: Node; answer?: () => ReturnType<typeof problem> } = {},
) {
  const bodies: Schemas["ServerResourcesUpdate"][] = [];
  const now = () => (bodies.length === 0 ? first : after);
  network.use(
    onGet("/api/application/servers/{server_id}", () => json(now())),
    clientServerFor(now),
    onGet("/api/application/nodes/{node_id}", () => json(node)),
    onPatch("/api/application/servers/{server_id}/resources", async ({ request }) => {
      bodies.push(await request.json());
      return answer?.() ?? json({ command_id: "cmd_01jd0000000000000000000009" }, 202);
    }),
  );
  return bodies;
}

async function openSheet(user: ReturnType<typeof renderApp>["user"]) {
  await user.click(await screen.findByRole("button", { name: "Edit container limits" }));
  return within(await screen.findByRole("dialog", { name: "Container limits of Lobby" }));
}

type User = ReturnType<typeof renderApp>["user"];
async function fill(user: User, field: HTMLElement, value: string) {
  await user.clear(field);
  if (value !== "") await user.type(field, value);
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("container rules (TASK-0592 AC-01)", () => {
  const form = (fields: Record<string, string>) => {
    const data = new FormData();
    for (const [name, value] of Object.entries(fields)) data.append(name, value);
    return data;
  };

  // Task: TASK-0592 AC-01
  it.each([
    ["swap_mib", ["-1", "0", "1048576"], ["-2", "1048577", "1.5", "", "abc"]],
    ["pids", ["1", "32768", ""], ["0", "-1", "32769", "1e3"]],
    ["tmpfs_size_mib", ["1", "4096", ""], ["0", "4097"]],
  ] as const)("checks the bounds of %s", (field, good, bad) => {
    for (const value of good) {
      expect(readContainer(form({ [field]: value }), NEW_CONTAINER).problems).toEqual({});
    }
    for (const value of bad) {
      expect(readContainer(form({ [field]: value }), NEW_CONTAINER).problems).toEqual({
        [field]: "range",
      });
    }
  });

  // Task: TASK-0592 AC-01
  it("checks label names, reserved prefixes, duplicates and value bytes", () => {
    const label = (key: string, value = "") =>
      labelProblem({ key, value }, [{ key: "a", value: "" }]);
    expect(label("traefik.http.routers.map_1-x")).toBeUndefined();
    expect(label("k".repeat(128))).toBeUndefined();
    expect(label("k".repeat(129))).toBe("key");
    for (const key of ["", ".dot", "with space", "ü"]) expect(label(key)).toBe("key");
    for (const key of ["halvo.x", "com.docker.x", "io.containerd.x", "org.opencontainers.x"]) {
      expect(label(key)).toBe("reserved");
    }
    expect(label("a")).toBe("duplicate");
    expect(label("b", "x".repeat(256))).toBeUndefined();
    // Bytes, not characters.
    expect(label("b", "ü".repeat(129))).toBe("value");

    const many = Object.fromEntries(
      Array.from({ length: 33 }, (_, index) => [`docker_label_key:${index}`, `k${index}`]),
    );
    expect(readContainer(form(many), NEW_CONTAINER).problems).toEqual({
      docker_labels: "too_many_labels",
    });
  });

  // Task: TASK-0592 AC-01
  it("places the panel's pointers on the row the label came from", () => {
    // Row 0 was removed and row 1 left empty: the request starts with row 2.
    const { rows } = readContainer(
      form({ "docker_label_key:1": "", "docker_label_key:2": "a", "docker_label_key:5": "b" }),
      NEW_CONTAINER,
    );
    expect(rows).toEqual(["2", "5"]);
    expect(containerFieldForPointer("/container_settings/docker_labels/1/value", rows)?.field).toBe(
      "docker_label_value:5",
    );
    expect(containerFieldForPointer("/container_settings/docker_labels/7/key", rows)).toBe(
      undefined,
    );
    expect(containerFieldForPointer("/limits/memory_mib", rows)).toBeUndefined();
  });

  // Task: TASK-0592 AC-01
  it("sends only what changed, and all overrides once one of them changed", () => {
    const limits = { ...LIMITS, swap_mib: 512, pids: 900 };
    const current = containerValues(limits, OWN);
    expect(containerUpdate(limits, current, { ...current, labels: [...current.labels] })).toBe(
      undefined,
    );
    expect(containerUpdate(limits, current, { ...current, swap: -1 })).toEqual({
      limits: { ...LIMITS, swap_mib: -1 },
    });
    expect(containerUpdate(limits, current, { ...current, tmpfsExec: undefined })).toEqual({
      limits: null,
      container_settings: { tmpfs_size_mib: 256, docker_labels: OWN.docker_labels },
    });
    // Everything back to the node: an empty object, never an absent one.
    expect(
      containerUpdate(limits, current, {
        ...current,
        tmpfsSize: undefined,
        tmpfsExec: undefined,
        labels: [],
      }),
    ).toEqual({ limits: null, container_settings: {} });
    expect(containerCreate(NEW_CONTAINER)).toEqual({ limits: {} });
    expect(nodeDefaults(undefined)).toBeUndefined();
    expect(nodeDefaults(SETTINGS)).toEqual({ pids: 512, tmpfs_size_mib: 100, tmpfs_exec: false });
  });
});

describe("container limits of a server (TASK-0592 AC-01)", () => {
  // Task: TASK-0592 AC-01
  it("shows the node's default for every value the server does not set", async () => {
    signIn();
    serve(admin(), {
      node: makeResourceNode({
        settings: { ...SETTINGS, pids: 700, tmpfs_size_mib: 64, tmpfs_exec: true },
      }),
    });
    const { user } = renderApp(STARTUP);
    const section = await screen.findByRole("region", { name: "Container limits" });
    await waitFor(() => expect(section).toHaveTextContent("Process limit700From the node"));
    expect(section).toHaveTextContent("SwapOff");
    expect(section).toHaveTextContent("Size of /tmp64 MiBFrom the node");
    expect(section).toHaveTextContent("Run programs from /tmpAllowedFrom the node");
    expect(section).toHaveTextContent("Docker labelsNone");

    const sheet = await openSheet(user);
    const swap = sheet.getByLabelText("Swap (MiB)");
    expect(swap).toHaveValue(0);
    expect(swap).toHaveAccessibleDescription(
      "On top of the RAM. 0 turns swap off (default), -1 allows unlimited swap.",
    );
    const pids = sheet.getByLabelText("Process limit (with threads)");
    expect(pids).toHaveValue(null);
    expect(pids).toHaveAccessibleDescription(/follows its node, currently 700/);
    expect(sheet.getByLabelText("Size of /tmp (MiB)")).toHaveAccessibleDescription(
      /follows its node, currently 64/,
    );
    expect(sheet.getByLabelText("Run programs from /tmp")).toHaveDisplayValue(
      "Follow the node (currently allowed)",
    );
  });

  // Task: TASK-0592 AC-01
  it("edits every value and sends them in one update", async () => {
    signIn();
    const bodies = serve(admin());
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    await fill(user, sheet.getByLabelText("Swap (MiB)"), "-1");
    await fill(user, sheet.getByLabelText("Process limit (with threads)"), "2048");
    await fill(user, sheet.getByLabelText("Size of /tmp (MiB)"), "512");
    await user.selectOptions(sheet.getByLabelText("Run programs from /tmp"), "Allowed");
    await user.click(sheet.getByRole("button", { name: "Add label" }));
    await waitFor(() => expect(sheet.getByLabelText("Label name")).toHaveFocus());
    await user.keyboard("traefik.enable");
    await user.type(sheet.getByLabelText("Value"), "true");
    await user.click(sheet.getByRole("button", { name: "Apply" }));

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      expected_generation: 3,
      limits: { ...LIMITS, swap_mib: -1, pids: 2048 },
      cpu: null,
      jvm: null,
      confirm_unlimited_cpu_contention: false,
      container_settings: {
        tmpfs_size_mib: 512,
        tmpfs_exec: true,
        docker_labels: [{ key: "traefik.enable", value: "true" }],
      },
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  // Task: TASK-0592 AC-01
  it("refuses bad values at their fields and sends nothing", async () => {
    signIn();
    const bodies = serve(admin());
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    const swap = sheet.getByLabelText("Swap (MiB)");
    await fill(user, swap, "-2");
    await fill(user, sheet.getByLabelText("Size of /tmp (MiB)"), "5000");
    await user.click(sheet.getByRole("button", { name: "Add label" }));
    await user.type(await sheet.findByLabelText("Label name"), "halvo.server");
    await user.click(sheet.getByRole("button", { name: "Apply" }));

    await waitFor(() => expect(swap).toHaveFocus());
    expect(swap).toHaveAccessibleDescription(/Enter a whole number from -1 to 1,048,576\./);
    expect(sheet.getByLabelText("Size of /tmp (MiB)")).toHaveAccessibleDescription(
      /Enter a whole number from 1 to 4,096\./,
    );
    expect(sheet.getByLabelText("Label name")).toHaveAccessibleDescription(/are reserved/);
    expect(bodies).toHaveLength(0);
  });

  // Task: TASK-0592 AC-01
  it("lets a PID limit change but says that it cannot be removed", async () => {
    signIn();
    const bodies = serve(admin({ limits: { ...LIMITS, pids: 900 } }));
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    const pids = sheet.getByLabelText("Process limit (with threads)");
    expect(pids).toHaveValue(900);
    expect(pids).toHaveAccessibleDescription(
      "This server has its own limit; the node's default is 512. It can be changed, but not removed.",
    );
    await fill(user, pids, "");
    await user.click(sheet.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(pids).toHaveFocus());
    expect(pids).toHaveAccessibleDescription(/can be changed, but not removed\. Enter a number\./);
    expect(bodies).toHaveLength(0);
    await fill(user, pids, "1000");
    await user.click(sheet.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.limits).toEqual({ ...LIMITS, pids: 1000 });
    expect(bodies[0]).not.toHaveProperty("container_settings");
  });

  // Task: TASK-0592 AC-01
  it("removes a label, keeps the other overrides and asks before discarding", async () => {
    signIn();
    const bodies = serve(admin({}, OWN));
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    await user.click(sheet.getByRole("button", { name: /^Remove/ }));
    expect(sheet.getByRole("button", { name: "Add label" })).toHaveFocus();
    // Removing a row is an unsaved change like any other.
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    await user.click(sheet.getByRole("button", { name: "Cancel" }));
    expect(confirm).toHaveBeenCalledWith("Discard your unsaved changes?");
    await user.click(sheet.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      limits: null,
      container_settings: { tmpfs_size_mib: 256, tmpfs_exec: true },
    });
    expect(bodies[0]?.container_settings).not.toHaveProperty("docker_labels");
  });

  // Task: TASK-0592 AC-01
  it("places a refusal of the panel at the label row", async () => {
    signIn();
    serve(admin({}, OWN), {
      answer: () =>
        problem("validation_failed", {
          errors: [
            { pointer: "/container_settings/docker_labels/0/key", code: "validation_failed" },
          ],
        }),
    });
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    await fill(user, sheet.getByLabelText("Swap (MiB)"), "64");
    await user.click(sheet.getByRole("button", { name: "Apply" }));
    const name = sheet.getByLabelText("Label name");
    await waitFor(() => expect(name).toHaveFocus());
    expect(name).toHaveAccessibleDescription(/The panel refused this label/);
  });

  // Task: TASK-0592 AC-01
  it.each([
    ["feature_unavailable", /daemon is too old for these limits.*nothing was saved/],
    ["conflict", /was changed in the meantime/],
    ["server_busy", /still open/],
    ["node_offline", /The node is offline/],
  ] as const)("says why %s refused the change and keeps the input", async (code, text) => {
    signIn();
    serve(admin(), { answer: () => problem(code) });
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    const swap = sheet.getByLabelText("Swap (MiB)");
    await fill(user, swap, "64");
    await user.click(sheet.getByRole("button", { name: "Apply" }));
    expect(await sheet.findByRole("alert")).toHaveTextContent(text);
    expect(swap).toHaveValue(64);
  });

  it("warns before editing when the node is known to be too old", async () => {
    signIn();
    serve(admin(), { node: makeResourceNode({ settings: { ...SETTINGS, node_outdated: true } }) });
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    expect(await sheet.findByText(/runs an older version that cannot apply/)).toBeInTheDocument();
  });

  it("locks swap and PID limit without the right to unlimited resources", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
      permission === "admin.servers.unlimited" ? false : real(user, permission, target),
    );
    signIn();
    const bodies = serve(
      admin({ limits: { ...LIMITS, swap_mib: 64, unlimited: { cpu: false, disk: true } } }),
    );
    const { user } = renderApp(STARTUP);
    const sheet = await openSheet(user);
    expect(sheet.getByLabelText("Swap (MiB)")).toBeDisabled();
    expect(sheet.getByLabelText("Process limit (with threads)")).toBeDisabled();
    expect(sheet.getByText(/needs the permission to give servers unlimited/)).toBeInTheDocument();
    await fill(user, sheet.getByLabelText("Size of /tmp (MiB)"), "300");
    await user.click(sheet.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ limits: null, container_settings: { tmpfs_size_mib: 300 } });
  });

  it("waits while another resource change is open and says so", async () => {
    signIn();
    serve(
      admin({
        pending_resource_update: {
          command_id: "cmd_01jd0000000000000000000009",
          state: "pending",
          error_type: null,
          requested_at: "2026-11-23T10:00:00Z",
          finished_at: null,
        },
      }),
    );
    const { user } = renderApp(STARTUP);
    const button = await screen.findByRole("button", { name: "Edit container limits" });
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toHaveAccessibleDescription(
      "Available again when the open resource change has finished.",
    );
    await user.click(button);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("shows the values without an edit button to a viewer", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
      permission === "admin.servers.resources" || permission === "admin.nodes.read"
        ? false
        : real(user, permission, target),
    );
    signIn();
    serve(admin({}, OWN));
    renderApp(STARTUP);
    const section = await screen.findByRole("region", { name: "Container limits" });
    expect(section).toHaveTextContent("traefik.enable=true");
    // The node cannot be read: its value stays out instead of a guessed one.
    expect(section).toHaveTextContent("Process limitFrom the node");
    expect(screen.queryByRole("button", { name: "Edit container limits" })).not.toBeInTheDocument();
  });
});

describe("restart hint (TASK-0592 AC-02)", () => {
  // Task: TASK-0592 AC-02
  it.each([
    ["Swap (MiB)", { limits: { ...LIMITS, swap_mib: 1024 } }, ["memory"], /^Restart required: /],
    ["Size of /tmp (MiB)", {}, [], /^Restart required$/],
  ] as const)(
    "shows the existing restart hint after %s of a running server changed",
    async (field, change, fields, hint) => {
      signIn();
      const bodies = serve(admin(), {
        after: admin({
          ...change,
          generation: 4,
          restart_required: true,
          restart_required_fields: [...fields],
        }),
      });
      const { user } = renderApp(STARTUP);
      const sheet = await openSheet(user);
      expect(sheet.getByText("Changes apply at the next start of the server.")).toBeInTheDocument();
      expect(screen.queryByText(/^Restart required/)).not.toBeInTheDocument();
      await fill(user, sheet.getByLabelText(field), "1024");
      await user.click(sheet.getByRole("button", { name: "Apply" }));
      await waitFor(() => expect(bodies).toHaveLength(1));
      expect((await screen.findAllByText(hint)).length).toBeGreaterThan(0);
      await waitFor(() =>
        expect(screen.getByRole("button", { name: "Edit container limits" })).toHaveFocus(),
      );
    },
  );
});
