// TASK-0458: the shell loads the upload tray only on a server's files page or
// once the queue has an item.
import { act, render } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const loads = vi.hoisted(() => ({ count: 0 }));
const location = vi.hoisted(() => ({ pathname: "/servers/srv_1/console" }));

vi.mock("@tanstack/react-router", () => ({
  useRouterState: <T,>({ select }: { select: (state: { location: { pathname: string } }) => T }) =>
    select({ location }),
}));

/** Fresh modules per case: the loader and the session are module state. */
async function load() {
  vi.resetModules();
  // The tray's chunk never arrives: the test sees the state while it loads.
  vi.doMock("@/components/upload-tray/upload-tray", () => {
    loads.count += 1;
    return new Promise<never>(() => undefined);
  });
  const { LazyUploadTray } = await import("@/components/upload-tray/lazy-upload-tray");
  const { publishUploads } = await import("@/features/files/upload-session");
  return { LazyUploadTray, publishUploads };
}

beforeEach(() => {
  loads.count = 0;
  location.pathname = "/servers/srv_1/console";
});

describe("LazyUploadTray", () => {
  it("renders nothing and loads no tray before the first upload", async () => {
    const { LazyUploadTray } = await load();
    const { container } = render(<LazyUploadTray />);
    await act(async () => undefined);
    expect(container).toBeEmptyDOMElement();
    expect(loads.count).toBe(0);
  });

  it("fetches the tray on a server's files page before the first upload", async () => {
    location.pathname = "/servers/srv_1/files";
    const { LazyUploadTray } = await load();
    const { container } = render(<LazyUploadTray />);
    await act(async () => undefined);
    expect(loads.count).toBe(1);
    expect(container).toBeEmptyDOMElement();
  });

  it("starts loading the tray with the first upload", async () => {
    const { LazyUploadTray, publishUploads } = await load();
    render(<LazyUploadTray />);
    await act(async () => {
      publishUploads([{ batch: 1, serverId: "srv_1", status: "queued" }]);
    });
    expect(loads.count).toBe(1);
  });
});
