// TASK-0588 AC-01: the language selector of the editor page. CodeMirror needs a
// layout, so a stand-in shows which language the page hands to it; the real
// editor runs in e2e/files-parity.mock.spec.ts.
import { screen } from "@testing-library/react";
import { HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";
import type { CodeEditorProps } from "@/features/files/code-editor";
import { onDaemonGet } from "@/mocks/daemon-http";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, serveFiles } from "@/test/files";
import { server } from "@/test/msw";

vi.mock("@/features/files/code-editor", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/features/files/code-editor")>()),
  supportsShadowEditor: () => true,
  CodeEditor: ({ fileName, language }: CodeEditorProps) => (
    <output data-testid="editor">{`${fileName}:${language ?? "by name"}`}</output>
  ),
}));

describe("language selector (TASK-0588 AC-01)", () => {
  // Task: TASK-0588 AC-01
  it("starts with the detected language and overrides it for this file only", async () => {
    signIn();
    serveFiles();
    server.use(
      onDaemonGet(
        "/api/servers/{server_id}/fs/content",
        () => new HttpResponse("a: 1\n", { headers: { ETag: '"v1"' } }),
      ),
    );
    const { user, router } = renderApp(`${FILES_URL}/edit?path=plugins%2Fconfig.yml`);
    const select = await screen.findByRole("combobox", { name: "Language" });
    expect(select).toHaveDisplayValue("Automatic (YAML)");
    expect(screen.getByTestId("editor")).toHaveTextContent("config.yml:by name");
    await user.selectOptions(select, "Lua");
    expect(screen.getByTestId("editor")).toHaveTextContent("config.yml:lua");

    const open = (path: string) =>
      router.navigate({
        to: "/servers/$serverId/files/edit",
        params: { serverId: "srv_01jd0000000000000000000001" },
        search: { path },
      });
    await open("notes.txt");
    expect(await screen.findByDisplayValue("Automatic (Plain text)")).toBeInTheDocument();
    expect(screen.getByTestId("editor")).toHaveTextContent("notes.txt:by name");
    await open("plugins/config.yml");
    expect(await screen.findByDisplayValue("Lua")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Language" }), "auto");
    expect(screen.getByTestId("editor")).toHaveTextContent("config.yml:by name");
  });
});
