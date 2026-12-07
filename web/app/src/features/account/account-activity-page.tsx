import { Trans, useLingui } from "@lingui/react/macro";
import { PageHeader } from "@/components/layout/page-header";
import { AccountNav } from "@/features/account/account-nav";
import { ActivityFeed } from "@/features/activity/activity-feed";
import { api, unwrap } from "@/lib/api";
import { useCurrentUser } from "@/lib/session";

export const ACCOUNT_ACTIVITY_PAGE_SIZE = 50;
export const accountActivityQueryKey = ["account", "activity"] as const;

/**
 * `/account/activity` (SPEC-0008 D4, P-UI-14, P-AUTH-12): the signed-in user's
 * own account and sign-in events and what they did, with their own IPs, as a
 * timeline (TASK-0286, P-01).
 */
export function AccountActivityPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  return (
    <>
      <PageHeader title={t`Account activity`} meta={user?.username} tabs={<AccountNav />} />
      <div className="flex min-w-0 flex-col gap-4">
        <p className="max-w-prose text-sm text-muted-foreground">
          <Trans>
            Sign-ins, password changes and what you did in the panel, newest first. Only you and
            admins see this list.
          </Trans>
        </p>
        <ActivityFeed
          queryKey={accountActivityQueryKey}
          fetchPage={(cursor) =>
            unwrap(
              api.GET("/api/client/account/activity", {
                params: {
                  query: {
                    limit: ACCOUNT_ACTIVITY_PAGE_SIZE,
                    ...(cursor !== undefined ? { cursor } : {}),
                  },
                },
              }),
            )
          }
          label={t`Account activity`}
          loadingText={t`Loading account activity…`}
          errorTitle={t`The account activity could not be loaded`}
          empty={<Trans>No activity recorded yet</Trans>}
          emptyDescription={<Trans>Sign-ins and changes to your account appear here.</Trans>}
        />
      </div>
    </>
  );
}
