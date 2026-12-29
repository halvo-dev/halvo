import type { ProblemCode } from "@halvo/api-client";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";
import { languageFor } from "@/features/files/code-editor";
import { decodeEditable, MAX_EDITABLE_BYTES } from "@/features/files/editor-page";
import { daemonProblem, onDaemonGet, onDaemonPut } from "@/mocks/daemon-http";
import { makeEntry } from "@/mocks/fixtures";
import { onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, serveFiles } from "@/test/files";
import { server } from "@/test/msw";

// jsdom has no layout, so CodeMirror cannot run here: these tests drive the
// editor page through the textarea editor (the D39 fallback, same contract).
// CodeMirror in the shadow root is tested in real browsers (e2e/editor.mock.spec.ts).
vi.mock("@/features/files/code-editor", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/features/files/code-editor")>()),
  supportsShadowEditor: () => false,
}));

const encoder = new TextEncoder();

function serveContent(content: string | Uint8Array | ProblemCode, etag = '"v1"') {
  server.use(
    onDaemonGet("/api/servers/{server_id}/fs/content", () => {
      if (typeof content === "string" && /^[a-z_]+$/.test(content) && content.includes("_")) {
        return daemonProblem(content as ProblemCode);
      }
      const bytes = typeof content === "string" ? encoder.encode(content) : content;
      return new HttpResponse(Uint8Array.from(bytes).buffer, {
        headers: { "Content-Type": "application/octet-stream", ETag: etag },
      });
    }),
  );
}

async function openEditor(
  path = "server.properties",
  setup: Parameters<typeof serveFiles>[0] = {},
) {
  signIn();
  serveFiles(setup);
  return renderApp(`${FILES_URL}/edit?path=${encodeURIComponent(path)}`);
}

describe("decodeEditable (§ 7.6)", () => {
  it("accepts UTF-8 text and keeps a BOM", () => {
    const bom = new Uint8Array([0xef, 0xbb, 0xbf, ...encoder.encode("a=1")]);
    expect(decodeEditable(bom.buffer)).toEqual({ kind: "text", text: "﻿a=1" });
  });
  it("refuses invalid UTF-8, NUL and more than 4 MiB", () => {
    expect(decodeEditable(new Uint8Array([0xc3, 0x28]).buffer)).toEqual({
      kind: "not_editable",
      reason: "not_utf8",
    });
    expect(decodeEditable(encoder.encode("a\u0000b").buffer as ArrayBuffer)).toEqual({
      kind: "not_editable",
      reason: "binary",
    });
    expect(decodeEditable(new ArrayBuffer(MAX_EDITABLE_BYTES + 1))).toEqual({
      kind: "not_editable",
      reason: "too_large",
    });
    // Exactly 4 MiB of zero bytes is within the size limit but binary.
    expect(decodeEditable(new ArrayBuffer(MAX_EDITABLE_BYTES))).toEqual({
      kind: "not_editable",
      reason: "binary",
    });
  });
  it("picks the language by extension", () => {
    expect(languageFor("a.json")).not.toEqual([]);
    expect(languageFor("a.YAML")).not.toEqual([]);
    expect(languageFor("a.properties")).not.toEqual([]);
    expect(languageFor("a.toml")).not.toEqual([]);
    expect(languageFor("start.sh")).not.toEqual([]);
    expect(languageFor("notes.txt")).toEqual([]);
  });
});

