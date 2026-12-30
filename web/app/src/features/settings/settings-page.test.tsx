// TASK-0294 (page audit P-03): the server settings page shows what the server
// is ("Über diesen Server": the server ID with copy and, TASK-0322, the whole
// SFTP connection), the form, and a separated danger zone (reinstall, admin
// view for admins).
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { makeServer, makeSftpDetails, makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/settings`;

describe("/servers/$serverId/settings (P-03)", () => {
  // Task: TASK-0294 AC-01
  // Task: TASK-0322 AC-03
  // Task: TASK-0322 AC-04
  it("shows the facts, the server ID and the SFTP connection", async () => {
    signIn();
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            primary_allocation: {
              id: "alloc_01jd0000000000000000000001",
              ip: "203.0.113.5",
              port: 25565,
              alias: null,
            },
            image_label: "Java 21",
            limits: { memory_mib: 4096, cpu_percent: 200, disk_mib: 10240 },
            backup_limit: 3,
            database_limit: 0,
            egg_id: "egg_01jd0000000000000000000001",
          }),
        ),
      ),
      onGet("/api/client/servers/{server_id}/sftp", () => json(makeSftpDetails())),
    );
    renderApp(PAGE);
    const about = await screen.findByRole("region", { name: "About this server" });
    const fact = (term: string) =>
      within(about).getByText(term, { selector: "dt" }).nextElementSibling as HTMLElement;
    expect(fact("Address")).toHaveTextContent("203.0.113.5:25565");
    expect(fact("Node")).toHaveTextContent("Online");
    expect(fact("Image")).toHaveTextContent("Java 21");
    expect(fact("Memory")).toHaveTextContent("4 GiB");
    expect(fact("CPU")).toHaveTextContent("200 % (2 cores)");
    expect(fact("Disk")).toHaveTextContent("10 GiB");
    expect(fact("Your access")).toHaveTextContent("You own this server");
    expect(fact("Backup slots")).toHaveTextContent("3");
    expect(fact("Databases")).toHaveTextContent("Off");
    // TASK-0322 AC-04: the server ID is one fact with copy; the other IDs are
    // for admins (the admin server page) and no disclosure is left.
    expect(fact("Server ID")).toHaveTextContent(SERVER_ID);
    expect(within(about).getByRole("button", { name: "Copy the server ID" })).toBeInTheDocument();
    expect(within(about).queryByText("Technical details")).toBeNull();
    expect(within(about).queryByText("egg_01jd0000000000000000000001")).toBeNull();

    // TASK-0322 AC-03: host, port, user and the address, each with copy, and
    // the sign-in hint with the link to change the password.
    const sftp = await within(about).findByRole("region", { name: "SFTP" });
    expect(await within(sftp).findByText(`admin.${SERVER_ID}`)).toBeInTheDocument();
    for (const name of [
      "Copy the SFTP address",
      "Copy the SFTP host",
      "Copy the SFTP port",
      "Copy username",
    ]) {
      expect(within(sftp).getByRole("button", { name })).toBeInTheDocument();
    }
    expect(
      within(sftp).getByText(/Sign in with one of your SSH keys, or with your panel password/),
    ).toBeInTheDocument();
    expect(within(sftp).getByRole("link", { name: "Change password" })).toHaveAttribute(
      "href",
      "/account",
    );
  });

  // Task: TASK-0294 AC-01
  // Task: TASK-0435 AC-01
  it("puts reinstall in a danger zone and the admin sections on the same tab", async () => {
    signIn();
    network.use(onGet("/api/client/servers/{server_id}", () => json(makeServer())));
    renderApp(PAGE);
    const zone = await screen.findByRole("region", { name: "Danger zone" });
    expect(within(zone).getByRole("button", { name: "Reinstall" })).toBeInTheDocument();
    // No second page any more: the admin sections are folded on this tab.
    expect(within(zone).queryByRole("link")).toBeNull();
    const group = screen.getByRole("region", { name: "Admin sections" });
    expect(within(group).getByRole("switch", { name: "Show admin sections" })).not.toBeChecked();
  });

  // Task: TASK-0294 AC-01, AC-03
  it("shows name and description as text to someone who may only look", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            access: "subuser",
            subuser_id: "sub_01jd0000000000000000000009",
            description: "<b>Nicht fett</b>",
            effective_permissions: ["server.details.read"],
          }),
        ),
      ),
    );
    renderApp(PAGE);
    const section = await screen.findByRole("region", { name: "Name and description" });
    expect(within(section).getByText("<b>Nicht fett</b>")).toBeInTheDocument();
    expect(within(section).queryByRole("textbox")).toBeNull();
    expect(screen.queryByRole("region", { name: "Danger zone" })).toBeNull();
    expect(
      screen.getByText("You do not have permission to change the settings of this server."),
    ).toBeInTheDocument();
    const about = screen.getByRole("region", { name: "About this server" });
    expect(within(about).getByText("Subuser")).toBeInTheDocument();
    // No SFTP permission: no SFTP section.
    expect(within(about).queryByRole("region", { name: "SFTP" })).toBeNull();
  });
});
