// Application startup is separate from main so the locale downloads alongside React.
import { I18nProvider } from "@lingui/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createRouter, RouterProvider } from "@tanstack/react-router";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { WritingDirection } from "@/components/writing-direction";
import { installServerAccessRefresh } from "@/features/servers/server-access-refresh";
import { installAdminGrantsRefresh } from "@/lib/admin-grants";
import { installUnauthorizedRedirect } from "@/lib/auth-redirect";
import { activateLocale, i18n, type Locale, preloadSignedInTexts } from "@/lib/i18n";
import { installMaintenanceRetry } from "@/lib/maintenance";
import { installNodeOriginWatch } from "@/lib/node-trust";
import { createQueryClient } from "@/lib/query-client";
import { routeTree } from "@/routeTree.gen";

const queryClient = createQueryClient();
const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: "intent",
  // Route loaders only start queries (WEB-06); React Query decides freshness,
  // so the router does not cache a preload on its own.
  defaultPreloadStaleTime: 0,
  scrollRestoration: true,
});
// Task: TASK-0437 AC-03
// Download the sign-in UI alongside the language catalog, rather than only
// after locale activation and the first RouterProvider render. Loading code
// alone runs no route loaders, auth requests or redirects (including mocks).
if (/^\/login\/?$/.test(window.location.pathname)) {
  void router.loadRouteChunk(router.routesById["/login/"])?.catch(() => undefined);
}
installUnauthorizedRedirect(router, queryClient);
installServerAccessRefresh(queryClient);
installAdminGrantsRefresh(queryClient);
installMaintenanceRetry(queryClient);
installNodeOriginWatch();

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}

const rootElement = document.getElementById("root");
if (rootElement === null) throw new Error("Missing #root element in index.html");
const root = rootElement;

/**
 * Activates the first language; if its catalog cannot be loaded, English, so
 * the app still renders (a later account language retries its own load).
 */
async function activateInitialLocale(locale: Locale): Promise<void> {
  try {
    await activateLocale(locale);
  } catch (error) {
    if (locale === "en") throw error;
    console.error("Catalog could not be loaded, falling back to English", error);
    await activateLocale("en");
  }
}

/**
 * TASK-0690: the texts of the signed-in pages follow in the background once the
 * page has loaded and the browser is idle, so the sign-in does not wait for
 * them; again after a change of the language. Those pages start the load
 * themselves (`_app`).
 */
function preloadTextsWhenIdle(): void {
  const later = () => {
    // Safari has no requestIdleCallback.
    if (typeof window.requestIdleCallback === "function") {
      window.requestIdleCallback(preloadSignedInTexts, { timeout: 2000 });
    } else window.setTimeout(preloadSignedInTexts, 200);
  };
  const begin = () => {
    later();
    i18n.on("change", later);
  };
  if (document.readyState === "complete") begin();
  else window.addEventListener("load", begin, { once: true });
}

export async function start(initialLocale: Locale) {
  // MOCK BUILDS ONLY (`vite build --mode mock`, used by the e2e suite): the
  // panel and the daemon console are replaced by MSW. In every other mode this
  // branch is a constant `false` and the mock code is not in the bundle.
  if (import.meta.env.MODE === "mock") {
    const { startMockPanel } = await import("@/mocks/browser");
    await startMockPanel();
    // SPEC-0013 D18: the test-only pseudo-locale en-XA of the layout run.
    const { installPseudoLocale } = await import("@/mocks/pseudo-locale");
    installPseudoLocale();
  }
  await activateInitialLocale(initialLocale);
  createRoot(root).render(
    <StrictMode>
      <I18nProvider i18n={i18n}>
        <QueryClientProvider client={queryClient}>
          <WritingDirection>
            <RouterProvider router={router} />
          </WritingDirection>
        </QueryClientProvider>
      </I18nProvider>
    </StrictMode>,
  );
  preloadTextsWhenIdle();
}
