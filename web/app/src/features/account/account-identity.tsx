// The identity header of `/account` (TASK-0288, page audit P-11): who this
// account is at a glance. Initials (the contract has no avatar or display
// name, D35), the username, the address, the role, the second-factor state
// and the member-since date, all from existing reads (account, MFA status,
// admin grants).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Skeleton } from "@/components/ui/skeleton";
import { accountQueryOptions, mfaStatusQueryOptions } from "@/features/account/account-queries";
import { Badge } from "@/features/account/account-ui";
import { adminGrantsQueryOptions } from "@/lib/admin-grants";
import type { Account } from "@/lib/api";
import { getDisplayTimeZone } from "@/lib/format";

/** Up to two letters from the username's parts ("anna.berg" → "AB"). */
export function accountInitials(username: string): string {
  const parts = username.split(/[._-]+/).filter((part) => part !== "");
  const letters =
    parts.length >= 2 ? `${parts[0]?.[0] ?? ""}${parts[1]?.[0] ?? ""}` : username.slice(0, 2);
  return letters.toUpperCase();
}

export function AccountIdentityHeader() {
  const account = useQuery(accountQueryOptions);
  if (account.data === undefined) {
    // The profile section below shows the loading and error states of the
    // same query; the header only keeps its place meanwhile.
    return account.isPending ? (
      <div aria-hidden="true" className="mb-8 flex items-center gap-4">
        <Skeleton className="size-14 rounded-full" />
        <div className="flex flex-1 flex-col gap-2">
          <Skeleton className="h-5 w-48" />
          <Skeleton className="h-4 w-72 max-w-full" />
        </div>
      </div>
    ) : null;
  }
  return <Identity account={account.data} />;
}

function Identity({ account }: { account: Account }) {
  const { t, i18n } = useLingui();
  const mfa = useQuery(mfaStatusQueryOptions);
  const grants = useQuery(adminGrantsQueryOptions(account.id));
  const since = new Intl.DateTimeFormat(i18n.locale, {
    dateStyle: "long",
    ...(getDisplayTimeZone() !== undefined ? { timeZone: getDisplayTimeZone() } : {}),
  }).format(new Date(account.created_at));
  const role = account.root_admin
    ? t`Root admin`
    : grants.data !== undefined && grants.data.grants.length > 0
      ? t`Admin through a role`
      : t`User`;
  const secured =
    mfa.data === undefined ? undefined : mfa.data.factors.length > 0 || mfa.data.passkeys > 0;
  return (
    <section
      aria-label={t`Your account`}
      className="mb-8 flex min-w-0 flex-wrap items-center gap-x-5 gap-y-4"
      data-account-identity
    >
      <div
        aria-hidden="true"
        className="flex size-14 shrink-0 items-center justify-center rounded-full border border-border-strong bg-muted text-lg font-semibold text-foreground"
      >
        {accountInitials(account.username)}
      </div>
      <div className="flex min-w-0 flex-1 flex-col gap-1.5">
        <p className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
          <span translate="no" className="text-section break-all">
            {account.username}
          </span>
          <span translate="no" className="text-sm break-all text-muted-foreground">
            {account.email}
          </span>
        </p>
        <ul className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 text-sm">
          <li>
            <Badge>{role}</Badge>
          </li>
          {secured !== undefined && (
            <li>
              {secured ? (
                <Badge tone="success">
                  <Trans>Second factor on</Trans>
                </Badge>
              ) : (
                <span className="inline-flex flex-wrap items-center gap-x-2">
                  <Badge tone="warning">
                    <Trans>No second factor</Trans>
                  </Badge>
                  <Link
                    to="/account/security"
                    className="inline-flex min-h-6 items-center rounded-sm font-medium text-primary underline-offset-4 hover:underline pointer-coarse:min-h-11"
                  >
                    <Trans>Set one up</Trans>
                  </Link>
                </span>
              )}
            </li>
          )}
          <li className="text-muted-foreground">
            <Trans>
              Member since <time dateTime={account.created_at}>{since}</time>
            </Trans>
          </li>
        </ul>
      </div>
    </section>
  );
}
