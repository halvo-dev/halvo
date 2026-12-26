// SPEC-0009 AC-15 (TASK-0153), D21, D23, D72, T-B07: the SSH key page and
// the key-only SFTP switch.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { sshKeysQueryOptions } from "@/features/account/account-queries";
import type { Schemas } from "@/lib/api";
import { makeAccount } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { MOCK_SSH_KEYS, parseMockSshKey, sshFingerprint } from "@/mocks/ssh-keys";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState, serveSudo } from "@/test/auth";
import { deferred } from "@/test/deferred";
import { server } from "@/test/msw";

function sshKey(overrides: Partial<Schemas["SshKey"]> = {}): Schemas["SshKey"] {
  return {
    id: "sshk_01jd0000000000000000000001",
    name: "Laptop",
    type: "ssh-ed25519",
    fingerprint: MOCK_SSH_KEYS.ed25519Fingerprint,
    created_at: "2026-11-04T12:00:00Z",
    ...overrides,
  };
}

function serveKeys(
  initial: Schemas["SshKey"][] = [],
  { factors = [] as Schemas["MfaFactorKind"][] } = {},
) {
  const state = { keys: initial };
  server.use(
    onGet("/api/client/account/ssh-keys", () => json({ data: state.keys })),
    onGet("/api/client/account/mfa", () => json(makeMfaStatus({ factors }))),
  );
  return state;
}

/** A multi-line PEM-shaped stand-in (not a real key) for the private-key check. */
const FAKE_PRIVATE_KEY = [
  "-----BEGIN OPENSSH PRIVATE KEY-----",
  "bm90LWEtcmVhbC1rZXktanVzdC1hLXRlc3QtZml4dHVyZS1ub3QtYS1yZWFsLWtleQ==",
  "bm90LWEtcmVhbC1rZXk=",
  "-----END OPENSSH PRIVATE KEY-----",
  "",
].join("\n");

