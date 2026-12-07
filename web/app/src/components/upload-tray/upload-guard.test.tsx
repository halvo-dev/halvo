// TASK-0458 (review 0458 B1, B2, S1): the shell's upload safety works while
// the tray's chunk is still loading or never arrives.
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  publishUploads,
  registerUploadControls,
  resetUploadSessionForTests,
} from "@/features/files/upload-session";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, SERVER_ID, serveFiles } from "@/test/files";

// The tray's chunk never arrives: everything below runs without it.
vi.mock("@/components/upload-tray/upload-tray", () => new Promise<never>(() => undefined));

const controls = { reset: vi.fn(), cancelBatch: vi.fn() };

function running(serverId = SERVER_ID) {
  publishUploads([{ batch: 1, serverId, status: "uploading" }]);
}

function leaveIsRefused(): boolean {
  const event = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(event);
  return event.defaultPrevented;
}

async function openServer(path = `/servers/${SERVER_ID}/settings`) {
  signIn();
  serveFiles();
  const app = renderApp(path);
  await waitFor(() => expect(app.router.state.location.pathname).toBe(path.split("?")[0]));
  // The signed-in shell (and its guard) is rendered.
  await screen.findByRole("main");
  return app;
}

beforeEach(() => {
  resetUploadSessionForTests();
  controls.reset.mockReset();
  controls.cancelBatch.mockReset();
  registerUploadControls(controls);
});

afterEach(() => {
  resetUploadSessionForTests();
});

describe("UploadGuard without the tray's chunk", () => {
  it("asks before leaving the server and keeps the person here on Cancel (B1)", async () => {
    const { router } = await openServer();
    act(() => running());
    await act(async () => {
      void router.navigate({ to: "/servers" });
    });
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Uploads are still running");
    within(dialog).getByRole("button", { name: "Cancel" }).click();
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(router.state.location.pathname).toBe(`/servers/${SERVER_ID}/settings`);
    expect(controls.cancelBatch).not.toHaveBeenCalled();

    await act(async () => {
      void router.navigate({ to: "/servers" });
    });
    const again = await screen.findByRole("alertdialog");
    within(again).getByRole("button", { name: "Leave anyway" }).click();
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(controls.cancelBatch).not.toHaveBeenCalled();
  });

  it("lets pages of the same server pass, Back included (S1)", async () => {
    const { router } = await openServer();
    act(() => running());
    await act(async () => {
      void router.navigate({
        to: "/servers/$serverId/files",
        params: { serverId: SERVER_ID },
        search: { path: "." },
      });
    });
    await waitFor(() => expect(router.state.location.pathname).toBe(FILES_URL));
    await act(async () => {
      router.history.back();
    });
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(`/servers/${SERVER_ID}/settings`),
    );
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("asks on reload only while an upload runs (B1)", async () => {
    await openServer();
    expect(leaveIsRefused()).toBe(false);
    act(() => running());
    expect(leaveIsRefused()).toBe(true);
    act(() => publishUploads([{ batch: 1, serverId: SERVER_ID, status: "done" }]));
    expect(leaveIsRefused()).toBe(false);
  });

  it("ends the uploads when the signed-in area closes (B2)", async () => {
    const { router } = await openServer();
    act(() => running());
    // The previous case's shell may still end its own session first.
    await new Promise((resolve) => setTimeout(resolve, 0));
    const before = controls.reset.mock.calls.length;
    await act(async () => {
      void router.navigate({ to: "/login" });
    });
    await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    await waitFor(() => expect(controls.reset).toHaveBeenCalledTimes(before + 1));
  });
});
