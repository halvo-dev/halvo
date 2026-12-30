// TASK-0598: the mail transports with their write-only keys and the provider's
// answer to a test mail, and the integrations area (paste target, telemetry
// with its payload, profile pictures, reCAPTCHA): the last two hidden on a real
// panel until it implements them, off by default, each with what leaves the panel.
import { settingsCatalog } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { NOT_SHOWN_YET } from "@/features/admin-settings/settings-groups";
import { missingMailKeys, type SettingsList } from "@/features/admin-settings/settings-model";
import type { Schemas } from "@/lib/api";
import { makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { makeMailDeliveryStatus } from "@/mocks/update-fixtures";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { serveSudo } from "@/test/auth";
import { server as network } from "@/test/msw";

type Setting = Schemas["Setting"];
type Value = string | number | boolean;
type Preview = Schemas["TelemetryPreview"];

/** The settings list with these stored values; `true` stands for a stored secret. */
function settingsWith(values: Record<string, Value> = {}, locked: Record<string, Value> = {}) {
  return settingsCatalog.map((entry): Setting => {
    const stored = locked[entry.key] ?? values[entry.key];
    const source =
      entry.key in locked ? "environment" : stored === undefined ? "default" : "database";
    const common = {
      key: entry.key,
      source,
      locked: entry.key in locked,
      ...("root_only" in entry ? { root_only: entry.root_only } : {}),
    } as const;
    if (entry.secret) {
      return { ...common, type: "string", value: null, has_value: stored !== undefined } as Setting;
    }
    const value = stored ?? entry.default;
    return { ...common, type: entry.type, value, has_value: value !== "" } as Setting;
  });
}

/** Serves the settings; a PATCH changes them like the panel does. */
function serveSettings(values: Record<string, Value> = {}, locked: Record<string, Value> = {}) {
  const stored = { ...values };
  const patches: Record<string, unknown>[] = [];
  network.use(
    onGet("/api/application/settings", () => json({ data: settingsWith(stored, locked) })),
    onPatch("/api/application/settings", async ({ request }) => {
      const body = (await request.json()).values as Record<string, Value | null>;
      patches.push(body);
      for (const [key, value] of Object.entries(body)) {
        if (value === null) delete stored[key];
        else stored[key] = value;
      }
      return json({ data: settingsWith(stored, locked) });
    }),
  );
  return { patches, stored };
}

const smtp = { "mail.host": "smtp.example.com", "mail.from_address": "noreply@example.com" };

describe("mail transports", () => {
  // Task: TASK-0598 AC-01
  it.each<[string, Record<string, Value>, string[]]>([
    ["smtp without anything", {}, ["mail.host", "mail.from_address"]],
    ["smtp", smtp, []],
    [
      "mailgun with a leftover SMTP server",
      { ...smtp, "mail.transport": "mailgun" },
      ["mail.mailgun_domain", "mail.mailgun_api_key"],
    ],
    [
      "mailgun complete",
      {
        "mail.transport": "mailgun",
        "mail.mailgun_domain": "mg.example.com",
        "mail.mailgun_api_key": true,
        "mail.from_address": "noreply@example.com",
      },
      [],
    ],
    ["postmark", { ...smtp, "mail.transport": "postmark" }, ["mail.postmark_token"]],
    ["mandrill", { ...smtp, "mail.transport": "mandrill" }, ["mail.mandrill_api_key"]],
    ["sendmail", { "mail.transport": "sendmail" }, ["mail.from_address"]],
    ["log", { ...smtp, "mail.transport": "log" }, []],
  ])("%s: names what the panel still needs", (_name, values, missing) => {
    expect(missingMailKeys({ data: settingsWith(values) } as SettingsList)).toEqual(missing);
  });

  // Task: TASK-0598 AC-01
  it("says in words what is missing, and nothing once it is saved", async () => {
    signIn();
    serveSettings({ "mail.transport": "postmark", "mail.from_address": "noreply@example.com" });
    const { user } = renderApp("/admin/settings/mail");
    expect(await screen.findByText(/Still missing: Postmark server token\./)).toBeVisible();
    const incomplete = /not complete yet, so the test cannot send anything/;
    expect(screen.getByText(incomplete)).toBeVisible();
    const form = screen.getByRole("region", { name: "Mail server" });
    await user.type(within(form).getByLabelText("Postmark server token"), "pm-token-1");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText("Settings saved.");
    expect(screen.queryByText("Mail is not set up")).not.toBeInTheDocument();
    expect(screen.queryByText(incomplete)).not.toBeInTheDocument();
  });

  // Task: TASK-0598 AC-01
  it("keeps the key of a mail service write-only and names it at its remove button", async () => {
    const SECRET = "key-Never-Shown-77aa";
    signIn();
    const { patches } = serveSettings({ ...smtp, "mail.transport": "mailgun" });
    const { user, queryClient } = renderApp("/admin/settings/mail");
    const form = await screen.findByRole("region", { name: "Mail server" });
    const key = within(form).getByLabelText("Mailgun API key");
    expect(key).toHaveAttribute("type", "password");
    expect(key).toHaveAccessibleDescription(expect.stringContaining("No value is stored."));
    await user.type(key, SECRET);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText("Settings saved.");
    expect(patches).toEqual([{ "mail.mailgun_api_key": SECRET }]);
    expect(key).toHaveValue("");
    expect(key).toHaveAccessibleDescription(
      expect.stringContaining("It is never shown; leave the field empty to keep it."),
    );
    expect(serializedQueryCache(queryClient)).not.toContain(SECRET);
    expect(document.body.innerHTML).not.toContain(SECRET);

    // Another field saved: the empty key field is not sent, so the key stays.
    await user.type(within(form).getByLabelText("Mailgun sending domain"), "mg.example.com");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(patches).toHaveLength(2));
    expect(patches[1]).toEqual({ "mail.mailgun_domain": "mg.example.com" });
    expect(
      within(form).getByRole("button", { name: "Remove the stored value: Mailgun API key" }),
    ).toHaveTextContent("Remove the stored value");
  });

  // Task: TASK-0598 AC-01, AC-03
  it("says who receives the mails before a mail service is saved", async () => {
    signIn();
    serveSettings(smtp);
    const { user } = renderApp("/admin/settings/mail");
    const form = await screen.findByRole("region", { name: "Mail server" });
    const transport = within(form).getByLabelText("Mail transport");
    const notice = () => form.querySelector("[data-setting='mail.transport'] [data-warning]");
    expect(notice()).toBeNull();
    for (const [value, text] of [
      ["mailgun", /Mailgun receives every mail in full/],
      ["postmark", /Postmark receives every mail in full/],
      ["mandrill", /Mandrill receives every mail in full/],
      ["log", /Nobody receives a mail/],
      ["sendmail", /\/usr\/sbin\/sendmail/],
    ] as const) {
      await user.selectOptions(transport, value);
      expect(notice()).toHaveTextContent(text);
      expect(transport).toHaveAccessibleDescription(expect.stringMatching(text));
    }
  });

  function serveTest(result: Schemas["MailTestResult"]) {
    network.use(onPost("/api/application/settings/mail/test", () => json(result)));
  }

  // Task: TASK-0598 AC-01
  it("shows the error of the mail service as text, not only that it failed", async () => {
    signIn();
    serveSettings({ ...smtp, "mail.transport": "postmark", "mail.postmark_token": true });
    serveTest({
      ok: false,
      error_type: "urn:halvo:problem:mail_send_failed",
      detail: "The mail provider returned HTTP 401. <b>x</b>",
    });
    const { user } = renderApp("/admin/settings/mail");
    const test = await screen.findByRole("region", { name: "Test mail" });
    await user.click(within(test).getByRole("button", { name: "Send test mail" }));
    expect(
      await within(test).findByText("The mail provider returned HTTP 401. <b>x</b>"),
    ).toBeVisible();
    expect(test.querySelector("b")).toBeNull();
    // A mail service is no mail server, and a 401 is about the key.
    expect(
      within(test).getByText(
        "Postmark refused the stored key. Enter a valid one in the mail settings.",
      ),
    ).toBeVisible();
  });

  // Task: TASK-0598 AC-01
  it.each<[string, string, string]>([
    ["postmark", "The mail provider returned HTTP 422.", "Postmark did not accept the mail."],
    ["mandrill", "The mail provider rejected the message.", "Mandrill did not accept the mail."],
    ["smtp", "550 no such user", "The mail server did not accept the mail."],
  ])("names who refused the mail with %s: %s", async (transport, detail, text) => {
    signIn();
    serveSettings({
      ...smtp,
      "mail.transport": transport,
      "mail.postmark_token": true,
      "mail.mandrill_api_key": true,
    });
    serveTest({ ok: false, error_type: "urn:halvo:problem:mail_send_failed", detail });
    const { user } = renderApp("/admin/settings/mail");
    const test = await screen.findByRole("region", { name: "Test mail" });
    await user.click(within(test).getByRole("button", { name: "Send test mail" }));
    expect(await within(test).findByText(text)).toBeVisible();
  });

  // Task: TASK-0598 AC-01
  // The panel reports no failures as well when it never tried to send a mail.
  it.each<[string, Record<string, Value>, RegExp]>([
    ["nothing is set up", {}, /^No mails are sent while mail is not set up\.$/],
    [
      "only the log gets them",
      { ...smtp, "mail.transport": "log" },
      /^No mails are sent: the panel/,
    ],
    ["they go out", smtp, /^Mails are being delivered\./],
  ])("says in the delivery status that %s", async (_, values, text) => {
    signIn();
    serveSettings(values);
    renderApp("/admin/settings/mail");
    const status = await screen.findByRole("region", { name: "Delivery status" });
    expect(await within(status).findByText(text)).toBeVisible();
    expect(status.querySelectorAll("[data-mail-status]")).toHaveLength(1);
  });

  // Task: TASK-0598 AC-01
  it("names the mail service in the delivery status, too", async () => {
    signIn();
    serveSettings({ ...smtp, "mail.transport": "postmark", "mail.postmark_token": true });
    network.use(
      onGet("/api/application/settings/mail/status", () =>
        json(
          makeMailDeliveryStatus({
            failures: 2,
            failed_at: "2026-12-27T10:00:00Z",
            error_type: "urn:halvo:problem:mail_send_failed",
            stage: "data",
            code: 401,
            detail: "The mail provider returned HTTP 401.",
          }),
        ),
      ),
    );
    renderApp("/admin/settings/mail");
    const status = await screen.findByRole("region", { name: "Delivery status" });
    expect(await within(status).findByText(/^Postmark refused the stored key\./)).toBeVisible();
  });

  // Task: TASK-0598 AC-01
  it.each([
    [
      "mailgun",
      { "mail.mailgun_domain": "mg.example.com", "mail.mailgun_api_key": true },
      /^Mailgun accepted the test mail for admin@example\.com/,
    ],
    ["log", {}, /^No mail was sent: the panel only noted the test in its log/],
  ])("says what an accepted test means with %s", async (transport, extra, text) => {
    signIn();
    serveSettings({ ...smtp, ...extra, "mail.transport": transport });
    serveTest({ ok: true, error_type: null, detail: "accepted" });
    const { user } = renderApp("/admin/settings/mail");
    const test = await screen.findByRole("region", { name: "Test mail" });
    await user.click(within(test).getByRole("button", { name: "Send test mail" }));
    expect(await within(test).findByText(text)).toBeVisible();
  });
});

