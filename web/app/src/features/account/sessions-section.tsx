// Sessions overview (SPEC-0009 D11, D41, D72; AC-15): device, IP, times,
// "remember me", the current session; ending one or all others needs sudo and
// bumps the account's auth version, so the confirmation says what else ends.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { LogOutIcon } from "lucide-react";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { LoadMoreButton } from "@/components/ui/load-more";
import {
  Badge,
  changeFailureText,
  QueryFrame,
  SectionCard,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import { useSudo } from "@/features/auth/sudo";
import { type AccountSession, api, type Schemas, unwrap } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

const sessionsQueryKey = ["account", "sessions"] as const;

type Revoke = { kind: "one"; session: AccountSession } | { kind: "others" } | undefined;

export function SessionsSection() {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const sessions = useInfiniteQuery({
    queryKey: sessionsQueryKey,
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/client/account/sessions", {
          params: { query: pageParam === null ? {} : { cursor: pageParam } },
        }),
      ),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.next_cursor,
  });
  const [revoke, setRevoke] = useState<Revoke>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  const methodLabel = useMethodLabel();

  async function ask(target: Exclude<Revoke, undefined>) {
    setFailure(undefined);
    setNotice(undefined);
    try {
      if (await sudo.ensure()) setRevoke(target);
    } catch (error) {
      setFailure(changeFailureText(i18n, error));
    }
  }

  const all = sessions.data?.pages.flatMap((page) => page.data) ?? [];
  const others = all.filter((session) => !session.current).length;

  return (
    <SectionCard
      title={t`Sessions`}
      description={<Trans>Where your account is signed in right now.</Trans>}
      action={
        others > 0 && (
          <Button size="wrap" variant="outline" onClick={() => void ask({ kind: "others" })}>
            <LogOutIcon aria-hidden="true" />
            <Trans>Sign out all other sessions</Trans>
          </Button>
        )
      }
    >
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {notice ?? ""}
      </p>
      <QueryFrame
        query={sessions}
        loadingLabel={t`Loading your sessions…`}
        errorTitle={t`Your sessions could not be loaded`}
      >
        {() => (
          <div className="flex min-w-0 flex-col gap-3">
            <ul aria-label={t`Sessions`} className="flex min-w-0 flex-col divide-y">
              {all.map((session) => (
                <li
                  key={session.id}
                  className="flex min-w-0 flex-wrap items-start justify-between gap-3 py-3"
                >
                  <div className="flex min-w-0 flex-col gap-1">
                    <p className="flex min-w-0 flex-wrap items-center gap-2 font-medium">
                      <span className="min-w-0 break-words">{session.device_label}</span>
                      {session.current && <Badge tone="success">{t`This session`}</Badge>}
                      {session.remember && <Badge>{t`Stays signed in`}</Badge>}
                    </p>
                    <p className="text-sm break-words text-muted-foreground">
                      {session.ip !== null && (
                        <>
                          <span translate="no" className="break-all">
                            {session.ip}
                          </span>
                          {" · "}
                        </>
                      )}
                      {t`Signed in ${formatDateTime(session.created_at, i18n.locale)} with ${methodLabel(session.auth_method)}`}
                      {" · "}
                      {t`Last active ${formatDateTime(session.last_seen_at, i18n.locale)}`}
                    </p>
                  </div>
                  {!session.current && (
                    <Button
                      variant="outline"
                      aria-label={t`Sign out session ${session.device_label}`}
                      onClick={() => void ask({ kind: "one", session })}
                    >
                      <LogOutIcon aria-hidden="true" />
                      <Trans>Sign out</Trans>
                    </Button>
                  )}
                </li>
              ))}
            </ul>
            {sessions.hasNextPage && (
              <LoadMoreButton pending={sessions.isFetchingNextPage} onLoad={sessions.fetchNextPage}>
                <Trans>Load more sessions</Trans>
              </LoadMoreButton>
            )}
          </div>
        )}
      </QueryFrame>
      <SudoConfirmDialog
        open={revoke !== undefined}
        onOpenChange={(open) => {
          if (!open) setRevoke(undefined);
        }}
        title={
          revoke?.kind === "one"
            ? t`Sign out the session “${revoke.session.device_label}”?`
            : t`Sign out all other sessions?`
        }
        description={
          <Trans>
            For your security every other session of your account must sign in again, and running
            consoles, file transfers and SFTP connections end. This session stays signed in.
          </Trans>
        }
        confirmLabel={t`Sign out`}
        pendingLabel={t`Signing out…`}
        onConfirm={async () => {
          if (revoke === undefined) return;
          if (revoke.kind === "one") {
            await unwrap(
              api.DELETE("/api/client/account/sessions/{session_id}", {
                params: { path: { session_id: revoke.session.id } },
              }),
            );
            setNotice(t`The session was signed out.`);
          } else {
            const result = await unwrap(api.POST("/api/client/account/sessions/revoke-others"));
            setNotice(revokedText(result));
          }
          await queryClient.invalidateQueries({ queryKey: sessionsQueryKey });
        }}
      />
    </SectionCard>
  );

  function revokedText(result: Schemas["SessionsRevoked"]): string {
    const count = result.revoked;
    return count === 1 ? t`1 session was signed out.` : t`${count} sessions were signed out.`;
  }
}

function useMethodLabel() {
  const { t } = useLingui();
  return (method: AccountSession["auth_method"]): string => {
    switch (method) {
      case "password":
        return t`password`;
      case "passkey":
        return t`passkey`;
      case "oidc":
        return t`an external account`;
      case "discord":
        return "Discord";
      case "github":
        return "GitHub";
      case "steam":
        return "Steam";
      case "recovery":
        return t`a recovery link`;
    }
  };
}
