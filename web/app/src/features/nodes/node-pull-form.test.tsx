// TASK-0692: what downloads from a URL may reach on a node. The page sends only
// what was changed, puts a refusal of the panel beside its entry, and shows the
// values that are locked or that the node does not apply.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  type EntryDraft,
  pullDraftOf,
  pullRequest,
  refusedEntries,
} from "@/features/nodes/node-pull-model";
import type { Node, NodeSettings, Schemas } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import { makeResourceNode, makeResourceServer } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const PAGE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings";
const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
};
const NULLS = {
  disk_overallocation_percent: null,
  memory_overallocation_percent: null,
  reserved_shared_cores: null,
  memory_reserve_mib: null,
};
const MIRROR = { host: "mirror.lan.example", ports: [443, 8443] };
const RANGE = { host: "10.20.0.0/16", ports: [80] };
const HOST_RULE = /^This address is not allowed\. Enter a private address, a range or a DNS name/;
const PORTS_RULE = "Enter 1 to 16 ports from 1 to 65535, separated by commas.";

function serve(
  settings: Partial<NodeSettings> = {},
  answer?: () => ReturnType<typeof problem> | undefined,
  facts: Partial<Node> = {},
): Schemas["NodeSettingsUpdate"][] {
  const node: Node = makeResourceNode({ settings: { ...SETTINGS, ...settings }, ...facts });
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
      return answer?.() ?? json({ ...node, settings: { ...SETTINGS, ...settings, ...changed } });
    }),
  );
  return bodies;
}

const refused = (...pointers: string[]) =>
  problem("validation_failed", {
    errors: pointers.map((pointer) => ({ pointer, code: "validation_failed" })),
  });

const section = async () =>
  within(await screen.findByRole("region", { name: "Downloads from a URL" }));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("entries as a request (TASK-0692 AC-02)", () => {
  const entry = (key: number, host: string, ports: string): EntryDraft => ({ key, host, ports });

  // Task: TASK-0692 AC-02
  it("leaves the check of an entry to the panel and skips empty lines", () => {
    expect(
      pullRequest([
        entry(0, " 10.0.0.5 ", "443"),
        entry(3, "", " "),
        entry(4, "8.8.8.8", "80 443,99999"),
        entry(7, "nas.lan", ""),
      ]),
    ).toEqual({
      list: [
        { host: "10.0.0.5", ports: [443] },
        { host: "8.8.8.8", ports: [80, 443, 99_999] },
        { host: "nas.lan", ports: [] },
      ],
      keys: [0, 4, 7],
      errors: {},
    });
    for (const text of ["https", "80-90", "-1", "4.5"]) {
      expect(pullRequest([entry(2, "nas.lan", text)]).errors).toEqual({ 2: ["ports"] });
    }
  });

  // Task: TASK-0692 AC-02
  it("finds the entry of a refusal by its place in the request", () => {
    const at = "/pull_private_allowlist";
    expect(refusedEntries([`${at}/1/host`, `${at}/1/ports`, `${at}/0/ports`], [4, 9])).toEqual({
      9: ["host", "ports"],
      4: ["ports"],
    });
    expect(refusedEntries([`${at}/0`], [4])).toEqual({ 4: ["host", "ports"] });
    expect(refusedEntries([at], [4])).toBeUndefined();
    expect(refusedEntries([`${at}/2/host`], [4])).toBeUndefined();
    expect(refusedEntries(["/pull_plain_http"], [4])).toBeUndefined();
  });

  // Task: TASK-0692 AC-02
  it("shows the defaults of the contract for a node without values", () => {
    expect(pullDraftOf(undefined)).toEqual({ plain: "off", redirects: "5", entries: [] });
  });
});

