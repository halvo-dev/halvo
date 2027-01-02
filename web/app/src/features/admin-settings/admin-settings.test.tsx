// SPEC-0008 AC-14 (settings part), TASK-0101 AC-1, T-B07: the catalog-driven
// settings pages with environment locks and resets, the write-only SMTP
// password, the test mail, the notification toggles, the per-user backup
// mails of a server, and one message per error code of every operation used.
import { operationErrors, settingsCatalog } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { SettingsDraftScope, SettingsForm } from "@/features/admin-settings/settings-form";
import { ACTIVITY_KEYS, CAPTCHA_KEYS } from "@/features/admin-settings/settings-model";
import { SudoProvider } from "@/features/auth/sudo";
import type { Schemas } from "@/lib/api";
import { activateLocale, i18n, LOCALES } from "@/lib/i18n";
import { problemMessage } from "@/lib/problem-messages";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem, type RequestBody } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState, serveSudo } from "@/test/auth";
import { withoutTranslation } from "@/test/languages";
import { server as network } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

type Setting = Schemas["Setting"];
type Values = RequestBody<"/api/application/settings", "patch">["values"];

const SMTP_PASSWORD = "Smtp-Secret-never-shown-9f2";
const HOSTILE = '<img src=x onerror="alert(1)">';

/** Every catalog key at its default, then the overrides. */
function makeSettings(overrides: Partial<Record<string, Partial<Setting>>> = {}): Setting[] {
  return settingsCatalog.map((entry): Setting => {
    const extra = overrides[entry.key] ?? {};
    const rootOnly = "root_only" in entry ? { root_only: entry.root_only } : {};
    if (entry.secret) {
      return {
        key: entry.key,
        type: "string",
        value: null,
        has_value: extra.has_value ?? false,
        source: extra.source ?? "default",
        locked: extra.locked ?? false,
        ...rootOnly,
      };
    }
    const value = (extra.value as string | number | boolean | undefined) ?? entry.default;
    return {
      key: entry.key,
      type: entry.type,
      value,
      has_value: value !== "",
      source: extra.source ?? "default",
      locked: extra.locked ?? false,
      ...rootOnly,
    };
  });
}

function serveSettings(settings: Setting[] = makeSettings()) {
  const current = { data: settings };
  const patches: Values[] = [];
  network.use(
    onGet("/api/application/settings", () => json(current)),
    onPatch("/api/application/settings", async ({ request }) => {
      const body = await request.json();
      patches.push(body.values);
      current.data = current.data.map((setting): Setting => {
        const value = (body.values as Record<string, string | number | boolean | null>)[
          setting.key
        ];
        if (value === undefined) return setting;
        if (setting.key === "mail.password") {
          return {
            ...setting,
            has_value: value !== null,
            source: value === null ? "default" : "database",
          };
        }
        const entry = settingsCatalog.find((candidate) => candidate.key === setting.key);
        return {
          ...setting,
          value: value ?? entry?.default ?? null,
          source: value === null ? "default" : "database",
        } as Setting;
      });
      return json(current);
    }),
  );
  return patches;
}

/** The page's one save bar (TASK-0288): shown while there are unsaved changes. */
function saveBar(): HTMLElement {
  return screen.getByRole("region", { name: "Unsaved changes" });
}

function saveButton(): HTMLElement {
  return within(saveBar()).getByRole("button", { name: "Save" });
}

function expectNoSaveBar() {
  expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
}

const configuredMail = {
  "mail.host": { value: "smtp.example.com", source: "database" as const },
  "mail.from_address": { value: "noreply@example.com", source: "database" as const },
  "mail.password": { has_value: true, source: "database" as const },
};

describe("error messages (TASK-0101 AC-1)", () => {
  // AC: SPEC-0008 AC-14
  it("has its own text for every error code of the settings and mail operations", () => {
    activateLocale("en");
    const missing: string[] = [];
    for (const operation of [
      "getSettings",
      "updateSettings",
      "testMail",
      "getNotificationSettings",
      "updateNotificationSettings",
    ]) {
      const codes = operationErrors[operation];
      expect(codes, operation).toBeDefined();
      for (const code of codes ?? []) {
        if (problemMessage(i18n, code) === code) missing.push(`${operation}: ${code}`);
      }
    }
    // The test mail's error_type URN (D19) has a text too.
    if (problemMessage(i18n, "mail_send_failed") === "mail_send_failed") {
      missing.push("mail_send_failed");
    }
    expect(missing).toEqual([]);
  });
});

