// The SPA's view of the login state machine (SPEC-0009 D1, D38, D63): the
// state probe, where each state continues, and the texts of the step errors.
import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { queryOptions } from "@tanstack/react-query";
import { PasskeyCeremonyError, type PasskeyFailure } from "@/features/auth/webauthn";
import { ApiError, type AuthState, api, isApiError, type LoginResult, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";

export type AuthProbe = AuthState | { state: "none" };

export const authStateQueryKey = ["auth-state"] as const;

/**
 * `GET /api/client/auth/state`. Without a session the panel answers 401 with
 * `{state: none}` (no problem body), which is an answer here, not an error.
 * Never cached for long: the sudo and pending expiries move.
 */
export const authStateQueryOptions = queryOptions({
  queryKey: authStateQueryKey,
  queryFn: async (): Promise<AuthProbe> => {
    try {
      return await unwrap(api.GET("/api/client/auth/state"));
    } catch (error) {
      if (isApiError(error) && error.status === 401) return { state: "none" };
      throw error;
    }
  },
  staleTime: 0,
  retry: false,
});

/** Where a sign-in result continues: the app, the second step or the setup. */
export type LoginStep = "done" | "mfa" | "setup";

export function stepOf(result: Pick<LoginResult, "state">): LoginStep {
  switch (result.state) {
    case "authenticated":
      return "done";
    case "mfa_setup_required":
      return "setup";
    // `mfa_required` is the pre-SPEC-0009 name of `mfa_pending`.
    case "mfa_pending":
    case "mfa_required":
      return "mfa";
  }
}

export const STEP_PATH = { mfa: "/login/mfa", setup: "/login/setup" } as const;

/** The text of a failed second-step, setup or sudo request. */
export function stepFailureText(i18n: I18n, error: unknown): string {
  if (error instanceof PasskeyCeremonyError) return passkeyFailureText(i18n, error.reason);
  if (error instanceof ApiError) {
    if (error.code === "mfa_locked" && error.retryAfterSeconds !== undefined) {
      const wait = formatWait(error.retryAfterSeconds, i18n.locale);
      return i18n._(msg`Too many wrong codes. Try again in ${wait}.`);
    }
    if (error.code === "invalid_credentials") {
      return i18n._(msg`This passkey or password is not known for an account here.`);
    }
  }
  return failureText(
    i18n,
    error,
    i18n._(msg`The request failed. Check your connection and try again.`),
  );
}

export function passkeyFailureText(i18n: I18n, reason: PasskeyFailure): string {
  switch (reason) {
    case "cancelled":
      return i18n._(msg`No passkey was used. The dialog was closed or timed out.`);
    case "exists":
      return i18n._(msg`This device already holds a passkey for your account.`);
    case "unavailable":
      return i18n._(msg`Passkeys are not available in this browser or at this address.`);
    case "failed":
      return i18n._(msg`The passkey could not be used. Try again or choose another method.`);
  }
}

/** A pending session ended (D38: at most 10 minutes) or was replaced: sign in again. */
export function isExpiredStep(error: unknown): boolean {
  return isApiError(error) && error.status === 401;
}
