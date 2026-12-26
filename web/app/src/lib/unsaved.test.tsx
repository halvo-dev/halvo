// The one leave guard of every form (lib/unsaved.ts): what asks, what does not.
import { I18nProvider } from "@lingui/react";
import {
  createBrowserHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { activateLocale, i18n } from "@/lib/i18n";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

const ROOT = "/admin/nodes/a";

type GuardOptions = Parameters<typeof useUnsavedChangesGuard>[1];
let guard: { dirty: boolean; options: GuardOptions } = { dirty: false, options: undefined };

function Page() {
  useUnsavedChangesGuard(guard.dirty, guard.options);
  return <p>page</p>;
}

/** A page with the guard on a browser history (a memory history has no reload prompt). */
async function open(options: GuardOptions, dirty = true) {
  activateLocale("en");
  window.history.replaceState(null, "", ROOT);
  guard = { dirty, options };
  const router = createRouter({
    routeTree: createRootRoute({ component: Page, notFoundComponent: () => null }),
    history: createBrowserHistory(),
  });
  render(
    <I18nProvider i18n={i18n}>
      <RouterProvider router={router} />
    </I18nProvider>,
  );
  await screen.findByText("page");
  const go = (href: string) =>
    act(async () => {
      // A refused navigation stays where it was; the promise tells nothing about it.
      void router.navigate({ href });
      await Promise.resolve();
    });
  return { router, go };
}

/** Whether the browser would ask before a reload or before the tab closes. */
function reloadAsks(): boolean {
  const event = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(event);
  return event.defaultPrevented;
}

afterEach(() => {
  vi.restoreAllMocks();
  window.history.replaceState(null, "", "/");
});

describe("useUnsavedChangesGuard with keepWithin", () => {
  it.each([
    ["the page itself with another tab", `${ROOT}?tab=settings`],
    ["a path below it", `${ROOT}/allocations`],
  ])("does not ask for %s", async (_name, href) => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    const { router, go } = await open({ keepWithin: ROOT });
    await go(href);
    await vi.waitFor(() => expect(router.state.location.href).toBe(href));
    expect(confirm).not.toHaveBeenCalled();
  });

  it.each([
    ["a neighbour whose name starts the same", "/admin/nodes/ab"],
    ["the list above it", "/admin/nodes"],
    ["another page", "/servers"],
  ])("asks for %s and stays when refused", async (_name, href) => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    const { router, go } = await open({ keepWithin: ROOT });
    await go(href);
    await vi.waitFor(() =>
      expect(confirm).toHaveBeenCalledExactlyOnceWith("Discard your unsaved changes?"),
    );
    expect(router.state.location.pathname).toBe(ROOT);
  });

  it("still warns before a reload or a closed tab, and only with unsaved input", async () => {
    await open({ keepWithin: ROOT });
    expect(reloadAsks()).toBe(true);
  });

  it("does not warn without unsaved input", async () => {
    await open({ keepWithin: ROOT }, false);
    expect(reloadAsks()).toBe(false);
  });
});
