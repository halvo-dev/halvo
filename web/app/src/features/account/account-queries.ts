// The account reads of SPEC-0009 (§ Access matrix "Account reads"). None of
// them ever holds a secret: keys, codes and TOTP secrets come only in the
// one-time responses of the mutations and stay in component state (T-B07).
import { queryOptions } from "@tanstack/react-query";
import { api, unwrap } from "@/lib/api";

export const accountQueryKey = ["account"] as const;

export const accountQueryOptions = queryOptions({
  queryKey: accountQueryKey,
  queryFn: () => unwrap(api.GET("/api/client/account")),
  staleTime: 30_000,
});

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
