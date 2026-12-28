// The account reads of SPEC-0009 (§ Access matrix "Account reads"). None of
// them ever holds a secret: keys, codes and TOTP secrets come only in the
// one-time responses of the mutations and stay in component state (T-B07).
import { type QueryClient, queryOptions } from "@tanstack/react-query";
import { type Account, api, unwrap } from "@/lib/api";

export const accountQueryKey = ["account"] as const;

export const accountQueryOptions = queryOptions({
  queryKey: accountQueryKey,
  queryFn: () => unwrap(api.GET("/api/client/account")),
  staleTime: 30_000,
});

/**
 * Puts what one form saved into the cached account. Only its own fields: the
 * answer may be older than what another form of the page saved meanwhile.
 */
export async function storeSaved(queryClient: QueryClient, saved: Partial<Account>) {
  const query = { queryKey: accountQueryKey, exact: true };
  const reading = queryClient.isFetching(query) > 0;
  // An answer from before the save must not undo it here.
  await queryClient.cancelQueries(query);
  queryClient.setQueryData<Account>(accountQueryKey, (current) =>
    current === undefined ? current : { ...current, ...saved },
  );
  // The cancelled read may have carried another change: ask again.
  if (reading) void queryClient.invalidateQueries(query);
}

export const mfaStatusQueryOptions = queryOptions({
  queryKey: [...accountQueryKey, "mfa"] as const,
  queryFn: () => unwrap(api.GET("/api/client/account/mfa")),
  staleTime: 30_000,
});

export const passkeysQueryOptions = queryOptions({
  queryKey: [...accountQueryKey, "passkeys"] as const,
  queryFn: () => unwrap(api.GET("/api/client/account/passkeys")),
  staleTime: 30_000,
});

export const identitiesQueryOptions = queryOptions({
  queryKey: [...accountQueryKey, "identities"] as const,
  queryFn: () => unwrap(api.GET("/api/client/account/identities")),
  staleTime: 30_000,
});

export const oauthProvidersQueryOptions = queryOptions({
  queryKey: ["oauth-providers"] as const,
  queryFn: () => unwrap(api.GET("/api/client/auth/oauth/providers")),
  staleTime: 60_000,
  retry: false,
});

export const sshKeysQueryOptions = queryOptions({
  queryKey: [...accountQueryKey, "ssh-keys"] as const,
  queryFn: () => unwrap(api.GET("/api/client/account/ssh-keys")),
  staleTime: 30_000,
});
