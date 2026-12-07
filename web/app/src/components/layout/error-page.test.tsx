import { I18nProvider } from "@lingui/react";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ErrorPage } from "@/components/layout/error-page";
import { activateLocale, i18n } from "@/lib/i18n";
import { Route as AppRootRoute } from "@/routes/__root";

const SECRET = "db password=hunter2 at internal/panel/auth.go:42";

let shouldThrow = true;

function renderAt(path: "/render" | "/loader") {
  const rootRoute = createRootRoute({ component: Outlet, errorComponent: ErrorPage });
  const renderRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/render",
    component: function ThrowsOnRender() {
      if (shouldThrow) throw new Error(SECRET);
      return <h1>Rendered</h1>;
    },
  });
  const loaderRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/loader",
    loader: () => {
      if (shouldThrow) throw new Error(SECRET);
      return null;
    },
    component: () => <h1>Loaded</h1>,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([renderRoute, loaderRoute]),
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  activateLocale("en");
  return render(
    <I18nProvider i18n={i18n}>
      <RouterProvider router={router} />
    </I18nProvider>,
  );
}

describe("ErrorPage (route error boundary)", () => {
  beforeEach(() => {
    shouldThrow = true;
    // React and the router log caught errors; keep the test output readable.
    vi.spyOn(console, "error").mockImplementation(() => {});
    vi.spyOn(console, "warn").mockImplementation(() => {});
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("is the app's root error component", () => {
    expect(AppRootRoute.options.errorComponent).toBe(ErrorPage);
  });

  for (const [path, recovered] of [
    ["/render", "Rendered"],
    ["/loader", "Loaded"],
  ] as const) {
    it(`catches a ${path.slice(1)} error without showing its details, and retries`, async () => {
      const user = userEvent.setup();
      const { container } = renderAt(path);

      expect(
        await screen.findByRole("heading", { level: 1, name: "Something went wrong" }),
      ).toBeInTheDocument();
      // Redaction: neither the message nor any part of it reaches the DOM.
      expect(container.textContent).not.toContain("hunter2");
      expect(container.textContent).not.toContain("auth.go");
      expect(document.body.innerHTML).not.toContain("hunter2");

      shouldThrow = false;
      await user.click(screen.getByRole("button", { name: "Try again" }));

      expect(await screen.findByRole("heading", { level: 1, name: recovered })).toBeInTheDocument();
      expect(screen.queryByText("Something went wrong")).not.toBeInTheDocument();
    });
  }

  it("keeps showing the error page when the retry fails again", async () => {
    const user = userEvent.setup();
    renderAt("/loader");
    await screen.findByRole("heading", { name: "Something went wrong" });

    await user.click(screen.getByRole("button", { name: "Try again" }));

    expect(
      await screen.findByRole("heading", { name: "Something went wrong" }),
    ).toBeInTheDocument();
    expect(document.body.innerHTML).not.toContain("hunter2");
  });
});
