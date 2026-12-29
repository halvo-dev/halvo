// SPEC-0008 AC-14 (webhooks), D21–D27, D42, D46 (9), D48, D50, T-B07, S-13:
// server and global webhook pages — the event picker, the template editor,
// confidential headers with keep/replace/remove, the secret shown once and
// never cached, the test send, the delivery log and the permission states.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import {
  subscribableEvents,
  type Webhook,
  type WebhookDelivery,
} from "@/features/webhooks/webhook-model";
import {
  createActivityWebhookHandlers,
  initialWebhooks,
  makeDelivery,
  makeWebhook,
} from "@/mocks/activity-webhooks";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem, type RequestBody } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

// jsdom lays out no text, so the template editor is the textarea editor here
// (as in editor-page.test.tsx); the CodeMirror one runs in the mock e2e suite.
vi.mock("@/features/files/code-editor", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/features/files/code-editor")>()),
  supportsShadowEditor: () => false,
}));

const SERVER_ID = "srv_01jd0000000000000000000001";
const LIST = `/servers/${SERVER_ID}/webhooks`;
const SECRET = "c2VjcmV0LW9ubHktc2hvd24tb25jZS0wMTIzNDU2Nzg5YWI";
const player = makeUser({
  id: "usr_01jd0000000000000000000002",
  username: "player",
  root_admin: false,
});
const MANAGE = ["server.details.read", "server.webhooks.read", "server.webhooks.manage"];

type CreateBody = RequestBody<"/api/client/servers/{server_id}/webhooks", "post">;
type UpdateBody = RequestBody<"/api/client/servers/{server_id}/webhooks/{webhook_id}", "patch">;

function serveServer(permissions: string[] = MANAGE) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ access: "subuser", effective_permissions: permissions as never })),
    ),
  );
}

interface Captured {
  created: CreateBody[];
  updated: UpdateBody[];
  deleted: string[];
}

function serveWebhooks(webhooks: Webhook[], deliveries: WebhookDelivery[] = []): Captured {
  const captured: Captured = { created: [], updated: [], deleted: [] };
  const store = [...webhooks];
  network.use(
    onGet("/api/client/servers/{server_id}/webhooks", () =>
      json({ data: store, next_cursor: null }),
    ),
    onGet("/api/client/servers/{server_id}/webhooks/{webhook_id}", ({ params }) => {
      const found = store.find((webhook) => webhook.id === params.webhook_id);
      return found === undefined ? problem("not_found") : json(found);
    }),
    onPost("/api/client/servers/{server_id}/webhooks", async ({ request }) => {
      const body = await request.json();
      captured.created.push(body);
      const webhook = makeWebhook({
        id: "whk_01jd0000000000000000000077",
        name: body.name,
        type: body.type,
        events: body.events,
        headers: (body.headers ?? []).map((header) => ({ name: header.name, has_value: true })),
      });
      store.push(webhook);
      return json({ ...webhook, secret: SECRET }, 201);
    }),
    onPatch(
      "/api/client/servers/{server_id}/webhooks/{webhook_id}",
      async ({ params, request }) => {
        const body = await request.json();
        captured.updated.push(body);
        const found = store.find((webhook) => webhook.id === params.webhook_id);
        if (found === undefined) return problem("not_found");
        Object.assign(found, body.name !== undefined ? { name: body.name } : {});
        return json(found);
      },
    ),
    onDelete("/api/client/servers/{server_id}/webhooks/{webhook_id}", ({ params }) => {
      captured.deleted.push(params.webhook_id);
      const index = store.findIndex((webhook) => webhook.id === params.webhook_id);
      if (index >= 0) store.splice(index, 1);
      return new Response(null, { status: 204 });
    }),
    onGet("/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries", ({ request }) => {
      const params = new URL(request.url).searchParams;
      const start = Number(params.get("cursor") ?? "0");
      const limit = Number(params.get("limit"));
      return json({
        data: deliveries.slice(start, start + limit),
        next_cursor: start + limit < deliveries.length ? String(start + limit) : null,
      });
    }),
  );
  return captured;
}

/** TASK-0312: the edit form opens in a side sheet from "Edit webhook". */
async function openEditSheet(user: ReturnType<typeof renderApp>["user"]) {
  await user.click(await screen.findByRole("button", { name: "Edit webhook" }));
  return screen.findByRole("dialog", { name: /^Edit “/ });
}

