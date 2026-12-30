// TASK-0704: the name and the address of a node. The panel asks a new address
// before it is saved, every answer but a clean one needs a second confirmation,
// a refusal of the panel lands at its field, and only a root admin gets the
// field of the address.
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  addressVerdict,
  isNodeName,
  isNodeUrl,
  sameNodeUrl,
} from "@/features/nodes/node-identity-model";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Node, Schemas } from "@/lib/api";
import { makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const reloadPage = vi.hoisted(() => vi.fn());
vi.mock("@/lib/reload-page", () => ({ reloadPage }));

type Check = Schemas["NodeAddressCheck"];

const PAGE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings";
const OLD = "https://node-1.example.com:8443";
const NEW = "https://fsn-1.example.net:8443";
const scope = { all: true, node_ids: [] };
const READER: AdminGrants["grants"] = [{ permission: "admin.nodes.read", scope }];
const MANAGER: AdminGrants["grants"] = [...READER, { permission: "admin.nodes.manage", scope }];
const ONLY_ROOT = /Only a root admin can change the address/;

const certificate = (more: Partial<Schemas["NodeAddressCertificate"]> = {}) => ({
  names_host: true,
  self_signed: false,
  trusted: true,
  valid_from: "2020-01-01T00:00:00Z",
  expires_at: "2099-01-01T00:00:00Z",
  ...more,
});
const FINE: Check = { result: "node", certificate: certificate() };

afterEach(() => vi.clearAllMocks());

/**
 * Serves the node; `check` and `refuse` answer one request each time they are
 * asked. A test that holds `stored` can change the node like somebody else.
 */
function serve({
  check = () => json(FINE),
  refuse,
  stored = { node: makeResourceNode() },
}: {
  check?: () => ReturnType<typeof problem> | ReturnType<typeof json<Check>>;
  refuse?: () => ReturnType<typeof problem> | undefined;
  stored?: { node: Node };
} = {}) {
  const calls: { checks: string[]; saves: Schemas["NodeIdentityUpdate"][] } = {
    checks: [],
    saves: [],
  };
  serveAdminServers([]);
  network.use(
    onGet("/api/application/nodes/{node_id}", () => json(stored.node)),
    onPost("/api/application/nodes/{node_id}/identity/check", async ({ request }) => {
      calls.checks.push((await request.json()).public_url);
      return check() as ReturnType<typeof json<Check>>;
    }),
    onPatch("/api/application/nodes/{node_id}/identity", async ({ request }) => {
      const body = await request.json();
      calls.saves.push(body);
      const refusal = refuse?.();
      if (refusal !== undefined) return refusal;
      stored.node = { ...stored.node, ...body };
      return json(stored.node);
    }),
  );
  return calls;
}

const row = async () =>
  waitFor(() => {
    const found = document.querySelector<HTMLElement>("[data-node-identity]");
    if (found === null) throw new Error("no row");
    return found;
  });

async function open() {
  const { user, queryClient } = renderApp(PAGE);
  await user.click(within(await row()).getByRole("button", { name: /^Change name/ }));
  const dialog = await screen.findByRole("dialog");
  const field = (name: string) => within(dialog).getByRole("textbox", { name });
  return {
    user,
    queryClient,
    dialog,
    field,
    fill: async (name: string, text: string) => {
      await user.clear(field(name));
      if (text !== "") await user.type(field(name), text);
    },
    press: (name: string) => user.click(within(dialog).getByRole("button", { name })),
    warning: () => dialog.querySelector<HTMLElement>("[data-address-verdict]"),
  };
}

describe("the rules in the browser (TASK-0704)", () => {
  // Task: TASK-0704 AC-01
  it("knows a name, an address and the same address in another spelling", () => {
    expect([isNodeName("n"), isNodeName("ü".repeat(64))]).toEqual([true, true]);
    expect([isNodeName(""), isNodeName("n".repeat(65))]).toEqual([false, false]);
    expect([isNodeUrl(OLD), isNodeUrl("node-1:8443"), isNodeUrl("https://a b")]).toEqual([
      true,
      false,
      false,
    ]);
    expect(sameNodeUrl(OLD, "https://NODE-1.example.com:8443/")).toBe(true);
    expect(sameNodeUrl(OLD, "https://node-1.example.com:9443")).toBe(false);
  });

  // Task: TASK-0704 AC-03
  it("calls only a valid certificate of the node itself fine", () => {
    const now = Date.parse("2027-01-01T00:00:00Z");
    const node = (more: Parameters<typeof certificate>[0]): Check => ({
      result: "node",
      certificate: certificate(more),
    });
    expect(addressVerdict(node({ self_signed: true }), now)).toBe("fine");
    expect(addressVerdict(node({ names_host: false }), now)).toBe("other_name");
    expect(addressVerdict(node({ trusted: false }), now)).toBe("fine");
    expect(addressVerdict(node({ expires_at: "2027-01-01T00:00:00Z" }), now)).toBe("expired");
    expect(addressVerdict(node({ valid_from: "2027-01-01T00:00:00Z" }), now)).toBe("fine");
    expect(addressVerdict(node({ valid_from: "2027-01-01T00:00:01Z" }), now)).toBe("not_yet_valid");
    for (const result of ["other_certificate", "unreachable", "blocked", "unknown_key"] as const) {
      expect(addressVerdict({ result }, now)).toBe(result);
    }
  });
});

describe("the name (TASK-0704)", () => {
  // Task: TASK-0704 AC-01
  it("is saved alone, without asking the address", async () => {
    signIn();
    const calls = serve();
    const { user, field, fill, dialog } = await open();
    expect(field("Name")).toHaveFocus();
    await fill("Name", "  Falkenstein 1 ");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(calls).toEqual({ checks: [], saves: [{ name: "Falkenstein 1" }] });
    const shown = within(await row());
    expect(shown.getByRole("status")).toHaveTextContent("The name was changed.");
    expect(shown.getByText("Falkenstein 1")).toBeInTheDocument();
    expect(shown.getByRole("button", { name: "Change name and address…" })).toHaveFocus();
  });

  // Task: TASK-0704 AC-01
  it("shows a taken name at its field and keeps the dialog", async () => {
    signIn();
    const calls = serve({
      refuse: () => problem("conflict", { errors: [{ pointer: "/name", code: "conflict" }] }),
    });
    const { fill, press, field } = await open();
    await fill("Name", "");
    await press("Save");
    expect(field("Name")).toHaveAccessibleDescription("Enter a name with 1 to 64 characters.");
    expect(calls.saves).toEqual([]);
    await fill("Name", "node-2");
    await press("Save");
    await waitFor(() =>
      expect(field("Name")).toHaveAccessibleDescription("A node with this name already exists."),
    );
    expect(field("Name")).toHaveFocus();
    expect(field("Address")).not.toHaveAttribute("aria-invalid", "true");
  });

  // Task: TASK-0704 AC-01
  it("sends nothing when nothing was changed", async () => {
    signIn();
    const calls = serve();
    const { fill, press, dialog } = await open();
    await fill("Address", `${OLD.toUpperCase().replace("HTTPS", "https")}/`);
    await press("Save");
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(calls).toEqual({ checks: [], saves: [] });
  });
});

describe("a change by somebody else while the dialog is open (TASK-0704)", () => {
  // Task: TASK-0704 AC-01
  it.each<[string, Partial<Node>, string, string, Schemas["NodeIdentityUpdate"]]>([
    ["an address", { public_url: "https://fsn-9.example.net" }, "Name", "fsn-1", { name: "fsn-1" }],
    ["a name", { name: "fsn-9" }, "Address", NEW, { public_url: NEW }],
  ])("is not taken back: %s", async (_, change, name, text, saved) => {
    signIn();
    const stored = { node: makeResourceNode() };
    const calls = serve({ stored });
    const { fill, user, queryClient } = await open();
    stored.node = { ...stored.node, ...change };
    await act(() => queryClient.invalidateQueries());
    const changed = Object.values(change).join();
    await waitFor(async () => expect(await row()).toHaveTextContent(changed));
    await fill(name, text);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(calls.saves).toEqual([saved]));
    await waitFor(async () => expect(await row()).toHaveTextContent(changed));
  });
});

