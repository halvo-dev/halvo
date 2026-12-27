// TASK-0588 AC-02: the draft of a new file in the editor and above the file
// list. The textarea editor stands in for CodeMirror (as in editor-page.test.tsx).
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { loadDrafts, storeDraft } from "@/features/files/file-drafts";
import { endUploadSession } from "@/features/files/upload-session";
import { daemonProblem, onDaemonGet, onDaemonPut } from "@/mocks/daemon-http";
import { makeEntry, makeUser } from "@/mocks/fixtures";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, SERVER_ID, serveFiles } from "@/test/files";
import { server } from "@/test/msw";

vi.mock("@/features/files/code-editor", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/features/files/code-editor")>()),
  supportsShadowEditor: () => false,
}));

const USER = makeUser().id;
const PATH = "plugins/new.yml";
const drafts = () => loadDrafts(USER, SERVER_ID, Date.now());
const keepDraft = (text: string, path = PATH) =>
  storeDraft(USER, SERVER_ID, path, text, Date.now());

function openEditor(content: string | null, setup: Parameters<typeof serveFiles>[0] = {}) {
  signIn();
  serveFiles(setup);
  const bodies: string[] = [];
  server.use(
    onDaemonGet("/api/servers/{server_id}/fs/content", () =>
      content === null
        ? daemonProblem("not_found")
        : new HttpResponse(content, { headers: { ETag: '"v1"' } }),
    ),
    onDaemonPut("/api/servers/{server_id}/fs/content", async ({ request }) => {
      bodies.push(await request.text());
      return HttpResponse.json(makeEntry(), { headers: { ETag: '"v2"' } });
    }),
  );
  return { ...renderApp(`${FILES_URL}/edit?path=${encodeURIComponent(PATH)}`), bodies };
}

/**
 * The last test's app closed its signed-in area, which clears the drafts one
 * task later (upload-guard.tsx): let that happen before the next draft exists.
 */
async function startClean() {
  cleanup();
  await new Promise((resolve) => setTimeout(resolve, 0));
  window.localStorage.clear();
}

const editor = () => screen.findByLabelText("Content of new.yml");

describe("draft of a new file in the editor (TASK-0588 AC-02)", () => {
  beforeEach(startClean);

  // Task: TASK-0588 AC-02
  it("keeps the text while typing and at once when the page goes away, until it is saved", async () => {
    const { user, bodies } = openEditor("");
    await user.type(await editor(), "a: 1");
    await waitFor(() => expect(drafts().map((draft) => draft.text)).toEqual(["a: 1"]));
    expect(await screen.findByText(/this browser keeps a copy of the new file/)).toBeVisible();
    await user.type(await editor(), "2");
    fireEvent(window, new Event("pagehide"));
    expect(drafts()[0]).toMatchObject({ path: PATH, text: "a: 12" });
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText("Saved.");
    expect(bodies).toEqual(["a: 12"]);
    expect(drafts()).toEqual([]);
  });

  // Task: TASK-0588 AC-02
  it("does not keep the text of a file that already had content", async () => {
    const { user } = openEditor("a: 1");
    await user.type(await editor(), "2");
    fireEvent(window, new Event("pagehide"));
    expect(drafts()).toEqual([]);
  });

  // Task: TASK-0588 AC-02
  it("offers the kept text after a reload and restores it into the editor", async () => {
    keepDraft("kept: true");
    const { user, bodies } = openEditor("");
    expect(await editor()).toHaveValue("");
    expect(screen.getByText("There is an unsaved version of this file")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Restore" }));
    expect(await editor()).toHaveValue("kept: true");
    expect(await editor()).toHaveFocus();
    expect(screen.getByText("Unsaved changes")).toBeVisible();
    expect(screen.queryByText("There is an unsaved version of this file")).toBeNull();
    // Restoring alone sends nothing and keeps the copy.
    expect(bodies).toEqual([]);
    expect(drafts()).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText("Saved.");
    expect(bodies).toEqual(["kept: true"]);
    expect(drafts()).toEqual([]);
  });

  // Task: TASK-0588 AC-02
  it("discards it, and new text never overwrites an offer that is still open", async () => {
    keepDraft("kept: true");
    const { user } = openEditor("");
    await user.type(await editor(), "x");
    fireEvent(window, new Event("pagehide"));
    expect(drafts()[0]?.text).toBe("kept: true");
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(drafts()).toEqual([]);
    expect(await editor()).toHaveFocus();
    expect(await editor()).toHaveValue("x");
  });

  // Task: TASK-0588 AC-02
  it("forgets the text when the person confirms leaving without saving", async () => {
    const { user } = openEditor("");
    await user.type(await editor(), "a");
    fireEvent(window, new Event("pagehide"));
    expect(drafts()).toHaveLength(1);
    const confirm = vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValue(true);
    const back = screen.getByRole("link", { name: "Back to the folder" });
    await user.click(back);
    expect(drafts()).toHaveLength(1);
    await user.click(back);
    await waitFor(() => expect(drafts()).toEqual([]));
    confirm.mockRestore();
  });

  // Task: TASK-0588 AC-02
  it("still hands out the text when the file is gone", async () => {
    keepDraft("kept: true");
    openEditor(null);
    expect(await screen.findByText(/the file does not exist any more/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "Restore" })).toBeNull();
    expect(screen.getByRole("button", { name: "Download my version" })).toBeVisible();
  });

  // Task: TASK-0588 AC-02
  it("offers no restore without the permission to save", async () => {
    keepDraft("kept: true");
    const { user } = openEditor("", { writePerms: null });
    await editor();
    expect(screen.queryByRole("button", { name: "Restore" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(drafts()).toEqual([]);
  });

  // Task: TASK-0588 AC-02
  it("is gone after signing out", () => {
    keepDraft("kept: true");
    endUploadSession();
    expect(window.localStorage.length).toBe(0);
  });
});

describe("draft above the file list (TASK-0588 AC-02)", () => {
  beforeEach(startClean);

  // Task: TASK-0588 AC-02
  it("offers the last unsaved new file of this server and can discard it", async () => {
    storeDraft(USER, SERVER_ID, "older.yml", "1", Date.now() - 1000);
    storeDraft(USER, "srv_01jd0000000000000000000002", "foreign.yml", "1", Date.now());
    keepDraft("kept", "plugins/\u202Egpj.yml");
    signIn();
    serveFiles();
    const { user } = renderApp(FILES_URL);
    const notice = (await screen.findByText(/was not saved/)).closest("[data-file-draft]");
    if (!(notice instanceof HTMLElement)) throw new Error("no notice");
    // S-12: a bidirectional control in the name shows as a marker.
    expect(notice).toHaveTextContent("Your new file plugins/⟨U+202E⟩gpj.yml was not saved");
    expect(within(notice).getByRole("link", { name: "Continue editing" })).toHaveAttribute(
      "href",
      expect.stringContaining("/files/edit?path=plugins"),
    );
    await user.click(within(notice).getByRole("button", { name: "Discard" }));
    expect(await screen.findByText("Your new file older.yml was not saved")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(screen.queryByText(/was not saved/)).toBeNull();
    expect(screen.getByRole("heading", { name: "Files" })).toHaveFocus();
    expect(drafts()).toEqual([]);
  });
});