/** TASK-0312: one table row per delivery (the expansion rows carry no data-delivery). */
function deliveryRows(table: HTMLElement): HTMLElement[] {
  return [...table.querySelectorAll<HTMLElement>("tbody tr[data-delivery]")];
}

async function chooseEvent(user: ReturnType<typeof renderApp>["user"], name: string) {
  const box = document.querySelector<HTMLInputElement>(`input[data-event="${name}"]`);
  if (box === null) throw new Error(`no checkbox for ${name}`);
  await user.click(box);
}

describe("server webhooks list (D21)", () => {
  // AC: SPEC-0008 AC-14
  it("lists the webhooks with the masked endpoint, state and the deactivation reason", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([
      makeWebhook(),
      makeWebhook({
        id: "whk_01jd0000000000000000000002",
        name: "Monitoring",
        active: false,
        deactivated_reason: "consecutive_failures",
        endpoint_display: "https://hooks.example.com/…",
      }),
    ]);
    renderApp(LIST);
    const table = await screen.findByRole("table", { name: "Webhooks of Lobby" });
    // A head row and one row per webhook, each named by its row header (MWG responsive-table).
    expect(within(table).getAllByRole("row")).toHaveLength(3);
    expect(within(table).getByRole("rowheader", { name: /Monitoring/ })).toBeInTheDocument();
    expect(within(table).getByRole("link", { name: "Monitoring" })).toBeInTheDocument();
    // The host only; the masked path stays on the webhook's page.
    expect(within(table).getByText("hooks.example.com")).toBeInTheDocument();
    expect(within(table).getByText(/Turned off after 50 failed deliveries/)).toBeInTheDocument();
    expect(within(table).getByText("Off")).toBeInTheDocument();
    expect(screen.getByText("2 of 10 webhooks")).toBeInTheDocument();
    expect(screen.getByText("1 active")).toBeInTheDocument();
    expect(screen.getByText("1 turned off")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "New webhook" })).toBeInTheDocument();
  });

  // TASK-0295 (P-05): the delivery health per row from the newest deliveries.
  it("shows the last delivery and the success rate per webhook, or why it cannot", async () => {
    signIn(player);
    serveServer();
    const healthy = makeWebhook();
    const silent = makeWebhook({ id: "whk_01jd0000000000000000000002", name: "Silent" });
    const broken = makeWebhook({ id: "whk_01jd0000000000000000000003", name: "Broken" });
    serveWebhooks([healthy, silent, broken]);
    const requested: string[] = [];
    network.use(
      onGet(
        "/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries",
        ({ params, request }) => {
          requested.push(new URL(request.url).searchParams.get("limit") ?? "");
          if (params.webhook_id === broken.id) return problem("internal");
          if (params.webhook_id === silent.id) return json({ data: [], next_cursor: null });
          return json({
            data: [
              makeDelivery({ id: "whd_01jd0000000000000000000010", state: "failed" }),
              makeDelivery({ id: "whd_01jd0000000000000000000009", state: "pending" }),
              ...Array.from({ length: 8 }, (_, index) =>
                makeDelivery({
                  id: `whd_01jd00000000000000000000${String(index).padStart(2, "0")}`,
                }),
              ),
            ],
            next_cursor: null,
          });
        },
      ),
    );
    renderApp(LIST);
    const table = await screen.findByRole("table", { name: "Webhooks of Lobby" });
    const row = (name: string) => {
      const header = within(table).getByRole("rowheader", { name: new RegExp(name) });
      const tr = header.closest("tr");
      if (tr === null) throw new Error("no row");
      return within(tr);
    };
    expect(await row(healthy.name).findByText("8 of 9 successful")).toBeInTheDocument();
    expect(row(healthy.name).getByText("Failed")).toBeInTheDocument();
    expect(await row("Silent").findByText("No deliveries yet")).toBeInTheDocument();
    expect(await row("Broken").findByText("Not available right now")).toBeInTheDocument();
    // Only the newest ten per webhook, not a full page.
    expect(requested.every((limit) => limit === "10")).toBe(true);
  });

  // AC: SPEC-0008 AC-14
  it("disables New at the limit of 10 and explains why", async () => {
    signIn(player);
    serveServer();
    serveWebhooks(
      Array.from({ length: 10 }, (_, index) =>
        makeWebhook({
          id: `whk_01jd00000000000000000000${String(index).padStart(2, "0")}`,
          name: `Hook ${index}`,
        }),
      ),
    );
    renderApp(LIST);
    const button = await screen.findByRole("button", { name: "New webhook" });
    expect(button).toBeDisabled();
    expect(button).toHaveAccessibleDescription(/maximum of 10 webhooks/);
  });

  // AC: SPEC-0008 AC-14
  it("shows the empty, error and no-permission states", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([]);
    const first = renderApp(LIST);
    expect(await screen.findByText("No webhooks yet")).toBeInTheDocument();
    first.unmount();

    network.use(onGet("/api/client/servers/{server_id}/webhooks", () => problem("internal")));
    const second = renderApp(LIST);
    expect(await screen.findByText("The webhooks could not be loaded")).toBeInTheDocument();
    second.unmount();

    serveServer(["server.details.read"]);
    renderApp(LIST);
    expect(
      await screen.findByText("You do not have permission to see the webhooks of this server."),
    ).toBeInTheDocument();
  });
});

