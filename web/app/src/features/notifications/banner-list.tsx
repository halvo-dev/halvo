// SPEC-0013 D14, D30(4), D31(2) (TASK-0125, P-UI-16): the caller's active
// banners above every page. Admin banners show the text of the viewer's
// language (plain text, never HTML or Markdown); system banners the catalog
// text of their kind (maintenance, updates, release keys, guard failures,
// paused mail delivery). Every banner except a critical one can be
// dismissed for this user.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, InfoIcon, TriangleAlertIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import {
  type Banner,
  bannersQueryOptions,
  notificationKeys,
  safeSpaLink,
} from "@/features/notifications/notification-queries";
import { pageHeading } from "@/lib/action-focus";
import { api, isApiError, unwrap } from "@/lib/api";
import { useFocusReturn } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { systemBannerText } from "@/lib/notification-messages";
import { cn } from "@/lib/utils";

const severityClass: Record<Banner["severity"], string> = {
  info: "border-info-solid/35 bg-info-soft text-foreground",
  warning: "border-warning-solid/50 bg-warning-soft text-foreground",
  critical: "border-destructive/50 bg-destructive/10 text-destructive",
};

export function BannerList() {
  const { t } = useLingui();
  const query = useQuery(bannersQueryOptions);
  // Here and not in the banner: that one is gone when the focus moves.
  const returnFocus = useFocusReturn();
  const banners = query.data?.data ?? [];
  // A failed read shows nothing: banners are notices, never a blocker.
  if (banners.length === 0) return null;
  return (
    <section aria-label={t`Announcements`} className="mb-6">
      <ul className="flex flex-col gap-2">
        {banners.map((banner) => (
          <BannerItem key={banner.id} banner={banner} returnFocus={returnFocus} />
        ))}
      </ul>
    </section>
  );
}

/** The banner's text in the viewer's language. */
export function useBannerText(): (banner: Banner) => string {
  const { i18n } = useLingui();
  return (banner) => {
    if (banner.source === "system" || banner.text === null) {
      return systemBannerText(i18n, banner.kind ?? "", banner.params);
    }
    return i18n.locale === "de" ? banner.text.de : banner.text.en;
  };
}

function SeverityIcon({ severity }: { severity: Banner["severity"] }) {
  const className = "mt-0.5 size-4 shrink-0";
  if (severity === "critical") return <CircleAlertIcon aria-hidden="true" className={className} />;
  if (severity === "warning") return <TriangleAlertIcon aria-hidden="true" className={className} />;
  return <InfoIcon aria-hidden="true" className={className} />;
}

/**
 * How a banner of `severity` looks above the pages (TASK-0288, the live
 * preview on the banners page). Only the look: no live region, no list item,
 * no dismiss action; the caller labels it as a preview.
 */
export function BannerPreview({
  severity,
  text,
  dismissible,
}: {
  severity: Banner["severity"];
  text: string;
  dismissible: boolean;
}) {
  return (
    <div
      className={cn(
        "flex min-w-0 items-start gap-x-3 rounded-lg border px-4 py-3 text-sm",
        severityClass[severity],
      )}
      data-banner-preview={severity}
    >
      <SeverityIcon severity={severity} />
      <p className="min-w-0 flex-1 break-words whitespace-pre-wrap">{text}</p>
      {/* The close mark only shows that users can dismiss it; it does nothing here. */}
      {dismissible && <XIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 opacity-70" />}
    </div>
  );
}

function BannerItem({
  banner,
  returnFocus,
}: {
  banner: Banner;
  returnFocus: ReturnType<typeof useFocusReturn>;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const textOf = useBannerText();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const text = textOf(banner);
  const link = safeSpaLink(banner.link);
  const severity =
    banner.severity === "critical"
      ? t`Critical:`
      : banner.severity === "warning"
        ? t`Warning:`
        : t`Information:`;

  async function dismiss(button: HTMLElement) {
    if (pending) return;
    // The banner goes away with its button: the next banner's button takes the
    // focus, else the one before, else the page's heading (WCAG 2.4.3).
    const buttons = [
      ...(button.closest("ul")?.querySelectorAll<HTMLElement>("[data-banner-dismiss]") ?? []),
    ];
    const index = buttons.indexOf(button);
    const neighbours = [buttons[index + 1], buttons[index - 1]].map((element) => ({
      current: element ?? null,
    }));
    setPending(true);
    setError(undefined);
    try {
      await unwrap(
        api.POST("/api/client/banners/{banner_id}/dismiss", {
          params: { path: { banner_id: banner.id } },
        }),
      );
      queryClient.setQueryData(
        notificationKeys.banners,
        (current: { data: Banner[] } | undefined) =>
          current === undefined
            ? current
            : { data: current.data.filter((candidate) => candidate.id !== banner.id) },
      );
      returnFocus(...neighbours, pageHeading);
    } catch (failure) {
      // 409: the banner became critical meanwhile; 404: it is gone. Either way reload.
      if (isApiError(failure) && (failure.status === 409 || failure.status === 404)) {
        await queryClient.invalidateQueries({ queryKey: notificationKeys.banners });
      } else {
        setError(failureText(i18n, failure, t`The banner could not be dismissed. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <li
      className={cn(
        "flex min-w-0 flex-wrap items-start gap-x-3 gap-y-2 rounded-lg border px-4 py-3 text-sm",
        severityClass[banner.severity],
      )}
      data-banner-id={banner.id}
      data-banner-kind={banner.kind ?? "admin"}
      data-severity={banner.severity}
    >
      <SeverityIcon severity={banner.severity} />
      <p className="min-w-0 flex-1 break-words">
        <span className="sr-only">{severity} </span>
        {text}
        {link !== undefined && (
          <>
            {" "}
            <Link to={link} className="font-medium underline underline-offset-4">
              <Trans>Details</Trans>
            </Link>
          </>
        )}
      </p>
      {banner.dismissible && (
        <Button
          variant="ghost"
          size="icon-lg"
          className="-my-1.5 shrink-0"
          aria-busy={pending}
          aria-disabled={pending}
          aria-label={t`Dismiss: ${text}`}
          data-banner-dismiss=""
          onClick={(event) => void dismiss(event.currentTarget)}
        >
          <XIcon aria-hidden="true" />
        </Button>
      )}
      {error !== undefined && (
        <p role="alert" className="w-full break-words font-medium">
          {error}
        </p>
      )}
    </li>
  );
}
