import { screen, waitFor, within } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Schemas } from "@/lib/api";
import { saveTextFile } from "@/lib/download";
import { makeEggRecord, makeUser, makeVariable, PAPER_EGG_ID } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";
import { exportFileName } from "./egg-export";

vi.mock("@/lib/download", async (original) => ({
  ...(await original<typeof import("@/lib/download")>()),
  saveTextFile: vi.fn(),
}));

type Report = Schemas["EggExportReport"];
const PATH = `/admin/eggs/${PAPER_EGG_ID}`;
const SECRET_URL = "https://eggs.example.com/paper.json?token=EXAMPLE-secret";

/** Serves reports and files and records what was asked for. */
function serveExport(report: (format: string, hidden: boolean) => Omit<Report, "format">) {
  const downloads: string[] = [];
  const reports: string[] = [];
  server.use(
    onGet("/api/application/eggs/{egg_id}/export/report", ({ request }) => {
      const query = new URL(request.url).searchParams;
      reports.push(query.toString());
      const format = query.get("format") as Report["format"];
      return json({
        format,
        ...report(format, query.get("include_hidden_defaults") === "true"),
      });
    }),
    http.get("/api/application/eggs/:egg_id/export", ({ request }) => {
      const query = new URL(request.url).searchParams;
      downloads.push(query.toString());
      const encoding = query.get("encoding") ?? "json";
      return new HttpResponse(encoding === "json" ? '{ "a":  1 }\n' : "a: 1\n", {
        headers: {
          "Content-Type": `application/${encoding}`,
          "Content-Disposition": `attachment; filename="egg-paper.${encoding}"`,
        },
      });
    }),
  );
  return { downloads, reports };
}

const EMPTY: Omit<Report, "format"> = { lossy: [], hidden_defaults: [] };

async function openExport(record = makeEggRecord()) {
  signIn();
  serveEggs([record]);
  const app = renderApp(PATH);
  await app.user.click(await screen.findByRole("button", { name: "Export" }));
  const sheet = await screen.findByRole("dialog", { name: "Export Paper" });
  return { ...app, sheet };
}

beforeEach(() => vi.mocked(saveTextFile).mockClear());

