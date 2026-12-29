// SPEC-0016 D37 (TASK-0614 AC-05, AC-06): the card "API compatibility" with its
// three settings and the way to the keys.
import { settingsCatalog } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { NOT_SHOWN_YET } from "@/features/admin-settings/settings-groups";
import { catalogEntry, checkDraft } from "@/features/admin-settings/settings-model";
import type { Schemas } from "@/lib/api";
import { makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveSudo } from "@/test/auth";
import { server } from "@/test/msw";

type Setting = Schemas["Setting"];
type Value = string | number | boolean;

function serveSettings() {
  const stored: Record<string, Value> = {};
  const patches: Record<string, unknown>[] = [];
  const list = () => ({
    data: settingsCatalog.map((entry): Setting => {
      const common = {
        key: entry.key,
        source: entry.key in stored ? "database" : "default",
        locked: false,
        ...("root_only" in entry ? { root_only: entry.root_only } : {}),
      } as const;
      if (entry.secret) {
        return { ...common, type: "string", value: null, has_value: false } as Setting;
      }
      const value = stored[entry.key] ?? entry.default;
      return { ...common, type: entry.type, value, has_value: value !== "" } as Setting;
    }),
  });
  server.use(
    onGet("/api/application/settings", () => json(list())),
    onPatch("/api/application/settings", async ({ request }) => {
      const values = (await request.json()).values as Record<string, Value>;
      patches.push(values);
      if (String(values["compat.cors_origins"] ?? "").includes("refused")) {
        return problem("setting_invalid", {
          errors: [{ pointer: "/values/compat.cors_origins", code: "setting_invalid" }],
        });
      }
      Object.assign(stored, values);
      return json(list());
    }),
  );
  return patches;
}

describe("API compatibility", () => {
  const hidden = [...NOT_SHOWN_YET];
  beforeEach(() => {
    NOT_SHOWN_YET.splice(0, NOT_SHOWN_YET.length, ...hidden.filter((key) => key !== "compat."));
  });
  afterEach(() => {
    NOT_SHOWN_YET.splice(0, NOT_SHOWN_YET.length, ...hidden);
  });

  // Task: TASK-0614 AC-06
  it("is not shown while the panel does not answer such keys", async () => {
    NOT_SHOWN_YET.push("compat.");
    signIn();
    serveSettings();
    renderApp("/admin/settings#network");
    expect(await screen.findByRole("region", { name: "API rate limits" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "API compatibility" })).not.toBeInTheDocument();
    expect(document.querySelector('[data-setting^="compat."]')).toBeNull();
  });

  // Task: TASK-0614 AC-05 AC-06
  it("shows the three settings with their defaults and saves them", async () => {
    signIn();
    serveSudo();
    const patches = serveSettings();
    const { user } = renderApp("/admin/settings#settings-compat");
    const card = within(await screen.findByRole("region", { name: "API compatibility" }));
    expect(card.getByRole("link", { name: "your API keys" })).toHaveAttribute(
      "href",
      "/account/api-keys",
    );
    expect(card.getByRole("link", { name: "application API keys" })).toHaveAttribute(
      "href",
      "/admin/api-keys",
    );
    const answer = card.getByRole("switch", {
      name: "Answer tools made for Pterodactyl and Pelican",
    });
    const console = card.getByRole("switch", { name: "Live console for these tools" });
    const pages = card.getByLabelText("Web pages that may call this API");
    expect(answer).toBeChecked();
    expect(console).toBeChecked();
    expect(pages).toHaveValue("");

    await user.click(answer);
    await user.type(pages, "https://shop.example.com/, https://b.example.com");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(pages).toHaveAccessibleDescription(
      expect.stringContaining("Enter at most 16 addresses such as https://shop.example.com"),
    );
    await waitFor(() => expect(pages).toHaveFocus());
    expect(patches).toEqual([]);
    await user.clear(pages);
    await user.type(pages, "https://shop.example.com, http://localhost:3000");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Settings saved.")).toBeInTheDocument();
    expect(patches).toEqual([
      {
        "compat.enabled": false,
        "compat.cors_origins": "https://shop.example.com, http://localhost:3000",
      },
    ]);

    // What only the panel can tell is at the field too.
    await user.clear(pages);
    await user.type(pages, "https://refused.example.com");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(pages).toBeInvalid());
  });

  // Task: TASK-0614 AC-05 AC-06
  it("leaves the switch of the API to root admins and names only the key page one can open", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.settings.read", scope: { all: true, node_ids: [] } },
      { permission: "admin.settings.manage", scope: { all: true, node_ids: [] } },
    ]);
    serveSettings();
    renderApp("/admin/settings#settings-compat");
    const card = within(await screen.findByRole("region", { name: "API compatibility" }));
    expect(card.getByRole("link", { name: "your API keys" })).toBeInTheDocument();
    expect(card.queryByRole("link", { name: "application API keys" })).not.toBeInTheDocument();
    // Only the switch of the whole API is a matter of trust (D37).
    const answer = card.getByRole("switch", {
      name: "Answer tools made for Pterodactyl and Pelican",
    });
    expect(answer).toHaveAttribute("aria-disabled", "true");
    expect(answer).toHaveAccessibleDescription(/Only a root admin can change this setting/);
    expect(card.getAllByText("Root admins only")).toHaveLength(1);
    expect(card.getByLabelText("Web pages that may call this API")).not.toHaveAttribute("readonly");
  });
});

// Task: TASK-0614 AC-05
it.each<[string, string | undefined]>([
  ["", undefined],
  ["https://shop.example.com", undefined],
  [" https://shop.example.com ,http://10.0.0.5:8080, https://[2001:db8::1]:8443 ", undefined],
  [Array.from({ length: 16 }, (_, i) => `https://a${i}.example.com`).join(","), undefined],
  [Array.from({ length: 17 }, (_, i) => `https://a${i}.example.com`).join(","), "origins"],
  ["*", "origins"],
  ["https://*.example.com", "origins"],
  ["shop.example.com", "origins"],
  ["ftp://shop.example.com", "origins"],
  ["https://shop.example.com/", "origins"],
  ["https://shop.example.com/cart", "origins"],
  ["https://Shop.example.com", "origins"],
  ["https://shop.example.com:443", "origins"],
  ["https://a.example.com,", "origins"],
  ["https://a.example.com https://b.example.com", "origins"],
  // As the panel, which refuses these too.
  ["https://a_b.example.com", "origins"],
  ["https://localhost.", "origins"],
  ["https://-a.example.com", "origins"],
  ["https://a..b", "origins"],
  ["https://a.example.com:0", "origins"],
  ["https://a.example.com:08443", "origins"],
  ["https://[2001:DB8::1]", "origins"],
  ["https://127.1", "origins"],
  ["http://localhost:3000", undefined],
  ["https://xn--mnchen-3ya.example", undefined],
])("checks the origins %j before they are sent", (draft, problem) => {
  expect(checkDraft(catalogEntry("compat.cors_origins"), draft)).toBe(problem);
});
