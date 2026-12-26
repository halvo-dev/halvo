import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { expect, it } from "vitest";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { eggKeys } from "@/features/eggs/egg-queries";
import { useRefreshPictures } from "@/features/icons/use-refresh-pictures";
import { serverKeys } from "@/features/servers/server-queries";

// Task: TASK-0571
it("loads every list again that shows a picture", async () => {
  const client = new QueryClient();
  const lists = [eggKeys.all, serverKeys.all, adminKeys.allServers];
  for (const key of lists) client.setQueryData([...key, "list"], []);
  const { result } = renderHook(() => useRefreshPictures(), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  await result.current();
  for (const key of lists) {
    expect(client.getQueryState([...key, "list"])?.isInvalidated).toBe(true);
  }
});