describe("the address (TASK-0704)", () => {
  // Task: TASK-0704 AC-03
  it("is saved at once when the node answers there, and asks for a reload", async () => {
    signIn();
    const calls = serve({
      check: () => json<Check>({ result: "node", certificate: certificate({ self_signed: true }) }),
    });
    const { fill, press, dialog, user } = await open();
    await fill("Address", NEW);
    await press("Check and save");
    const title = await within(dialog).findByRole("heading", { name: "The address was changed" });
    await waitFor(() => expect(title).toHaveFocus());
    expect(calls).toEqual({ checks: [NEW], saves: [{ public_url: NEW }] });
    expect(dialog).toHaveTextContent("Browsers now go to fsn-1.example.net:8443.");
    expect(dialog).toHaveTextContent("The certificate is self-signed");
    expect(reloadPage).not.toHaveBeenCalled();
    await press("Reload the page");
    expect(reloadPage).toHaveBeenCalledTimes(1);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(await row()).toHaveTextContent(NEW);
  });

  // Task: TASK-0704 AC-03
  it.each<[string, Check, string]>([
    ["other_name", { result: "node", certificate: certificate({ names_host: false }) }, "does not"],
    [
      "expired",
      { result: "node", certificate: certificate({ expires_at: "2020-01-01T00:00:00Z" }) },
      "renew its certificate",
    ],
    [
      "not_yet_valid",
      { result: "node", certificate: certificate({ valid_from: "2098-01-01T00:00:00Z" }) },
      "until its certificate is valid",
    ],
    ["other_certificate", { result: "other_certificate" }, "another machine answers"],
    ["unreachable", { result: "unreachable" }, "Nothing answered at fsn-1.example.net:8443"],
    ["blocked", { result: "blocked" }, "never connects to its own machine"],
    ["unknown_key", { result: "unknown_key" }, "reports its certificate when it connects"],
  ])("needs a second confirmation for the answer %s", async (verdict, answer, text) => {
    signIn();
    const calls = serve({ check: () => json(answer) });
    const { fill, press, warning, user, dialog } = await open();
    await fill("Address", NEW);
    await press("Check and save");
    await waitFor(() => expect(warning()).toHaveAttribute("data-address-verdict", verdict));
    expect(warning()).toHaveTextContent(text);
    // A second Enter must not confirm what nobody has read.
    expect(warning()).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(calls.saves).toEqual([]);
    await press("Save anyway");
    await within(dialog).findByRole("heading", { name: "The address was changed" });
    expect(calls).toEqual({ checks: [NEW], saves: [{ public_url: NEW }] });
  });

  // Task: TASK-0704 AC-03
  it.each<[string, Partial<Schemas["NodeAddressCertificate"]>, RegExp | undefined]>([
    ["self-signed", { self_signed: true, trusted: false }, /The certificate is self-signed/],
    ["by an unknown authority", { trusted: false }, /An authority the panel does not know/],
    ["by a known authority", {}, undefined],
  ])("says what browsers ask after the change: a certificate %s", async (_, more, note) => {
    signIn();
    serve({ check: () => json<Check>({ result: "node", certificate: certificate(more) }) });
    const { fill, press, dialog } = await open();
    await fill("Address", NEW);
    await press("Check and save");
    await within(dialog).findByRole("heading", { name: "The address was changed" });
    if (note !== undefined) expect(dialog).toHaveTextContent(note);
    else expect(dialog).not.toHaveTextContent(/certificate/);
  });

  // Task: TASK-0704 AC-03
  it("warns about an IPv6 address, which browsers refuse, and still saves it", async () => {
    signIn();
    const literal = "https://[2001:db8::5]:8443";
    const calls = serve({
      check: () =>
        json<Check>({
          result: "node",
          certificate: certificate({ names_host: false, self_signed: true }),
        }),
    });
    const { fill, field, user, press, warning, dialog } = await open();
    // What the check of another address said does not count for this one.
    await fill("Address", "https://wrong.example.net");
    await press("Check and save");
    await waitFor(() => expect(warning()).toHaveAttribute("data-address-verdict", "other_name"));
    await user.clear(field("Address"));
    await user.click(field("Address"));
    await user.paste(literal);
    await press("Check and save");
    await waitFor(() => expect(warning()).toHaveAttribute("data-address-verdict", "ipv6_literal"));
    expect(warning()).toHaveFocus();
    expect(warning()).toHaveTextContent("[2001:db8::5]:8443");
    expect(calls.saves).toEqual([]);
    await press("Save anyway");
    await within(dialog).findByRole("heading", { name: "The address was changed" });
    expect(calls.saves).toEqual([{ public_url: literal }]);
    expect(dialog).toHaveTextContent("Browsers do not connect to [2001:db8::5]:8443");
    expect(dialog).not.toHaveTextContent("self-signed");
    // A reload would change nothing.
    expect(within(dialog).queryByRole("button", { name: "Reload the page" })).toBeNull();
  });

  // Task: TASK-0704 AC-03
  it("checks again when the address is edited after the warning", async () => {
    signIn();
    const answers: Check[] = [{ result: "other_certificate" }, FINE];
    const calls = serve({ check: () => json(answers.shift() ?? FINE) });
    const { fill, press, warning, dialog } = await open();
    await fill("Address", "https://wrong.example.net");
    await press("Check and save");
    await waitFor(() => expect(warning()).toBeVisible());
    await fill("Address", NEW);
    expect(warning()).toBeNull();
    await press("Check and save");
    await within(dialog).findByRole("heading", { name: "The address was changed" });
    expect(calls).toEqual({
      checks: ["https://wrong.example.net", NEW],
      saves: [{ public_url: NEW }],
    });
  });

  // Task: TASK-0704 AC-01
  it("shows an address in use and a refused address at its field", async () => {
    signIn();
    const refusals = [
      problem("conflict", { errors: [{ pointer: "/public_url", code: "conflict" }] }),
      problem("validation_failed", {
        errors: [{ pointer: "/public_url", code: "validation_failed" }],
      }),
    ];
    const calls = serve({ refuse: () => refusals.shift() });
    const { fill, press, field } = await open();
    await fill("Address", "node-2.example.com");
    await press("Check and save");
    expect(field("Address")).toHaveAccessibleDescription(/Enter the node's address, for example/);
    expect(calls.checks).toEqual([]);
    await fill("Address", NEW);
    await press("Check and save");
    await waitFor(() =>
      expect(field("Address")).toHaveAccessibleDescription(
        /Another node already has this address\.$/,
      ),
    );
    expect(field("Address")).toHaveFocus();
    await press("Check and save");
    await waitFor(() =>
      expect(field("Address")).toHaveAccessibleDescription(/Enter an https address of at most 255/),
    );
  });

  // Task: TASK-0704 AC-03
  it("says when there were too many checks and saves nothing", async () => {
    signIn();
    const calls = serve({
      check: () => problem("rate_limited", { retryAfterSeconds: 40 }),
    });
    const { fill, press, dialog } = await open();
    await fill("Address", NEW);
    await press("Check and save");
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "Too many requests. Try again in 40 seconds.",
    );
    expect(calls.saves).toEqual([]);
  });

  // Task: TASK-0704 AC-02
  it("asks for sudo in between and keeps what was typed", async () => {
    signIn();
    let confirmed = false;
    const calls = serve({
      check: () => (confirmed ? json(FINE) : problem("sudo_required")),
    });
    network.use(
      onPost("/api/client/auth/sudo", () => {
        confirmed = true;
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
    );
    const { fill, press, user } = await open();
    await fill("Name", "fsn-1");
    await fill("Address", NEW);
    await press("Check and save");
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(sudo).findByLabelText("Password", { selector: "input[type=password]" }),
      "example-password",
    );
    await user.click(within(sudo).getByRole("button", { name: "Confirm" }));
    await screen.findByRole("heading", { name: "The address was changed" });
    expect(calls).toEqual({ checks: [NEW, NEW], saves: [{ name: "fsn-1", public_url: NEW }] });
  });

  // Task: TASK-0704 AC-02
  it("can be opened again after sudo was cancelled", async () => {
    signIn();
    const calls = serve({ check: () => problem("sudo_required") });
    const { fill, press, user } = await open();
    await fill("Address", NEW);
    await press("Check and save");
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.click(within(sudo).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(calls.saves).toEqual([]);
    await user.click(within(await row()).getByRole("button", { name: /^Change name/ }));
    const again = await screen.findByRole("dialog", { name: "Change name and address" });
    expect(within(again).getByRole("textbox", { name: "Address" })).toHaveValue(OLD);
  });
});

describe("who may change what (TASK-0704)", () => {
  // Task: TASK-0704 AC-02
  it("gives a node manager the name and shows the address with the reason", async () => {
    signIn(makeUser({ root_admin: false }), MANAGER);
    const calls = serve();
    const { fill, press, dialog } = await open();
    expect(within(await row()).getByText(ONLY_ROOT)).toBeInTheDocument();
    expect(await row()).toHaveTextContent(OLD);
    expect(within(dialog).getAllByRole("textbox")).toHaveLength(1);
    await fill("Name", "fsn-1");
    await press("Save");
    await waitFor(() => expect(calls.saves).toEqual([{ name: "fsn-1" }]));
  });

  // Task: TASK-0704 AC-02
  it("offers a reader no change", async () => {
    signIn(makeUser({ root_admin: false }), READER);
    serve();
    renderApp(PAGE);
    const shown = within(await row());
    expect(shown.getByText("node-1")).toBeInTheDocument();
    expect(shown.queryByRole("button")).toBeNull();
    expect(shown.queryByText(ONLY_ROOT)).toBeNull();
  });
});