describe("export of an egg (TASK-0595)", () => {
  // Task: TASK-0595 AC-01
  it("downloads the chosen format and file type as the panel wrote it", async () => {
    const { downloads } = serveExport(() => EMPTY);
    const { user, sheet } = await openExport();
    expect(within(sheet).getByRole("radio", { name: "Halvo" })).toBeChecked();
    expect(
      await within(sheet).findByText("The file holds every field of this egg."),
    ).toBeInTheDocument();
    await user.click(within(sheet).getByRole("button", { name: "Download file" }));
    expect(await within(sheet).findByText("egg-paper.json was saved.")).toBeInTheDocument();
    expect(saveTextFile).toHaveBeenLastCalledWith(
      "egg-paper.json",
      '{ "a":  1 }\n',
      "application/json",
    );

    await user.click(within(sheet).getByRole("radio", { name: "Pelican" }));
    await user.click(within(sheet).getByRole("radio", { name: "YAML" }));
    const download = within(sheet).getByRole("button", { name: "Download file" });
    await waitFor(() => expect(download).toBeEnabled());
    await user.click(download);
    expect(await within(sheet).findByText("egg-paper.yaml was saved.")).toBeInTheDocument();
    expect(saveTextFile).toHaveBeenLastCalledWith("egg-paper.yaml", "a: 1\n", "application/yaml");

    // Pterodactyl has no YAML; the choice is gone and JSON is sent.
    await user.click(within(sheet).getByRole("radio", { name: "Pterodactyl" }));
    expect(within(sheet).queryByRole("radio", { name: "YAML" })).toBeNull();
    await waitFor(() => expect(download).toBeEnabled());
    await user.click(download);
    await waitFor(() => expect(downloads).toHaveLength(3));
    expect(downloads).toEqual([
      "format=halvo&include_hidden_defaults=false&encoding=json",
      "format=plcn_v3&include_hidden_defaults=false&encoding=yaml",
      "format=ptdl_v2&include_hidden_defaults=false&encoding=json",
    ]);
  });

  // Task: TASK-0595 AC-01
  it("names every field the format leaves out before the download", async () => {
    serveExport((format) =>
      format === "ptdl_v2"
        ? {
            lossy: [
              {
                pointer: "/startup/1",
                code: "startup_extra_dropped",
                message_key: "egg.export.startup_extra_dropped",
              },
              {
                pointer: "/default_port",
                code: "field_unsupported",
                message_key: "egg.export.field_unsupported",
              },
              {
                pointer: "/variables/0/rules/patterns/0",
                code: "rule_unrepresentable",
                message_key: "egg.export.rule_unrepresentable",
              },
            ],
            hidden_defaults: [],
          }
        : EMPTY,
    );
    const { user, sheet } = await openExport();
    await user.click(within(sheet).getByRole("radio", { name: "Pterodactyl" }));
    expect(await within(sheet).findByText("3 fields are left out of the file")).toBeInTheDocument();
    for (const pointer of ["/startup/1", "/default_port", "/variables/0/rules/patterns/0"]) {
      expect(within(sheet).getByText(pointer)).toBeInTheDocument();
    }
    expect(within(sheet).getByText("Variable SERVER_JARFILE")).toBeInTheDocument();
    expect(within(sheet).getByText("Default port")).toBeInTheDocument();
  });

  // Task: TASK-0595 (review note of TASK-0569): a warning, not a loss, and never the URL.
  it("warns about an update URL with parameters without showing it", async () => {
    serveExport(() => ({
      lossy: [
        {
          pointer: "/source/update_url",
          code: "update_url_has_query",
          message_key: "egg.export.update_url_has_query",
        },
      ],
      hidden_defaults: [],
    }));
    const paper = makeEggRecord();
    if (paper.source === null) throw new Error("fixture has a source");
    const { sheet } = await openExport({
      ...paper,
      source: { ...paper.source, update_url: SECRET_URL },
    });
    expect(
      await within(sheet).findByText("The update URL of this egg has parameters"),
    ).toBeInTheDocument();
    expect(within(sheet).getByText("The file holds every field of this egg.")).toBeInTheDocument();
    expect(within(sheet).queryByText(/left out of the file/)).toBeNull();
    expect(sheet).not.toHaveTextContent("EXAMPLE-secret");
    expect(sheet).not.toHaveTextContent("eggs.example.com");
  });

  // Task: TASK-0595 AC-01
  it("lists the hidden variables without their default and can include them", async () => {
    const { downloads } = serveExport((_, hidden) =>
      hidden
        ? EMPTY
        : {
            lossy: [
              {
                pointer: "/variables/4/default",
                code: "hidden_default_blanked",
                message_key: "egg.export.hidden_default_blanked",
              },
            ],
            hidden_defaults: ["RCON_PASSWORD"],
          },
    );
    const { user, sheet } = await openExport();
    expect(await within(sheet).findByText("RCON_PASSWORD")).toBeInTheDocument();
    expect(
      within(sheet).getByText("The file holds every field of this egg except the values below."),
    ).toBeInTheDocument();
    await user.click(
      within(sheet).getByRole("checkbox", {
        name: "Include the default values of hidden variables",
      }),
    );
    expect(
      await within(sheet).findByText("The file holds every field of this egg."),
    ).toBeInTheDocument();
    await user.click(within(sheet).getByRole("button", { name: "Download file" }));
    await waitFor(() => expect(downloads).toHaveLength(1));
    expect(downloads[0]).toContain("include_hidden_defaults=true");
  });

  // Task: TASK-0595 AC-01
  it("does not offer hidden values for an egg without hidden variables", async () => {
    serveExport(() => EMPTY);
    const paper = makeEggRecord();
    const { sheet } = await openExport({
      ...paper,
      definition: { ...paper.definition, variables: [makeVariable()] },
    });
    expect(within(sheet).queryByRole("checkbox")).toBeNull();
  });

  // Task: TASK-0595 AC-01
  it("does not download without the report, and says why a download failed", async () => {
    let available = false;
    serveExport(() => EMPTY);
    server.use(
      onGet("/api/application/eggs/{egg_id}/export/report", () =>
        available ? json({ format: "halvo" as const, ...EMPTY }) : problem("not_implemented"),
      ),
      http.get("/api/application/eggs/:egg_id/export", () => problem("not_found")),
    );
    const { user, sheet } = await openExport();
    expect(await within(sheet).findByRole("alert")).toHaveTextContent(
      "This is not available on this panel yet.",
    );
    const download = within(sheet).getByRole("button", { name: "Download file" });
    expect(download).toBeDisabled();
    available = true;
    await user.click(within(sheet).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(download).toBeEnabled());
    await user.click(download);
    expect(await within(sheet).findByRole("alert")).toHaveTextContent("This egg no longer exists.");
    expect(saveTextFile).not.toHaveBeenCalled();
  });

  // Task: TASK-0595 AC-01
  it("says that the saved version is exported", async () => {
    serveExport(() => EMPTY);
    const { sheet } = await openExport();
    expect(sheet).toHaveAccessibleDescription(
      /The saved version is exported, without unsaved changes on this page\./,
    );
  });

  // Task: TASK-0595 AC-01, AC-02: the catalog text of not_found speaks of a server.
  it("says that the egg is gone in the report, the copy and the update", async () => {
    signIn();
    serveEggs([makeEggRecord()]);
    server.use(
      onGet("/api/application/eggs/{egg_id}/export/report", () => problem("not_found")),
      onPost("/api/application/eggs/{egg_id}/duplicate", () => problem("not_found")),
      onPost("/api/application/eggs/{egg_id}/refresh", () => problem("not_found")),
    );
    const { user } = renderApp(PATH);
    await user.click(await screen.findByRole("button", { name: "Update from source" }));
    expect((await screen.findByRole("alert")).textContent).toBe("This egg no longer exists.");

    await user.click(screen.getByRole("button", { name: "Export" }));
    const sheet = await screen.findByRole("dialog", { name: "Export Paper" });
    expect((await within(sheet).findByRole("alert")).textContent).toBe(
      "This egg no longer exists.",
    );
    // Trying again cannot bring it back.
    expect(within(sheet).queryByRole("button", { name: "Try again" })).toBeNull();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    await user.click(screen.getByRole("button", { name: "Duplicate" }));
    const copy = await screen.findByRole("dialog", { name: "Duplicate Paper" });
    await user.click(within(copy).getByRole("button", { name: "Duplicate egg" }));
    expect((await within(copy).findByRole("alert")).textContent).toBe("This egg no longer exists.");
  });

  // Task: TASK-0595 AC-01
  it("lets an admin who may only read eggs export, but not duplicate", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.eggs.read", scope: { all: true, node_ids: [] } },
    ]);
    serveEggs([makeEggRecord()]);
    renderApp(PATH);
    expect(await screen.findByRole("button", { name: "Export" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Duplicate" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Update from source" })).toBeNull();
  });

  // Task: TASK-0595 AC-01
  it("takes only a file name the contract allows", () => {
    expect(exportFileName('attachment; filename="egg-paper.yaml"', "yaml")).toBe("egg-paper.yaml");
    expect(exportFileName('attachment; filename="../../x.json"', "json")).toBe("egg-export.json");
    expect(exportFileName(null, "yaml")).toBe("egg-export.yaml");
  });
});

