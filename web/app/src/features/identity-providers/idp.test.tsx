// SPEC-0009 AC-15 (TASK-0088): admin identity providers.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { IdentityProvider, Schemas } from "@/lib/api";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveSudo } from "@/test/auth";
import { server } from "@/test/msw";

const ID = "idp_01jd0000000000000000000001";

function idp(overrides: Partial<IdentityProvider> = {}): IdentityProvider {
  return {
    id: ID,
    kind: "oidc",
    name: "Firmen-Login",
    client_id: "halvo-panel",
    has_client_secret: true,
    issuer: "https://sso.example.com",
    discovery_url: null,
    scopes: ["openid", "email"],
    allowed_algs: ["RS256"],
    azp_required: true,
    allow_private_network: false,
    create_users: false,
    link_by_email: false,
    enabled: true,
    ca_pem: null,
    redirect_uri: `https://panel.example.com/api/client/auth/oauth/${ID}/callback`,
    identity_count: 3,
    created_at: "2026-11-01T12:00:00Z",
    updated_at: "2026-11-01T12:00:00Z",
    ...overrides,
  };
}

describe("identity providers (D13, D43, D49, D89)", () => {
  // AC: SPEC-0009 AC-15
  it("lists providers and keeps a refused deletion in the dialog", async () => {
    signIn();
    server.use(
      onGet("/api/application/identity-providers", () =>
        json({ data: [idp()], next_cursor: null }),
      ),
      onDelete("/api/application/identity-providers/{idp_id}", () =>
        problem("identity_last_login_method"),
      ),
    );
    const { user } = renderApp("/admin/identity-providers");
    expect(await screen.findByRole("link", { name: "Firmen-Login" })).toHaveAttribute(
      "href",
      `/admin/identity-providers/${ID}`,
    );
    expect(screen.getByText(/3 linked accounts/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete provider Firmen-Login" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete provider" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "This is the last way to sign in",
    );
  });

  // AC: SPEC-0009 AC-15
  it("shows the empty state", async () => {
    signIn();
    server.use(
      onGet("/api/application/identity-providers", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin/identity-providers");
    expect(await screen.findByText(/No provider is set up/)).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("creates a Steam provider without client fields and opens it", async () => {
    signIn();
    serveSudo();
    const bodies: Schemas["IdentityProviderCreate"][] = [];
    server.use(
      onGet("/api/application/identity-providers", () => json({ data: [], next_cursor: null })),
      onPost("/api/application/identity-providers", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json(idp({ kind: "steam", name: body.name, identity_count: 0 }), 201);
      }),
      onGet("/api/application/identity-providers/{idp_id}", () =>
        json(idp({ kind: "steam", name: "Steam", identity_count: 0 })),
      ),
    );
    const { user, router } = renderApp("/admin/identity-providers/new");
    await user.selectOptions(await screen.findByLabelText("Kind"), "steam");
    expect(screen.queryByLabelText("Client ID")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Link by confirmed email address")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Show on the sign-in page")).not.toBeChecked();
    await user.type(screen.getByLabelText("Name on the sign-in page"), "Steam");
    await user.click(screen.getByRole("button", { name: "Create provider" }));
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(`/admin/identity-providers/${ID}`),
    );
    expect(bodies).toEqual([{ kind: "steam", name: "Steam", create_users: false, enabled: false }]);
    expect(await screen.findByDisplayValue(idp().redirect_uri)).toBeInTheDocument();
  });

  // Task: TASK-0598 AC-03
  it("offers only the kinds the panel accepts, each switched off and with what it sends", async () => {
    signIn();
    const { user } = renderApp("/admin/identity-providers/new");
    const kind = await screen.findByLabelText("Kind");
    const values = within(kind)
      .getAllByRole<HTMLOptionElement>("option")
      .map((option) => option.value);
    expect(values).toEqual(["oidc", "discord", "github", "steam", "facebook", "x", "bitbucket"]);
    expect(kind).toHaveAccessibleDescription(
      /Facebook, X and Steam tell the panel no confirmed email address\./,
    );
    for (const [value, text] of [
      ["oidc", /opens the provider's page/],
      ["discord", /opens discord\.com, and the panel asks discord\.com/],
      [
        "github",
        /opens github\.com\. The panel sends github\.com the client ID, the client secret and the one-time code of this sign-in, and asks api\.github\.com/,
      ],
      ["steam", /opens steamcommunity\.com, and the panel has steamcommunity\.com confirm/],
    ] as const) {
      await user.selectOptions(kind, value);
      expect(screen.getByLabelText("Show on the sign-in page")).not.toBeChecked();
      const notice = document.querySelector("[data-warning=idp]");
      expect(notice).toHaveTextContent(/What leaves the panel: Nothing until a user clicks/);
      expect(notice).toHaveTextContent(text);
      expect(screen.getByLabelText("Show on the sign-in page")).toHaveAccessibleDescription(
        /^Off by default\. .* What leaves the panel: Nothing until/,
      );
    }
  });

  // Task: TASK-0598 AC-03
  it("drops a box that Steam cannot have, also when it was ticked before", async () => {
    signIn();
    serveSudo();
    const bodies: Schemas["IdentityProviderCreate"][] = [];
    server.use(
      onPost("/api/application/identity-providers", async ({ request }) => {
        bodies.push(await request.json());
        return problem("internal");
      }),
    );
    const { user } = renderApp("/admin/identity-providers/new");
    await user.click(await screen.findByLabelText("Create an account for new users"));
    await user.selectOptions(screen.getByLabelText("Kind"), "steam");
    expect(screen.queryByLabelText("Create an account for new users")).not.toBeInTheDocument();
    expect(screen.getByText(/tells the panel no confirmed email address/)).toBeVisible();
    await user.type(screen.getByLabelText("Name on the sign-in page"), "Steam");
    await user.click(screen.getByRole("button", { name: "Create provider" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      kind: "steam",
      name: "Steam",
      create_users: false,
      enabled: false,
    });
  });

  describe("the kinds of TASK-0547", () => {
    // Task: TASK-0708 AC-03, TASK-0598 AC-01, AC-03
    it.each([
      [
        "facebook",
        "opens www.facebook.com, and the panel asks graph.facebook.com who signed in",
        false,
      ],
      ["x", "opens x.com, and the panel asks api.x.com who signed in", false],
      [
        "bitbucket",
        "opens bitbucket.org. The panel sends bitbucket.org the client ID, the client secret and the one-time code of this sign-in, and asks api.bitbucket.org who signed in",
        true,
      ],
    ] as const)(
      "%s: a client, its addresses and only the boxes it can have",
      async (kind, notice, email) => {
        signIn();
        serveSudo();
        const bodies: Schemas["IdentityProviderCreate"][] = [];
        server.use(
          onPost("/api/application/identity-providers", async ({ request }) => {
            bodies.push(await request.json());
            return problem("internal");
          }),
        );
        const { user } = renderApp("/admin/identity-providers/new");
        await user.selectOptions(await screen.findByLabelText("Kind"), kind);
        expect(document.querySelector("[data-warning=idp]")).toHaveTextContent(notice);
        expect(screen.queryByLabelText("Issuer")).not.toBeInTheDocument();
        expect(screen.queryAllByLabelText("Create an account for new users")).toHaveLength(
          email ? 1 : 0,
        );
        expect(screen.queryAllByText(/tells the panel no confirmed email address/)).toHaveLength(
          email ? 0 : 1,
        );
        await user.type(screen.getByLabelText("Name on the sign-in page"), "Login");
        await user.type(screen.getByLabelText("Client ID"), "client-1");
        const secret = screen.getByLabelText("Client secret");
        expect(secret).toHaveAttribute("type", "password");
        await user.type(secret, "s3cret");
        await user.click(screen.getByRole("button", { name: "Create provider" }));
        await waitFor(() => expect(bodies).toHaveLength(1));
        expect(bodies[0]).toEqual({
          kind,
          name: "Login",
          client_id: "client-1",
          client_secret: "s3cret",
          create_users: false,
          enabled: false,
          ...(email ? { link_by_email: false } : {}),
        });
      },
    );
  });

  // Task: TASK-0708 AC-03
  it("keeps the app of a Facebook provider that accounts are linked to", async () => {
    signIn();
    let linked = 1;
    server.use(
      onGet("/api/application/identity-providers/{idp_id}", () =>
        json(idp({ kind: "facebook", identity_count: linked })),
      ),
    );
    const { unmount } = renderApp(`/admin/identity-providers/${ID}`);
    const client = await screen.findByLabelText("Client ID");
    expect(client).toBeDisabled();
    expect(client).toHaveAccessibleDescription(/Facebook gives every app its own IDs/);
    expect(screen.getByLabelText("Client secret")).toBeEnabled();
    unmount();
    linked = 0;
    renderApp(`/admin/identity-providers/${ID}`);
    expect(await screen.findByLabelText("Client ID")).toBeEnabled();
  });

  // AC: SPEC-0009 AC-15
  it("validates an OIDC provider before sending", async () => {
    signIn();
    let calls = 0;
    server.use(
      onPost("/api/application/identity-providers", () => {
        calls += 1;
        return problem("internal");
      }),
    );
    const { user } = renderApp("/admin/identity-providers/new");
    await user.click(await screen.findByRole("button", { name: "Create provider" }));
    expect(screen.getByLabelText("Name on the sign-in page")).toHaveFocus();
    expect(screen.getByLabelText("Issuer")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("Client secret")).toHaveAttribute("aria-invalid", "true");
    expect(calls).toBe(0);
  });

  // AC: SPEC-0009 AC-15
  it("sends only changed fields, keeps the secret and locks the issuer of a linked provider", async () => {
    signIn();
    const bodies: Schemas["IdentityProviderUpdate"][] = [];
    server.use(
      onGet("/api/application/identity-providers/{idp_id}", () => json(idp())),
      onGet("/api/application/identity-providers", () =>
        json({ data: [idp()], next_cursor: null }),
      ),
      onPatch("/api/application/identity-providers/{idp_id}", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json(idp({ name: body.name ?? "Firmen-Login", updated_at: "2026-11-25T12:00:00Z" }));
      }),
    );
    const { user } = renderApp(`/admin/identity-providers/${ID}`);
    const issuer = await screen.findByLabelText("Issuer");
    expect(issuer).toBeDisabled();
    expect(
      screen.getByText(/A secret is stored. Leave the field empty to keep it./),
    ).toBeInTheDocument();
    const name = screen.getByLabelText("Name on the sign-in page");
    await user.clear(name);
    await user.type(name, "SSO");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toEqual([{ name: "SSO" }]));
  });

  // AC: SPEC-0009 AC-15
  it("explains a trust change that needs a root admin", async () => {
    signIn();
    server.use(
      onGet("/api/application/identity-providers/{idp_id}", () => json(idp({ identity_count: 0 }))),
      onPatch("/api/application/identity-providers/{idp_id}", () =>
        problem("root_session_required"),
      ),
    );
    const { user } = renderApp(`/admin/identity-providers/${ID}`);
    await user.click(await screen.findByLabelText("Create an account for new users"));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(
      await screen.findByText(
        "Only a root admin can change this setting, after confirming their identity.",
      ),
    ).toBeInTheDocument();
  });
});