describe("creating a webhook (D21–D25, D46 (9))", () => {
  // AC: SPEC-0008 AC-14
  it("preselects Discord, sends the body and shows the secret once, never caching it", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([]);
    const { user, queryClient, router } = renderApp(`${LIST}/new`);
    await user.type(await screen.findByLabelText("Name"), "Status");
    await user.type(
      screen.getByLabelText("Endpoint URL"),
      "https://discord.com/api/webhooks/1/token",
    );
    expect(screen.getByLabelText("Discord message")).toBeChecked();
    expect(screen.getByText(/Discord was chosen because the endpoint/)).toBeInTheDocument();
    await chooseEvent(user, "server:crashed");
    await user.click(screen.getByRole("button", { name: "Add header" }));
    await waitFor(() => expect(screen.getByLabelText("Header name")).toHaveFocus());
    await user.type(screen.getByLabelText("Header name"), "X-Api-Key");
    await user.type(screen.getByLabelText("Value"), "header-secret");
    await user.click(screen.getByRole("button", { name: "Create webhook" }));

    const panel = await screen.findByRole("heading", { name: "Signing secret" });
    await waitFor(() => expect(panel).toHaveFocus());
    expect(screen.getByLabelText("Secret (version 1)")).toHaveValue(SECRET);
    expect(captured.created).toEqual([
      {
        name: "Status",
        description: "",
        type: "discord",
        endpoint: "https://discord.com/api/webhooks/1/token",
        events: ["server:crashed"],
        payload_template: null,
        headers: [{ name: "X-Api-Key", value: "header-secret" }],
        active: true,
      },
    ]);
    const cache = serializedQueryCache(queryClient);
    expect(cache).not.toContain(SECRET);
    expect(cache).not.toContain("header-secret");
    expect(cache).not.toContain("discord.com/api/webhooks/1/token");
    expect(window.sessionStorage.length + window.localStorage.length).toBeLessThanOrEqual(1);
    for (const store of [window.sessionStorage, window.localStorage]) {
      for (let index = 0; index < store.length; index += 1) {
        const key = store.key(index) ?? "";
        expect(store.getItem(key) ?? "").not.toContain(SECRET);
      }
    }
    expect(router.state.location.href).not.toContain(SECRET);

    await user.click(
      screen.getByRole("button", { name: "I have stored the secret, open the webhook" }),
    );
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(`${LIST}/whk_01jd0000000000000000000077`),
    );
    expect(screen.queryByText(SECRET)).not.toBeInTheDocument();
    expect(screen.queryByDisplayValue(SECRET)).not.toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("keeps the focus on Select all and Clear after they act (L3)", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([]);
    const { user } = renderApp(`${LIST}/new`);
    // Derived from the generated catalog, so later contract tasks that add
    // server webhook events need no change here (TASK-0103, msg_ba13a4f88514).
    const total = subscribableEvents({ kind: "server", serverId: SERVER_ID }).length;
    const all = new RegExp(`^${total} of ${total} events selected`);
    const selectAll = await screen.findByRole("button", { name: "Select all: Server events" });
    const clear = screen.getByRole("button", { name: "Clear: Server events" });
    expect(clear).toHaveAttribute("aria-disabled", "true");
    selectAll.focus();
    await user.keyboard("{Enter}");
    expect(screen.getByText(all)).toBeInTheDocument();
    expect(selectAll).toHaveFocus();
    expect(selectAll).toHaveAttribute("aria-disabled", "true");
    expect(selectAll).not.toBeDisabled();
    await user.keyboard("{Enter}");
    expect(screen.getByText(all)).toBeInTheDocument();
    clear.focus();
    await user.keyboard("{Enter}");
    expect(clear).toHaveFocus();
    expect(screen.getByText(new RegExp(`^0 of ${total} events selected`))).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("keeps a type the user chose when the endpoint changes", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([]);
    const { user } = renderApp(`${LIST}/new`);
    await user.click(await screen.findByLabelText("JSON (regular)"));
    await user.type(screen.getByLabelText("Endpoint URL"), "https://discord.com/api/webhooks/1/x");
    expect(screen.getByLabelText("JSON (regular)")).toBeChecked();
    expect(screen.getByText(/looks like a Discord webhook URL/)).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("checks the fields before sending and focuses the first problem", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([]);
    const { user } = renderApp(`${LIST}/new`);
    await user.click(await screen.findByRole("button", { name: "Create webhook" }));
    expect(screen.getByLabelText("Name")).toHaveFocus();
    expect(screen.getByText("Enter a name.")).toBeInTheDocument();
    expect(screen.getByText("Enter the URL that receives the events.")).toBeInTheDocument();
    expect(screen.getByText("Choose at least one event.")).toBeInTheDocument();

    await user.type(screen.getByLabelText("Name"), "Hook");
    await user.type(screen.getByLabelText("Endpoint URL"), "http://example.com/hook");
    await user.click(screen.getByRole("button", { name: "Create webhook" }));
    expect(screen.getByLabelText("Endpoint URL")).toHaveFocus();
    expect(screen.getByText("The URL must start with https://.")).toBeInTheDocument();
    expect(captured.created).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  it("refuses protected headers and unknown placeholders at the field", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([]);
    const { user } = renderApp(`${LIST}/new`);
    await user.type(await screen.findByLabelText("Name"), "Hook");
    await user.type(screen.getByLabelText("Endpoint URL"), "https://example.com/hook");
    await chooseEvent(user, "server:backup.complete");
    await user.click(screen.getByLabelText("Send a custom payload"));
    const editor = await screen.findByRole("textbox", { name: "Payload template (JSON)" });
    await user.clear(editor);
    await user.type(editor, '{{"b": "{{{{properties.exit_code}}"}');
    expect(
      await screen.findByText(/None of the chosen events offers these placeholders/),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Add header" }));
    await user.type(screen.getByLabelText("Header name"), "Authorization");
    await user.type(screen.getByLabelText("Value"), "Bearer x");
    await user.click(screen.getByRole("button", { name: "Create webhook" }));
    expect(
      screen.getByText(/Authorization is available only on global webhooks/),
    ).toBeInTheDocument();
    expect(captured.created).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  it("puts the panel's endpoint refusal on the endpoint field", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([]);
    network.use(
      onPost("/api/client/servers/{server_id}/webhooks", () =>
        problem("webhook_endpoint_refused", {
          detail: "Private and loopback endpoints are not allowed.",
        }),
      ),
    );
    const { user } = renderApp(`${LIST}/new`);
    await user.type(await screen.findByLabelText("Name"), "Hook");
    await user.type(screen.getByLabelText("Endpoint URL"), "https://10.0.0.5/hook");
    await chooseEvent(user, "server:crashed");
    await user.click(screen.getByRole("button", { name: "Create webhook" }));
    const endpoint = screen.getByLabelText("Endpoint URL");
    await waitFor(() => expect(endpoint).toHaveFocus());
    // The panel's English `detail` is not shown; the catalog text is localized (L1).
    expect(endpoint).toHaveAccessibleDescription(/The panel does not send webhooks to this URL/);
    expect(endpoint).not.toHaveAccessibleDescription(/Private and loopback/);
  });
});

describe("a webhook's page (D24–D27, D42, D48, D50)", () => {
  const stored = makeWebhook({
    headers: [
      { name: "X-Api-Key", has_value: true },
      { name: "X-Team", has_value: true },
    ],
  });
  const page = `${LIST}/${stored.id}`;

  // AC: SPEC-0008 AC-14
  it("never shows a header value; patches keep/replace/remove and keeps the endpoint", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([structuredClone(stored)]);
    const { user } = renderApp(page);
    expect((await screen.findAllByText("https://discord.com/…")).length).toBeGreaterThan(0);
    await openEditSheet(user);
    expect(screen.getAllByText("A value is stored (not shown).")).toHaveLength(2);
    await user.selectOptions(screen.getByLabelText("Value of X-Api-Key"), "replace");
    await user.type(screen.getByLabelText("New value of X-Api-Key"), "rotated-key");
    await user.selectOptions(screen.getByLabelText("Value of X-Team"), "remove");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(captured.updated).toHaveLength(1));
    expect(captured.updated[0]).toEqual({
      headers: { "X-Api-Key": { value: "rotated-key" }, "X-Team": null },
    });
    expect(
      await screen.findByText(/The changes to “Discord #server-status” were saved/),
    ).toBeInTheDocument();
    // The sheet closes and the focus returns to its trigger (WCAG 2.4.3).
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("button", { name: "Edit webhook" })).toHaveFocus());
  });

  // AC: SPEC-0008 AC-14
  it("says when nothing changed instead of sending an empty update", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([structuredClone(stored)]);
    const { user } = renderApp(page);
    await openEditSheet(user);
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByText("Nothing to save: no field was changed.")).toBeInTheDocument();
    expect(captured.updated).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  it("sends a test event and shows the answer, the time and the key version", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([structuredClone(stored)]);
    let calls = 0;
    network.use(
      onPost("/api/client/servers/{server_id}/webhooks/{webhook_id}/test", () => {
        calls += 1;
        if (calls === 1)
          return json({ status_code: 204, duration_ms: 184, error_type: null, secret_version: 1 });
        if (calls === 2)
          return json({ status_code: 503, duration_ms: 90, error_type: null, secret_version: 1 });
        return problem("rate_limited", { retryAfterSeconds: 60 });
      }),
    );
    const { user } = renderApp(page);
    await user.click(await screen.findByRole("button", { name: "Send a test event" }));
    expect(await screen.findByText("The endpoint accepted the test event.")).toBeInTheDocument();
    expect(screen.getByText("HTTP 204")).toBeInTheDocument();
    expect(screen.getByText("184 ms")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send a test event" }));
    expect(
      await screen.findByText("The endpoint did not accept the test event."),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send a test event" }));
    expect(await screen.findByText(/Too many requests/)).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("refuses an empty replacement value instead of storing an empty header (L5)", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([structuredClone(stored)]);
    const { user } = renderApp(page);
    await openEditSheet(user);
    await user.selectOptions(await screen.findByLabelText("Value of X-Api-Key"), "replace");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    const value = screen.getByLabelText("New value of X-Api-Key");
    expect(value).toHaveAttribute("aria-invalid", "true");
    expect(value).toHaveAccessibleDescription("Enter a value.");
    expect(captured.updated).toEqual([]);
  });

  // Task: TASK-0687 AC-02
  it("empties the stored header values for a new origin, says why and brings them back", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([structuredClone(stored)]);
    const { user } = renderApp(page);
    await openEditSheet(user);
    const endpoint = screen.getByLabelText("New endpoint URL (optional)");
    const mode = () => screen.getByLabelText<HTMLSelectElement>("Value of X-Api-Key");
    const why = /Stored header values are not sent there/;

    // Another path of the same host keeps them.
    await user.type(endpoint, "https://discord.com/api/webhooks/2/y");
    expect(mode()).toHaveValue("keep");
    expect(screen.queryByText(why)).not.toBeInTheDocument();

    await user.clear(endpoint);
    await user.type(endpoint, "https://hooks.example.com/x");
    expect(screen.getByText(why)).toHaveAttribute("role", "status");
    expect(mode()).toHaveValue("replace");
    expect(within(mode()).queryByRole("option", { name: "Keep" })).not.toBeInTheDocument();
    expect(screen.getByLabelText("New value of X-Api-Key")).toHaveValue("");
    expect(screen.queryByText("A value is stored (not shown).")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(screen.getByLabelText("New value of X-Api-Key")).toHaveAccessibleDescription(
      "Enter a value.",
    );
    expect(captured.updated).toEqual([]);

    // The old host again: nothing was lost.
    await user.clear(endpoint);
    expect(mode()).toHaveValue("keep");
    expect(screen.queryByText(why)).not.toBeInTheDocument();

    await user.type(endpoint, "https://hooks.example.com/x");
    await user.type(screen.getByLabelText("New value of X-Api-Key"), "own-key");
    await user.selectOptions(screen.getByLabelText("Value of X-Team"), "remove");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(captured.updated).toHaveLength(1));
    expect(captured.updated[0]).toEqual({
      endpoint: "https://hooks.example.com/x",
      headers: { "X-Api-Key": { value: "own-key" }, "X-Team": null },
    });
  });

  // AC: SPEC-0008 AC-14
  it("treats a malformed webhook ID in the URL as not found without a request (N7)", async () => {
    signIn(player);
    serveServer();
    let detailRequests = 0;
    serveWebhooks([]);
    network.use(
      onGet("/api/client/servers/{server_id}/webhooks/{webhook_id}", () => {
        detailRequests += 1;
        return problem("not_found");
      }),
    );
    renderApp(`${LIST}/%2E%2E`);
    expect(
      await screen.findByText("This webhook does not exist or was deleted."),
    ).toBeInTheDocument();
    expect(detailRequests).toBe(0);
  });

  // AC: SPEC-0008 AC-14
  it("rotates the secret after a confirmation and shows the new one once", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([structuredClone(stored)]);
    network.use(
      onPost("/api/client/servers/{server_id}/webhooks/{webhook_id}/rotate-secret", () =>
        json({ ...stored, secret_version: 2, secret: SECRET }),
      ),
    );
    const { user, queryClient } = renderApp(page);
    await user.click(await screen.findByRole("button", { name: "Rotate the secret" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Rotate the secret" }));
    expect(await screen.findByRole("heading", { name: "New signing secret" })).toBeInTheDocument();
    expect(screen.getByLabelText("Secret (version 2)")).toHaveValue(SECRET);
    expect(serializedQueryCache(queryClient)).not.toContain(SECRET);
    await user.click(screen.getByRole("button", { name: "I have stored the new secret" }));
    expect(screen.queryByDisplayValue(SECRET)).not.toBeInTheDocument();
    expect(screen.getByText(/signed with secret version 2/)).toBeInTheDocument();
  });

  // Task: TASK-0640 (r4 finding 10)
  it("asks before the page is left with a secret nobody has stored yet", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([structuredClone(stored)]);
    network.use(
      onPost("/api/client/servers/{server_id}/webhooks/{webhook_id}/rotate-secret", () =>
        json({ ...stored, secret_version: 2, secret: SECRET }),
      ),
    );
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    const { user, router } = renderApp(page);
    await user.click(await screen.findByRole("button", { name: "Rotate the secret" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Rotate the secret" }));
    await screen.findByLabelText("Secret (version 2)");

    await user.click(screen.getByRole("link", { name: "Overview" }));
    expect(confirm).toHaveBeenCalledExactlyOnceWith(
      "Leave without storing the signing secret? It cannot be shown again.",
    );
    expect(router.state.location.pathname).toBe(page);
    expect(screen.getByLabelText("Secret (version 2)")).toHaveValue(SECRET);

    // Stored: nothing is left to lose, and the page is left without a question.
    await user.click(screen.getByRole("button", { name: "I have stored the new secret" }));
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Signing secret" })).toHaveFocus(),
    );
    await user.click(screen.getByRole("link", { name: "Overview" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/servers/${SERVER_ID}`));
    expect(confirm).toHaveBeenCalledOnce();
    confirm.mockRestore();
  });

  // Task: TASK-0640 (r3 finding 1)
  it("does not send the form when Enter is pressed in the event filter", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([]);
    const { user } = renderApp(`${LIST}/new`);
    await user.type(await screen.findByLabelText("Name"), "Status");
    await user.type(screen.getByLabelText("Endpoint URL"), "https://hooks.example.com/x");
    await chooseEvent(user, "server:crashed");
    await user.type(screen.getByRole("searchbox"), "backup{Enter}");
    expect(screen.getByRole("searchbox")).toHaveFocus();
    expect(captured.created).toEqual([]);
    expect(screen.queryByRole("heading", { name: "Signing secret" })).toBeNull();
  });

  // AC: SPEC-0008 AC-14
  it("shows deliveries with the payload as text and loads older ones (T-B07)", async () => {
    signIn(player);
    serveServer();
    const markup = '<img src=x onerror="window.__xss=1">';
    serveWebhooks(
      [structuredClone(stored)],
      [
        makeDelivery({
          id: "whd_01jd0000000000000000000099",
          state: "failed",
          status_code: 404,
          payload: JSON.stringify({ text: markup }),
        }),
        ...Array.from({ length: 55 }, (_, index) =>
          makeDelivery({ id: `whd_01jd0000000000000000000${String(index).padStart(3, "0")}` }),
        ),
      ],
    );
    const { user, container, router } = renderApp(page);
    const table = await screen.findByRole("table", { name: "Delivery log" });
    // TASK-0312: ten rows at a time, newest first.
    expect(deliveryRows(table)).toHaveLength(10);
    const first = deliveryRows(table)[0] as HTMLElement;
    expect(within(first).getByText("HTTP 404")).toBeInTheDocument();
    await user.click(within(first).getByRole("button", { name: /^Details of / }));
    expect(screen.getByText(/<img src=x onerror/)).toBeInTheDocument();
    // The header shows the server's own picture; the markup added no element.
    expect(container.querySelector("img:not([data-slot=server-thumb])")).toBeNull();
    expect(container.querySelector("[onerror]")).toBeNull();
    // The state filter narrows the loaded deliveries.
    await user.click(screen.getByRole("button", { name: /^Failed/ }));
    expect(deliveryRows(table)).toHaveLength(1);
    // Task: TASK-0314 AC-03 (list filters live in the URL)
    await waitFor(() => expect(router.state.location.search).toEqual({ deliveries: "failed" }));
    await user.click(screen.getByRole("button", { name: /^All/ }));
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    // "Show more" reveals the next ten and then loads older pages from the panel.
    for (let shown = 10; shown < 50; shown += 10) {
      await user.click(screen.getByRole("button", { name: "Show more deliveries" }));
      await waitFor(() => expect(deliveryRows(table)).toHaveLength(shown + 10));
      expect(document.activeElement).toBe(deliveryRows(table)[shown]);
    }
    await user.click(screen.getByRole("button", { name: "Show more deliveries" }));
    await waitFor(() => expect(deliveryRows(table)).toHaveLength(56));
    await waitFor(() => expect(document.activeElement).toBe(deliveryRows(table)[50]));
    expect(screen.queryByRole("button", { name: "Show more deliveries" })).toBeNull();
  });

  // AC: SPEC-0008 AC-14
  it("redelivers by keyboard, preserves the call key on failure and refreshes the list", async () => {
    // TASK-0191 AC-03 (D67).
    // AC: SPEC-0008 AC-14
    signIn(player);
    serveServer();
    const original = makeDelivery({ state: "failed", status_code: 503 });
    const deliveries = [original];
    serveWebhooks([structuredClone(stored)], deliveries);
    const keys: (string | null)[] = [];
    network.use(
      onPost(
        "/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver",
        ({ request, params }) => {
          keys.push(request.headers.get("Idempotency-Key"));
          expect(params.delivery_id).toBe(original.id);
          if (keys.length === 1) return problem("internal");
          const copy = makeDelivery({
            id: `whd_01jd000000000000000000007${keys.length}`,
            state: "pending",
          });
          deliveries.unshift(copy);
          return json(copy, 201);
        },
      ),
    );
    const { user } = renderApp(page);
    const table = await screen.findByRole("table", { name: "Delivery log" });
    const originalItem = deliveryRows(table)[0] as HTMLElement;
    const action = within(originalItem).getByRole("button", { name: "Redeliver" });
    action.focus();
    await user.keyboard("{Enter}");
    expect(await within(originalItem).findByRole("alert")).toBeInTheDocument();
    expect(action).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(await within(originalItem).findByText("A new delivery was queued.")).toBeInTheDocument();
    await waitFor(() => expect(deliveryRows(table)).toHaveLength(2));
    expect(keys[0]).toBeTruthy();
    expect(keys[1]).toBe(keys[0]);
    expect(action).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(keys).toHaveLength(3));
    expect(keys[2]).not.toBe(keys[1]);
  });

  // TASK-0191 AC-03 (D67).

  // AC: SPEC-0008 AC-14
  it("announces a pending redelivery and prevents duplicate in-flight calls", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([structuredClone(stored)], [makeDelivery({ state: "failed" })]);
    const gate: { release?: () => void } = {};
    const waiting = new Promise<void>((resolve) => {
      gate.release = resolve;
    });
    let calls = 0;
    network.use(
      onPost(
        "/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver",
        async () => {
          calls += 1;
          await waiting;
          return json(makeDelivery({ state: "pending" }), 201);
        },
      ),
    );
    const { user } = renderApp(page);
    const action = await screen.findByRole("button", { name: "Redeliver" });
    action.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("button", { name: "Queuing…" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await user.keyboard("{Enter}");
    expect(calls).toBe(1);
    gate.release?.();
    expect(await screen.findByText("A new delivery was queued.")).toBeInTheDocument();
    expect(action).toHaveFocus();
  });

  // AC: SPEC-0008 AC-14
  it("deletes after a confirmation and returns to the list", async () => {
    signIn(player);
    serveServer();
    const captured = serveWebhooks([structuredClone(stored)]);
    const { user, router } = renderApp(page);
    await user.click(await screen.findByRole("button", { name: "Delete webhook" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete webhook" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(LIST));
    expect(captured.deleted).toEqual([stored.id]);
    expect(await screen.findByText("No webhooks yet")).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("is read-only with server.webhooks.read", async () => {
    signIn(player);
    serveServer(["server.details.read", "server.webhooks.read"]);
    serveWebhooks([structuredClone(stored)], [makeDelivery()]);
    renderApp(page);
    expect(await screen.findByRole("table", { name: "Delivery log" })).toBeInTheDocument();
    expect(screen.getByText("X-Api-Key")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit webhook" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save changes" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send a test event" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Rotate the secret" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Delete webhook" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Redeliver" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("explains a deleted webhook", async () => {
    signIn(player);
    serveServer();
    serveWebhooks([]);
    renderApp(page);
    expect(
      await screen.findByText("This webhook does not exist or was deleted."),
    ).toBeInTheDocument();
  });
});

describe("test sends are not logged (D26, TASK-0071 TestSend)", () => {
  // AC: SPEC-0008 AC-14
  it("shows the result under Test and leaves the delivery log as it was (mock as the panel)", async () => {
    signIn();
    const state = initialWebhooks(true);
    const core = {
      signedIn: () => true,
      user: () => makeUser(),
      now: () => "2026-11-25T10:00:00Z",
    } as unknown as CoreOpsContext;
    network.use(
      ...createActivityWebhookHandlers({
        core,
        scenario: () => "servers",
        state: () => state,
        save: () => {},
      }),
    );
    const id = "whk_01jd0000000000000000000003";
    const { user } = renderApp(`/admin/webhooks/${id}`);
    const empty = await screen.findByText(/No deliveries yet/);
    expect(empty).toHaveTextContent(
      "Test events are not logged; their result is shown under Test.",
    );
    await user.click(screen.getByRole("button", { name: "Send a test event" }));
    expect(await screen.findByText("The endpoint accepted the test event.")).toBeInTheDocument();
    expect(screen.getByText("HTTP 204")).toBeInTheDocument();
    expect(screen.getByText(/No deliveries yet/)).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Delivery log" })).not.toBeInTheDocument();
    expect(state.deliveries[id] ?? []).toEqual([]);
  });
});

describe("global webhooks (admin.webhooks.manage)", () => {
  // AC: SPEC-0008 AC-14
  it("allows Authorization and http endpoints, and hides the pages from non-admins", async () => {
    signIn();
    network.use(
      onGet("/api/application/webhooks", () =>
        json({
          data: [makeWebhook({ scope: "global", server_id: null, name: "Audit-Export" })],
          next_cursor: null,
        }),
      ),
    );
    const captured: RequestBody<"/api/application/webhooks", "post">[] = [];
    network.use(
      onPost("/api/application/webhooks", async ({ request }) => {
        const body = await request.json();
        captured.push(body);
        return json({ ...makeWebhook({ scope: "global", server_id: null }), secret: SECRET }, 201);
      }),
    );
    const { user } = renderApp("/admin/webhooks");
    expect(await screen.findByRole("link", { name: "Audit-Export" })).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "New webhook" }));
    await user.type(await screen.findByLabelText("Name"), "SIEM");
    await user.type(screen.getByLabelText("Endpoint URL"), "http://10.0.0.5/hook");
    await chooseEvent(user, "admin:server.create");
    await user.click(screen.getByRole("button", { name: "Add header" }));
    await user.type(screen.getByLabelText("Header name"), "Authorization");
    await user.type(screen.getByLabelText("Value"), "Bearer t");
    await user.click(screen.getByRole("button", { name: "Create webhook" }));
    expect(await screen.findByRole("heading", { name: "Signing secret" })).toBeInTheDocument();
    expect(captured[0]?.headers).toEqual([{ name: "Authorization", value: "Bearer t" }]);
    expect(captured[0]?.endpoint).toBe("http://10.0.0.5/hook");
  });

  // AC: SPEC-0008 AC-14
  it("shows no permission to a non-admin", async () => {
    signIn(player);
    renderApp("/admin/webhooks");
    expect(
      await screen.findByText("You do not have permission to see global webhooks."),
    ).toBeInTheDocument();
  });
});
