// TASK-0708 AC-04 (SPEC-0006 D124, D125): the archives a node prepares for
// backup downloads: read, changed one by one, and explained on an older node.
import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import type { Node, NodeSettings, Schemas } from "@/lib/api";
import { makeResourceNode, makeResourceServer } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const PAGE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings";
const GIB = 1_073_741_824;
const SPACE = "Space for prepared archives (GiB)";
const DIGEST = "Prepare the archive and its SHA-256";
const SAVE = "Save the download settings";
const NULLS = {
  disk_overallocation_percent: null,
  memory_overallocation_percent: null,
  reserved_shared_cores: null,
  memory_reserve_mib: null,
};
const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
  backup_archive_digest: "on_download",
};
const NEW: Partial<Node> = { host_network_allowed: false, custom_networks: [] };

function serve(
  overrides: Partial<Node>,
  settings: Partial<NodeSettings> = {},
  answer?: () => ReturnType<typeof problem> | undefined,
) {
  const node = makeResourceNode({ ...overrides, settings: { ...SETTINGS, ...settings } });
  const bodies: Schemas["NodeSettingsUpdate"][] = [];
  serveAdminServers([makeResourceServer()]);
  network.use(
    onGet("/api/application/nodes/{node_id}", () => json(node)),
    onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      const changed = Object.fromEntries(
        Object.entries(body).filter(([, value]) => value !== null),
      );
      return answer?.() ?? json({ ...node, settings: { ...node.settings, ...changed } } as Node);
    }),
  );
  return bodies;
}

const section = async () => within(await screen.findByRole("region", { name: "Backup downloads" }));

beforeEach(() => signIn());

describe("backup downloads of a node", () => {
  // Task: TASK-0708 AC-04
  it("shows the default and saves only what changed", async () => {
    const bodies = serve(NEW);
    const { user } = renderApp(PAGE);
    const form = await section();
    const space = form.getByLabelText(SPACE);
    expect(space).toHaveValue("");
    expect(space).toHaveAccessibleDescription(/Empty: 100 GiB or 20 % of the file system/);
    const digest = form.getByLabelText(DIGEST);
    expect(digest).toHaveDisplayValue("With the first download");

    await user.selectOptions(digest, "Right after every backup");
    await user.click(form.getByRole("button", { name: SAVE }));
    await waitFor(() =>
      expect(bodies).toEqual([{ ...NULLS, backup_archive_digest: "after_backup" }]),
    );
    expect(await form.findByText("The settings were saved.")).toBeInTheDocument();

    await user.type(space, "250");
    await user.click(form.getByRole("button", { name: SAVE }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]).toEqual({ ...NULLS, backup_export_max_bytes: 250 * GIB });
  });

  // Task: TASK-0708 AC-04
  it("refuses a wrong number and an emptied one at the field", async () => {
    const bodies = serve(NEW, { backup_export_max_bytes: 5 * GIB });
    const { user } = renderApp(PAGE);
    const form = await section();
    const space = form.getByLabelText(SPACE);
    expect(space).toHaveValue("5");
    await user.clear(space);
    await user.type(space, "1.5");
    await user.click(form.getByRole("button", { name: SAVE }));
    await waitFor(() => expect(space).toHaveFocus());
    expect(space).toHaveAccessibleDescription(/Enter a whole number from 0 to 1,048,576\./);
    await user.clear(space);
    await user.click(form.getByRole("button", { name: SAVE }));
    expect(space).toHaveAccessibleDescription(/Enter a number; the default is 100 GiB or 20 %/);
    expect(bodies).toEqual([]);
    await user.type(space, "0");
    await user.click(form.getByRole("button", { name: SAVE }));
    await waitFor(() => expect(bodies).toEqual([{ ...NULLS, backup_export_max_bytes: 0 }]));
  });

  // Task: TASK-0708 AC-02, AC-04
  it("says before the save that an older node cannot apply them", async () => {
    const bodies = serve({});
    renderApp(PAGE);
    const form = await section();
    const reason = /too old for this setting\. Update the node to use it\./;
    expect(form.getByLabelText(SPACE)).toHaveAttribute("readonly");
    expect(form.getByLabelText(SPACE)).toHaveAccessibleDescription(reason);
    expect(form.getByLabelText(DIGEST)).toBeDisabled();
    expect(form.getByLabelText(DIGEST)).toHaveAccessibleDescription(reason);
    expect(form.queryByRole("button", { name: SAVE })).toBeNull();
    expect(bodies).toEqual([]);
  });

  // Task: TASK-0708 AC-02, AC-04
  it("lets a value from before go on an older node", async () => {
    const bodies = serve({}, { backup_archive_digest: "after_backup" });
    const { user } = renderApp(PAGE);
    const form = await section();
    await user.selectOptions(form.getByLabelText(DIGEST), "With the first download");
    await user.click(form.getByRole("button", { name: SAVE }));
    await waitFor(() =>
      expect(bodies).toEqual([{ ...NULLS, backup_archive_digest: "on_download" }]),
    );
    expect(await form.findByText("The settings were saved.")).toBeInTheDocument();
  });

  // Task: TASK-0708 AC-04
  it("names an unapplied value and a refusal", async () => {
    serve(
      NEW,
      {
        backup_archive_digest: "after_backup",
        unapplied_fields: [{ field: "backup_archive_digest", reason: "feature_unavailable" }],
      },
      () => problem("feature_unavailable"),
    );
    const { user } = renderApp(PAGE);
    const form = await section();
    expect(form.getByLabelText(DIGEST)).toHaveAccessibleDescription(
      /daemon does not support this setting/,
    );
    await user.type(form.getByLabelText(SPACE), "10");
    await user.click(form.getByRole("button", { name: SAVE }));
    expect(await form.findByRole("alert")).toHaveTextContent(/nothing was saved/);
    expect(form.getByLabelText(SPACE)).toHaveValue("10");
  });
});
