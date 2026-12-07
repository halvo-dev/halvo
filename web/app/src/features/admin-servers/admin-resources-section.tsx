// TASK-0435: the admin's "Resources and limits" of a server, on the merged
// page's startup tab (it was on the admin server page's "Startup and
// resources" tab): the limits, the open resource update, the JVM mode and the
// edit dialog (`admin.servers.resources`).
import { useLingui } from "@lingui/react/macro";
import { AdminServerSection } from "@/features/admin-servers/admin-server-sections";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { ResourceEditDialog } from "@/features/resources/resource-edit-dialog";
import { RestartRequiredBadge, UnlimitedBadges } from "@/features/resources/resource-ui";
import { ResourceStatus, ServerLimitFacts } from "@/features/resources/server-resources";
import type { AdminServer } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function AdminResourcesSection({
  admin,
  deleting,
  onChanged,
  report,
}: {
  admin: AdminServer;
  deleting: boolean;
  onChanged: () => Promise<void>;
  report: (key: string, dirty: boolean) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const server = admin.server;
  return (
    <AdminServerSection id="server-resources" report={report}>
      <PreviewSection title={t`Resources and limits`}>
        <div className="flex flex-wrap gap-2 empty:hidden">
          <RestartRequiredBadge server={server} />
          <UnlimitedBadges limits={server.limits} />
        </div>
        <ResourceStatus server={server} />
        <ServerLimitFacts server={server} />
        {admin.jvm !== undefined && (
          <Facts>
            <Fact label={t`JVM mode`}>
              {admin.jvm.mode === "auto"
                ? t`Automatic`
                : admin.jvm.mode === "profile"
                  ? t`Fixed profile: ${admin.jvm.profile ?? "–"}`
                  : t`Off (extra flags only)`}
            </Fact>
            <Fact label={t`Extra JVM flags`}>
              {admin.jvm.extra_flags.length === 0 ? (
                t`None`
              ) : (
                <code className="font-mono text-xs break-all">
                  {admin.jvm.extra_flags.join(" ")}
                </code>
              )}
            </Fact>
          </Facts>
        )}
        {!deleting && canPerform(user, "admin.servers.resources", server) && (
          <ResourceEditDialog admin={admin} onChanged={onChanged} />
        )}
      </PreviewSection>
    </AdminServerSection>
  );
}
