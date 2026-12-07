import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { StatusPage } from "@/components/layout/status-page";
import { buttonVariants } from "@/components/ui/button";

export function NotFoundPage() {
  const { t } = useLingui();
  return (
    <StatusPage
      scene="not-found"
      title={t`Page not found`}
      description={<Trans>The page you are looking for does not exist or has moved.</Trans>}
      action={
        <Link to="/servers" className={buttonVariants({ size: "lg" })}>
          <Trans>Go to servers</Trans>
        </Link>
      }
    />
  );
}
