// TASK-0591 (AC-02): the API documentation page with the document the panel ships.
import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import * as spec from "@/features/api-docs/spec";
import * as download from "@/lib/download";
import { makeUser } from "@/mocks/fixtures";
import { renderApp, signIn } from "@/test/app";

const somebody = () => makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false });

beforeEach(() => {
  Element.prototype.scrollIntoView = vi.fn();
});

const row = (id: string) => document.querySelector<HTMLElement>(`[data-operation="${id}"]`);

/** One titled part of an open request. */
function part(entry: HTMLElement, title: string): HTMLElement {
  const heading = within(entry).getByRole("heading", { level: 4, name: title });
  return heading.closest("[data-part]") as HTMLElement;
}

// Task: TASK-0591 AC-02
describe("the API documentation page", () => {
  it("lists the requests by area and shows what a key needs to know about one", async () => {
    signIn(somebody());
    const { user, router } = renderApp("/api-docs");
    const power = await screen.findByRole("region", { name: "Console and power" });
    expect(row("listServers")).toBeInTheDocument();
    expect(row("listNodes")).toBeNull();
    // Nobody without the application keys is offered the admin API.
    expect(screen.queryByRole("button", { name: "Admin API" })).toBeNull();

    const button = within(power).getByRole("button", { name: /^Start, stop, restart or kill/ });
    expect(button).toHaveAccessibleName(/POST \/api\/client\/servers\/\{server_id\}\/power/);
    expect(button).toHaveAttribute("aria-expanded", "false");
    await user.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    const entry = row("powerServer") as HTMLElement;
    const permission = part(entry, "Permission of the key");
    expect(permission).toHaveTextContent(/It depends on the field action:/);
    expect(permission).toHaveTextContent(/kill: .*server\.power\.stop/);
    expect(part(entry, "Parameters")).toHaveTextContent(
      /server_id.*string.*required, in the address/,
    );
    expect(part(entry, "Body")).toHaveTextContent(/One of start, stop, restart, kill/);
    expect(part(entry, "Response")).toHaveTextContent("202");
    expect(part(entry, "Example with curl")).toHaveTextContent(/halvo_k_….*SERVER_ID\/power/);
    await user.click(within(entry).getByText(/^Show \d+ possible errors$/));
    const errors = within(entry).getByRole("table");
    expect(within(errors).getByText("node_offline").closest("tr")).toHaveTextContent("409");
    // The address leads to this request now.
    await waitFor(() => expect(router.state.location.search).toEqual({ op: "powerServer" }));
    await user.click(button);
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    expect(within(entry).queryByRole("heading", { level: 4 })).toBeNull();
  });

  it("marks the English texts of the contract in a German page", async () => {
    signIn(somebody());
    renderApp("/api-docs?op=powerServer", { locale: "de" });
    expect(await screen.findByRole("heading", { name: "API-Dokumentation" })).toBeVisible();
    await waitFor(() => expect(row("powerServer")).not.toBeNull());
    const entry = row("powerServer") as HTMLElement;
    for (const text of [/^Start, stop, restart or kill/, /Start\/restart return 409/]) {
      expect(within(entry).getByText(text).closest("[lang]")).toHaveAttribute("lang", "en");
    }
    expect(part(entry, "Berechtigung des Schlüssels")).toBeVisible();
  });

  it("searches addresses, permissions and errors, and says when nothing matches", async () => {
    signIn(somebody());
    const { user, router } = renderApp("/api-docs");
    const field = await screen.findByRole("searchbox", {
      name: "Address, name, permission or error",
    });
    await user.type(field, "server.databases.create{Enter}");
    await waitFor(() => expect(row("listServers")).toBeNull());
    expect(row("createDatabase")).toBeInTheDocument();
    expect(screen.getByText(/^\d+ requests? shown\.$/)).toHaveAttribute("role", "status");
    expect(router.state.location.search).toEqual({ q: "server.databases.create" });

    await user.clear(field);
    await user.type(field, "nothing like this{Enter}");
    expect(await screen.findByRole("heading", { name: "No request matches" })).toBeVisible();
    expect(screen.getByText("0 requests shown.")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "Reset filters" })[0] as HTMLElement);
    await waitFor(() => expect(row("listServers")).toBeInTheDocument());

    await user.selectOptions(screen.getByRole("combobox", { name: "Area" }), "Backups");
    await waitFor(() => expect(row("listServers")).toBeNull());
    expect(row("createBackup")).toBeInTheDocument();
  });

  it("finds the words it shows, also for a permission that depends on a field", async () => {
    signIn(somebody());
    const { user } = renderApp("/api-docs", { locale: "de" });
    const field = await screen.findByRole("searchbox", {
      name: "Adresse, Name, Berechtigung oder Fehler",
    });
    await user.type(field, "Server stoppen{Enter}");
    await waitFor(() => expect(row("listServers")).toBeNull());
    await user.click(within(row("powerServer") as HTMLElement).getByRole("button"));
    expect(
      part(row("powerServer") as HTMLElement, "Berechtigung des Schlüssels"),
    ).toHaveTextContent(/Server stoppen/);
  });

  it("finds a status code", async () => {
    signIn(somebody());
    renderApp("/api-docs?q=404");
    await waitFor(() => expect(screen.getByText(/^\d+ requests? shown\.$/)).toBeVisible());
    expect(screen.getByRole("searchbox")).toHaveValue("404");
    const shown = document.querySelectorAll("[data-operation]").length;
    expect(shown).toBeGreaterThan(0);
    expect(row("powerServer")).toBeInTheDocument();
    expect(row("listServers")).toBeNull();
  });

  it.each([
    "q=true",
    "q=[1]",
    'q={"a":1}',
    "q=null",
    "area=[1]",
    "api={}",
    "api=1",
    "op=[1]",
    'op={"a":1}',
  ])("opens with the address ?%s", async (query) => {
    signIn();
    const { user } = renderApp(`/api-docs?${encodeURI(query)}`);
    const area = await screen.findByRole("combobox", { name: "Area" });
    expect(area).toHaveValue("");
    expect(screen.getByRole("button", { name: "Client API" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    if (query !== "q=true") expect(row("listServers")).toBeInTheDocument();
    await user.selectOptions(area, "Backups");
    await waitFor(() => expect(area).toHaveValue("backups"));
  });

  it("opens the request of a link that does not say which API it is in", async () => {
    signIn();
    const { user, router } = renderApp("/api-docs?op=createServer");
    await waitFor(() => expect(row("createServer")).not.toBeNull());
    const button = within(row("createServer") as HTMLElement).getAllByRole("button")[0];
    expect(button).toHaveAttribute("aria-expanded", "true");
    // Closing it leaves the reader in the list that is on the screen.
    await user.click(button as HTMLElement);
    await waitFor(() => expect(router.state.location.search).toEqual({ api: "application" }));
    expect(row("createServer")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Client API" }));
    await waitFor(() => expect(row("listServers")).toBeInTheDocument());
  });

  it("does not show the admin API for such a link to somebody without it", async () => {
    signIn(somebody());
    renderApp("/api-docs?op=createServer");
    await waitFor(() => expect(row("listServers")).not.toBeNull());
    expect(row("createServer")).toBeNull();
  });

  it("opens the request of a link and scrolls to it", async () => {
    signIn();
    renderApp("/api-docs?api=application&op=createServer");
    await waitFor(() => expect(row("createServer")).not.toBeNull());
    const entry = row("createServer") as HTMLElement;
    expect(within(entry).getAllByRole("button")[0]).toHaveAttribute("aria-expanded", "true");
    expect(vi.mocked(Element.prototype.scrollIntoView).mock.contexts).toContain(entry);
    expect(screen.getByRole("button", { name: "Admin API" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(screen.getByRole("link", { name: "the application API keys" })).toHaveAttribute(
      "href",
      "/admin/api-keys",
    );
  });

  it("opens nested fields one level at a time", async () => {
    signIn();
    const { user } = renderApp("/api-docs?api=application&op=createServer");
    await waitFor(() => expect(row("createServer")).not.toBeNull());
    const body = part(row("createServer") as HTMLElement, "Body");
    expect(body.querySelector('[data-field="memory_bytes"]')).toBeNull();
    await user.click(within(body).getByText("Fields of limits"));
    await waitFor(() =>
      expect(body.querySelector('[data-field="limits"] [data-field]')).not.toBeNull(),
    );
  });

  it("shows the client API when the admin API is not for this user", async () => {
    signIn(somebody());
    renderApp("/api-docs?api=application");
    await waitFor(() => expect(row("listServers")).not.toBeNull());
    expect(row("listNodes")).toBeNull();
  });

  it("saves the document as a file", async () => {
    const save = vi.spyOn(download, "saveTextFile").mockImplementation(() => undefined);
    signIn();
    const { user } = renderApp("/api-docs");
    await waitFor(() => expect(row("listServers")).not.toBeNull());
    await user.click(screen.getByRole("button", { name: "OpenAPI file" }));
    expect(save).toHaveBeenCalledWith(
      "halvo-openapi.json",
      expect.stringContaining('"openapi": "3.1.0"'),
      "application/json",
    );
    save.mockRestore();
  });

  it("explains a document that cannot be loaded and tries again", async () => {
    const load = vi.spyOn(spec, "loadApiDocument").mockRejectedValueOnce(new Error("no chunk"));
    signIn();
    const { user } = renderApp("/api-docs");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The API documentation could not be loaded");
    await user.click(within(alert).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(row("listServers")).not.toBeNull());
    load.mockRestore();
  });
});

// Task: TASK-0591 AC-02
it("both pages for API keys lead to their half of the documentation", async () => {
  signIn();
  const account = renderApp("/account/api-keys");
  expect(await screen.findByRole("link", { name: "All requests of the API" })).toHaveAttribute(
    "href",
    "/api-docs",
  );
  account.unmount();
  renderApp("/admin/api-keys");
  expect(await screen.findByRole("link", { name: "All requests of the API" })).toHaveAttribute(
    "href",
    "/api-docs?api=application",
  );
});
