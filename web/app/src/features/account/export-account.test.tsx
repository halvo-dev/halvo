// TASK-0148 FT-P1 (PRIV-NC): the account data export on /account — sudo
// first, then one JSON file; the export never enters the query cache or
// storage, and the rate limit and failures are explained.
import { screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { exportFileName } from "@/features/account/export-account-section";
import type { Schemas } from "@/lib/api";
import { makeAccount } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, serveAuthState, serveSudo } from "@/test/auth";
import { server } from "@/test/msw";

const MARKER = "203.0.113.77";

function exportBody(): Schemas["AccountExport"] {
  return {
    format: "halvo.account-export.v1",
    exported_at: "2026-11-27T09:30:00Z",
    account: makeAccount(),
    mfa: {
      factors: [],
      passkeys: 0,
      recovery_codes_remaining: 0,
      required: false,
      email_verified: true,
    },
    passkeys: [],
    identities: [],
    sessions: [
      {
        id: "ses_01jd0000000000000000000001",
        device_label: "Firefox on Linux",
        ip: MARKER,
        user_agent: "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0",
        created_at: "2026-11-20T08:00:00Z",
        last_seen_at: "2026-11-27T09:00:00Z",
        remember: false,
        current: true,
        state: "authenticated",
        auth_method: "password",
      },
    ],
    api_keys: [],
    ssh_keys: [],
    servers: [],
    activity: [],
    truncated: [],
  };
}

describe("account data export (TASK-0148 FT-P1)", () => {
  let blobs: Blob[];
  let downloads: string[];
  beforeEach(() => {
    blobs = [];
    downloads = [];
    vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
      blobs.push(blob as Blob);
      return "blob:mock-export";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      downloads.push(this.download);
    });
  });
  afterEach(() => vi.restoreAllMocks());

  it("asks for sudo, then saves the export as one JSON file", async () => {
    signIn();
    serveAuthState(makeAuthState());
    let attempts = 0;
    server.use(
      onGet("/api/client/account", () => json(makeAccount())),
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
      onGet("/api/client/account/export", () => {
        attempts += 1;
        return attempts === 1 ? problem("sudo_required") : json(exportBody());
      }),
    );
    const { user, queryClient } = renderApp("/account");
    const section = await screen.findByRole("region", { name: "Export your data" });
    expect(
      within(section).getByText(/Passwords, keys and other secrets are never part of it/),
    ).toBeInTheDocument();
    await user.click(within(section).getByRole("button", { name: "Export my data" }));

    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
      "pw",
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    expect(
      await within(section).findByText(
        "Your data was exported. Keep the file safe: it contains personal data.",
      ),
    ).toBeInTheDocument();
    expect(attempts).toBe(2);
    expect(downloads).toEqual(["halvo-account-export-2026-11-27.json"]);
    expect(blobs).toHaveLength(1);
    const saved = JSON.parse(await (blobs[0] as Blob).text()) as Schemas["AccountExport"];
    expect(saved.format).toBe("halvo.account-export.v1");
    expect(saved.sessions[0]?.ip).toBe(MARKER);
    // The export lives only for the download (S-13 style: no cache, no storage).
    expect(serializedQueryCache(queryClient)).not.toContain(MARKER);
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      MARKER,
    );
  });

  it("explains the hourly limit with the wait", async () => {
    signIn();
    serveSudo();
    server.use(
      onGet("/api/client/account", () => json(makeAccount())),
      onGet("/api/client/account/export", () =>
        problem("rate_limited", { retryAfterSeconds: 1_200 }),
      ),
    );
    const { user } = renderApp("/account");
    const section = await screen.findByRole("region", { name: "Export your data" });
    await user.click(within(section).getByRole("button", { name: "Export my data" }));
    expect(
      await within(section).findByText(
        "You have reached the hourly limit for data exports. All data exports you started in the last hour count toward it. Try again in 20 minutes.",
      ),
    ).toBeInTheDocument();
    expect(downloads).toEqual([]);
    expect(within(section).getByRole("button", { name: "Export my data" })).toBeEnabled();
  });

  it("shows a failure without a file", async () => {
    signIn();
    serveSudo();
    server.use(
      onGet("/api/client/account", () => json(makeAccount())),
      onGet("/api/client/account/export", () => problem("internal")),
    );
    const { user } = renderApp("/account");
    const section = await screen.findByRole("region", { name: "Export your data" });
    await user.click(within(section).getByRole("button", { name: "Export my data" }));
    expect(await within(section).findByRole("alert")).toBeInTheDocument();
    expect(downloads).toEqual([]);
  });

  it("names the file after the export date", () => {
    expect(exportFileName({ ...exportBody(), exported_at: "2027-01-02T23:59:59Z" })).toBe(
      "halvo-account-export-2027-01-02.json",
    );
  });
});