describe("/admin/settings captcha (SPEC-0009 D15, D49, D59; TASK-0154)", () => {
  // AC: SPEC-0008 AC-14
  it("explains every kind and warns that Turnstile and reCAPTCHA send visitor data to a third party", async () => {
    signIn();
    serveSettings();
    const { user } = renderApp("/admin/settings#sign-in");
    const captcha = await screen.findByRole("region", { name: "Sign-in protection" });
    const select = within(captcha).getByLabelText("Captcha");
    expect(select).toHaveValue("off");
    expect(
      within(select)
        .getAllByRole("option")
        .map((option) => option.textContent),
    ).toEqual([
      "Off",
      "Proof of work (recommended, runs locally)",
      "Cloudflare Turnstile (sends visitor data to Cloudflare)",
      "Google reCAPTCHA (sends visitor data to Google)",
    ]);
    // Task: TASK-0305 AC-01
    // The explanation of the choices sits behind a disclosure (density rule 5).
    expect(within(captcha).getByText(/no third party is involved/)).not.toBeVisible();
    await user.click(within(captcha).getByText("What the choices mean"));
    expect(within(captcha).getByText(/no third party is involved/)).toBeVisible();
    expect(within(captcha).getByText(/Cloudflare receives data about every visitor/)).toBeVisible();
    expect(captcha.querySelector("[data-warning=captcha-turnstile]")).toBeNull();
    // Task: TASK-0598 AC-03
    // Keys that do not count wait behind one line until their kind is chosen.
    expect(within(captcha).getByLabelText("Turnstile secret key")).not.toBeVisible();
    await user.selectOptions(select, "turnstile");
    expect(within(captcha).getByLabelText("Turnstile secret key")).toBeVisible();
    const turnstileSecret = captcha.querySelector<HTMLElement>(
      '[data-setting="auth.turnstile.secret_key"]',
    );
    expect(turnstileSecret).not.toBeNull();
    expect(within(turnstileSecret ?? captcha).getByText("No value is stored.")).toBeVisible();
    expect(captcha.querySelector("[data-warning=captcha-turnstile]")).toHaveTextContent(
      /Mention this in your privacy policy/,
    );
    // Task: TASK-0548 AC-01
    expect(within(captcha).getByLabelText("reCAPTCHA secret key")).not.toBeVisible();
    await user.selectOptions(select, "recaptcha");
    expect(within(captcha).getByLabelText("reCAPTCHA secret key")).toBeVisible();
    expect(within(captcha).getByLabelText("Turnstile secret key")).not.toBeVisible();
    expect(captcha.querySelector("[data-warning=captcha-recaptcha]")).toHaveTextContent(
      /Google receives data about them/,
    );
  });

  // AC: SPEC-0008 AC-14
  it("shows root-only keys read-only to an admin who is not root (D49, D84)", async () => {
    // Role holders with admin.settings.manage reach the page from TASK-0091 on; the form
    // itself is rendered here (the route guard still admits root admins only).
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.settings.read", scope: { all: true, node_ids: [] } },
      { permission: "admin.settings.manage", scope: { all: true, node_ids: [] } },
    ]);
    const patches = serveSettings();
    const user = userEvent.setup();
    renderWithProviders(
      <SudoProvider>
        <SettingsDraftScope
          keys={[...CAPTCHA_KEYS, ...ACTIVITY_KEYS]}
          settings={{ data: makeSettings() }}
        >
          <SettingsForm
            form="captcha"
            title="Sign-in protection"
            keys={CAPTCHA_KEYS}
            settings={{ data: makeSettings() }}
          />
          <SettingsForm
            form="activity"
            title="Activity log"
            keys={ACTIVITY_KEYS}
            settings={{ data: makeSettings() }}
          />
        </SettingsDraftScope>
      </SudoProvider>,
    );
    const captcha = await screen.findByRole("region", { name: "Sign-in protection" });
    await waitFor(() =>
      expect(within(captcha).getByLabelText("Captcha")).toHaveAttribute("aria-disabled", "true"),
    );
    const select = within(captcha).getByLabelText("Captcha");
    expect(select).toHaveAttribute("aria-disabled", "true");
    expect(select).toHaveAccessibleDescription(/Only a root admin can change this setting/);
    expect(within(captcha).getAllByText("Root admins only")).toHaveLength(4);
    await user.selectOptions(select, "pow");
    // A locked control takes no draft: nothing to save, so no save bar.
    expect(select).toHaveValue("off");
    expectNoSaveBar();
    expect(patches).toEqual([]);
    // Keys that are not root-only stay editable.
    const activity = screen.getByRole("region", { name: "Activity log" });
    expect(within(activity).getByLabelText("Keep activity for (days)")).not.toHaveAttribute(
      "readonly",
    );
  });

  // AC: SPEC-0008 AC-14
  it("asks for sudo when the panel needs it and saves the captcha once confirmed (D49)", async () => {
    signIn();
    serveAuthState(makeAuthState());
    const patches = serveSettings();
    let attempts = 0;
    network.use(
      onGet("/api/client/account/mfa", () => json(makeMfaStatus())),
      onGet("/api/client/account/identities", () => json({ data: [] })),
      onPost("/api/client/auth/sudo", () => {
        serveSudo();
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
      onPatch("/api/application/settings", async ({ request }) => {
        attempts += 1;
        if (attempts === 1) return problem("sudo_required");
        patches.push((await request.json()).values);
        return json({
          data: makeSettings({ "auth.captcha": { value: "pow", source: "database" } }),
        });
      }),
    );
    const { user } = renderApp("/admin/settings#sign-in");
    const captcha = await screen.findByRole("region", { name: "Sign-in protection" });
    await user.selectOptions(within(captcha).getByLabelText("Captcha"), "pow");
    await user.click(saveButton());
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
      "pw",
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
    expect(await screen.findByText("Settings saved.")).toBeInTheDocument();
    expect(patches).toEqual([{ "auth.captcha": "pow" }]);
  });
});

