// TASK-0543: the upload of a panel log and of a diagnostics bundle to the paste
// service of the operator. The dialog shows the whole text and the address it
// goes to, sends the SHA-256 of what was shown, and shows the link once.
import { settingsCatalog } from "@halvo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Schemas } from "@/lib/api";
import { makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { deferred } from "@/test/deferred";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

type Preview = Schemas["UploadPreview"];

const TARGET = "https://paste.example.com/upload";
const LINK = "https://paste.example.com/s/Ab12";
const DAY = "2026-11-01";
const NODE = "node_01jd0000000000000000000001";
const LEVEL = "Only errors (whole day)";
const LOG_READER: AdminGrants["grants"] = [
  { permission: "admin.logs.read", scope: { all: true, node_ids: [] } },
];

const textOf = (content: string): Preview => ({
  content,
  lines: content.split("\n").length - 1,
  bytes: content.length,
  sha256: String(content.length).padStart(64, "0"),
});

function serveSettings(first: { enabled?: boolean; url?: string } = {}) {
  const paste = { enabled: true, url: TARGET, ...first };
  network.use(
    onGet("/api/application/settings", () =>
      json({
        data: settingsCatalog.map((entry) => {
          const value =
            entry.key === "integrations.paste.enabled"
              ? paste.enabled
              : entry.key === "integrations.paste.url"
                ? paste.url
                : entry.secret
                  ? null
                  : entry.default;
          return {
            key: entry.key,
            type: entry.type,
            value,
            has_value: value !== null && value !== "",
            source: "default",
            locked: false,
          } as Schemas["Setting"];
        }),
      }),
    ),
  );
  return paste;
}

/** The log page with its two operations; `send` answers instead of the paste service. */
function serveLog(preview = textOf('{"msg":"first"}\n{"msg":"second"}\n')) {
  const state = {
    preview,
    previews: [] as (string | null)[],
    sent: [] as { level: string | null; body: Schemas["UploadRequest"] }[],
    send: undefined as (() => Response) | undefined,
  };
  const levelOf = (request: Request) => new URL(request.url).searchParams.get("level");
  network.use(
    onGet("/api/application/logs", () =>
      json({ data: [{ date: DAY, size_bytes: 2048, parts: 1 }] }),
    ),
    onGet("/api/application/logs/{date}", () =>
      json({ date: DAY, lines: ['{"level":"INFO","msg":"first"}'], next_cursor: null }),
    ),
    onGet("/api/application/logs/{date}/upload-preview", ({ request }) => {
      state.previews.push(levelOf(request));
      return json(state.preview);
    }),
    onPost("/api/application/logs/{date}/upload", async ({ request }) => {
      const body = await request.json();
      state.sent.push({ level: levelOf(request), body });
      if (state.send !== undefined) return state.send() as never;
      return body.content_sha256 === state.preview.sha256
        ? json({ url: LINK })
        : problem("preview_stale");
    }),
  );
  return state;
}

const uploadButton = () => screen.findByRole("button", { name: "Upload as a link…" });
const confirmButton = (dialog: HTMLElement) =>
  within(dialog).getByRole("button", { name: "Upload" });

async function openDialog(user: ReturnType<typeof renderApp>["user"]) {
  await user.click(await uploadButton());
  return screen.findByRole("alertdialog");
}

describe("the upload of a panel log", () => {
  // Task: TASK-0543 AC-02
  it("shows the whole text and the address, sends what was shown and shows the link once", async () => {
    signIn();
    serveSettings();
    const state = serveLog();
    const { user, queryClient } = renderApp("/admin/logs");
    const button = await uploadButton();
    expect(state.previews).toEqual([]);
    const dialog = await openDialog(user);
    expect(dialog).toHaveAccessibleName(/^Upload the log of /);
    const text = await within(dialog).findByLabelText("Text to upload: 2 lines, 33 B");
    expect(text).toHaveValue(state.preview.content);
    expect(text).toHaveAttribute("readonly");
    expect(dialog.querySelector("[data-upload-target]")).toHaveTextContent(TARGET);
    const expires = within(dialog).getByLabelText("The link expires after");
    expect(expires).toHaveDisplayValue("14 days");
    await user.selectOptions(expires, "1 hour");
    expect(state.sent).toEqual([]);

    await user.click(confirmButton(dialog));
    const link = await screen.findByRole("link", { name: LINK });
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(link).toHaveAttribute("href", LINK);
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(link.closest("[role=status]")).toHaveTextContent(/the panel does not keep it/);
    expect(screen.getByRole("button", { name: "Copy the link of the upload" })).toBeVisible();
    expect(button).toHaveFocus();
    expect(state.previews).toEqual(["debug"]);
    expect(state.sent).toEqual([
      { level: "debug", body: { content_sha256: state.preview.sha256, expires: "1h" } },
    ]);
    expect(serializedQueryCache(queryClient)).not.toContain(LINK);

    // A new dialog starts anew: without the link and without the text from before.
    const held = deferred();
    network.use(
      onGet("/api/application/logs/{date}/upload-preview", async () => {
        await held.promise;
        return json(textOf("later\n"));
      }),
    );
    const again = await openDialog(user);
    expect(screen.queryByText(LINK)).toBeNull();
    expect(within(again).queryByLabelText(/^Text to upload/)).toBeNull();
    expect(serializedQueryCache(queryClient)).not.toContain("second");
    held.resolve();
    expect(await within(again).findByLabelText(/^Text to upload: 1 line/)).toHaveValue("later\n");
  });

  // Task: TASK-0543 AC-02
  it("uploads the errors of the day when only those are asked for", async () => {
    signIn();
    serveSettings();
    const state = serveLog();
    const { user } = renderApp("/admin/logs");
    await user.click(await screen.findByRole("checkbox", { name: LEVEL }));
    const dialog = await openDialog(user);
    expect(dialog).toHaveAccessibleName(/^Upload the errors of /);
    await waitFor(() => expect(confirmButton(dialog)).toBeEnabled());
    await user.click(confirmButton(dialog));
    await screen.findByRole("link", { name: LINK });
    expect(state.previews).toEqual(["error"]);
    expect(state.sent[0]?.level).toBe("error");
    expect(state.sent[0]?.body.expires).toBe("14d");
  });

  // Task: TASK-0543 AC-02
  it("shows a text that changed meanwhile again instead of sending it", async () => {
    signIn();
    serveSettings();
    const state = serveLog();
    const { user } = renderApp("/admin/logs");
    const dialog = await openDialog(user);
    await waitFor(() => expect(confirmButton(dialog)).toBeEnabled());
    state.preview = textOf('{"msg":"second"}\n{"msg":"third line"}\n');
    const reading = deferred();
    const read = deferred();
    network.use(
      onGet("/api/application/logs/{date}/upload-preview", async () => {
        reading.resolve();
        await read.promise;
        return json(state.preview);
      }),
    );
    await user.click(confirmButton(dialog));
    // It keeps the focus while the new text is read, so Enter works afterwards.
    await reading.promise;
    expect(within(dialog).getByRole("button", { name: "Uploading…" })).toBeEnabled();
    read.resolve();
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The data has changed since the preview.",
    );
    expect(within(dialog).getByLabelText(/^Text to upload/)).toHaveValue(state.preview.content);
    expect(screen.queryByRole("link", { name: LINK })).toBeNull();
    await user.click(confirmButton(dialog));
    await screen.findByRole("link", { name: LINK });
    expect(state.sent.map((sent) => sent.body.content_sha256)).toEqual([
      textOf('{"msg":"first"}\n{"msg":"second"}\n').sha256,
      state.preview.sha256,
    ]);
  });

  // Task: TASK-0543 AC-02
  it("keeps the dialog and says so when the service does not take the text", async () => {
    signIn();
    serveSettings();
    const state = serveLog();
    state.send = () => problem("integration_failed");
    const { user } = renderApp("/admin/logs");
    const dialog = await openDialog(user);
    await waitFor(() => expect(confirmButton(dialog)).toBeEnabled());
    await user.click(confirmButton(dialog));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The external service did not accept the data or did not answer.",
    );
    expect(state.previews).toHaveLength(1);
  });

  // Task: TASK-0543 AC-02
  it("sends nothing before the text is there, and nothing at all without a line", async () => {
    signIn();
    serveSettings();
    const state = serveLog(textOf(""));
    const held = deferred();
    network.use(
      onGet("/api/application/logs/{date}/upload-preview", async () => {
        await held.promise;
        return json(state.preview);
      }),
    );
    const { user } = renderApp("/admin/logs");
    const dialog = await openDialog(user);
    expect(confirmButton(dialog)).toBeDisabled();
    held.resolve();
    expect(await within(dialog).findByText("There is no text to upload.")).toBeVisible();
    expect(confirmButton(dialog)).toBeDisabled();
    expect(state.sent).toEqual([]);
  });

  // Task: TASK-0543 AC-01
  // Task: TASK-0543 AC-02
  it("names the address as it is now, and sends nothing once uploads are off", async () => {
    signIn();
    const paste = serveSettings();
    serveLog();
    const { user } = renderApp("/admin/logs");
    await uploadButton();
    paste.url = "https://other.example.net/in";
    const dialog = await openDialog(user);
    await waitFor(() =>
      expect(dialog.querySelector("[data-upload-target]")).toHaveTextContent(paste.url),
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    paste.enabled = false;
    const again = await openDialog(user);
    expect(
      await within(again).findByText("Uploads were turned off in the settings."),
    ).toBeVisible();
    expect(confirmButton(again)).toBeDisabled();
  });

  // Task: TASK-0543 AC-01
  it("is not offered while uploads are off, nor to an admin who may not see the address", async () => {
    signIn();
    serveSettings({ enabled: false });
    serveLog();
    const first = renderApp("/admin/logs");
    await screen.findByRole("link", { name: "Download the day" });
    await waitFor(() =>
      expect(serializedQueryCache(first.queryClient)).toContain("integrations.paste.enabled"),
    );
    expect(screen.queryByRole("button", { name: "Upload as a link…" })).toBeNull();
    first.unmount();

    signIn(makeUser({ root_admin: false }), LOG_READER);
    serveSettings();
    renderApp("/admin/logs");
    await screen.findByRole("link", { name: "Download the day" });
    expect(screen.queryByRole("button", { name: "Upload as a link…" })).toBeNull();
  });

  it("uses the formal address in German", async () => {
    signIn();
    serveSettings();
    serveLog();
    const { user } = renderApp("/admin/logs", { locale: "de" });
    await user.click(await screen.findByRole("button", { name: "Als Link hochladen …" }));
    const dialog = await screen.findByRole("alertdialog");
    await within(dialog).findByLabelText(/^Text zum Hochladen: 2 Zeilen/);
    await user.click(within(dialog).getByRole("button", { name: "Hochladen" }));
    const link = await screen.findByRole("link", { name: LINK });
    expect(link.closest("[role=status]")).toHaveTextContent(/Kopieren Sie den Link jetzt/);
  });
});

