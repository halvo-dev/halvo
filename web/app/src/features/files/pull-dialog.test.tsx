// SPEC-0014 D13, D67(2) (TASK-0137): a holder of files.create without
// files.archive can start a pull but not follow or cancel it, so the dialog
// says so and waits in the foreground; with files.archive it tracks the pull.
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { FileOperation } from "@/features/files/daemon";
import { PullDialog } from "@/features/files/file-remainder";
import { capabilitiesOf, type FilesApi } from "@/features/files/files-api";
import { makeOperation } from "@/mocks/fixtures";
import { renderWithProviders } from "@/test/render";

function fakeApi(archive: boolean, result: () => Promise<FileOperation>) {
  const pull = vi.fn(result);
  const api = {
    serverId: "srv_01jd0000000000000000000001",
    capabilities: capabilitiesOf(
      ["files.read_content"],
      archive ? ["files.create", "files.archive"] : ["files.create"],
    ),
    pull,
  } as unknown as FilesApi;
  return { api, pull };
}

describe("PullDialog", () => {
  // AC: SPEC-0014 AC-10
  it("waits in the foreground and says why without files.archive", async () => {
    const operation = makeOperation({ kind: "pull", state: "succeeded" });
    const { api, pull } = fakeApi(false, () => Promise.resolve(operation));
    const onStarted = vi.fn();
    const onClose = vi.fn();
    renderWithProviders(
      <PullDialog api={api} path="plugins" onClose={onClose} onStarted={onStarted} />,
    );
    expect(screen.getByText(/following and cancelling them needs the permission/)).toBeVisible();
    await userEvent.type(screen.getByLabelText("File address (URL)"), "https://example.com/a.jar");
    await userEvent.click(screen.getByRole("button", { name: "Download to the server" }));
    await waitFor(() => expect(onStarted).toHaveBeenCalledWith(operation));
    expect(pull).toHaveBeenCalledWith({
      url: "https://example.com/a.jar",
      directory: "plugins",
      use_header_name: false,
      foreground: true,
    });
    expect(onClose).toHaveBeenCalled();
  });

  // AC: SPEC-0014 AC-10
  it("tracks the pull with files.archive and shows refusals in the dialog", async () => {
    const { api, pull } = fakeApi(true, () => Promise.reject(new Error("refused")));
    renderWithProviders(<PullDialog api={api} path="." onClose={vi.fn()} onStarted={vi.fn()} />);
    const url = screen.getByLabelText("File address (URL)");
    await userEvent.type(url, "https://example.com/a.jar");
    await userEvent.type(screen.getByLabelText("File name (optional)"), "../x");
    await userEvent.click(screen.getByRole("button", { name: "Download to the server" }));
    expect(screen.getByLabelText("File name (optional)")).toHaveFocus();
    expect(pull).not.toHaveBeenCalled();
    await userEvent.clear(screen.getByLabelText("File name (optional)"));
    await userEvent.click(screen.getByRole("button", { name: "Download to the server" }));
    await waitFor(() =>
      expect(pull).toHaveBeenCalledWith(expect.objectContaining({ foreground: false })),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The node could not be reached. Check your connection and try again.",
    );
  });
});
