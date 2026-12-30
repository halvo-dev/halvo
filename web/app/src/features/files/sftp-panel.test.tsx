import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { sftpAddress } from "@/features/files/sftp-panel";
import { makeServer, makeSftpDetails, makeUser, type SftpDetails } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

function openSettings(details: SftpDetails | "forbidden", grants?: string[]) {
  server.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer(grants !== undefined ? { effective_permissions: grants } : {})),
    ),
    onGet("/api/client/servers/{server_id}/sftp", () =>
      details === "forbidden" ? problem("forbidden") : json(details),
    ),
  );
  return renderApp(`/servers/${SERVER_ID}/settings`);
}

describe("Settings > About this server > SFTP (AC-41, § 7.8, D37)", () => {
  // AC: SPEC-0003 AC-41
  it("formats IPv6 hosts in brackets with the port", () => {
    expect(sftpAddress("2001:db8::10", 2022)).toBe("[2001:db8::10]:2022");
    expect(sftpAddress("node-1.example.com", 2022)).toBe("node-1.example.com:2022");
  });

  // AC: SPEC-0003 AC-41
  // Task: TASK-0439 AC-03
  it("shows host, port, username and fingerprint with copy buttons", async () => {
    signIn();
    const details = makeSftpDetails({ host: "2001:db8::10" });
    const { user } = openSettings(details);
    const about = await screen.findByRole("region", { name: "About this server" });
    const panel = await within(about).findByRole("region", { name: "SFTP" });
    expect(await within(panel).findByText("2001:db8::10")).toBeInTheDocument();
    expect(within(panel).getByText("[2001:db8::10]:2022")).toBeInTheDocument();
    expect(within(panel).getByText("2022")).toBeInTheDocument();
    expect(within(panel).getByText("admin.srv_01jd0000000000000000000001")).toBeInTheDocument();
    expect(within(panel).getByText(/^SHA256:/)).toBeInTheDocument();
    expect(
      within(panel).getByText(/Sign in with one of your SSH keys, or with your panel password/),
    ).toBeInTheDocument();
    expect(
      within(panel).getByText(
        "Compare the host key fingerprint when your SFTP client connects for the first time.",
      ),
    ).toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "Copy username" }));
    // user-event provides the clipboard of the test environment.
    expect(await navigator.clipboard.readText()).toBe("admin.srv_01jd0000000000000000000001");
    expect(await within(panel).findByText("Copied")).toBeInTheDocument();
    await user.tab();
    const copyFingerprint = within(panel).getByRole("button", {
      name: "Copy host key fingerprint",
    });
    expect(copyFingerprint).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(await navigator.clipboard.readText()).toBe(details.host_key_fingerprint);
  });

  // AC: SPEC-0003 AC-41
  it("says SFTP is disabled when the node reports none (enabled: false)", async () => {
    signIn();
    openSettings(
      makeSftpDetails({ enabled: false, host: null, port: null, host_key_fingerprint: null }),
    );
    const panel = await screen.findByRole("region", { name: "SFTP" });
    expect(
      await within(panel).findByText("SFTP is disabled on this server's node."),
    ).toBeInTheDocument();
    expect(within(panel).queryByRole("button")).toBeNull();
  });

  // AC: SPEC-0003 AC-41
  it("handles a 403 from the panel", async () => {
    signIn();
    openSettings("forbidden");
    const panel = await screen.findByRole("region", { name: "SFTP" });
    expect(await within(panel).findByRole("alert")).toHaveTextContent(
      "You do not have permission to connect with SFTP.",
    );
  });

  // AC: SPEC-0003 AC-41
  it("keeps the loading state free of connection offers until the response arrives", async () => {
    signIn();
    let finish = () => {};
    const pending = new Promise<void>((resolve) => {
      finish = resolve;
    });
    openSettings(makeSftpDetails());
    server.use(
      onGet("/api/client/servers/{server_id}/sftp", async () => {
        await pending;
        return json(makeSftpDetails());
      }),
    );
    try {
      const panel = await screen.findByRole("region", { name: "SFTP" });
      expect(await within(panel).findByRole("status")).toHaveTextContent(
        "Loading the SFTP details…",
      );
      expect(panel.querySelector("[aria-busy=true]")).toBeInTheDocument();
      expect(within(panel).queryByRole("button")).toBeNull();
      finish();
      expect(await within(panel).findByText(/^SHA256:/)).toBeInTheDocument();
    } finally {
      finish();
    }
  });

  // AC: SPEC-0003 AC-41
  it("does not invent a fingerprint when the node has not reported one", async () => {
    signIn();
    openSettings(makeSftpDetails({ host_key_fingerprint: null }));
    const panel = await screen.findByRole("region", { name: "SFTP" });
    expect(await within(panel).findByText(`admin.${SERVER_ID}`)).toBeInTheDocument();
    expect(within(panel).queryByText("Host key fingerprint")).toBeNull();
    expect(within(panel).queryByRole("button", { name: "Copy host key fingerprint" })).toBeNull();
  });

  // AC: SPEC-0003 AC-41
  it("is hidden for a user without server.files.sftp (hiding only, S-01)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000009", root_admin: false }));
    let sftpReads = 0;
    openSettings(makeSftpDetails(), ["server.details.read", "server.console.read"]);
    server.use(
      onGet("/api/client/servers/{server_id}/sftp", () => {
        sftpReads += 1;
        return json(makeSftpDetails());
      }),
    );
    await screen.findByRole("region", { name: "About this server" });
    expect(screen.queryByRole("region", { name: "SFTP" })).not.toBeInTheDocument();
    expect(sftpReads).toBe(0);
  });
});