describe("the integrations area", () => {
  // Task: TASK-0598 AC-03
  // Task: TASK-0543 AC-02
  // Task: TASK-0543 AC-03
  // Task: TASK-0548 AC-02
  it("offers the profile pictures, the uploads and telemetry", async () => {
    signIn();
    serveSettings();
    renderApp("/admin/settings#integrations");
    expect(await screen.findByRole("region", { name: "Telemetry" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Log and diagnostics upload" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Profile pictures" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Integrations" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    for (const key of ["app.avatars.provider", "app.avatars.upload"]) {
      expect(document.querySelector(`[data-setting="${key}"]`)).not.toBeNull();
    }
  });
});

describe("integrations", () => {
  const TARGET = "https://telemetry.example.com/v1";
  const hidden = [...NOT_SHOWN_YET];
  beforeEach(() => {
    NOT_SHOWN_YET.length = 0;
  });
  afterEach(() => {
    NOT_SHOWN_YET.splice(0, NOT_SHOWN_YET.length, ...hidden);
  });

  function makePreview(servers = 18, overrides: Partial<Preview> = {}): Preview {
    return {
      payload: {
        schema: "halvo-telemetry-v1",
        instance_id: "",
        sent_at: "",
        panel: { version: "1.0.0", os_family: "debian", arch: "amd64", postgres_major: 18 },
        counts: {
          nodes: 1,
          servers,
          servers_suspended: 0,
          users: 3,
          root_admins: 1,
          eggs: 5,
          allocations: 10,
          allocations_used: 4,
          backups: 2,
          backup_bytes_bucket: 4,
          mounts: 0,
          database_hosts: 0,
        },
        features: {
          captcha: "off",
          mfa_required: "none",
          idp_kinds: [],
          avatar_provider: "initials",
          macvlan_nodes: 0,
        },
        nodes: [],
      },
      sha256: String(servers).padStart(64, "0"),
      last_sent_at: null,
      last_status: null,
      ...overrides,
    };
  }

  /** The telemetry operations: enable takes only the SHA-256 of `current`. */
  function serveTelemetry(stored: Record<string, Value>, first = makePreview()) {
    const state = { current: first, enabled: [] as string[], disabled: 0 };
    network.use(
      onGet("/api/application/telemetry/preview", () => json(state.current)),
      onPost("/api/application/telemetry/enable", async ({ request }) => {
        const seen = (await request.json()).preview_sha256;
        state.enabled.push(seen);
        if (seen !== state.current.sha256) return problem("preview_stale");
        stored["integrations.telemetry.enabled"] = true;
        return new Response(null, { status: 204 });
      }),
      onPost("/api/application/telemetry/disable", () => {
        state.disabled += 1;
        stored["integrations.telemetry.enabled"] = false;
        return new Response(null, { status: 204 });
      }),
    );
    return state;
  }

  async function openArea() {
    const app = renderApp("/admin/settings#integrations");
    await screen.findByRole("region", { name: "Telemetry" });
    return app;
  }

  const shownPayload = (within: ParentNode) =>
    JSON.parse(within.querySelector("[data-telemetry-payload]")?.textContent ?? "null");

  // Task: TASK-0598 AC-03
  it("shows every integration off by default, each with what leaves the panel", async () => {
    signIn();
    const { stored } = serveSettings();
    serveTelemetry(stored);
    const { user } = await openArea();
    for (const name of ["Profile pictures", "Log and diagnostics upload", "Telemetry"]) {
      expect(screen.getByRole("region", { name })).toHaveTextContent("Off (default)");
    }
    const paste = screen.getByRole("switch", { name: "Allow uploads to a paste service" });
    expect(paste).not.toBeChecked();
    expect(paste).toHaveAccessibleDescription(
      expect.stringMatching(/What leaves the panel:.*up to 1,000 lines of a panel log/),
    );
    expect(document.querySelector("[data-warning=telemetry]")).toHaveTextContent(
      /What leaves the panel:.*the telemetry target you enter/,
    );

    const pictures = screen.getByRole("region", { name: "Profile pictures" });
    const provider = within(pictures).getByLabelText("Source of the pictures");
    expect(provider).toHaveDisplayValue("Initials (sends nothing)");
    expect(pictures.querySelector("[data-warning]")).toBeNull();
    await user.selectOptions(provider, "gravatar");
    expect(provider).toHaveAccessibleDescription(
      expect.stringMatching(/sends gravatar\.com a hash \(SHA-256\)/),
    );
    await user.selectOptions(provider, "uiavatars");
    expect(provider).toHaveAccessibleDescription(
      expect.stringMatching(/sends ui-avatars\.com that user's two initials/),
    );
  });

  // Task: TASK-0598 AC-01, AC-03
  it("keeps the token of the paste service write-only and points at a missing address", async () => {
    signIn();
    const { stored, patches } = serveSettings({ "integrations.paste.token": true });
    serveTelemetry(stored);
    const { user } = await openArea();
    const paste = screen.getByRole("region", { name: "Log and diagnostics upload" });
    const token = within(paste).getByLabelText("Access token of the paste service");
    expect(token).toHaveValue("");
    expect(token).toHaveAccessibleDescription(expect.stringContaining("A value is stored."));
    network.use(
      onPatch("/api/application/settings", () =>
        problem("integration_not_configured", {
          errors: [
            { pointer: "/values/integrations.paste.url", code: "integration_not_configured" },
          ],
        }),
      ),
    );
    await user.click(
      within(paste).getByRole("switch", { name: "Allow uploads to a paste service" }),
    );
    await user.click(screen.getByRole("button", { name: "Save" }));
    const address = within(paste).getByLabelText("Address of the paste service");
    await waitFor(() => expect(address).toHaveFocus());
    expect(address).toHaveAccessibleDescription(
      expect.stringContaining("an address or a key is missing"),
    );
    expect(patches).toEqual([]);
  });

  // Task: TASK-0598 AC-03
  it("says what reCAPTCHA sends to Google before it is saved", async () => {
    signIn();
    serveSettings();
    const { user } = renderApp("/admin/settings#sign-in");
    const captcha = await screen.findByRole("region", { name: "Sign-in protection" });
    await user.selectOptions(within(captcha).getByLabelText("Captcha"), "recaptcha");
    expect(within(captcha).getByLabelText("reCAPTCHA site key")).toBeVisible();
    expect(within(captcha).getByLabelText("Turnstile site key")).not.toBeVisible();
    expect(captcha.querySelector("[data-warning=captcha-recaptcha]")).toHaveTextContent(
      /Google receives data about them, such as their IP address/,
    );
  });

  // Task: TASK-0598 AC-02
  it("turns telemetry on only with the payload the admin saw in full", async () => {
    signIn();
    serveSudo();
    const { stored } = serveSettings({ "integrations.telemetry.url": TARGET });
    const state = serveTelemetry(stored);
    const { user } = await openArea();
    await user.click(await screen.findByRole("button", { name: "Turn telemetry on…" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Turn telemetry on?" });
    await waitFor(() => expect(shownPayload(dialog)).toEqual(state.current.payload));
    expect(dialog).toHaveTextContent(TARGET);
    expect(state.enabled).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Turn telemetry on" }));
    expect(await screen.findByText("Telemetry is on. The panel sends once a day.")).toBeVisible();
    expect(state.enabled).toEqual([state.current.sha256]);
    const off = await screen.findByRole("button", { name: "Turn telemetry off" });
    await waitFor(() => expect(off).toHaveFocus());

    await user.click(off);
    expect(
      await screen.findByText("Telemetry is off. The panel sends nothing any more."),
    ).toBeVisible();
    expect(state.disabled).toBe(1);
    expect(await screen.findByRole("button", { name: "Turn telemetry on…" })).toBeVisible();
  });

  // Task: TASK-0598 AC-02
  it("shows the new payload when the instance changed under the open dialog", async () => {
    signIn();
    serveSudo();
    const { stored } = serveSettings({ "integrations.telemetry.url": TARGET });
    const state = serveTelemetry(stored);
    const { user } = await openArea();
    await user.click(await screen.findByRole("button", { name: "Turn telemetry on…" }));
    const dialog = await screen.findByRole("alertdialog");
    const confirm = within(dialog).getByRole("button", { name: "Turn telemetry on" });
    await waitFor(() => expect(confirm).toBeEnabled());
    state.current = makePreview(19);
    await user.click(confirm);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The data has changed since the preview.",
    );
    expect(shownPayload(dialog).counts.servers).toBe(19);
    expect(stored["integrations.telemetry.enabled"]).toBeUndefined();
    await user.click(confirm);
    await screen.findByText("Telemetry is on. The panel sends once a day.");
    expect(state.enabled).toEqual([makePreview(18).sha256, makePreview(19).sha256]);
  });

  // Task: TASK-0598 AC-02
  it("does not offer the dialog without a payload to show", async () => {
    signIn();
    const { stored } = serveSettings({ "integrations.telemetry.url": TARGET });
    serveTelemetry(stored);
    network.use(onGet("/api/application/telemetry/preview", () => problem("internal")));
    const { user } = await openArea();
    expect(await screen.findByText("The telemetry payload could not be loaded")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Turn telemetry on…" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("button", { name: "Turn telemetry on" })).toBeDisabled();
  });

  // Task: TASK-0598 AC-02
  it("does not turn on with an old payload when loading the current one failed", async () => {
    signIn();
    const { stored } = serveSettings({ "integrations.telemetry.url": TARGET });
    const state = serveTelemetry(stored);
    const { user } = await openArea();
    const open = await screen.findByRole("button", { name: "Turn telemetry on…" });
    await screen.findByText("Show exactly what is sent");
    network.use(onGet("/api/application/telemetry/preview", () => problem("internal")));
    await user.click(open);
    const dialog = await screen.findByRole("alertdialog");
    expect(
      await within(dialog).findByText("The telemetry payload could not be loaded"),
    ).toBeVisible();
    expect(shownPayload(dialog)).toBeNull();
    const confirm = within(dialog).getByRole("button", { name: "Turn telemetry on" });
    expect(confirm).toBeDisabled();
    await user.click(confirm);
    expect(state.enabled).toEqual([]);
  });

  // Task: TASK-0598 AC-02
  it("names the target as it is now, not as it was when the page was opened", async () => {
    signIn();
    const { stored } = serveSettings({ "integrations.telemetry.url": TARGET });
    serveTelemetry(stored);
    const { user } = await openArea();
    const open = await screen.findByRole("button", { name: "Turn telemetry on…" });
    // Another admin changes it meanwhile.
    stored["integrations.telemetry.url"] = "https://other.example.net/t";
    await user.click(open);
    const dialog = await screen.findByRole("alertdialog");
    await waitFor(() => expect(dialog).toHaveTextContent("https://other.example.net/t"));
    expect(dialog).not.toHaveTextContent(TARGET);
    const confirm = within(dialog).getByRole("button", { name: "Turn telemetry on" });
    await waitFor(() => expect(confirm).toBeEnabled());
  });

  // Task: TASK-0598 AC-02
  it("does not turn on without a target that was removed meanwhile", async () => {
    signIn();
    const { stored } = serveSettings({ "integrations.telemetry.url": TARGET });
    serveTelemetry(stored);
    const { user } = await openArea();
    const open = await screen.findByRole("button", { name: "Turn telemetry on…" });
    delete stored["integrations.telemetry.url"];
    await user.click(open);
    const dialog = await screen.findByRole("alertdialog");
    expect(
      await within(dialog).findByText(/^The address of the telemetry target was removed\./),
    ).toBeVisible();
    await waitFor(() => expect(shownPayload(dialog)).not.toBeNull());
    expect(within(dialog).getByRole("button", { name: "Turn telemetry on" })).toBeDisabled();
  });

  // Task: TASK-0598 AC-02
  it("needs a saved address first and says so", async () => {
    signIn();
    const { stored } = serveSettings();
    serveTelemetry(stored);
    const { user } = await openArea();
    const button = await screen.findByRole("button", { name: "Turn telemetry on…" });
    // What leaves the panel is read out with the button, before why it is blocked.
    expect(button).toHaveAccessibleDescription(
      /^What leaves the panel: .* Enter the address of the telemetry target below and save it first\.$/,
    );
    await user.click(button);
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Address of the telemetry target"), TARGET);
    expect(button).toHaveAccessibleDescription(/ Save or discard your changes first\.$/);
  });

  // Task: TASK-0598 AC-02
  it.each<[Partial<Preview>, RegExp]>([
    [{}, /^Nothing was sent so far\.$/],
    [{ last_sent_at: "2026-12-26T03:12:00Z", last_status: "succeeded" }, /^Last sent: /],
    [{ last_sent_at: "2026-12-26T03:12:00Z", last_status: "failed" }, /^The last send failed \(/],
  ])("says how the last send went: %j", async (last, text) => {
    signIn();
    const { stored } = serveSettings({ "integrations.telemetry.enabled": true });
    serveTelemetry(stored, makePreview(18, last));
    await openArea();
    expect(await screen.findByText(text)).toBeVisible();
    expect(screen.getByRole("region", { name: "Telemetry" })).not.toHaveTextContent(
      "Off (default)",
    );
  });

  // Task: TASK-0598 AC-02, AC-03
  it("offers no switch when the environment forces telemetry off", async () => {
    signIn();
    const { stored } = serveSettings({}, { "integrations.telemetry.enabled": false });
    serveTelemetry(stored);
    await openArea();
    expect(screen.getByText("HALVO_INTEGRATIONS_TELEMETRY_ENABLED")).toBeVisible();
    expect(screen.queryByRole("button", { name: /Turn telemetry/ })).not.toBeInTheDocument();
  });

  // Task: TASK-0598 AC-03
  it("shows a role holder who is not root what is sent, but no switch", async () => {
    signIn(
      makeUser({ root_admin: false }),
      ["admin.settings.read", "admin.settings.manage"].map((permission) => ({
        permission,
        scope: { all: true, node_ids: [] },
      })),
    );
    const { stored } = serveSettings();
    const state = serveTelemetry(stored);
    const { user } = await openArea();
    expect(screen.queryByRole("button", { name: /Turn telemetry/ })).not.toBeInTheDocument();
    const paste = screen.getByRole("switch", { name: "Allow uploads to a paste service" });
    expect(paste).toHaveAttribute("aria-disabled", "true");
    await user.click(await screen.findByText("Show exactly what is sent"));
    expect(shownPayload(document)).toEqual(state.current.payload);
  });
});
