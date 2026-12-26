import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { i18n } from "@/lib/i18n";
import { problemMessage } from "@/lib/problem-messages";
import { PAPER_EGG_ID } from "@/mocks/fixtures";
import { createMockPanel } from "@/mocks/panel";
import { renderApp } from "@/test/app";
import { FakeTerminal } from "@/test/fake-terminal";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

const SERVER = "srv_01jd0000000000000000000001";
const OLD_SERVER = "srv_01jd0000000000000000000002";
const NODE = "node_01jd0000000000000000000001";

// Exercise the same real routes and deterministic fixture as the existing
// parity-remainder.mock.spec.ts, in the Vitest job that records W results.
beforeEach(() => {
  window.history.replaceState(null, "", "/?mock=parity");
  server.use(...createMockPanel().handlers);
});

afterEach(() => window.history.replaceState(null, "", "/"));

const DETACHED = "Commands cannot reach the server until the node reattaches.";

describe("parity remainder acceptance in the web job", () => {
  // AC: SPEC-0014 AC-10
  it("shows the crash loop and disables a detached console until it reattaches", async () => {
    renderApp(`/servers/${SERVER}`);
    expect(await screen.findByText("Crash loop: the server stays offline")).toBeInTheDocument();
    const lastCrash = document.querySelector("[data-exit-history]");
    expect(lastCrash).toHaveTextContent(/Last crash: out of memory/);
    expect(lastCrash).toHaveTextContent(/Exit code 137/);
    expect(lastCrash).toHaveTextContent(/not restarted: crash loop/);
    expect(screen.getByText(DETACHED)).toBeInTheDocument();
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const socket = FakeWebSocket.latest();
    act(() => {
      socket.open();
      socket.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 600_000).toISOString(),
        perms: ["console.command"],
      });
    });
    expect(screen.getByLabelText("Console command")).toBeDisabled();
    expect(
      screen.getByText("Commands cannot be sent while the console output is paused."),
    ).toBeInTheDocument();
    act(() => socket.receive({ type: "console_state", state: "attached" }));
    expect(screen.queryByText(DETACHED)).not.toBeInTheDocument();
    expect(screen.getByLabelText("Console command")).toBeEnabled();
  });

  // AC: SPEC-0014 AC-10
  it("warns about an outdated node and hides the new file actions", async () => {
    const { router } = renderApp(`/servers/${OLD_SERVER}`);
    expect(
      await screen.findByText(/Node outdated: denylist, crash policy and IO weight/),
    ).toBeInTheDocument();
    await act(() =>
      router.navigate({
        to: "/servers/$serverId/files",
        params: { serverId: OLD_SERVER },
        search: { path: "." },
      }),
    );
    await screen.findByRole("table");
    expect(screen.queryByRole("button", { name: "Download from URL" })).not.toBeInTheDocument();
    expect(screen.queryByRole("search", { name: "Search file names" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0014 AC-10
  it("explains download-session expiry with one uniform retry instruction", async () => {
    renderApp(`/servers/${SERVER}/files`);
    await screen.findByRole("table");
    expect(screen.getByText(/for 10 minutes/)).toBeInTheDocument();
    expect(problemMessage(i18n, "download_session_invalid")).toBe(
      "The download link is no longer valid. Start the download again.",
    );
  });

  // AC: SPEC-0014 AC-10
  it("shows orphan containers and locks remote settings while saving valid tags", async () => {
    const { user } = renderApp(`/admin/nodes/${NODE}`);
    // TASK-0640: unknown containers are a notice of the overview, the report is a technical detail.
    await user.click(await screen.findByText("Show the containers"));
    expect(screen.getByRole("table", { name: "Unknown Halvo containers" })).toHaveTextContent(
      "halvo-srv_01jd0000000000000000000099",
    );
    await user.click(screen.getByText("Technical details"));
    const report = await screen.findByRole("region", { name: "Runtime report" });
    expect(report).toHaveTextContent("Turned off on the node (--no-remote-settings)");
    expect(report).toHaveTextContent("No: IO weight not supported on this node");
    await user.click(screen.getByRole("tab", { name: "Settings" }));
    const reserve = await screen.findByRole("spinbutton", { name: /Memory reserve/ });
    expect(reserve).toHaveAttribute("readonly");
    expect(reserve).toHaveAccessibleDescription(/Locked by the node/);
    const tags = screen.getByLabelText("Tags (separated by commas)");
    await user.clear(tags);
    await user.type(tags, "Bad{Enter}");
    expect(await screen.findByText(/"Bad" is not a valid tag/)).toBeInTheDocument();
    expect(tags).toHaveFocus();
    await user.clear(tags);
    await user.type(tags, "eu-central, nvme, gpu{Enter}");
    expect(await screen.findByText("Tags saved.")).toBeInTheDocument();
  });

  // AC: SPEC-0014 AC-10
  it("validates IO weight, preserves focus and saves the crash policy", async () => {
    const { user } = renderApp(`/admin/servers/${SERVER}?tab=startup`);
    const restart = await screen.findByRole("checkbox", {
      name: /Restart the server after a crash/,
    });
    expect(restart).toBeChecked();
    await user.click(restart);
    await user.click(screen.getByRole("button", { name: "Save crash policy" }));
    expect(await screen.findByText("Crash policy saved.")).toBeInTheDocument();
    expect(screen.getByText("IO weight not supported on this node")).toBeInTheDocument();
    const weight = screen.getByLabelText("IO weight (10–1000, default 500)");
    await user.clear(weight);
    await user.type(weight, "5{Enter}");
    expect(await screen.findByText("Enter a whole number from 10 to 1000.")).toBeInTheDocument();
    expect(weight).toHaveFocus();
    expect(weight).toHaveAttribute("aria-invalid", "true");
    await user.clear(weight);
    await user.type(weight, "800{Enter}");
    expect(
      await screen.findByText("IO weight saved. It applies at the next start of the server."),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0014 AC-10
  it("streams admin install output as terminal text and keeps the token out of the URL", async () => {
    const { user } = renderApp(`/admin/servers/${SERVER}`);
    await user.click(await screen.findByRole("button", { name: "Follow the install output" }));
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const socket = FakeWebSocket.latest();
    expect(socket.url).toMatch(/\/install\/stream$/);
    act(() => {
      socket.open();
      socket.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 600_000).toISOString(),
        perms: [],
      });
      socket.receive({ type: "install_state", state: "succeeded" });
      socket.receive({
        type: "install_output",
        lines: ["RCON_PASSWORD=[redacted]", "<b>this is text, not HTML</b>"],
      });
    });
    expect(await screen.findByText("The last install succeeded.")).toBeInTheDocument();
    const terminal = FakeTerminal.instances.find((instance) => !instance.disposed);
    expect(terminal?.text).toContain("<b>this is text, not HTML</b>");
    expect(terminal?.text).toContain("RCON_PASSWORD=[redacted]");
    expect(screen.queryByText("this is text, not HTML", { selector: "b" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Download the full log" })).toBeEnabled();
  });

  // AC: SPEC-0014 AC-10
  it("links the parser re-import warning to the egg import flow", async () => {
    renderApp(`/admin/eggs/${PAPER_EGG_ID}`);
    expect(
      await screen.findByText(/Re-import to restore the ini\/xml\/toml config files/),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Import the egg again" })).toHaveAttribute(
      "href",
      expect.stringContaining("/admin/eggs/import"),
    );
  });

  // AC: SPEC-0014 AC-10
  it("shows placement rejections and creates a server with matching node tags", async () => {
    const { user, router } = renderApp("/admin/servers/new");
    await user.type(await screen.findByLabelText("Name"), "Deployed");
    await user.click(
      screen.getByRole("radio", { name: "Automatically on a node with matching tags" }),
    );
    expect(screen.queryByLabelText("Node", { exact: true })).not.toBeInTheDocument();
    const tags = screen.getByLabelText("Node tags (separated by commas)");
    await user.type(tags, "gpu");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    expect(await screen.findByText("No node can take the server")).toBeInTheDocument();
    expect(screen.getByText("node-1: not enough free memory")).toBeInTheDocument();
    expect(tags).toHaveFocus();
    await user.clear(tags);
    await user.type(tags, "eu-central");
    await user.click(screen.getByRole("button", { name: "Create server" }));
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/servers\/srv_/));
    expect(
      within(screen.getByRole("main")).queryByText("No node can take the server"),
    ).not.toBeInTheDocument();
  });
});