describe("editor page (AC-42 W, § 7.6)", () => {
  // AC: SPEC-0003 AC-42
  it("loads the text, saves with If-Match and Ctrl+S, and keeps the label", async () => {
    serveContent("motd=hello\n");
    const puts: { ifMatch: string | null; body: string; mode: string | null }[] = [];
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", async ({ request }) => {
        puts.push({
          ifMatch: request.headers.get("If-Match"),
          body: await request.text(),
          mode: new URL(request.url).searchParams.get("mode"),
        });
        return HttpResponse.json(makeEntry(), { headers: { ETag: '"v2"' } });
      }),
    );
    const { user } = await openEditor();
    const editor = await screen.findByLabelText("Content of server.properties");
    expect(editor).toHaveValue("motd=hello\n");
    await user.type(editor, "x");
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    await user.type(editor, "y");
    fireEvent.keyDown(editor, { key: "s", ctrlKey: true });
    await waitFor(() => expect(puts).toHaveLength(2));
    expect(puts).toEqual([
      { ifMatch: '"v1"', body: "motd=hello\nx", mode: "replace" },
      { ifMatch: '"v2"', body: "motd=hello\nxy", mode: "replace" },
    ]);
  });

  // AC: SPEC-0003 AC-42
  it("keeps text typed during a slow save as unsaved (review finding 1)", async () => {
    serveContent("a");
    const bodies: string[] = [];
    let release: (() => void) | undefined;
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", async ({ request }) => {
        bodies.push(await request.text());
        if (bodies.length === 1) await new Promise<void>((resolve) => (release = resolve));
        return HttpResponse.json(makeEntry(), { headers: { ETag: `"v${bodies.length + 1}"` } });
      }),
    );
    const { user } = await openEditor();
    const editor = await screen.findByLabelText("Content of server.properties");
    await user.type(editor, "b");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(bodies).toEqual(["ab"]));
    // Typed while the PUT of "ab" is still in flight.
    await user.type(editor, "c");
    release?.();
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toBeEnabled());
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
    expect(screen.queryByText("Saved.")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    expect(bodies).toEqual(["ab", "abc"]);
  });

  // AC: SPEC-0003 AC-42
  it("keeps the buffer when token renewal fails for good, locks saving and reconnects (review finding 3)", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"], shouldAdvanceTime: true });
    serveContent("a");
    const puts: string[] = [];
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", async ({ request }) => {
        puts.push(await request.text());
        return HttpResponse.json(makeEntry(), { headers: { ETag: '"v2"' } });
      }),
    );
    const { user } = await openEditor();
    const editor = await screen.findByLabelText("Content of server.properties");
    await user.type(editor, "b");

    // Every background renewal now fails with a network error until the tokens expire.
    server.use(onPost("/api/client/servers/{server_id}/files-token", () => HttpResponse.error()));
    await act(() => vi.advanceTimersByTimeAsync(10 * 60_000));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The connection to the server files was lost");
    expect(screen.getByLabelText("Content of server.properties")).toHaveValue("ab");
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    expect(within(alert).getByRole("button", { name: "Download my version" })).toBeInTheDocument();

    // Reconnect fails while the network is down, then works.
    await user.click(within(alert).getByRole("button", { name: "Reconnect" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("lost");
    serveFiles();
    await user.click(within(screen.getByRole("alert")).getByRole("button", { name: "Reconnect" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toBeEnabled());
    expect(screen.getByLabelText("Content of server.properties")).toHaveValue("ab");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    expect(puts).toEqual(["ab"]);
  });

  // AC: SPEC-0003 AC-42
  it("offers Reload, Overwrite and Download my version on 412 file_changed (D35)", async () => {
    serveContent("a=1\n");
    const puts: (string | null)[] = [];
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", ({ request }) => {
        const ifMatch = request.headers.get("If-Match");
        puts.push(ifMatch);
        if (ifMatch !== null) return daemonProblem("file_changed");
        return HttpResponse.json(makeEntry(), { headers: { ETag: '"v9"' } });
      }),
    );
    const createObjectURL = vi.fn(() => "blob:mine");
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL, revokeObjectURL: vi.fn() }));
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const { user } = await openEditor();
    const editor = await screen.findByLabelText("Content of server.properties");
    await user.type(editor, "b=2");
    await user.click(screen.getByRole("button", { name: "Save" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("server.properties was changed elsewhere");

    await user.click(within(dialog).getByRole("button", { name: "Download my version" }));
    expect(createObjectURL).toHaveBeenCalledTimes(1);
    expect(click).toHaveBeenCalledTimes(1);
    // The buffer is untouched while the dialog is open.
    expect(editor).toHaveValue("a=1\nb=2");

    await user.click(within(dialog).getByRole("button", { name: "Overwrite the file" }));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    expect(puts).toEqual(['"v1"', null]);
    click.mockRestore();
  });

  // AC: SPEC-0003 AC-42
  it("Reload discards the buffer and reads the file again", async () => {
    let reads = 0;
    server.use(
      onDaemonGet("/api/servers/{server_id}/fs/content", () => {
        reads += 1;
        return new HttpResponse(Uint8Array.from(encoder.encode(`version ${reads}`)).buffer, {
          headers: { "Content-Type": "application/octet-stream", ETag: `"v${reads}"` },
        });
      }),
      onDaemonPut("/api/servers/{server_id}/fs/content", () => daemonProblem("file_changed")),
    );
    const { user } = await openEditor();
    const editor = await screen.findByLabelText("Content of server.properties");
    await user.type(editor, " mine");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Reload" }),
    );
    await waitFor(() =>
      expect(screen.getByLabelText("Content of server.properties")).toHaveValue("version 2"),
    );
    expect(screen.queryByText("Unsaved changes")).not.toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-42
  it("keeps the buffer and shows the error when saving fails", async () => {
    serveContent("a=1");
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", () => daemonProblem("quota_exceeded")),
    );
    const { user } = await openEditor();
    const editor = await screen.findByLabelText("Content of server.properties");
    await user.type(editor, "2");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The server has no disk space left.",
    );
    expect(editor).toHaveValue("a=12");
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
  });

  it.each([
    ["file_too_large", "The file is larger than 4 MiB."],
    [new Uint8Array([0, 1, 2]), "The file contains binary data."],
    [new Uint8Array([0xff, 0xfe, 0x41]), "The file is not valid UTF-8 text."],
  ] as const)("shows %s as not editable with a download", async (content, reason) => {
    serveContent(content);
    await openEditor("world/level.dat");
    expect(
      await screen.findByText("This file cannot be edited in the browser"),
    ).toBeInTheDocument();
    expect(screen.getByText(reason)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Download" })).toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-42
  it("is read only without files.update and offers no save", async () => {
    serveContent("a=1");
    await openEditor("server.properties", { writePerms: ["files.delete"] });
    const editor = await screen.findByLabelText("Content of server.properties");
    expect(editor).toHaveAttribute("readonly");
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(screen.getByText(/You can only view this file./)).toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-42
  // AC: SPEC-0003 AC-43
  it("Tab inserts indentation only with the toggle on, and Esc then Tab leaves", async () => {
    serveContent("");
    const { user } = await openEditor("start.sh");
    const editor = await screen.findByLabelText("Content of start.sh");
    editor.focus();
    await user.keyboard("{Tab}");
    expect(editor).not.toHaveFocus();
    expect(editor).toHaveValue("");

    await user.click(screen.getByRole("checkbox", { name: "Tab inserts indentation" }));
    editor.focus();
    await user.keyboard("{Tab}");
    expect(editor).toHaveFocus();
    expect(editor).toHaveValue("\t");
    await user.keyboard("{Escape}{Tab}");
    expect(editor).not.toHaveFocus();
  });

  // AC: SPEC-0003 AC-42
  it("shows an error per code when the read fails", async () => {
    serveContent("session_revoked");
    await openEditor();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Your file session was ended, for example by a password change.",
    );
  });
});
