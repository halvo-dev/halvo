import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { SectionTabs, sectionTabClass } from "@/components/layout/section-tabs";

/** The sections of the account pages; render it as `PageHeader`'s `tabs`. */
export function AccountNav() {
  const { t } = useLingui();
  return (
    <SectionTabs label={t`Account sections`}>
      <li>
        <Link
          to="/account"
          activeOptions={{ exact: true, includeSearch: false }}
          className={sectionTabClass}
        >
          <Trans>Profile</Trans>
        </Link>
      </li>
      <li>
        <Link to="/account/preferences" className={sectionTabClass}>
          <Trans>Preferences</Trans>
        </Link>
      </li>
      <li>
        <Link to="/account/security" className={sectionTabClass}>
          <Trans>Security</Trans>
        </Link>
      </li>
      <li>
        <Link to="/account/api-keys" className={sectionTabClass}>
          <Trans>API keys</Trans>
        </Link>
      </li>
      <li>
        <Link to="/account/ssh-keys" className={sectionTabClass}>
          <Trans>SSH keys</Trans>
        </Link>
      </li>
      <li>
        <Link to="/account/activity" className={sectionTabClass}>
          <Trans>Activity</Trans>
        </Link>
      </li>
    </SectionTabs>
  );
}
