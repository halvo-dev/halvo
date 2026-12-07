// TASK-0458 (review 0458 S2): in development React's Strict Mode unmounts and
// remounts every new component once. The first upload mounts the lazy tray;
// that remount must not end the queue it was mounted for.
import { I18nProvider } from "@lingui/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRouter, RouterProvider } from "@tanstack/react-router";
import { fireEvent, render, screen } from "@testing-library/react";
import { StrictMode } from "react";
import { afterEach, expect, it } from "vitest";
import { getUploadSnapshot, resetUploads } from "@/features/files/upload-store";
import { activateLocale, i18n } from "@/lib/i18n";
import { onDaemonPut } from "@/mocks/daemon-http";
import { routeTree } from "@/routeTree.gen";
import { signIn } from "@/test/app";
import { FILES_URL, serveFiles } from "@/test/files";
import { server } from "@/test/msw";

afterEach(() => resetUploads());

it("keeps the first upload under Strict Mode and shows the tray", async () => {
  signIn();
  serveFiles();
  // The upload stays open: the test looks at the queue while it runs.
  server.use(
    onDaemonPut("/api/servers/{server_id}/fs/content", () => new Promise<never>(() => undefined)),
  );
  activateLocale("en");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createRouter({
    routeTree,
    context: { queryClient },
    history: createMemoryHistory({ initialEntries: [`${FILES_URL}?path=.`] }),
  });
  const { container, unmount } = render(
    <StrictMode>
      <I18nProvider i18n={i18n}>
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </I18nProvider>
    </StrictMode>,
  );
  await screen.findByRole("table");
  const input = container.querySelector<HTMLInputElement>(
    "input[type=file]:not([webkitdirectory])",
  );
  if (input === null) throw new Error("no file input");
  fireEvent.change(input, { target: { files: [new File(["world"], "world.zip")] } });

  await screen.findByRole("region", { name: "Uploads" });
  // Past the task in which a Strict Mode remount would have ended the queue.
  await new Promise((resolve) => setTimeout(resolve, 50));
  expect(getUploadSnapshot().items.map((item) => item.label)).toEqual(["world.zip"]);
  expect(screen.getByRole("region", { name: "Uploads" })).toBeInTheDocument();
  unmount();
});