describe("duplicate of an egg (TASK-0595)", () => {
  // Task: TASK-0595 AC-01
  it("asks for a name, copies the egg and opens the copy", async () => {
    const names: string[] = [];
    const copy = makeEggRecord({ id: "egg_01jd0000000000000000000077", version: 1, source: null });
    signIn();
    serveEggs([makeEggRecord(), copy]);
    server.use(
      onPost("/api/application/eggs/{egg_id}/duplicate", async ({ request }) => {
        const { name } = await request.json();
        names.push(name);
        if (names.length === 1) {
          return problem("validation_failed", {
            errors: [{ pointer: "/name", code: "validation_failed" }],
          });
        }
        copy.definition = { ...copy.definition, name };
        return json(copy, 201);
      }),
    );
    const { user, router } = renderApp(PATH);
    await user.click(await screen.findByRole("button", { name: "Duplicate" }));
    const sheet = await screen.findByRole("dialog", { name: "Duplicate Paper" });
    const name = within(sheet).getByLabelText("Name of the copy");
    // The sheet moves the focus a moment after it appears.
    await waitFor(() => expect(name).toHaveFocus());
    expect(name).toHaveValue("Copy of Paper");

    // An empty or too long name is refused here, without cutting what was typed.
    await user.clear(name);
    await user.keyboard("{Enter}");
    expect(name).toHaveAccessibleDescription(/Enter a name of 1 to 64 characters\./);
    await user.click(name);
    await user.paste("x".repeat(65));
    await user.keyboard("{Enter}");
    expect(name).toHaveValue("x".repeat(65));
    expect(names).toEqual([]);

    await user.clear(name);
    await user.type(name, "Paper Lobby{Enter}");
    await waitFor(() => expect(names).toEqual(["Paper Lobby"]));
    await waitFor(() => expect(name).toHaveAttribute("aria-invalid", "true"));
    await user.click(within(sheet).getByRole("button", { name: "Duplicate egg" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/admin/eggs/${copy.id}`));
    expect(await screen.findByRole("heading", { level: 1, name: "Paper Lobby" })).toBeVisible();
  });

  // Task: TASK-0595 AC-01
  it("says that the copy exists when unsaved changes keep the admin on the page", async () => {
    const copy = makeEggRecord({ id: "egg_01jd0000000000000000000077", version: 1, source: null });
    copy.definition = { ...copy.definition, name: "Copy of Paper" };
    signIn();
    serveEggs([makeEggRecord(), copy]);
    let copies = 0;
    server.use(
      onPost("/api/application/eggs/{egg_id}/duplicate", () => {
        copies += 1;
        return json(copy, 201);
      }),
    );
    const leave = vi.spyOn(window, "confirm").mockReturnValue(false);
    const { user, router } = renderApp(PATH);
    await screen.findByRole("region", { name: "General" });
    await user.type(screen.getByLabelText("Description"), "x");
    await user.click(screen.getByRole("button", { name: "Duplicate" }));
    const sheet = await screen.findByRole("dialog", { name: "Duplicate Paper" });
    await user.click(within(sheet).getByRole("button", { name: "Duplicate egg" }));
    await waitFor(() => expect(leave).toHaveBeenCalledTimes(1));

    expect(await within(sheet).findByRole("status")).toHaveTextContent(
      "“Copy of Paper” was created.",
    );
    expect(router.state.location.pathname).toBe(PATH);
    // The button that would make a second copy is gone; the link takes the focus.
    expect(within(sheet).queryByRole("button", { name: "Duplicate egg" })).toBeNull();
    const link = within(sheet).getByRole("link", { name: "Open the copy" });
    await waitFor(() => expect(link).toHaveFocus());
    leave.mockReturnValue(true);
    await user.click(link);
    await waitFor(() => expect(router.state.location.pathname).toBe(`/admin/eggs/${copy.id}`));
    expect(copies).toBe(1);
    leave.mockRestore();
  });

  // Task: TASK-0595 AC-01
  it("shortens the suggested name to what the panel takes", async () => {
    signIn();
    const paper = makeEggRecord();
    serveEggs([{ ...paper, definition: { ...paper.definition, name: "é".repeat(64) } }]);
    const { user } = renderApp(PATH);
    await user.click(await screen.findByRole("button", { name: "Duplicate" }));
    expect([...(screen.getByLabelText("Name of the copy") as HTMLInputElement).value]).toHaveLength(
      64,
    );
  });
});
