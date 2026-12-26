import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import {
  estimateSecondsLeft,
  getUploadSnapshot,
  type UploadItem,
} from "@/features/files/upload-store";
import { onDaemonPut } from "@/mocks/daemon-http";
import { makeEntry } from "@/mocks/fixtures";
import { json } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, SERVER_ID, serveFiles } from "@/test/files";
import { server } from "@/test/msw";

async function openFiles() {
  signIn();
  const served = serveFiles();
  const rendered = renderApp(`${FILES_URL}?path=.`);
  await screen.findByRole("table");
  return { ...rendered, ...served };
}

function upload(container: HTMLElement, names: string[]) {
  const input = container.querySelector<HTMLInputElement>(
    "input[type=file]:not([webkitdirectory])",
  );
  if (input === null) throw new Error("no file input");
  fireEvent.change(input, { target: { files: names.map((name) => new File([name], name)) } });
}

/** PUTs that wait until the test releases them. */
function holdPuts() {
  const release: ((ok: boolean) => void)[] = [];
  server.use(
    onDaemonPut("/api/servers/{server_id}/fs/content", async () => {
      const ok = await new Promise<boolean>((resolve) => release.push(resolve));
      return ok ? json(makeEntry(), 201) : HttpResponse.error();
    }),
  );
  return release;
}