describe("SSH keys (D21, D9)", () => {
  // AC: SPEC-0009 AC-15
  it("adds a key after sudo, names it from the comment and keeps the line out of storage", async () => {
    signIn();
    serveAuthState(makeAuthState());
    const state = serveKeys();
    let attempts = 0;
    const bodies: Schemas["SshKeyCreate"][] = [];
    server.use(
      onGet("/api/client/account/mfa", () => json(makeMfaStatus())),
      onGet("/api/client/account/identities", () => json({ data: [] })),
      onPost("/api/client/auth/sudo", () => {
        serveSudo();
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
      onPost("/api/client/account/ssh-keys", async ({ request }) => {
        attempts += 1;
        if (attempts === 1) return problem("sudo_required");
        const body = await request.json();
        bodies.push(body);
        const created = sshKey({ name: body.name });
        state.keys = [created];
        return json(created, 201);
      }),
    );
    const { user, queryClient } = renderApp("/account/ssh-keys");
    expect(await screen.findByText(/You have no SSH keys yet/)).toBeInTheDocument();
    expect(screen.getByText("0 of 50 SSH keys")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Add SSH key" }));
    expect(screen.getByRole("heading", { name: "Add an SSH key" })).toHaveFocus();
    const field = screen.getByLabelText("Public key");
    await user.click(field);
    await user.paste(`${MOCK_SSH_KEYS.ed25519}\n`);
    await user.tab();
    expect(screen.getByLabelText("Name")).toHaveValue("admin@laptop");
    await user.click(screen.getByRole("button", { name: "Add key" }));

    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
      "pw",
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    expect(await screen.findByText("The SSH key “admin@laptop” was added.")).toBeInTheDocument();
    expect(bodies).toEqual([{ name: "admin@laptop", public_key: MOCK_SSH_KEYS.ed25519 }]);
    const list = await screen.findByRole("table", { name: "SSH keys" });
    expect(list).toHaveTextContent("Ed25519");
    expect(list).toHaveTextContent(MOCK_SSH_KEYS.ed25519Fingerprint);
    expect(screen.getByText("1 of 50 SSH keys")).toBeInTheDocument();
    // Focus returns to the add button once the form closes.
    await waitFor(() => expect(screen.getByRole("button", { name: "Add SSH key" })).toHaveFocus());
    const keyBody = MOCK_SSH_KEYS.ed25519.split(" ")[1] ?? "";
    expect(serializedQueryCache(queryClient)).not.toContain(keyBody);
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      keyBody,
    );
  });

  // AC: SPEC-0009 AC-15
  it("checks the line before sending: empty, several keys, a private key and options", async () => {
    signIn();
    serveSudo();
    serveKeys();
    let sent = 0;
    server.use(
      onPost("/api/client/account/ssh-keys", () => {
        sent += 1;
        return json(sshKey(), 201);
      }),
    );
    const { user } = renderApp("/account/ssh-keys");
    await user.click(await screen.findByRole("button", { name: "Add SSH key" }));
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(screen.getByText("Paste the public key.")).toBeInTheDocument();
    expect(
      screen.getByText("Give the key a name, for example the computer it belongs to."),
    ).toBeInTheDocument();
    // The first invalid field gets the focus and names its error.
    const field = screen.getByLabelText("Public key");
    expect(field).toHaveFocus();
    expect(field).toHaveAttribute("aria-invalid", "true");
    expect(field).toHaveAccessibleDescription(/Paste the public key\./);

    await user.type(screen.getByLabelText("Name"), "Zwei Schlüssel");
    await user.click(field);
    await user.paste(`${MOCK_SSH_KEYS.ed25519}\n${MOCK_SSH_KEYS.ecdsa}`);
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(
      screen.getByText("Paste exactly one key. Add further keys one after the other."),
    ).toBeInTheDocument();

    // A real private key spans many lines: it gets its own message, never the line-count one.
    await user.clear(field);
    await user.paste(FAKE_PRIVATE_KEY);
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(screen.getByText(/This is a private key\. Never share it/)).toBeInTheDocument();
    expect(screen.queryByText(/Paste exactly one key/)).not.toBeInTheDocument();

    await user.clear(field);
    await user.paste("PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none\nComment: fake\n");
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(screen.getByText(/This is a private key\. Never share it/)).toBeInTheDocument();

    await user.clear(field);
    await user.paste(
      '---- BEGIN SSH2 PUBLIC KEY ----\nComment: "fake"\nAAAAC3Nz\n---- END SSH2 PUBLIC KEY ----',
    );
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(screen.getByText(/Convert it with ssh-keygen -i -f/)).toBeInTheDocument();

    await user.clear(field);
    await user.paste("-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0C\n-----END PUBLIC KEY-----");
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(screen.getByText(/This looks like a PEM file/)).toBeInTheDocument();

    await user.clear(field);
    await user.paste(`from="203.0.113.7" ${MOCK_SSH_KEYS.ed25519}`);
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(screen.getByText(/Options in front of the type are not accepted/)).toBeInTheDocument();
    expect(sent).toBe(0);
  });

  // AC: SPEC-0009 AC-15
  it("shows the parser error, the duplicate and the limit answers of the panel", async () => {
    signIn();
    serveSudo();
    serveKeys();
    const answers = [
      problem("ssh_key_invalid", {
        detail: "ssh: RSA key has 1024 bits, 2048 to 16384 are accepted",
      }),
      problem("ssh_key_exists"),
      problem("ssh_key_limit_reached"),
    ];
    server.use(
      onPost("/api/client/account/ssh-keys", () => answers.shift() ?? problem("internal")),
    );
    const { user } = renderApp("/account/ssh-keys");
    await user.click(await screen.findByRole("button", { name: "Add SSH key" }));
    await user.click(screen.getByLabelText("Public key"));
    await user.paste(MOCK_SSH_KEYS.rsa1024);
    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(await screen.findByText(/The panel could not read the key/)).toBeInTheDocument();
    expect(
      screen.getByText("ssh: RSA key has 1024 bits, 2048 to 16384 are accepted"),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("Public key")).toHaveFocus();
    expect(screen.getByLabelText("Public key")).toHaveAccessibleDescription(/1024 bits/);

    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(await screen.findByText("You have already added this key.")).toBeInTheDocument();
    expect(screen.queryByText(/1024 bits/)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Add key" }));
    expect(
      await screen.findByText(
        "You have reached the limit of 50 SSH keys. Remove a key you no longer use first.",
      ),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("disables adding at the limit of 50 keys and says why", async () => {
    signIn();
    serveKeys(
      Array.from({ length: 50 }, (_, index) =>
        sshKey({
          id: `sshk_01jd${String(index + 1).padStart(22, "0")}`,
          name: `Schlüssel ${index + 1}`,
        }),
      ),
    );
    renderApp("/account/ssh-keys");
    const button = await screen.findByRole("button", { name: "Add SSH key" });
    expect(button).toBeDisabled();
    expect(button).toHaveAccessibleDescription(
      "You have reached the limit of 50 SSH keys. Remove a key you no longer use to add a new one.",
    );
  });

  // AC: SPEC-0009 AC-15
  it("removes a key with the revocation warning (D72)", async () => {
    signIn();
    serveSudo();
    const state = serveKeys([sshKey({ name: "Alter Laptop" })]);
    const removed: string[] = [];
    server.use(
      onDelete("/api/client/account/ssh-keys/{ssh_key_id}", ({ params }) => {
        removed.push(params.ssh_key_id);
        state.keys = [];
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp("/account/ssh-keys");
    await user.click(await screen.findByRole("button", { name: "Remove SSH key Alter Laptop" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Remove the SSH key “Alter Laptop”?",
    });
    expect(dialog).toHaveTextContent("every other session of your account must sign in again");
    await user.click(within(dialog).getByRole("button", { name: "Remove key" }));
    expect(await screen.findByText("The SSH key “Alter Laptop” was removed.")).toBeInTheDocument();
    expect(removed).toEqual(["sshk_01jd0000000000000000000001"]);
    expect(await screen.findByText(/You have no SSH keys yet/)).toBeInTheDocument();
    // The removed row is gone: focus lands on the add button, not on <body>.
    await waitFor(() => expect(screen.getByRole("button", { name: "Add SSH key" })).toHaveFocus());
  });

  // AC: SPEC-0009 AC-15
  it("shows a failed list with a retry", async () => {
    signIn();
    server.use(
      onGet("/api/client/account/ssh-keys", () => problem("internal")),
      onGet("/api/client/account/mfa", () => json(makeMfaStatus())),
    );
    renderApp("/account/ssh-keys");
    expect(await screen.findByText("Your SSH keys could not be loaded")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add SSH key" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("is reachable from the account navigation", async () => {
    signIn();
    serveKeys();
    const { user } = renderApp("/account");
    await user.click(await screen.findByRole("link", { name: "SSH keys" }));
    expect(await screen.findByRole("heading", { level: 1, name: "SSH keys" })).toBeInTheDocument();
  });
});

describe("key-only SFTP (D23)", () => {
  // AC: SPEC-0009 AC-15
  it("switches password SFTP off and on again without sudo", async () => {
    signIn();
    serveKeys([sshKey()]);
    const bodies: Schemas["SftpSettingsUpdate"][] = [];
    let sudoRequests = 0;
    server.use(
      onPatch("/api/client/account/sftp", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json({ password_login: body.password_login });
      }),
      onPost("/api/client/auth/sudo", () => {
        sudoRequests += 1;
        return problem("internal");
      }),
    );
    const { user } = renderApp("/account/ssh-keys");
    const toggle = await screen.findByRole("switch", { name: "Allow sign-in with my password" });
    expect(toggle).toBeChecked();
    toggle.focus();
    await user.keyboard(" ");
    expect(await screen.findByText("SFTP now accepts only your SSH keys.")).toBeInTheDocument();
    // Saving never takes the focus away from the switch (no `disabled` on it).
    expect(toggle).toHaveFocus();
    expect(toggle).not.toBeChecked();
    expect(toggle).toHaveAccessibleDescription(
      "Off: SFTP accepts only your SSH keys (key-only mode).",
    );
    expect(screen.queryByText("You cannot sign in to SFTP")).not.toBeInTheDocument();
    await user.keyboard(" ");
    expect(
      await screen.findByText("SFTP accepts your password and your SSH keys again."),
    ).toBeInTheDocument();
    expect(toggle).toHaveFocus();
    expect(bodies).toEqual([{ password_login: false }, { password_login: true }]);
    expect(sudoRequests).toBe(0);
    expect(screen.queryByRole("dialog", { name: "Confirm it is you" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("ignores a second change while saving and keeps the focus", async () => {
    signIn();
    serveKeys([sshKey()]);
    let release: () => void = () => {};
    const bodies: Schemas["SftpSettingsUpdate"][] = [];
    server.use(
      onPatch("/api/client/account/sftp", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        await new Promise<void>((resolve) => {
          release = resolve;
        });
        return json({ password_login: body.password_login });
      }),
    );
    const { user } = renderApp("/account/ssh-keys");
    const toggle = await screen.findByRole("switch", { name: "Allow sign-in with my password" });
    toggle.focus();
    await user.keyboard(" ");
    await waitFor(() => expect(toggle).toHaveAttribute("aria-disabled", "true"));
    expect(toggle).toHaveFocus();
    await user.keyboard(" ");
    release();
    expect(await screen.findByText("SFTP now accepts only your SSH keys.")).toBeInTheDocument();
    expect(bodies).toEqual([{ password_login: false }]);
    expect(toggle).toHaveAttribute("aria-disabled", "false");
  });

  // AC: SPEC-0009 AC-15
  it("warns when password SFTP is off and there is no key", async () => {
    signIn();
    serveKeys();
    server.use(
      onGet("/api/client/account", () => json(makeAccount({ sftp: { password_login: false } }))),
    );
    renderApp("/account/ssh-keys");
    expect(await screen.findByText("You cannot sign in to SFTP")).toBeInTheDocument();
    expect(
      screen.getByRole("switch", { name: "Allow sign-in with my password" }),
    ).not.toBeChecked();
  });

  // AC: SPEC-0009 AC-15
  it("keeps the old value when saving fails", async () => {
    signIn();
    serveKeys([sshKey()]);
    server.use(onPatch("/api/client/account/sftp", () => problem("rate_limited")));
    const { user } = renderApp("/account/ssh-keys");
    const toggle = await screen.findByRole("switch", { name: "Allow sign-in with my password" });
    await user.click(toggle);
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(toggle).toBeChecked();
    expect(toggle).toHaveAttribute("aria-disabled", "false");
  });

  // M2: SPEC-0003 D33 (no password SFTP with a second factor) and has_password (D88).
  const combinations = [
    { mfa: false, hasPassword: true, block: undefined },
    { mfa: true, hasPassword: true, block: /Your account has a second factor/ },
    { mfa: false, hasPassword: false, block: /Your account has no password/ },
    { mfa: true, hasPassword: false, block: /Your account has a second factor/ },
  ] as const;
  for (const { mfa, hasPassword, block } of combinations) {
    // AC: SPEC-0009 AC-15
    it(`second factor ${mfa ? "yes" : "no"}, password ${hasPassword ? "yes" : "no"}: what SFTP accepts, without and with a key`, async () => {
      signIn();
      const state = serveKeys([], { factors: mfa ? ["totp"] : [] });
      server.use(
        onGet("/api/client/account", () => json(makeAccount({ has_password: hasPassword }))),
      );
      const { user, queryClient } = renderApp("/account/ssh-keys");
      const toggle = await screen.findByRole("switch", {
        name: "Allow sign-in with my password",
      });
      if (block === undefined) {
        expect(toggle).toHaveAccessibleDescription(
          "On: SFTP accepts your account password and your SSH keys.",
        );
        expect(
          screen.queryByText("SFTP works only with SSH keys for your account"),
        ).not.toBeInTheDocument();
        expect(screen.queryByText("Add an SSH key to use SFTP.")).not.toBeInTheDocument();
        expect(screen.queryByText("You cannot sign in to SFTP")).not.toBeInTheDocument();
        return;
      }
      expect(toggle).toHaveAccessibleDescription(
        "No effect for your account: SFTP accepts only your SSH keys.",
      );
      expect(screen.getByText("SFTP works only with SSH keys for your account")).toBeVisible();
      expect(screen.getByText(block)).toBeVisible();
      // No key: a call to add one, not the lockout warning of the switch.
      expect(screen.getByText("Add an SSH key to use SFTP.")).toBeVisible();
      expect(screen.queryByText("You cannot sign in to SFTP")).not.toBeInTheDocument();
      const buttons = screen.getAllByRole("button", { name: "Add SSH key" });
      expect(buttons).toHaveLength(2);
      await user.click(buttons[1] as HTMLElement);
      expect(screen.getByRole("heading", { name: "Add an SSH key" })).toHaveFocus();
      await user.click(screen.getByRole("button", { name: "Cancel" }));

      // With a key the call to action goes away; the explanation stays.
      state.keys = [sshKey()];
      await queryClient.invalidateQueries({ queryKey: sshKeysQueryOptions.queryKey });
      await waitFor(() =>
        expect(screen.queryByText("Add an SSH key to use SFTP.")).not.toBeInTheDocument(),
      );
      expect(screen.getByText("SFTP works only with SSH keys for your account")).toBeVisible();
    });
  }

  // AC: SPEC-0009 AC-15
  it("speaks German with the formal Sie", async () => {
    signIn();
    serveKeys();
    renderApp("/account/ssh-keys", { locale: "de" });
    expect(await screen.findByRole("heading", { level: 1, name: "SSH-Schlüssel" })).toBeVisible();
    expect(await screen.findByText(/Sie haben noch keine SSH-Schlüssel/)).toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

describe("the mock parser (fixtures of the UI tests)", () => {
  // AC: SPEC-0009 AC-15
  it("computes the fingerprints ssh-keygen prints", async () => {
    for (const [line, fingerprint] of [
      [MOCK_SSH_KEYS.ed25519, MOCK_SSH_KEYS.ed25519Fingerprint],
      [MOCK_SSH_KEYS.ed25519Second, MOCK_SSH_KEYS.ed25519SecondFingerprint],
      [MOCK_SSH_KEYS.ecdsa, MOCK_SSH_KEYS.ecdsaFingerprint],
    ] as const) {
      const parsed = parseMockSshKey(line);
      if (!parsed.ok) throw new Error(parsed.detail);
      expect(await sshFingerprint(parsed.blob)).toBe(fingerprint);
    }
  });

  // AC: SPEC-0009 AC-15
  it("refuses short RSA keys, options, unknown types and mismatched blobs", () => {
    expect(parseMockSshKey(MOCK_SSH_KEYS.rsa1024)).toEqual({
      ok: false,
      detail: "ssh: RSA key has 1024 bits, 2048 to 16384 are accepted",
    });
    expect(parseMockSshKey(`no-pty ${MOCK_SSH_KEYS.ed25519}`)).toMatchObject({ ok: false });
    expect(parseMockSshKey("ssh-dss AAAA")).toMatchObject({ ok: false });
    const blob = MOCK_SSH_KEYS.ed25519.split(" ")[1] ?? "";
    expect(parseMockSshKey(`ecdsa-sha2-nistp256 ${blob}`)).toEqual({
      ok: false,
      detail: "ssh: key type does not match the encoded key",
    });
  });
});

it("keeps the add form open against Cancel while the request runs", async () => {
  signIn();
  serveSudo();
  serveKeys();
  const finished = deferred();
  server.use(
    onPost("/api/client/account/ssh-keys", async () => {
      await finished.promise;
      return problem("internal");
    }),
  );
  try {
    const { user } = renderApp("/account/ssh-keys");
    await screen.findByText(/You have no SSH keys yet/);
    await user.click(screen.getByRole("button", { name: "Add SSH key" }));
    await user.click(screen.getByLabelText("Public key"));
    await user.paste(MOCK_SSH_KEYS.ed25519);
    await user.tab();
    await user.click(screen.getByRole("button", { name: "Add key" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    finished.resolve();
    expect(await screen.findByRole("alert")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("heading", { name: "Add an SSH key" })).not.toBeInTheDocument();
  } finally {
    finished.resolve();
  }
});

it("names the fingerprint in the confirmation, for keys with the same name", async () => {
  signIn();
  serveSudo();
  const other = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
  serveKeys([sshKey(), sshKey({ id: "sshk_01jd0000000000000000000002", fingerprint: other })]);
  const { user } = renderApp("/account/ssh-keys");
  const buttons = await screen.findAllByRole("button", { name: "Remove SSH key Laptop" });
  await user.click(buttons[1] as HTMLElement);
  expect(await screen.findByRole("alertdialog")).toHaveTextContent(other);
});
