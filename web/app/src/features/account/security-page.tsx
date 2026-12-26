// `/account/security` (SPEC-0009 AC-15): second factors and recovery codes,
// passkeys, linked accounts and sessions. The OAuth callback of a link or an
// IdP sudo returns here with `#error=oauth_failed` on any failure (D63, D64).
import { Trans, useLingui } from "@lingui/react/macro";
import { PageHeader } from "@/components/layout/page-header";
import { SettingsAnchor } from "@/components/layout/settings-layout";
import { AccountNav } from "@/features/account/account-nav";
import { AccountColumns } from "@/features/account/account-ui";
import { FactorsSection } from "@/features/account/factors-section";
import { IdentitiesSection } from "@/features/account/identities-section";
import { PasskeysSection } from "@/features/account/passkeys-section";
import { SessionsSection } from "@/features/account/sessions-section";
import { FailureAlert } from "@/features/auth/factor-ui";
import { useFragmentError } from "@/features/auth/fragment-error";
import { useCurrentUser } from "@/lib/session";

export function AccountSecurityPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const oauthError = useFragmentError(["oauth_failed"] as const);
  return (
    <>
      <PageHeader title={t`Account security`} meta={user?.username} tabs={<AccountNav />} />
      <div className="flex min-w-0 flex-col gap-5">
        {oauthError !== undefined && (
          <FailureAlert title={t`The external account could not be used`}>
            <p>
              <Trans>
                Linking or confirming with the external account did not work. It may be linked to
                another user, or the sign-in there was cancelled or took too long. Try again.
              </Trans>
            </p>
          </FailureAlert>
        )}
        {/* The two short lists stand under the two long ones, so neither column ends in empty space. */}
        <AccountColumns
          first={
            <>
              <SettingsAnchor id="security-factors">
                <FactorsSection />
              </SettingsAnchor>
              <SettingsAnchor id="security-sessions">
                <SessionsSection />
              </SettingsAnchor>
            </>
          }
          second={
            <>
              <SettingsAnchor id="security-passkeys">
                <PasskeysSection />
              </SettingsAnchor>
              <SettingsAnchor id="security-identities">
                <IdentitiesSection />
              </SettingsAnchor>
            </>
          }
        />
      </div>
    </>
  );
}
