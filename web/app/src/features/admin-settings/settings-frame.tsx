// The admin settings area (SPEC-0008 AC-14, P-BASE-04): the sections General
// and Mail, the panel's 403 shown as "no access" (SPEC-0010 AC-06: role
// holders with admin.settings.read reach the page; S-01),
// the settings query's loading and error states, and one unsaved-changes
// guard for every form of the page.
import { Trans, useLingui } from "@lingui/react/macro";
import { Link, useLocation } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import { createContext, type ReactNode, useCallback, useContext, useMemo, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { SectionTabs, sectionTabClass } from "@/components/layout/section-tabs";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Skeleton } from "@/components/ui/skeleton";
import { isForbidden } from "@/features/admin/admin-ui";
import { areaOfHash, type SettingsArea } from "@/features/admin-settings/settings-groups";
import { type SettingsList, useInstanceSettings } from "@/features/admin-settings/settings-model";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

interface DirtyForms {
  dirty: ReadonlySet<string>;
  setDirty: (form: string, dirty: boolean) => void;
}

const DirtyFormsContext = createContext<DirtyForms>({ dirty: new Set(), setDirty: () => {} });

export function useDirtyForms(): DirtyForms {
  return useContext(DirtyFormsContext);
}

export function SettingsFrame({
  title,
  description,
  children,
}: {
  title: string;
  description: ReactNode;
  children: (settings: SettingsList) => ReactNode;
}) {
  return (
    <>
      <PageHeader title={title} description={description} tabs={<SettingsTabs />} />
      <SettingsBody>{children}</SettingsBody>
    </>
  );
}

/**
 * One tab row for the settings areas and pages (TASK-0305 round 2): the four
 * areas of `/admin/settings` (hash links, so each is a deep link and the
 * unsaved-changes guard asks before switching), then Mail and Banners. The
 * router marks only an exact hash as current, so the current area is set
 * here (an old `#settings-…` section link counts for its area).
 */
function SettingsTabs() {
  const { t } = useLingui();
  const location = useLocation();
  const onGeneralPage = location.pathname.replace(/\/$/, "") === "/admin/settings";
  const area = areaOfHash(location.hash);
  const areas: { id: SettingsArea; label: string }[] = [
    { id: "general", label: t`General` },
    { id: "appearance", label: t`Appearance` },
    { id: "sign-in", label: t`Sign-in and security` },
    { id: "network", label: t`Network and API` },
    { id: "data", label: t`Backups and logs` },
  ];
  return (
    <SectionTabs label={t`Settings sections`}>
      {areas.map((entry) => {
        const current = onGeneralPage && area === entry.id;
        return (
          <li key={entry.id}>
            <Link
              to="/admin/settings"
              hash={entry.id === "general" ? "" : entry.id}
              hashScrollIntoView={false}
              activeOptions={{ exact: true, includeHash: true }}
              aria-current={current ? "page" : undefined}
              className={sectionTabClass}
              data-settings-area={entry.id}
            >
              {entry.label}
            </Link>
          </li>
        );
      })}
      <li>
        <Link to="/admin/settings/mail" className={sectionTabClass}>
          <Trans>Mail</Trans>
        </Link>
      </li>
      <li>
        <Link to="/admin/settings/banners" className={sectionTabClass}>
          <Trans>Banners</Trans>
        </Link>
      </li>
    </SectionTabs>
  );
}

function SettingsBody({ children }: { children: (settings: SettingsList) => ReactNode }) {
  const { t } = useLingui();
  const query = useInstanceSettings(true);
  const [dirty, setDirtySet] = useState<ReadonlySet<string>>(new Set());
  const setDirty = useCallback((form: string, value: boolean) => {
    setDirtySet((current) => {
      if (current.has(form) === value) return current;
      const next = new Set(current);
      if (value) next.add(form);
      else next.delete(form);
      return next;
    });
  }, []);
  const context = useMemo(() => ({ dirty, setDirty }), [dirty, setDirty]);
  useUnsavedChangesGuard(dirty.size > 0);

  // The panel decides who may read the settings (admin.settings.read, also
  // through a role; S-01): its 403 is "no access", never a guess from the
  // session. Root-only keys follow Setting.root_only (SPEC-0009 D84, D87).
  if (query.isError && isForbidden(query.error)) {
    return (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to manage the instance settings.</Trans>
        </AlertDescription>
      </Alert>
    );
  }
  if (query.isPending) {
    return (
      <div
        aria-busy="true"
        className="grid gap-6 lg:grid-cols-[minmax(11rem,13rem)_minmax(0,1fr)] lg:gap-10"
      >
        <p role="status" className="sr-only">
          {t`Loading settings…`}
        </p>
        {/* Shaped like the settings shell: the section nav, then rows. */}
        <div className="hidden flex-col gap-2 lg:flex">
          {[0, 1, 2, 3, 4].map((row) => (
            <Skeleton key={row} className="h-7 w-4/5" />
          ))}
        </div>
        <div className="flex flex-col gap-4">
          <Skeleton className="h-5 w-40" />
          <div className="flex flex-col divide-y rounded-[10px] border">
            {[0, 1, 2].map((row) => (
              <div key={row} className="grid gap-3 p-5 lg:grid-cols-[2fr_3fr]">
                <div className="flex flex-col gap-2">
                  <Skeleton className="h-4 w-1/2" />
                  <Skeleton className="h-3.5 w-4/5" />
                </div>
                <Skeleton className="h-10 w-full" />
              </div>
            ))}
          </div>
        </div>
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The settings could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  return (
    <DirtyFormsContext value={context}>
      <div className="flex min-w-0 flex-col gap-6">{children(query.data)}</div>
    </DirtyFormsContext>
  );
}
