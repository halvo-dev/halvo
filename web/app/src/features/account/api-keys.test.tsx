// SPEC-0009 AC-15, T-B07 (TASK-0088): account and application API keys.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { NOT_SHOWN_YET } from "@/features/admin-settings/settings-groups";
import type { Schemas } from "@/lib/api";
import { formatListTime } from "@/lib/format";
import { makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, serveAuthState, serveSudo } from "@/test/auth";
import { deferred } from "@/test/deferred";
import { server } from "@/test/msw";

const SECRET = `halvo_k_${"a".repeat(32)}_bcdefgh`;

function key(overrides: Partial<Schemas["ApiKey"]> = {}): Schemas["ApiKey"] {
  return {
    id: "key_01jd0000000000000000000001",
    kind: "account",
    prefix: "abcdefgh",
    description: "Deploy-Skript",
    allowed_ips: [],
    expires_at: null,
    last_used_at: null,
    last_used_ip: null,
    created_at: "2026-11-01T12:00:00Z",
    ...overrides,
  };
}

describe("account API keys (D16, D56, D72)", () => {
  // AC: SPEC-0009 AC-15
  it("creates a key after sudo and shows it once, never in the cache or storage", async () => {
    signIn();
    serveAuthState(makeAuthState());
    let keys: Schemas["ApiKey"][] = [];
    let attempts = 0;
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account/api-keys", () => json({ data: keys, next_cursor: null })),
      onGet("/api/client/account/mfa", () =>
        json({
          factors: [],
          passkeys: 0,
          recovery_codes_remaining: 0,
          required: false,
          email_verified: true,
        }),
      ),
      onGet("/api/client/account/identities", () => json({ data: [] })),
      onPost("/api/client/auth/sudo", () => {
        serveSudo();
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
      onPost("/api/client/account/api-keys", async ({ request }) => {
        attempts += 1;
        if (attempts === 1) return problem("sudo_required");
        const body = await request.json();
        bodies.push(body);
        const created = key({ description: body.description, allowed_ips: body.allowed_ips ?? [] });
        keys = [created];
        return json({ ...created, key: SECRET }, 201);
      }),
    );
    const { user, queryClient } = renderApp("/account/api-keys");
    expect(await screen.findByText("There are no API keys yet.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "New API key" }));
    expect(screen.getByRole("heading", { name: "New API key" })).toHaveFocus();
    await user.type(screen.getByLabelText("Description"), "CI-Pipeline");
    await user.type(
      screen.getByLabelText("Allowed addresses (optional)"),
      "203.0.113.7\nnot-an-ip",
    );
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(screen.getByText("“not-an-ip” is not an IP address or range.")).toBeInTheDocument();
    await user.clear(screen.getByLabelText("Allowed addresses (optional)"));
    await user.type(screen.getByLabelText("Allowed addresses (optional)"), "203.0.113.7");
    await user.click(screen.getByRole("button", { name: "Create key" }));

    // The panel asks for sudo; the dialog confirms and the creation is sent once more.
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
      "pw",
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    const field = await screen.findByLabelText("API key “CI-Pipeline”");
    expect(field).toHaveValue(SECRET);
    expect(bodies).toHaveLength(1);
    expect(bodies[0]).toMatchObject({ description: "CI-Pipeline", allowed_ips: ["203.0.113.7"] });
    expect(bodies[0]).not.toHaveProperty("scopes");
    expect(serializedQueryCache(queryClient)).not.toContain(SECRET);
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      SECRET,
    );
    expect(await screen.findByText("halvo_k_abcdefgh…")).toBeInTheDocument();
    screen.getByRole("button", { name: "I have stored the key" }).focus();
    await user.keyboard("{Enter}");
    expect(screen.queryByDisplayValue(SECRET)).not.toBeInTheDocument();
    // WCAG 2.4.3: the focus goes back to the button that opened the form, not to the page.
    await waitFor(() => expect(screen.getByRole("button", { name: "New API key" })).toHaveFocus());
  });

  // AC: SPEC-0009 AC-15
  // The panel moves the focus to its heading one frame
  // after it appears (past a closing dialog's focus return), but never away
  // from a control in the panel that was focused before that frame: on a
  // loaded machine the frame can come after the "I have stored the key"
  // button already has the focus, and Enter then did nothing.
  it("moves the focus to the new key's heading without taking it from the panel", async () => {
    signIn();
    serveSudo();
    server.use(
      onGet("/api/client/account/api-keys", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/account/api-keys", async ({ request }) => {
        const body = await request.json();
        return json({ ...key({ description: body.description }), key: SECRET }, 201);
      }),
    );
    // Frames run only when the test says so.
    const frames: FrameRequestCallback[] = [];
    const runFrames = () => {
      for (const frame of frames.splice(0)) frame(performance.now());
    };
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    await user.type(screen.getByLabelText("Description"), "CI-Pipeline");
    const raf = vi.spyOn(window, "requestAnimationFrame").mockImplementation((frame) => {
      frames.push(frame);
      return frames.length;
    });
    try {
      // Nothing in the panel has the focus when the frame comes: the heading takes it.
      await user.click(screen.getByRole("button", { name: "Create key" }));
      expect(await screen.findByLabelText("API key “CI-Pipeline”")).toHaveValue(SECRET);
      runFrames();
      expect(screen.getByRole("heading", { name: "Your new API key" })).toHaveFocus();
      await user.click(screen.getByRole("button", { name: "I have stored the key" }));
      expect(screen.queryByDisplayValue(SECRET)).not.toBeInTheDocument();
      runFrames();
      expect(screen.getByRole("button", { name: "New API key" })).toHaveFocus();

      // The button already has the focus when the frame comes: it keeps it, and Enter works.
      await user.click(screen.getByRole("button", { name: "New API key" }));
      await user.type(screen.getByLabelText("Description"), "CI-Pipeline");
      await user.click(screen.getByRole("button", { name: "Create key" }));
      expect(await screen.findByLabelText("API key “CI-Pipeline”")).toHaveValue(SECRET);
      const done = screen.getByRole("button", { name: "I have stored the key" });
      done.focus();
      runFrames();
      expect(done).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(screen.queryByDisplayValue(SECRET)).not.toBeInTheDocument();
    } finally {
      raf.mockRestore();
    }
  });

  // AC: SPEC-0009 AC-15
  // WCAG 2.4.3: the first key is dismissed while the list
  // still shows its empty state; when the list arrives, "New API key" moves
  // from the empty state to the header, and the focus follows it.
  it("keeps the focus on New API key when the list arrives after the dismissal", async () => {
    signIn();
    serveSudo();
    let release = () => {};
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    let lists = 0;
    server.use(
      onGet("/api/client/account/api-keys", async () => {
        lists += 1;
        if (lists === 1) return json({ data: [], next_cursor: null });
        await held;
        return json({ data: [key({ description: "CI-Pipeline" })], next_cursor: null });
      }),
      onPost("/api/client/account/api-keys", async ({ request }) => {
        const body = await request.json();
        return json({ ...key({ description: body.description }), key: SECRET }, 201);
      }),
    );
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    await user.type(screen.getByLabelText("Description"), "CI-Pipeline");
    await user.click(screen.getByRole("button", { name: "Create key" }));
    screen.getByRole("button", { name: "I have stored the key" }).focus();
    await user.keyboard("{Enter}");
    // The list request is still held: the empty state's button takes the focus.
    await waitFor(() => expect(screen.getByRole("button", { name: "New API key" })).toHaveFocus());
    expect(screen.getByText("There are no API keys yet.")).toBeInTheDocument();
    release();
    expect(await screen.findByText("halvo_k_abcdefgh…")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "New API key" })).toHaveFocus());
  });

  // AC: SPEC-0009 AC-15
  it("limits a key to chosen server permissions", async () => {
    signIn();
    serveSudo();
    const bodies: Schemas["ApiKeyCreate"][] = [];
    server.use(
      onGet("/api/client/account/api-keys", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/account/api-keys", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json({ ...key({ scopes: body.scopes ?? [] }), key: SECRET }, 201);
      }),
    );
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    await user.type(screen.getByLabelText("Description"), "Nur Konsole");
    await user.click(screen.getByLabelText("Only the permissions chosen below"));
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(screen.getByText("Choose at least one permission.")).toBeInTheDocument();
    await user.click(screen.getByLabelText("Send console commands."));
    await user.selectOptions(screen.getByLabelText("Expires"), "never");
    await user.click(screen.getByRole("button", { name: "Create key" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      description: "Nur Konsole",
      allowed_ips: [],
      expires_at: null,
      scopes: ["server.console.command"],
    });
  });

  // AC: SPEC-0009 AC-15
  it("deletes a key with the revocation warning and shows the empty, loading and error states", async () => {
    signIn();
    serveSudo();
    let keys = [key()];
    server.use(
      onGet("/api/client/account/api-keys", () => json({ data: keys, next_cursor: null })),
      onDelete("/api/client/account/api-keys/{key_id}", () => {
        keys = [];
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "Delete API key Deploy-Skript" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Scripts that use the key stop working at once.");
    await user.click(within(dialog).getByRole("button", { name: "Delete key" }));
    expect(await screen.findByText("The API key “Deploy-Skript” was deleted.")).toBeInTheDocument();
    expect(await screen.findByText("There are no API keys yet.")).toBeInTheDocument();
  });

  // TASK-0296 AC-01 (P-04): the table shows scope, addresses, use and expiry at a glance.
  it("lists keys in a table with scope popover, last use and expiry marks", async () => {
    signIn();
    const now = Date.now();
    const lastUsed = new Date(now - 3 * 3_600_000).toISOString();
    server.use(
      onGet("/api/client/account/api-keys", () =>
        json({
          data: [
            key(),
            key({
              id: "key_01jd0000000000000000000002",
              prefix: "qrstuvwx",
              description: "Monitoring",
              scopes: ["server.console.command", "server.details.read"],
              allowed_ips: ["192.0.2.10", "192.0.2.11", "2001:db8::/48"],
              expires_at: new Date(now + 5 * 86_400_000).toISOString(),
              last_used_at: lastUsed,
              last_used_ip: "192.0.2.10",
            }),
            key({
              id: "key_01jd0000000000000000000003",
              prefix: "zzzzzzzz",
              description: "Alt",
              expires_at: new Date(now - 86_400_000).toISOString(),
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    server.use(
      onGet("/api/application/dashboard", () =>
        json({
          panel_version: "1.0.0",
          help_links: [
            { label_key: "dashboard.help.documentation", url: "https://docs.example.com/halvo" },
          ],
        }),
      ),
    );
    const { user } = renderApp("/account/api-keys");
    const table = await screen.findByRole("table", { name: "API keys" });
    const rows = within(table).getAllByRole("row");
    // Head row plus three keys; each key's name is its row header.
    expect(rows).toHaveLength(4);
    const deploy = within(table)
      .getByRole("rowheader", { name: /^Deploy-Skript/ })
      .closest("tr");
    const monitoring = within(table)
      .getByRole("rowheader", { name: /^Monitoring/ })
      .closest("tr");
    const old = within(table).getByRole("rowheader", { name: /^Alt/ }).closest("tr");
    if (deploy === null || monitoring === null || old === null) throw new Error("rows missing");
    expect(deploy).toHaveTextContent("halvo_k_abcdefgh…");
    expect(deploy).toHaveTextContent("All server permissions");
    expect(deploy).toHaveTextContent("Any address");
    expect(deploy).toHaveTextContent("Never");
    // The clock time is in the row itself, not only in a tooltip.
    expect(monitoring).toHaveTextContent(formatListTime(lastUsed, "en", now));
    expect(formatListTime(lastUsed, "en", now)).toMatch(/^(today|yesterday) \d{2}:\d{2} [AP]M$/);
    expect(monitoring).toHaveTextContent("192.0.2.10");
    expect(monitoring).toHaveTextContent("in 5 days");
    expect(old).toHaveTextContent("Expired");

    // The scope summary opens the list of permissions; Escape closes it.
    await user.click(within(monitoring).getByRole("button", { name: "2 permissions" }));
    const scopes = await screen.findByRole("dialog", { name: "Permissions of “Monitoring”" });
    expect(scopes).toHaveTextContent("Send console commands.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(scopes).not.toBeInTheDocument());
    await user.click(within(monitoring).getByRole("button", { name: "3 addresses" }));
    expect(
      await screen.findByRole("dialog", { name: "Allowed addresses of “Monitoring”" }),
    ).toHaveTextContent("2001:db8::/48");

    // The rail shows how to send the key to this panel.
    const rail = screen.getByRole("complementary", { name: "How to use the key" });
    expect(rail).toHaveTextContent(`${window.location.origin}/api/client/servers`);
    expect(rail).toHaveTextContent("Authorization: Bearer halvo_k_…");
    expect(await within(rail).findByRole("link", { name: /Documentation/ })).toHaveAttribute(
      "href",
      "https://docs.example.com/halvo",
    );
  });

  // AC: SPEC-0009 AC-15
  it("shows a failed list with a retry", async () => {
    signIn();
    server.use(onGet("/api/client/account/api-keys", () => problem("internal")));
    renderApp("/account/api-keys");
    expect(await screen.findByText("The API keys could not be loaded")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});

describe("application API keys (D17, D24)", () => {
  // AC: SPEC-0009 AC-15
  it("requires admin scopes", async () => {
    signIn();
    serveSudo();
    const bodies: Schemas["ApiKeyCreate"][] = [];
    server.use(
      onGet("/api/application/api-keys", () => json({ data: [], next_cursor: null })),
      onPost("/api/application/api-keys", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json(
          {
            ...key({ kind: "application", scopes: body.scopes ?? [] }),
            key: `halvo_a_${"b".repeat(32)}_cdefghi`,
          },
          201,
        );
      }),
    );
    const { user } = renderApp("/admin/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    expect(screen.queryByLabelText("All of my server permissions")).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Description"), "Abrechnung");
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(screen.getByText("Choose at least one permission.")).toBeInTheDocument();
    const scope = screen.getAllByRole("checkbox")[0];
    if (scope === undefined) throw new Error("no scope checkbox");
    await user.click(scope);
    await user.click(screen.getByRole("button", { name: "Create key" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.scopes?.[0]).toMatch(/^admin\./);
  });

  // AC: SPEC-0009 AC-15
  it("is hidden for users without the permission", async () => {
    signIn(makeUser({ root_admin: false }));
    renderApp("/admin/api-keys");
    expect(
      await screen.findByText("You do not have permission to see application API keys."),
    ).toBeInTheDocument();
  });
});

it("keeps the create form open against Cancel while the request runs", async () => {
  signIn();
  serveSudo();
  const finished = deferred();
  server.use(
    onGet("/api/client/account/api-keys", () => json({ data: [], next_cursor: null })),
    onPost("/api/client/account/api-keys", async () => {
      await finished.promise;
      return problem("internal");
    }),
  );
  try {
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    await user.type(screen.getByLabelText("Description"), "CI");
    await user.click(screen.getByRole("button", { name: "Create key" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    finished.resolve();
    expect(await screen.findByRole("alert")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("heading", { name: "New API key" })).not.toBeInTheDocument();
  } finally {
    finished.resolve();
  }
});

it("names the identifier in the confirmation, for keys with the same description", async () => {
  signIn();
  serveSudo();
  const keys = [key(), key({ id: "key_01jd0000000000000000000002", prefix: "zyxwvuts" })];
  server.use(onGet("/api/client/account/api-keys", () => json({ data: keys, next_cursor: null })));
  const { user } = renderApp("/account/api-keys");
  const buttons = await screen.findAllByRole("button", { name: "Delete API key Deploy-Skript" });
  await user.click(buttons[1] as HTMLElement);
  expect(await screen.findByRole("alertdialog")).toHaveTextContent("halvo_k_zyxwvuts…");
});

describe("keys in the format of another panel (SPEC-0016 D5 to D7)", () => {
  const hidden = [...NOT_SHOWN_YET];
  beforeEach(() => {
    NOT_SHOWN_YET.splice(0, NOT_SHOWN_YET.length, ...hidden.filter((key) => key !== "compat."));
  });
  afterEach(() => {
    NOT_SHOWN_YET.splice(0, NOT_SHOWN_YET.length, ...hidden);
  });

  /** Serves the list and the creation; the key comes back with the parts of its format. */
  function serveKeys(kind: "account" | "application", refusal?: () => Response) {
    const bodies: Schemas["ApiKeyCreate"][] = [];
    const parts = {
      halvo: { identifier: "halvo_k_abcdefgh", key: SECRET },
      pterodactyl: { identifier: "ptlc_AbCdEf01234", key: `ptlc_AbCdEf01234${"x".repeat(32)}` },
      pelican: { identifier: "papp_AbCdEf01234", key: `papp_AbCdEf01234${"y".repeat(32)}` },
    } as const;
    const create = async (body: Schemas["ApiKeyCreate"]) => {
      bodies.push(body);
      const refused = refusal?.();
      if (refused !== undefined) return refused;
      const { key: secret, identifier } = parts[body.format ?? "halvo"];
      return json(
        {
          ...key({
            kind,
            format: body.format ?? "halvo",
            identifier,
            description: body.description,
            ...(body.scopes !== undefined ? { scopes: body.scopes } : {}),
          }),
          key: secret,
        },
        201,
      );
    };
    server.use(
      onGet("/api/client/account/api-keys", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/api-keys", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/account/api-keys", async ({ request }) => create(await request.json())),
      onPost("/api/application/api-keys", async ({ request }) => create(await request.json())),
    );
    return bodies;
  }
  const resource = (name: string) => within(screen.getByRole("radiogroup", { name }));

  // Task: TASK-0614 AC-06
  it("are not offered while the panel does not answer them", async () => {
    NOT_SHOWN_YET.push("compat.");
    signIn();
    serveKeys("account");
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    expect(screen.getByLabelText("Description")).toBeInTheDocument();
    expect(screen.queryByRole("group", { name: "Format" })).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent("Pterodactyl");
  });

  // Task: TASK-0614 AC-06
  it("creates an account key for Pterodactyl and says how to use it", async () => {
    signIn();
    serveSudo();
    const bodies = serveKeys("account");
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    const formats = within(screen.getByRole("group", { name: "Format" }));
    expect(formats.getByRole("radio", { name: "Halvo" })).toBeChecked();
    // By keyboard: one Tab stop, the arrow keys choose.
    await user.type(screen.getByLabelText("Description"), "Bot");
    await user.tab();
    expect(formats.getByRole("radio", { name: "Halvo" })).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    const pterodactyl = formats.getByRole("radio", { name: "Pterodactyl" });
    expect(pterodactyl).toBeChecked();
    expect(pterodactyl).toHaveAccessibleDescription(/a tool made for Pterodactyl/);
    // The server permissions are chosen as for every account key.
    expect(screen.getByLabelText("All of my server permissions")).toBeChecked();
    expect(screen.queryByRole("radiogroup")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(await screen.findByLabelText("API key “Bot”")).toHaveValue(
      `ptlc_AbCdEf01234${"x".repeat(32)}`,
    );
    expect(bodies).toHaveLength(1);
    expect(bodies[0]).toMatchObject({ description: "Bot", format: "pterodactyl" });
    expect(bodies[0]).not.toHaveProperty("scopes");
    expect(screen.getByRole("region", { name: "Your new API key" })).toHaveTextContent(
      `Enter it in your tool for Pterodactyl, with ${window.location.origin} as the address`,
    );
  });

  // Task: TASK-0614 AC-04 AC-06
  it("turns the resource matrix into native permissions, write with read", async () => {
    signIn(makeUser({ root_admin: true }));
    serveSudo();
    const bodies = serveKeys("application");
    const { user } = renderApp("/admin/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    await user.type(screen.getByLabelText("Description"), "Billing");
    // A native choice does not go into the other format.
    await user.click(screen.getAllByRole("checkbox")[0] as HTMLElement);
    await user.click(screen.getByRole("radio", { name: "Pterodactyl" }));
    expect(screen.getAllByRole("radiogroup")).toHaveLength(6);
    expect(screen.queryByRole("radiogroup", { name: "Mounts" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: "Pelican" }));
    expect(screen.getAllByRole("radiogroup")).toHaveLength(9);
    for (const group of screen.getAllByRole("radiogroup")) {
      expect(within(group).getByRole("radio", { name: "None" })).toBeChecked();
    }
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(screen.getByText("Choose at least one permission.")).toBeInTheDocument();
    expect(screen.getByRole("group", { name: "Permissions" })).toHaveFocus();

    // Databases of servers have no level "Read", and need the servers.
    const databases = resource("Databases of servers");
    expect(
      screen.getByRole("radiogroup", { name: "Databases of servers" }),
    ).toHaveAccessibleDescription("Also needs at least “Read” for the servers.");
    expect(databases.queryByRole("radio", { name: "Read" })).not.toBeInTheDocument();
    await user.click(databases.getByRole("radio", { name: "Read and write" }));
    await user.click(screen.getByRole("button", { name: "Create key" }));
    expect(
      screen.getByText(
        "For the databases of servers, also choose at least “Read” for the servers.",
      ),
    ).toBeInTheDocument();
    expect(bodies).toHaveLength(0);
    await user.click(resource("Servers").getByRole("radio", { name: "Read" }));
    await user.click(resource("Users").getByRole("radio", { name: "Read and write" }));
    await user.click(screen.getByRole("button", { name: "Create key" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      format: "pelican",
      scopes: [
        "admin.users.read",
        "admin.users.manage",
        "admin.users.preferences",
        "admin.servers.read",
        "admin.servers.databases",
      ],
    });
  });

  // Task: TASK-0614 AC-06
  it("puts a refusal of the format at the choice", async () => {
    signIn();
    serveSudo();
    serveKeys("account", () =>
      problem("validation_failed", {
        errors: [{ pointer: "/format", code: "validation_failed" }],
      }),
    );
    const { user } = renderApp("/account/api-keys");
    await user.click(await screen.findByRole("button", { name: "New API key" }));
    await user.type(screen.getByLabelText("Description"), "Bot");
    await user.click(screen.getByRole("radio", { name: "Pelican" }));
    await user.click(screen.getByRole("button", { name: "Create key" }));
    const formats = screen.getByRole("group", { name: "Format" });
    await waitFor(() => expect(formats).toHaveFocus());
    expect(formats).toHaveAccessibleDescription("The panel did not accept the format of the key.");
  });

  // Task: TASK-0614 AC-06
  it("lists every key with its identifier, and another panel's with its name", async () => {
    signIn();
    server.use(
      onGet("/api/client/account/api-keys", () =>
        json({
          data: [
            key({ format: "halvo", identifier: "halvo_k_abcdefgh" }),
            key({
              id: "key_01jd0000000000000000000002",
              description: "Bot",
              prefix: "AbCdEf01",
              format: "pterodactyl",
              identifier: "ptlc_AbCdEf01234",
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/account/api-keys");
    const table = await screen.findByRole("table", { name: "API keys" });
    expect(within(table).getByRole("columnheader", { name: "Identifier" })).toBeInTheDocument();
    const cell = (name: RegExp) =>
      within(within(table).getByRole("row", { name })).getAllByRole("cell")[0];
    expect(cell(/^Deploy-Skript/)).toHaveTextContent(/^halvo_k_abcdefgh…$/);
    expect(cell(/^Bot/)).toHaveTextContent(/^ptlc_AbCdEf01234…Pterodactyl$/);
  });
});
