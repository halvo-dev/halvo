import type { QueryClient } from "@tanstack/react-query";
import { createRootRouteWithContext, Outlet, useRouter } from "@tanstack/react-router";
import { useEffect } from "react";
import { ErrorPage } from "@/components/layout/error-page";
import { MaintenanceNotice } from "@/components/layout/maintenance-notice";
import { NotFoundPage } from "@/components/layout/not-found-page";
import { focusHeadingOnNavigation } from "@/lib/focus";

export interface RouterContext {
  queryClient: QueryClient;
}

function RootComponent() {
  const router = useRouter();
  useEffect(() => focusHeadingOnNavigation(router), [router]);
  return (
    <>
      {/* SPEC-0012 D13: the maintenance notice of every page (TASK-0118). */}
      <MaintenanceNotice />
      <Outlet />
    </>
  );
}

export const Route = createRootRouteWithContext<RouterContext>()({
  component: RootComponent,
  notFoundComponent: NotFoundPage,
  errorComponent: ErrorPage,
});
