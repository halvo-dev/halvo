import { I18nProvider } from "@lingui/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRouter, RouterProvider } from "@tanstack/react-router";
import { render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { WritingDirection } from "@/components/writing-direction";
import { installServerAccessRefresh } from "@/features/servers/server-access-refresh";
import { type AdminGrants, installAdminGrantsRefresh } from "@/lib/admin-grants";
import type { User } from "@/lib/api";
import { installUnauthorizedRedirect } from "@/lib/auth-redirect";
import { activateLocale, i18n, type Locale } from "@/lib/i18n";
import { installMaintenanceRetry } from "@/lib/maintenance";
import { keepFailures } from "@/lib/query-client";
import { makeSession, makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { routeTree } from "@/routeTree.gen";
import { server } from "@/test/msw";

/**
 * Serves `GET /api/client/auth/session` for `user` (a root admin by default)
 * and its admin grants (SPEC-0010 D53): root for a root admin, else `grants`.
 */
export function signIn(user: User = makeUser(), grants: AdminGrants["grants"] = []): User {
  server.use(
    onGet("/api/client/auth/session", () => json(makeSession(user))),
    onGet("/api/client/account/admin-grants", () =>
      json({ root: user.root_admin, grants: user.root_admin ? [] : grants, auth_version: 1 }),
    ),
  );
  return user;
}

/** Renders the real route tree at `path`, wired like main.tsx. */
export function renderApp(path: string, { locale = "en" }: { locale?: Locale } = {}) {
  activateLocale(locale);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  keepFailures(queryClient);
  const router = createRouter({
    routeTree,
    context: { queryClient },
    defaultPreloadStaleTime: 0,
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  installUnauthorizedRedirect(router, queryClient);
  installServerAccessRefresh(queryClient);
  installAdminGrantsRefresh(queryClient);
  installMaintenanceRetry(queryClient);
  const user = userEvent.setup();
  const result = render(
    <I18nProvider i18n={i18n}>
      <QueryClientProvider client={queryClient}>
        <WritingDirection>
          <RouterProvider router={router} />
        </WritingDirection>
      </QueryClientProvider>
    </I18nProvider>,
  );
  return { ...result, router, queryClient, user };
}

/** Every value in the query cache, serialized (to prove secrets never enter it). */
export function serializedQueryCache(queryClient: QueryClient): string {
  return JSON.stringify([
    ...queryClient
      .getQueryCache()
      .getAll()
      .map((query) => query.state.data),
    ...queryClient
      .getMutationCache()
      .getAll()
      .map((mutation) => mutation.state),
  ]);
}