describe("/admin/settings (D20, P-BASE-04)", () => {
  // Task: TASK-0672 AC-01
  it("offers the translated languages and the stored one, by their names", async () => {
    withoutTranslation("pt-BR");
    signIn();
    const patches = serveSettings(
      makeSettings({ "app.default_locale": { value: "pt-BR", source: "database" } }),
    );
    const { user } = renderApp("/admin/settings#appearance");
    const select = await screen.findByLabelText("Default language");
    const brazilian = "Português (Brasil) (machine-translated)";
    expect(select).toHaveDisplayValue(brazilian);
    const names = () =>
      within(select)
        .getAllByRole("option")
        .map((option) => option.textContent);
    const translated = Object.keys(LOCALES);
    expect(translated).not.toContain("pt-BR");
    expect(names()).toHaveLength(translated.length + 1);
    expect(names().slice(0, 2)).toEqual(["English", "Deutsch"]);
    expect(names()).toContain("Polski (machine-translated)");
    await user.selectOptions(select, "Deutsch");
    // The stored one stays, so the choice can be taken back.
    expect(names()).toContain(brazilian);
    await user.click(saveButton());
    expect(await screen.findByText("Settings saved.")).toBeInTheDocument();
    expect(patches).toEqual([{ "app.default_locale": "de" }]);
  });

  // AC: SPEC-0008 AC-14
  it("builds the fields from the catalog and shows locks, sources and values as text", async () => {
    signIn();
    serveSettings(
      makeSettings({
        "activity.retention_days": { value: 180, source: "environment", locked: true },
        "app.public_url": {
          value: "https://panel.example.com",
          source: "environment",
          locked: true,
        },
        "webhooks.retention_days": { value: 14, source: "database" },
      }),
    );
    const { user } = renderApp("/admin/settings#data");
    await screen.findByRole("heading", { level: 1, name: "Settings" });
    const activity = await screen.findByRole("region", { name: "Activity log" });
    const retention = within(activity).getByLabelText("Keep activity for (days)");
    expect(retention).toHaveValue("180");
    expect(retention).toHaveAttribute("readonly");
    expect(within(activity).getByText("HALVO_ACTIVITY_RETENTION_DAYS")).toBeInTheDocument();
    expect(within(activity).getByText("Set by the environment")).toBeInTheDocument();
    expect(retention).toHaveAccessibleDescription(/HALVO_ACTIVITY_RETENTION_DAYS/);
    const webhooks = screen.getByRole("region", { name: "Webhooks" });
    expect(within(webhooks).getByLabelText("Keep webhook deliveries for (days)")).toHaveValue("14");
    expect(within(webhooks).getByText("Changed")).toBeInTheDocument();
    expect(within(webhooks).getByText("From 1 to 365.", { exact: false })).toBeInTheDocument();
    expect(
      within(webhooks).getByRole("switch", { name: "Allow global webhooks to private networks" }),
    ).not.toBeChecked();
    expect(screen.queryByRole("region", { name: "Mail server" })).not.toBeInTheDocument();
    // Task: TASK-0305 AC-01
    // The General area holds the public URL.
    await user.click(screen.getByRole("link", { name: "General" }));
    const publicURL = await screen.findByLabelText("Public panel URL");
    expect(publicURL).toHaveValue("https://panel.example.com");
    expect(publicURL).toHaveAttribute("readonly");
    expect(publicURL).toHaveAccessibleDescription(/HALVO_PUBLIC_URL/);
  });

  // Task: TASK-0691 AC-04
  it("shows the size limit of the editor with its bounds", async () => {
    signIn();
    serveSettings(
      makeSettings({ "files.editor_max_bytes": { value: 8_388_608, source: "database" } }),
    );
    renderApp("/admin/settings#servers");
    const field = await screen.findByLabelText("Maximum file editor size (bytes)");
    expect(field).toHaveValue("8388608");
    expect(field).toHaveAccessibleDescription(/From 1 to 16,777,216\./);
    expect(field).toHaveAccessibleDescription(/older version of Halvo keep 4,194,304 bytes/);
  });

  // TASK-0305 round 2: the catalog in areas, one at a time, each a deep link.
  // Task: TASK-0305 AC-01
  it("shows one area at a time, marks its tab and asks before leaving unsaved changes", async () => {
    signIn();
    serveSettings();
    const { user } = renderApp("/admin/settings#data");
    const webhooks = await screen.findByRole("region", { name: "Webhooks" });
    const nav = screen.getByRole("navigation", { name: "Settings sections" });
    const tabs = within(nav).getAllByRole("link");
    expect(tabs.map((tab) => tab.textContent)).toEqual([
      "General",
      "Appearance",
      "Sign-in and security",
      "Servers",
      "Network and API",
      "Backups and logs",
      "Integrations",
      "Mail",
      "Banners",
    ]);
    expect(within(nav).getByRole("link", { name: "Backups and logs" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    expect(screen.getByRole("region", { name: "Backups" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Sign-in protection" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();

    // A change, then another area: the guard asks; "cancel" keeps the change.
    const field = within(webhooks).getByLabelText("Keep webhook deliveries for (days)");
    await user.clear(field);
    await user.type(field, "45");
    const confirm = vi.spyOn(window, "confirm").mockReturnValueOnce(false);
    await user.click(within(nav).getByRole("link", { name: "Network and API" }));
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(field).toHaveValue("45");
    // "OK" discards it and opens the other area.
    confirm.mockReturnValueOnce(true);
    await user.click(within(nav).getByRole("link", { name: "Network and API" }));
    expect(await screen.findByRole("region", { name: "API rate limits" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Daemon connection" })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Webhooks" })).not.toBeInTheDocument();
    expect(within(nav).getByRole("link", { name: "Network and API" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    confirm.mockRestore();
  });

  // Task: TASK-0305 AC-01
  it("opens the area of an old section link", async () => {
    signIn();
    serveSettings();
    renderApp("/admin/settings#settings-captcha");
    expect(await screen.findByRole("region", { name: "Sign-in protection" })).toBeInTheDocument();
    expect(
      within(screen.getByRole("navigation", { name: "Settings sections" })).getByRole("link", {
        name: "Sign-in and security",
      }),
    ).toHaveAttribute("aria-current", "page");
  });

  // AC: SPEC-0008 AC-14
  it("saves only the changed keys and resets a key to its default with null", async () => {
    signIn();
    const patches = serveSettings(
      makeSettings({ "webhooks.retention_days": { value: 14, source: "database" } }),
    );
    const { user } = renderApp("/admin/settings#data");
    const activity = await screen.findByRole("region", { name: "Activity log" });
    await user.click(
      within(activity).getByRole("switch", { name: "Show admin actions in server activity" }),
    );
    await user.click(saveButton());
    expect(await screen.findByText("Settings saved.")).toBeInTheDocument();
    expect(patches).toEqual([{ "activity.show_admin_on_servers": true }]);

    const webhooks = screen.getByRole("region", { name: "Webhooks" });
    await user.click(
      within(webhooks).getByRole("button", {
        name: "Reset to default: Keep webhook deliveries for (days)",
      }),
    );
    expect(within(webhooks).getByLabelText("Keep webhook deliveries for (days)")).toHaveValue("30");
    expect(
      within(webhooks).getByText("Goes back to the default (30) when you save."),
    ).toBeVisible();
    await user.click(saveButton());
    await screen.findByText("Settings saved.");
    expect(patches[1]).toEqual({ "webhooks.retention_days": null });
    expect(within(webhooks).queryByText("Changed")).not.toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("checks the catalog bounds before sending and focuses the field", async () => {
    signIn();
    const patches = serveSettings();
    const { user } = renderApp("/admin/settings#data");
    const activity = await screen.findByRole("region", { name: "Activity log" });
    const retention = within(activity).getByLabelText("Keep activity for (days)");
    await user.clear(retention);
    await user.type(retention, "7");
    await user.click(saveButton());
    expect(
      await within(activity).findByText("Enter a whole number from 30 to 3,650."),
    ).toBeInTheDocument();
    expect(retention).toHaveFocus();
    expect(retention).toHaveAttribute("aria-invalid", "true");
    expect(within(saveBar()).getByRole("alert")).toHaveTextContent("Check the marked fields.");
    expect(patches).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  it("shows the save bar only while something changed and discards the changes (P-11)", async () => {
    signIn();
    const patches = serveSettings();
    const { user } = renderApp("/admin/settings#data");
    const webhooks = await screen.findByRole("region", { name: "Webhooks" });
    expectNoSaveBar();
    const field = within(webhooks).getByLabelText("Keep webhook deliveries for (days)");
    await user.clear(field);
    await user.type(field, "45");
    const activity = screen.getByRole("region", { name: "Activity log" });
    await user.click(
      within(activity).getByRole("switch", { name: "Show admin actions in server activity" }),
    );
    expect(within(saveBar()).getByText("2 unsaved changes")).toBeVisible();
    // Typing the saved value again is no change.
    await user.clear(field);
    await user.type(field, "30");
    expect(within(saveBar()).getByText("1 unsaved change")).toBeVisible();
    await user.click(within(saveBar()).getByRole("button", { name: "Discard" }));
    expectNoSaveBar();
    expect(await screen.findByText("Changes discarded.")).toBeInTheDocument();
    expect(
      within(activity).getByRole("switch", { name: "Show admin actions in server activity" }),
    ).not.toBeChecked();
    // Focus goes back to the field that was changed, not to <body>.
    await waitFor(() =>
      expect(
        within(activity).getByRole("switch", { name: "Show admin actions in server activity" }),
      ).toHaveFocus(),
    );
    expect(patches).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  it("shows the panel's own reason for a 422 setting_invalid at its field", async () => {
    signIn();
    serveSettings();
    network.use(
      onPatch("/api/application/settings", () =>
        problem("setting_invalid", {
          errors: [{ pointer: "/values/webhooks.retention_days", code: "setting_invalid" }],
        }),
      ),
    );
    const { user } = renderApp("/admin/settings#data");
    const webhooks = await screen.findByRole("region", { name: "Webhooks" });
    const field = within(webhooks).getByLabelText("Keep webhook deliveries for (days)");
    await user.clear(field);
    await user.type(field, "100");
    await user.click(saveButton());
    // 100 is inside the catalog bounds: the field shows the panel's code text,
    // not a bounds hint guessed from the field type.
    expect(
      await within(webhooks).findByText(problemMessage(i18n, "setting_invalid")),
    ).toBeInTheDocument();
    expect(within(webhooks).queryByText(/Enter a whole number/)).not.toBeInTheDocument();
    expect(field).toHaveAccessibleDescription(
      expect.stringContaining(problemMessage(i18n, "setting_invalid")),
    );
    await waitFor(() => expect(field).toHaveFocus());
    expect(within(saveBar()).getByRole("alert")).toHaveTextContent(
      "The panel did not accept the marked fields.",
    );
  });

  // AC: SPEC-0008 AC-14
  it("drops the stale draft of a key that became locked (409 setting_locked)", async () => {
    signIn();
    let locked = false;
    const patches: Values[] = [];
    network.use(
      onGet("/api/application/settings", () =>
        json({
          data: makeSettings(
            locked
              ? { "webhooks.retention_days": { value: 60, source: "environment", locked: true } }
              : {},
          ),
        }),
      ),
      onPatch("/api/application/settings", async ({ request }) => {
        patches.push((await request.json()).values);
        locked = true;
        return problem("setting_locked", {
          errors: [{ pointer: "/values/webhooks.retention_days", code: "setting_locked" }],
        });
      }),
    );
    const { user } = renderApp("/admin/settings#data");
    const webhooks = await screen.findByRole("region", { name: "Webhooks" });
    const field = within(webhooks).getByLabelText("Keep webhook deliveries for (days)");
    await user.clear(field);
    await user.type(field, "100");
    await user.click(saveButton());
    expect(await within(webhooks).findByText("HALVO_WEBHOOKS_RETENTION_DAYS")).toBeInTheDocument();
    // The field shows the environment's value read-only, not the typed 100.
    await waitFor(() => expect(field).toHaveValue("60"));
    expect(field).toHaveAttribute("readonly");
    expect(within(webhooks).getByText(problemMessage(i18n, "setting_locked"))).toBeInTheDocument();
    // The page-level reason stays after the save bar hid (nothing left to save).
    expect(screen.getByText(/locked by an environment variable in the meantime/)).toBeVisible();
    // Nothing is left to save: the stale draft is gone with the save bar.
    expectNoSaveBar();
    expect(patches).toEqual([{ "webhooks.retention_days": 100 }]);
  });

  /** The first save finds a locked key; every later read of the settings waits for `answer`. */
  function serveLateLock() {
    const patches: Values[] = [];
    let current = makeSettings();
    let reads = 0;
    let answer = () => {};
    const held = new Promise<void>((resolve) => {
      answer = resolve;
    });
    network.use(
      onGet("/api/application/settings", async () => {
        reads += 1;
        const data = current;
        if (reads > 1) await held;
        return json({ data });
      }),
      onPatch("/api/application/settings", async ({ request }) => {
        const { values } = await request.json();
        patches.push(values);
        const locked = {
          "webhooks.retention_days": { value: 60, source: "environment", locked: true },
        } as const;
        if (values["webhooks.retention_days"] !== undefined) {
          current = makeSettings(locked);
          return problem("setting_locked", {
            errors: [{ pointer: "/values/webhooks.retention_days", code: "setting_locked" }],
          });
        }
        current = makeSettings({
          ...locked,
          "activity.retention_days": {
            value: values["activity.retention_days"] ?? null,
            source: "database",
          },
        });
        return json({ data: current });
      }),
    );
    return { patches, answer: () => answer(), reads: () => reads };
  }

  async function openRetention() {
    const app = renderApp("/admin/settings#data");
    const webhooks = await screen.findByRole("region", { name: "Webhooks" });
    const activity = screen.getByRole("region", { name: "Activity log" });
    return {
      ...app,
      locked: within(webhooks).getByLabelText("Keep webhook deliveries for (days)"),
      other: within(activity).getByLabelText("Keep activity for (days)"),
    };
  }

  // Task: TASK-0757 AC-01
  it("takes Enter while the settings are still being read again after a lock", async () => {
    signIn();
    const { patches, answer, reads } = serveLateLock();
    const { user, locked, other } = await openRetention();
    await user.clear(other);
    await user.type(other, "45");
    await user.clear(locked);
    await user.type(locked, "100{Enter}");
    expect(
      await screen.findByText(/locked by an environment variable in the meantime/),
    ).toBeVisible();
    await waitFor(() => expect(reads()).toBe(2));

    // The page still shows both changes, and Enter sends what it shows.
    await user.clear(other);
    await user.type(other, "120{Enter}");
    await waitFor(() => expect(patches).toHaveLength(2));
    expect(patches[1]).toEqual({
      "activity.retention_days": 120,
      "webhooks.retention_days": 100,
    });
    expect(
      await screen.findByText(/locked by an environment variable in the meantime/),
    ).toBeVisible();

    // The read ends: the lock shows, and what was typed since then stays.
    await user.clear(other);
    await user.type(other, "150");
    answer();
    await waitFor(() => expect(locked).toHaveAttribute("readonly"));
    expect(locked).toHaveValue("60");
    expect(other).toHaveValue("150");
    await user.type(other, "{Enter}");
    expect(await screen.findByText("Settings saved.")).toBeVisible();
    expect(patches[2]).toEqual({ "activity.retention_days": 150 });
  });

  // Task: TASK-0757 AC-01
  it("keeps a second save when the read after the lock answers later", async () => {
    signIn();
    const { patches, answer, reads } = serveLateLock();
    const { user, queryClient, locked, other } = await openRetention();
    const before = (locked as HTMLInputElement).value;
    await user.clear(locked);
    await user.type(locked, "100{Enter}");
    expect(
      await screen.findByText(/locked by an environment variable in the meantime/),
    ).toBeVisible();
    await waitFor(() => expect(reads()).toBe(2));

    await user.clear(locked);
    await user.type(locked, before);
    await user.clear(other);
    await user.type(other, "120{Enter}");
    expect(await screen.findByText("Settings saved.")).toBeVisible();
    expect(patches[1]).toEqual({ "activity.retention_days": 120 });

    // That read started before the second save and still holds the old value.
    answer();
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(other).toHaveValue("120");
    expect(locked).toHaveValue("60");
  });

  // AC: SPEC-0008 AC-14
  it("does not count a trailing space as a change", async () => {
    signIn();
    const patches = serveSettings(makeSettings(configuredMail));
    const { user } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    await user.type(within(server).getByLabelText("SMTP server"), " ");
    expectNoSaveBar();
    expect(patches).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  it("refuses control characters such as a pasted tab before sending", async () => {
    signIn();
    const patches = serveSettings();
    const { user } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    const name = within(server).getByLabelText("Sender name");
    await user.clear(name);
    await user.click(name);
    await user.paste("Halvo\tPanel");
    await user.click(saveButton());
    expect(await within(server).findByText("Remove the control characters.")).toBeInTheDocument();
    await waitFor(() => expect(name).toHaveFocus());
    expect(patches).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  it("counts max_len in code points and does not cut a long value", async () => {
    signIn();
    const patches = serveSettings();
    const { user } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    const name = within(server).getByLabelText("Sender name");
    expect(name).not.toHaveAttribute("maxlength");
    // 191 code points of which many take 2 UTF-16 units (and 4 UTF-8 bytes).
    const fits = "\u{1F680}".repeat(100) + "ä".repeat(91);
    await user.clear(name);
    await user.click(name);
    await user.paste(fits);
    await user.click(saveButton());
    await screen.findByText("Settings saved.");
    expect(patches).toEqual([{ "mail.from_name": fits }]);
    await user.click(name);
    await user.paste("x");
    await user.click(saveButton());
    expect(await within(server).findByText("Enter at most 191 characters.")).toBeInTheDocument();
    expect(patches).toHaveLength(1);
  });

  // AC: SPEC-0008 AC-14
  it("moves the focus between Reset and Undo and to Undo after Remove (keyboard)", async () => {
    signIn();
    serveSettings(
      makeSettings({
        ...configuredMail,
        "mail.port": { value: 465, source: "database" },
      }),
    );
    const { user } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    const reset = within(server).getByRole("button", { name: "Reset to default: Port" });
    reset.focus();
    await user.keyboard("{Enter}");
    const undo = within(server).getByRole("button", { name: "Undo: Port" });
    expect(undo).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(within(server).getByRole("button", { name: "Reset to default: Port" })).toHaveFocus();

    within(server).getByRole("button", { name: "Remove the stored password" }).focus();
    await user.keyboard("{Enter}");
    expect(within(server).getByRole("button", { name: "Undo: SMTP password" })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(
      within(server).getByRole("button", { name: "Remove the stored password" }),
    ).toHaveFocus();
  });

  // AC: SPEC-0008 AC-14
  it("shows the loading state and an error with a retry", async () => {
    signIn();
    let fail = true;
    network.use(
      onGet("/api/application/settings", () =>
        fail ? problem("internal") : json({ data: makeSettings() }),
      ),
    );
    const { user } = renderApp("/admin/settings#data");
    expect(await screen.findByText("The settings could not be loaded")).toBeInTheDocument();
    fail = false;
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("region", { name: "Activity log" })).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("shows no access when the panel refuses the settings (403)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    network.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/settings", () => problem("forbidden")),
    );
    renderApp("/admin/settings");
    expect(
      await screen.findByText("You do not have permission to see the instance settings."),
    ).toBeInTheDocument();
    const nav = screen.getByRole("navigation", { name: "Main" });
    expect(within(nav).queryByRole("link", { name: "Settings" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0010 AC-06
  it("lets a role holder who is not root use the page, root-only keys read-only (SPEC-0010 AC-06, D87)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }), [
      { permission: "admin.settings.read", scope: { all: true, node_ids: [] } },
      { permission: "admin.settings.manage", scope: { all: true, node_ids: [] } },
    ]);
    serveSettings();
    const { user } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    expect(within(server).getByLabelText("SMTP server")).toHaveAttribute("readonly");
    expect(within(server).getByLabelText("SMTP server")).toHaveAccessibleDescription(
      /Only a root admin can change this setting/,
    );
    // mail.from_name is not root-only (D87): editable.
    expect(within(server).getByLabelText("Sender name")).not.toHaveAttribute("readonly");
    await user.click(screen.getByRole("link", { name: "Sign-in and security" }));
    const captcha = await screen.findByRole("region", { name: "Sign-in protection" });
    expect(within(captcha).getByLabelText("Captcha")).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("link", { name: "Backups and logs" }));
    const activity = await screen.findByRole("region", { name: "Activity log" });
    expect(within(activity).getByLabelText("Keep activity for (days)")).not.toHaveAttribute(
      "readonly",
    );
  });

  // AC: SPEC-0008 AC-14
  it("links the settings in the main navigation for admins", async () => {
    signIn();
    serveSettings();
    renderApp("/admin/settings");
    const nav = await screen.findByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: "Settings" })).toHaveAttribute(
      "href",
      "/admin/settings",
    );
  });
});

describe("/admin/settings/mail (D11, D14, D19)", () => {
  // AC: SPEC-0008 AC-14
  it("shows the not-configured state and the hostile values as text", async () => {
    signIn();
    serveSettings(makeSettings({ "mail.from_name": { value: HOSTILE, source: "database" } }));
    renderApp("/admin/settings/mail");
    expect(await screen.findByText("Mail is not set up")).toBeInTheDocument();
    const server = screen.getByRole("region", { name: "Mail server" });
    expect(within(server).getByLabelText("Sender name")).toHaveValue(HOSTILE);
    expect(document.querySelector("img")).toBeNull();
    expect(within(server).getByText("No password is stored.")).toBeInTheDocument();
    expect(within(server).getByLabelText("Encryption")).toHaveValue("starttls");
  });

  // AC: SPEC-0008 AC-14
  it("keeps the SMTP password write-only and out of the cache and browser storage", async () => {
    signIn();
    const patches = serveSettings(makeSettings(configuredMail));
    const { user, queryClient } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    expect(screen.queryByText("Mail is not set up")).not.toBeInTheDocument();
    const password = within(server).getByLabelText("SMTP password");
    expect(password).toHaveAttribute("type", "password");
    expect(password).toHaveAttribute("autocomplete", "new-password");
    expect(password).toHaveValue("");
    expect(within(server).getByText(/A password is stored\. It is never shown/)).toBeVisible();

    await user.type(password, SMTP_PASSWORD);
    await user.click(saveButton());
    await screen.findByText("Settings saved.");
    expect(patches).toEqual([{ "mail.password": SMTP_PASSWORD }]);
    expect(within(server).getByLabelText("SMTP password")).toHaveValue("");
    expect(serializedQueryCache(queryClient)).not.toContain(SMTP_PASSWORD);
    expect(JSON.stringify({ ...window.sessionStorage })).not.toContain(SMTP_PASSWORD);
    expect(JSON.stringify({ ...window.localStorage })).not.toContain(SMTP_PASSWORD);
    expect(document.body.innerHTML).not.toContain(SMTP_PASSWORD);

    await user.click(within(server).getByRole("button", { name: "Remove the stored password" }));
    expect(within(server).getByText("The stored password is removed when you save.")).toBeVisible();
    expect(within(server).getByLabelText("SMTP password")).toHaveAttribute("readonly");
    await user.click(saveButton());
    await within(server).findByText("No password is stored.");
    expect(patches[1]).toEqual({ "mail.password": null });
  });

  // AC: SPEC-0008 AC-14
  it("shows a locked password and locked fields read-only", async () => {
    signIn();
    serveSettings(
      makeSettings({
        "mail.host": { value: "smtp.example.com", source: "environment", locked: true },
        "mail.password": { has_value: true, source: "environment", locked: true },
        "mail.encryption": { value: "tls", source: "environment", locked: true },
      }),
    );
    renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    expect(within(server).getByLabelText("SMTP server")).toHaveAttribute("readonly");
    expect(within(server).getByLabelText("SMTP password")).toHaveAttribute("readonly");
    // Locked select and checkboxes stay focusable and keep their value.
    const encryption = within(server).getByLabelText("Encryption");
    expect(encryption).toHaveAttribute("aria-disabled", "true");
    expect(encryption).toBeEnabled();
    expect(within(server).getByText("HALVO_MAIL_PASSWORD")).toBeInTheDocument();
    expect(
      within(server).queryByRole("button", { name: "Remove the stored password" }),
    ).not.toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("warns about unencrypted mail", async () => {
    signIn();
    serveSettings(makeSettings(configuredMail));
    const { user } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    await user.selectOptions(within(server).getByLabelText("Encryption"), "none");
    expect(within(server).getByText(/sent unencrypted/)).toBeVisible();
  });

  // AC: SPEC-0008 AC-14
  it("sends the test mail and shows success", async () => {
    signIn();
    serveSettings(makeSettings(configuredMail));
    const sent: string[] = [];
    network.use(
      onPost("/api/application/settings/mail/test", async ({ request }) => {
        sent.push((await request.json()).to);
        return json({ ok: true, error_type: null, detail: "250 Ok" });
      }),
    );
    const { user } = renderApp("/admin/settings/mail");
    const test = await screen.findByRole("region", { name: "Test mail" });
    expect(within(test).getByLabelText("Recipient")).toHaveValue("admin@example.com");
    await user.click(within(test).getByRole("button", { name: "Send test mail" }));
    expect(
      await within(test).findByText(/accepted the test mail for admin@example\.com/),
    ).toBeInTheDocument();
    expect(sent).toEqual(["admin@example.com"]);
  });

  // AC: SPEC-0008 AC-14
  it("shows a failed send with the mail server's answer as text", async () => {
    signIn();
    serveSettings(makeSettings(configuredMail));
    network.use(
      onPost("/api/application/settings/mail/test", () =>
        json({
          ok: false,
          error_type: "urn:halvo:problem:mail_send_failed",
          detail: `550 5.1.1 ${HOSTILE} rejected`,
        }),
      ),
    );
    const { user } = renderApp("/admin/settings/mail");
    const test = await screen.findByRole("region", { name: "Test mail" });
    await user.click(within(test).getByRole("button", { name: "Send test mail" }));
    expect(
      await within(test).findByText("The mail server did not accept the mail."),
    ).toBeInTheDocument();
    expect(within(test).getByText(`550 5.1.1 ${HOSTILE} rejected`)).toBeInTheDocument();
    expect(document.querySelector("img")).toBeNull();
  });

  // AC: SPEC-0008 AC-14
  it("explains mail_not_configured and checks the recipient", async () => {
    signIn();
    serveSettings();
    let calls = 0;
    network.use(
      onPost("/api/application/settings/mail/test", () => {
        calls += 1;
        return problem("mail_not_configured");
      }),
    );
    const { user } = renderApp("/admin/settings/mail");
    const test = await screen.findByRole("region", { name: "Test mail" });
    const recipient = within(test).getByLabelText("Recipient");
    await user.clear(recipient);
    await user.click(within(test).getByRole("button", { name: "Send test mail" }));
    expect(
      within(test).getByText("Enter the email address that should receive the test mail."),
    ).toBeInTheDocument();
    expect(recipient).toHaveFocus();
    expect(calls).toBe(0);
    await user.type(recipient, "ops@example.com");
    await user.click(within(test).getByRole("button", { name: "Send test mail" }));
    expect(await within(test).findByText(/Mail is not set up yet/)).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("announces the send and shows each kind of failed result", async () => {
    signIn();
    serveSettings(makeSettings(configuredMail));
    let release: () => void = () => {};
    const answers: Schemas["MailTestResult"][] = [
      { ok: false, error_type: "urn:halvo:problem:mail_not_configured", detail: "" },
      { ok: false, error_type: null, detail: "421 try later" },
    ];
    let call = 0;
    network.use(
      onPost("/api/application/settings/mail/test", async () => {
        call += 1;
        if (call === 1) {
          await new Promise<void>((resolve) => {
            release = resolve;
          });
          return json({ ok: true, error_type: null, detail: "250 Ok" });
        }
        const answer = answers.shift();
        if (answer !== undefined) return json(answer);
        return problem("rate_limited", { retryAfterSeconds: 600 });
      }),
    );
    const { user } = renderApp("/admin/settings/mail");
    const test = await screen.findByRole("region", { name: "Test mail" });
    const send = within(test).getByRole("button", { name: /Send test mail|Sending/ });
    await user.click(send);
    expect(
      await within(test).findByText("Sending the test mail… This can take up to 15 seconds."),
    ).toBeInTheDocument();
    release();
    expect(await within(test).findByText(/accepted the test mail/)).toBeInTheDocument();

    // ok:false with the not-configured type (D19 allows both URNs).
    await user.click(send);
    expect(
      await within(test).findByText(problemMessage(i18n, "mail_not_configured")),
    ).toBeInTheDocument();
    // ok:false without a type: the generic text and the server's answer.
    await user.click(send);
    expect(await within(test).findByText("The test mail could not be sent.")).toBeInTheDocument();
    expect(within(test).getByText("421 try later")).toBeInTheDocument();
    // 429: five test mails per admin and hour, with the wait.
    await user.click(send);
    expect(await within(test).findByText(/Too many requests\. Try again in/)).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("tells that the test uses the saved settings while the mail server form is dirty", async () => {
    signIn();
    serveSettings(makeSettings(configuredMail));
    const { user } = renderApp("/admin/settings/mail");
    const server = await screen.findByRole("region", { name: "Mail server" });
    await user.type(within(server).getByLabelText("Port"), "0");
    const test = screen.getByRole("region", { name: "Test mail" });
    expect(within(test).getByText(/You have unsaved changes to the mail server/)).toBeVisible();
  });

  describe("fields of the other mail services", () => {
    async function openMail() {
      const { user } = renderApp("/admin/settings/mail");
      const server = await screen.findByRole("region", { name: "Mail server" });
      const other = server.querySelector("details");
      if (other === null) throw new Error("no disclosure for the other services");
      const summary = within(other).getByText("Other mail services");
      return { user, server, other, summary };
    }

    it("sit closed behind one line, and every mail key stays on the page", async () => {
      signIn();
      serveSettings(makeSettings(configuredMail));
      const { user, server, other, summary } = await openMail();
      expect(other).not.toHaveAttribute("open");
      expect(other).not.toContainElement(within(server).getByLabelText("SMTP server"));
      expect(other).toContainElement(within(server).getByLabelText("Mailgun sending domain"));
      expect(other).toContainElement(within(server).getByLabelText("Postmark server token"));
      for (const entry of settingsCatalog.filter((candidate) =>
        candidate.key.startsWith("mail."),
      )) {
        expect(document.querySelectorAll(`[data-setting="${entry.key}"]`)).toHaveLength(1);
      }
      await user.click(summary);
      expect(other).toHaveAttribute("open");
    });

    it("follow the chosen transport; stored values of the former one open the line", async () => {
      signIn();
      serveSettings(makeSettings(configuredMail));
      const { user, server, other } = await openMail();
      await user.selectOptions(within(server).getByLabelText("Mail transport"), "mailgun");
      expect(other).not.toContainElement(within(server).getByLabelText("Mailgun sending domain"));
      expect(other).toContainElement(within(server).getByLabelText("SMTP server"));
      expect(other).toHaveAttribute("open");
      expect(within(server).getByLabelText("Mail transport")).toHaveFocus();
    });

    it("are open from the start when one of them has a stored value", async () => {
      signIn();
      serveSettings(
        makeSettings({
          ...configuredMail,
          "mail.postmark_token": { has_value: true, source: "environment", locked: true },
        }),
      );
      const { other } = await openMail();
      expect(other).toHaveAttribute("open");
    });

    it("open again for a field error and when a discard gives the focus back", async () => {
      signIn();
      serveSettings(makeSettings(configuredMail));
      network.use(
        onPatch("/api/application/settings", () =>
          problem("validation_failed", {
            errors: [{ pointer: "/values/mail.mailgun_domain", code: "setting_invalid" }],
          }),
        ),
      );
      const { user, server, other, summary } = await openMail();
      await user.click(summary);
      const domain = within(server).getByLabelText("Mailgun sending domain");
      await user.type(domain, "mg.example.com");
      await user.click(summary);
      expect(other).not.toHaveAttribute("open");
      await user.click(saveButton());
      await waitFor(() => expect(domain).toHaveFocus());
      expect(other).toHaveAttribute("open");
      expect(domain).toHaveAccessibleDescription(
        expect.stringContaining(problemMessage(i18n, "setting_invalid")),
      );

      await user.click(summary);
      expect(other).not.toHaveAttribute("open");
      await user.click(within(saveBar()).getByRole("button", { name: "Discard" }));
      await waitFor(() => expect(domain).toHaveFocus());
      expect(other).toHaveAttribute("open");
    });
  });

  // AC: SPEC-0008 AC-14
  it("turns a notification mail off for the instance", async () => {
    signIn();
    const patches = serveSettings();
    const { user } = renderApp("/admin/settings/mail");
    const notifications = await screen.findByRole("region", { name: "Notification mails" });
    const toggles = within(notifications).getAllByRole("switch");
    expect(toggles).toHaveLength(
      settingsCatalog.filter((entry) => entry.key.startsWith("mail.notify.")).length,
    );
    await user.click(within(notifications).getByRole("switch", { name: "Install finished" }));
    await user.click(saveButton());
    await screen.findByText("Settings saved.");
    expect(patches).toEqual([{ "mail.notify.install_finished": false }]);
  });

  // AC: SPEC-0008 AC-14
  it("renders in German", async () => {
    signIn();
    serveSettings();
    renderApp("/admin/settings/mail", { locale: "de" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Mail-Einstellungen" }),
    ).toBeVisible();
    expect(await screen.findByRole("region", { name: "Testmail" })).toBeInTheDocument();
  });
});

describe("backup mails of a server (D14)", () => {
  const SERVER_ID = "srv_01jd0000000000000000000001";

  // AC: SPEC-0008 AC-14
  it("reads and saves the caller's manual and scheduled backup mails", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    const saved: RequestBody<"/api/client/servers/{server_id}/notification-settings", "patch">[] =
      [];
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            backup_limit: 3,
            effective_permissions: ["server.details.read", "server.backups.read"],
          }),
        ),
      ),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [] })),
      onGet("/api/client/servers/{server_id}/notification-settings", () =>
        json({ backup_finished_manual: false, backup_finished_scheduled: true }),
      ),
      onPatch("/api/client/servers/{server_id}/notification-settings", async ({ request }) => {
        const body = await request.json();
        saved.push(body);
        return json(body);
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/backups`);
    // TASK-0306: the backup mails open in a side sheet.
    await user.click(await screen.findByRole("button", { name: "Backup notifications" }));
    const region = await screen.findByRole("dialog", { name: "Backup mails" });
    const manual = await within(region).findByRole("checkbox", { name: "Manual backups" });
    expect(manual).not.toBeChecked();
    expect(within(region).getByRole("checkbox", { name: "Scheduled backups" })).toBeChecked();
    await user.click(manual);
    await user.click(within(region).getByRole("button", { name: "Save" }));
    expect(await within(region).findByText("Your mail settings were saved.")).toBeInTheDocument();
    expect(saved).toEqual([{ backup_finished_manual: true, backup_finished_scheduled: true }]);
  });

  // AC: SPEC-0008 AC-14
  it("shows a failed save", async () => {
    signIn();
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            backup_limit: 3,
            effective_permissions: ["server.details.read", "server.backups.read"],
          }),
        ),
      ),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [] })),
      onPatch("/api/client/servers/{server_id}/notification-settings", () =>
        problem("server_suspended"),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/backups`);
    // TASK-0306: the backup mails open in a side sheet.
    await user.click(await screen.findByRole("button", { name: "Backup notifications" }));
    const region = await screen.findByRole("dialog", { name: "Backup mails" });
    await user.click(await within(region).findByRole("checkbox", { name: "Manual backups" }));
    await user.click(within(region).getByRole("button", { name: "Save" }));
    expect(await within(region).findByRole("alert")).toHaveTextContent("The server is suspended.");
  });
});

// S-01: sending is a change for the panel, so a role that may only read the
// settings is not offered it.
describe("mail page of a role that may only read", () => {
  it.each([
    ["admin.settings.read", 0],
    ["admin.settings.manage", 1],
  ])("%s", async (permission, buttons) => {
    signIn(
      makeUser({ root_admin: false }),
      ["admin.settings.read", permission].map((key) => ({
        permission: key,
        scope: { all: true, node_ids: [] },
      })),
    );
    serveSettings();
    renderApp("/admin/settings/mail");
    await screen.findByRole("heading", { level: 2, name: "Mail server" });
    expect(screen.queryAllByRole("button", { name: "Send test mail" })).toHaveLength(buttons);
  });
});