describe("upload tray (TASK-0444)", () => {
  // Task: TASK-0444 AC-01
  it("keeps uploading on another page of the same server and announces the end once", async () => {
    const { container, router } = await openFiles();
    const release = holdPuts();
    upload(container, ["world.zip"]);
    const tray = await screen.findByRole("region", { name: "Uploads" });
    await waitFor(() => expect(release).toHaveLength(1));
    expect(within(tray).getByRole("heading")).toHaveTextContent(/^Uploading to /);
    expect(within(tray).getByText("/")).toBeInTheDocument();
    const bar = within(tray).getByRole("progressbar", { name: "Overall progress" });
    expect(bar).toHaveAttribute("aria-valuenow", "0");
    expect(bar).toHaveAttribute("aria-valuetext", "0 %, 0 of 1 files");

    // Another page of the same server: no question, the upload keeps running.
    await act(() => router.navigate({ to: "/servers/$serverId", params: { serverId: SERVER_ID } }));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(router.state.location.pathname).toBe(`/servers/${SERVER_ID}`);
    // The queue's own connection carries the upload after the files page closed.
    await act(async () => release.shift()?.(true));

    const after = await screen.findByRole("region", { name: "Uploads" });
    await waitFor(() =>
      expect(within(after).getByRole("heading")).toHaveTextContent("Upload complete: 1 file"),
    );
    expect(within(after).getByText("Uploaded")).toBeInTheDocument();
    expect(within(after).getByRole("progressbar")).toHaveAttribute("aria-valuenow", "100");
    expect(screen.getByText("Uploads finished: 1 of 1 files uploaded.")).toHaveAttribute(
      "role",
      "status",
    );
    expect(within(after).getByRole("link", { name: "Show" })).toHaveAttribute(
      "href",
      `${FILES_URL}?path=.`,
    );

    // Closing acknowledges the run: the tray disappears.
    fireEvent.click(within(after).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("region", { name: "Uploads" })).not.toBeInTheDocument();
    expect(getUploadSnapshot().items).toEqual([]);
  });

  // Task: TASK-0444 AC-02
  it("asks before leaving the server: Stay keeps the page, Keep uploading is remembered", async () => {
    const { container, router } = await openFiles();
    const release = holdPuts();
    upload(container, ["world.zip"]);
    await waitFor(() => expect(release).toHaveLength(1));

    act(() => void router.navigate({ to: "/servers" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(/^Uploads to .+ are still running/);
    await waitFor(() =>
      expect(within(dialog).getByRole("button", { name: "Stay here" })).toHaveFocus(),
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Stay here" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(router.state.location.pathname).toBe(FILES_URL);

    act(() => void router.navigate({ to: "/servers" }));
    fireEvent.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Keep uploading",
      }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(getUploadSnapshot().items.map((item) => item.status)).toEqual(["uploading"]);
    // The answer holds for this batch: the next page does not ask again.
    await act(() => router.navigate({ to: "/account" }));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    await act(async () => release.shift()?.(true));
    await waitFor(() =>
      expect(getUploadSnapshot().items.map((item) => item.status)).toEqual(["done"]),
    );
  });

  // Task: TASK-0444 AC-02
  it("Cancel uploads on leaving the server cancels the batch and leaves", async () => {
    const { container, router } = await openFiles();
    const release = holdPuts();
    upload(container, ["a.txt", "b.txt", "c.txt"]);
    await waitFor(() => expect(release).toHaveLength(2));

    act(() => void router.navigate({ to: "/servers" }));
    fireEvent.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Cancel uploads",
      }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(getUploadSnapshot().items.map((item) => item.status)).toEqual([
      "canceled",
      "canceled",
      "canceled",
    ]);
    for (const next of release) next(true);
  });

  // Task: TASK-0444 AC-01
  it("shows a failed file with Retry, which uploads it again", async () => {
    const { container } = await openFiles();
    const release = holdPuts();
    upload(container, ["server.properties"]);
    const tray = await screen.findByRole("region", { name: "Uploads" });
    await waitFor(() => expect(release).toHaveLength(1));
    await act(async () => release.shift()?.(false));
    expect(await within(tray).findByText("Connection interrupted")).toBeInTheDocument();
    expect(within(tray).getByRole("heading")).toHaveTextContent("1 of 1 uploads failed");

    fireEvent.click(
      within(tray).getByRole("button", { name: "Retry the upload of server.properties" }),
    );
    await waitFor(() => expect(release).toHaveLength(1));
    await act(async () => release.shift()?.(true));
    await waitFor(() =>
      expect(within(tray).getByRole("heading")).toHaveTextContent("Upload complete: 1 file"),
    );
  });

  // Task: TASK-0444 AC-01
  it("folds into one line and cancels all uploads only after asking", async () => {
    const { container } = await openFiles();
    const release = holdPuts();
    upload(container, ["a.txt", "b.txt", "c.txt"]);
    const tray = await screen.findByRole("region", { name: "Uploads" });
    await waitFor(() => expect(release).toHaveLength(2));

    const toggle = within(tray).getByRole("button", { name: "Collapse the list" });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(toggle);
    expect(within(tray).getByRole("button", { name: "Expand the list" })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
    expect(within(tray).getByRole("heading")).toHaveTextContent("Uploading · 0 %");
    expect(within(tray).queryByRole("listitem")).not.toBeInTheDocument();

    fireEvent.click(within(tray).getByRole("button", { name: "Cancel all uploads" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Cancel the running uploads?");
    expect(dialog).toHaveTextContent("3 files are not uploaded.");
    expect(within(dialog).getByRole("button", { name: "Keep uploading" })).toBeVisible();
    expect(within(dialog).queryByRole("button", { name: "Cancel" })).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel uploads" }));
    await waitFor(() =>
      expect(within(tray).getByRole("heading")).toHaveTextContent("Uploads canceled"),
    );
    expect(getUploadSnapshot().items.every((item) => item.status === "canceled")).toBe(true);
    for (const next of release) next(true);
  });

  // Task: TASK-0444 AC-02
  it("warns before a reload while uploads run, and ends them when the signed-in area closes", async () => {
    const { container, unmount } = await openFiles();
    const release = holdPuts();
    upload(container, ["world.zip"]);
    await waitFor(() => expect(release).toHaveLength(1));
    const running = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(running);
    expect(running.defaultPrevented).toBe(true);

    unmount();
    // TASK-0458: the reset waits one task (React Strict Mode remounts).
    await waitFor(() => expect(getUploadSnapshot().items).toEqual([]));
    const idle = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(idle);
    expect(idle.defaultPrevented).toBe(false);
    release.shift()?.(true);
  });
});

describe("estimateSecondsLeft", () => {
  const item = (patch: Partial<UploadItem>): UploadItem => ({
    id: 1,
    batch: 1,
    serverId: "srv",
    dir: ".",
    path: "a",
    label: "a",
    size: 1000,
    loaded: 0,
    status: "uploading",
    mode: "create",
    canReplace: true,
    ...patch,
  });

  // Task: TASK-0444 AC-01
  it("uses the run's average rate and waits for two seconds of data", () => {
    const items = [item({ loaded: 400 }), item({ id: 2, loaded: 0, status: "queued" })];
    expect(estimateSecondsLeft({ items, startedAt: 0, baseLoaded: 0 }, 1000)).toBeUndefined();
    // 400 bytes in 4 s = 100 B/s; 600 + 1000 bytes left = 16 s.
    expect(estimateSecondsLeft({ items, startedAt: 0, baseLoaded: 0 }, 4000)).toBe(16);
    expect(
      estimateSecondsLeft({ items, startedAt: undefined, baseLoaded: 0 }, 4000),
    ).toBeUndefined();
  });
});
