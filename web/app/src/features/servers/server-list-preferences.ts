// TASK-0587 (F2-UI-03): the two account preferences the server list honours.
// `dashboard_layout` picks the table (absent or "table": today's view) or the
// cards ("grid"); `servers_per_page` is the page size of the list (absent: the
// default page size). Both are read defensively like the other display
// preferences (applied-preferences.ts): a value from an older or newer panel
// falls back to the default. The layout toggle saves through the account's
// own PATCH and writes the answer into the account query, like the
// preferences page.
import { useLingui } from "@lingui/react/macro";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import { announceAccountChange, clampToRange } from "@/features/account/applied-preferences";
import { SERVER_PAGE_SIZE } from "@/features/servers/server-queries";
import { type Account, api, unwrap } from "@/lib/api";

export type ServerListLayout = "table" | "grid";

/** The contract's `servers_per_page` range (AccountPreferences). */
export const SERVERS_PER_PAGE_LIMITS = { min: 1, max: 100 } as const;

function preference(preferences: unknown, key: string): unknown {
  if (typeof preferences !== "object" || preferences === null) return undefined;
  return Object.hasOwn(preferences, key)
    ? (preferences as Record<string, unknown>)[key]
    : undefined;
}

/** "grid" shows the cards; anything else (absent, "table", unknown) the table. */
export function serverListLayoutOf(preferences: unknown): ServerListLayout {
  return preference(preferences, "dashboard_layout") === "grid" ? "grid" : "table";
}

/** The page size: `servers_per_page` clamped to 1–100, else the default. */
export function serversPerPageOf(preferences: unknown): number {
  return clampToRange(
    preference(preferences, "servers_per_page"),
    SERVERS_PER_PAGE_LIMITS,
    SERVER_PAGE_SIZE,
  );
}

export interface ServerListPreferences {
  /** False until the account is read (or failed): the list waits so it asks once. */
  ready: boolean;
  layout: ServerListLayout;
  pageSize: number;
  setLayout: (layout: ServerListLayout) => void;
  /** Why the last layout change was not saved; cleared by the next change. */
  error: string | undefined;
}

export function useServerListPreferences(): ServerListPreferences {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const account = useQuery(accountQueryOptions);
  const save = useMutation({
    mutationFn: (layout: ServerListLayout) =>
      unwrap(
        api.PATCH("/api/client/account", { body: { preferences: { dashboard_layout: layout } } }),
      ),
    // The view switches at once; a failed save puts the previous view back.
    onMutate: (layout) => {
      const previous = queryClient.getQueryData<Account>(accountQueryKey);
      if (previous !== undefined) {
        queryClient.setQueryData<Account>(accountQueryKey, {
          ...previous,
          preferences: { ...previous.preferences, dashboard_layout: layout },
        });
      }
      return { previous };
    },
    onError: (_error, _layout, context) => {
      if (context?.previous !== undefined) {
        queryClient.setQueryData(accountQueryKey, context.previous);
      }
    },
    onSuccess: (updated) => {
      queryClient.setQueryData(accountQueryKey, updated);
      announceAccountChange();
    },
  });
  const preferences = account.data?.preferences;
  return {
    ready: !account.isPending,
    layout: serverListLayoutOf(preferences),
    pageSize: serversPerPageOf(preferences),
    setLayout: (layout) => {
      if (layout === serverListLayoutOf(preferences) && !save.isError) return;
      save.mutate(layout);
    },
    error: save.isError
      ? t`The layout could not be saved. Check your connection and choose it again.`
      : undefined,
  };
}
