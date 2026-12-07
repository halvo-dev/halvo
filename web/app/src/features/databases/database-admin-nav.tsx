// The sections of the admin database area (SPEC-0007 AC-15, P-INFRA-05): hosts
// and orphaned databases. Hidden by the caller's permissions only; the panel
// answers 403 otherwise (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { SectionTabs, sectionTabClass } from "@/components/layout/section-tabs";
import { Alert, AlertDescription } from "@/components/ui/alert";

export function DatabaseAdminFrame({
  title,
  description,
  info,
  action,
  allowed,
  noPermission,
  children,
}: {
  title: string;
  /** One short sentence (≤ ~70 characters); longer help goes into `info`. */
  description: ReactNode;
  info?: ReactNode;
  action?: ReactNode;
  allowed: boolean;
  noPermission: string;
  children: ReactNode;
}) {
  const { t } = useLingui();
  return (
    <>
      <PageHeader
        title={title}
        description={description}
        info={info}
        action={action}
        tabs={
          allowed ? (
            <SectionTabs label={t`Database sections`}>
              <li>
                <Link
                  to="/admin/database-hosts"
                  activeOptions={{ exact: true, includeSearch: false }}
                  className={sectionTabClass}
                >
                  <Trans>Hosts</Trans>
                </Link>
              </li>
              <li>
                <Link to="/admin/database-hosts/orphaned" className={sectionTabClass}>
                  <Trans>Orphaned databases</Trans>
                </Link>
              </li>
            </SectionTabs>
          ) : undefined
        }
      />
      {allowed ? (
        children
      ) : (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{noPermission}</AlertDescription>
        </Alert>
      )}
    </>
  );
}