describe("the upload of a diagnostics bundle", () => {
  // Task: TASK-0543 AC-02
  it("sends the preview of the panel, not the text of the page", async () => {
    signIn();
    serveSettings();
    serveAdminServers([]);
    const preview = textOf("panel: [redacted]\ntoken: [redacted]\n");
    const sent: Schemas["UploadRequest"][] = [];
    network.use(
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode({ id: NODE }))),
      onGet("/api/application/nodes/{node_id}/docker/disk-usage", () => problem("not_found")),
      onGet("/api/application/nodes/{node_id}/docker/image-prune", () => problem("not_found")),
      onGet("/api/application/nodes/{node_id}/diagnostics", () =>
        json({
          include_endpoints: false,
          include_logs: true,
          log_lines: 200,
          state: "succeeded",
          error_type: null,
          created_at: "2026-12-27T09:00:00Z",
          finished_at: "2026-12-27T09:00:10Z",
          result: {
            content: "panel: [redacted]\ntoken: abc\n",
            bytes: 29,
            sha256: "f".repeat(64),
            redacted: [],
          },
        } satisfies Schemas["NodeDiagnosticsRun"]),
      ),
      onGet("/api/application/nodes/{node_id}/diagnostics/upload-preview", ({ params }) =>
        params.node_id === NODE ? json(preview) : problem("not_found"),
      ),
      onPost("/api/application/nodes/{node_id}/diagnostics/upload", async ({ request }) => {
        sent.push(await request.json());
        return json({ url: LINK });
      }),
    );
    const { user } = renderApp(`/admin/nodes/${NODE}`);
    const card = await screen.findByRole("region", { name: "Diagnostics bundle" });
    await user.click(await within(card).findByRole("button", { name: "Upload as a link…" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Upload the diagnostics bundle?",
    });
    expect(await within(dialog).findByLabelText(/^Text to upload: 2 lines/)).toHaveValue(
      preview.content,
    );
    expect(dialog).toHaveTextContent(TARGET);
    await user.click(confirmButton(dialog));
    expect(await within(card).findByRole("link", { name: LINK })).toBeVisible();
    expect(sent).toEqual([{ content_sha256: preview.sha256, expires: "14d" }]);
  });
});