describe("the form (TASK-0692 AC-02)", () => {
  // Task: TASK-0692 AC-02 (S-15)
  it("says beside the list whom it opens the network to, and saves only the changes", async () => {
    signIn();
    const bodies = serve({ pull_private_allowlist: [RANGE] });
    const { user } = renderApp(PAGE);
    const form = await section();
    const list = form.getByRole("group", { name: "Private addresses allowed for downloads" });
    expect(list).toHaveAccessibleDescription(
      expect.stringContaining(
        "This opens the node's own network: everyone who may download files from a URL on a server of this node reaches the addresses in the list and can find out which of them answer.",
      ),
    );
    expect(form.getByLabelText("Address or name of entry 1")).toHaveValue("10.20.0.0/16");
    const save = form.getByRole("button", { name: "Save downloads" });
    await user.click(save);
    expect(form.getByRole("status")).toHaveTextContent("Nothing to save: nothing was changed.");

    await user.click(form.getByRole("button", { name: "Add address" }));
    expect(form.getByLabelText("Address or name of entry 2")).toHaveFocus();
    await user.keyboard("mirror.lan.example");
    await user.tab();
    await user.keyboard("443 8443{Enter}");
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({ ...NULLS, pull_private_allowlist: [RANGE, MIRROR] });
    await waitFor(() =>
      expect(form.getByRole("status")).toHaveTextContent("The settings for downloads were saved."),
    );
    // The answer of the panel is what the page shows.
    expect(form.getByLabelText("Ports of entry 2")).toHaveValue("443, 8443");

    await user.selectOptions(
      form.getByLabelText("Downloads over http://"),
      "Only from the private addresses in the list",
    );
    const redirects = form.getByLabelText("Redirects per download");
    await user.clear(redirects);
    await user.type(redirects, "0{Enter}");
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]).toMatchObject({ pull_plain_http: "private", pull_max_redirects: 0 });
  });

  // Task: TASK-0771 AC-02
  // AC: SPEC-0014 AC-15
  it("warns beside each of the three settings, in German with the formal Sie", async () => {
    signIn();
    serve({ pull_private_allowlist: [RANGE] });
    renderApp(PAGE, { locale: "de" });
    const plain = await screen.findByLabelText("Downloads über http://");
    expect(plain).toHaveAccessibleDescription(
      expect.stringContaining("können andere auf dem Übertragungsweg eine Datei lesen"),
    );
    expect(screen.getByLabelText("Weiterleitungen pro Download")).toHaveAccessibleDescription(
      expect.stringContaining("Das Ziel jeder Weiterleitung wird wie die erste Adresse geprüft."),
    );
    const form = plain.closest("form") as HTMLFormElement;
    expect(form).toHaveTextContent("Damit öffnen Sie das eigene Netz des Knotens");
    expect(form).toHaveTextContent("Tragen Sie deshalb einzelne Adressen statt ganzer Bereiche");
    expect(form.textContent).not.toMatch(/\b(du|dein|deine|deinen|dich|dir)\b/i);
  });

  // Task: TASK-0692 AC-02
  it("removes entries with the keyboard, down to an empty list", async () => {
    signIn();
    const bodies = serve({ pull_private_allowlist: [RANGE, MIRROR] });
    const { user } = renderApp(PAGE);
    const form = await section();
    form.getByRole("button", { name: "Remove entry 1" }).focus();
    await user.keyboard("{Enter}");
    expect(form.getByLabelText("Address or name of entry 1")).toHaveValue("mirror.lan.example");
    expect(form.getByLabelText("Address or name of entry 1")).toHaveFocus();
    form.getByRole("button", { name: "Remove entry 1" }).focus();
    await user.keyboard(" ");
    expect(form.getByRole("button", { name: "Add address" })).toHaveFocus();
    await user.click(form.getByRole("button", { name: "Save downloads" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({ ...NULLS, pull_private_allowlist: [] });
  });

  // Task: TASK-0692 AC-02
  it("puts a refusal with the rule beside its entry and keeps the input", async () => {
    signIn();
    let answer: ReturnType<typeof problem> | undefined = refused(
      "/pull_private_allowlist/1/host",
      "/pull_private_allowlist/2/ports",
    );
    const bodies = serve(
      { pull_private_allowlist: [RANGE, { host: "8.8.8.8", ports: [443] }, MIRROR] },
      () => answer,
    );
    const { user } = renderApp(PAGE);
    const form = await section();
    await user.click(form.getByRole("button", { name: "Add address" })); // stays empty
    const host = form.getByLabelText("Address or name of entry 2");
    const ports = form.getByLabelText("Ports of entry 3");
    await user.clear(ports);
    await user.type(ports, "0{Enter}");
    await waitFor(() => expect(host).toBeInvalid());
    expect(bodies[0]?.pull_private_allowlist).toHaveLength(3);
    expect(host).toHaveFocus();
    expect(host).toHaveAccessibleDescription(HOST_RULE);
    expect(ports).toBeInvalid();
    expect(ports).toHaveValue("0");
    expect(ports).toHaveAccessibleDescription(PORTS_RULE);
    for (const label of ["Address or name of entry 1", "Ports of entry 2"]) {
      expect(form.getByLabelText(label)).toBeValid();
    }

    // The error goes with its entry, also when another one takes its place.
    await user.click(form.getByRole("button", { name: "Remove entry 2" }));
    expect(form.getByLabelText("Address or name of entry 2")).toBeValid();
    expect(form.getByLabelText("Ports of entry 2")).toBeInvalid();
    answer = undefined;
    await user.clear(form.getByLabelText("Ports of entry 2"));
    await user.type(form.getByLabelText("Ports of entry 2"), "443{Enter}");
    await waitFor(() => expect(bodies).toHaveLength(2));
    await waitFor(() => expect(form.getByLabelText("Ports of entry 2")).toBeValid());
    expect(form.queryByText(PORTS_RULE)).not.toBeInTheDocument();
  });

  // Task: TASK-0692 AC-02
  it("does not give a new entry the error of a removed one", async () => {
    signIn();
    serve({ pull_private_allowlist: [RANGE] });
    const { user } = renderApp(PAGE);
    const form = await section();
    await user.type(form.getByLabelText("Ports of entry 1"), "x{Enter}");
    expect(form.getByLabelText("Ports of entry 1")).toBeInvalid();
    await user.click(form.getByRole("button", { name: "Remove entry 1" }));
    await user.click(form.getByRole("button", { name: "Add address" }));
    expect(form.getByLabelText("Ports of entry 1")).toBeValid();
  });

  // Task: TASK-0692 AC-02
  it("sends nothing while a number is wrong", async () => {
    signIn();
    const bodies = serve();
    const { user } = renderApp(PAGE);
    const form = await section();
    const redirects = form.getByLabelText("Redirects per download");
    await user.clear(redirects);
    await user.type(redirects, "11{Enter}");
    expect(redirects).toHaveFocus();
    expect(redirects).toHaveAccessibleDescription(
      expect.stringContaining("Enter a whole number from 0 to 10."),
    );
    expect(bodies).toHaveLength(0);
  });

  // Task: TASK-0692 AC-02
  it("takes at most 32 entries", async () => {
    signIn();
    const entries = Array.from({ length: 31 }, (_, i) => ({
      host: `10.0.0.${i + 1}`,
      ports: [80],
    }));
    serve({ pull_private_allowlist: entries });
    const { user } = renderApp(PAGE);
    const form = await section();
    const add = form.getByRole("button", { name: "Add address" });
    await user.click(add);
    expect(form.getByLabelText("Address or name of entry 32")).toHaveFocus();
    expect(add).toBeDisabled();
  });
});

describe("values the node keeps or does not apply (TASK-0692)", () => {
  // Task: TASK-0692 AC-02
  it("shows a locked field read-only with the note and saves the others", async () => {
    signIn();
    const bodies = serve({ pull_private_allowlist: [RANGE] }, undefined, {
      remote_settings_disabled: false,
      remote_settings_locked_fields: ["pull_private_allowlist", "pull_plain_http"],
    });
    const { user } = renderApp(PAGE);
    const form = await section();
    const list = form.getByRole("list", { name: "Private addresses allowed for downloads" });
    expect(list).toHaveTextContent("10.20.0.0/16Ports 80");
    expect(list).toHaveAccessibleDescription(expect.stringContaining("Locked by the node's"));
    expect(form.queryByRole("button", { name: "Add address" })).not.toBeInTheDocument();
    const plain = form.getByLabelText("Downloads over http://");
    expect(plain).toBeDisabled();
    expect(plain).toHaveAccessibleDescription(expect.stringContaining("Locked by the node's"));
    const redirects = form.getByLabelText("Redirects per download");
    await user.clear(redirects);
    await user.type(redirects, "3{Enter}");
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({ ...NULLS, pull_max_redirects: 3 });
  });

  // Task: TASK-0692 AC-02, AC-03
  it.each([
    ["node_outdated", "Not applied: the node's daemon is too old for this setting."],
    ["feature_unavailable", "Not applied: the node's daemon does not support this setting."],
  ] as const)("names a value the node does not apply (%s)", async (reason, text) => {
    signIn();
    serve({
      pull_private_allowlist: [MIRROR],
      pull_plain_http: "all",
      unapplied_fields: [
        { field: "pull_private_allowlist", reason },
        { field: "pull_plain_http", reason },
      ],
    });
    renderApp(PAGE);
    const form = await section();
    for (const control of [
      form.getByRole("group", { name: "Private addresses allowed for downloads" }),
      form.getByLabelText("Downloads over http://"),
    ]) {
      expect(control).toHaveAccessibleDescription(expect.stringContaining(text));
    }
    expect(form.getAllByText(text)).toHaveLength(2);
  });

  // Task: TASK-0692 AC-03
  it("says that an older node does not apply the values, and that nothing was saved", async () => {
    signIn();
    serve({}, () => problem("feature_unavailable"));
    const { user } = renderApp(PAGE);
    const form = await section();
    expect(
      form.getByText(/The node applies these settings from daemon protocol version 1\.13\./),
    ).toBeVisible();
    await user.selectOptions(form.getByLabelText("Downloads over http://"), "Allowed");
    await user.click(form.getByRole("button", { name: "Save downloads" }));
    expect(await form.findByRole("alert")).toHaveTextContent(
      "The node's daemon cannot apply these settings yet. Update the node and try again; nothing was saved.",
    );
    expect(form.getByLabelText("Downloads over http://")).toHaveValue("all");
  });

  // Task: TASK-0692 AC-02 (S-01)
  it("is read-only without the permission to change the node", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, scope) =>
      permission === "admin.nodes.manage" ? false : real(user, permission, scope),
    );
    signIn();
    serve({ pull_private_allowlist: [MIRROR] });
    renderApp(PAGE);
    const form = await section();
    expect(form.getByRole("list")).toHaveTextContent("mirror.lan.examplePorts 443, 8443");
    expect(form.getByLabelText("Downloads over http://")).toBeDisabled();
    expect(form.getByLabelText("Redirects per download")).toHaveAttribute("readonly");
    expect(form.queryByRole("button")).not.toBeInTheDocument();
  });
});
