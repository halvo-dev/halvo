import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import { PageHeader } from "@/components/layout/page-header";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { buttonVariants } from "@/components/ui/button";
import { BackLink } from "@/features/admin/admin-ui";
import { EggEditor, type EggEditorTab, useEditorErrors } from "@/features/eggs/egg-editor";
import { emptyDefinition } from "@/features/eggs/egg-model";
import { eggKeys } from "@/features/eggs/egg-queries";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** `/admin/eggs/new`: write a Halvo-native egg (AC-35). */
export function NewEggPage({
  tab,
  onTab,
}: {
  /** The editor tab from `?tab=` (TASK-0313). */
  tab?: EggEditorTab | undefined;
  onTab?: (tab: EggEditorTab) => void;
} = {}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { fromError } = useEditorErrors();

  return (
    <>
      <BackLink to="/admin/eggs">
        <Trans>All eggs</Trans>
      </BackLink>
      <PageHeader
        title={t`New egg`}
        description={<Trans>Write an egg in the Halvo format.</Trans>}
      />
      {canPerform(user, "admin.eggs.manage") ? (
        <EggEditor
          initial={emptyDefinition()}
          tab={tab}
          onTab={onTab}
          submitLabel={t`Create egg`}
          pendingLabel={t`Creating…`}
          secondaryAction={
            <Link to="/admin/eggs" className={buttonVariants({ variant: "outline" })}>
              <Trans>Cancel</Trans>
            </Link>
          }
          onSubmit={async (definition) => {
            try {
              const record = await unwrap(
                api.POST("/api/application/eggs", { body: { definition } }),
              );
              queryClient.setQueryData(eggKeys.detail(record.id), record);
              await queryClient.invalidateQueries({ queryKey: eggKeys.all });
              await navigate({ to: "/admin/eggs/$eggId", params: { eggId: record.id } });
              return { ok: true };
            } catch (error) {
              return fromError(error);
            }
          }}
        />
      ) : (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You do not have permission to create eggs.</Trans>
          </AlertDescription>
        </Alert>
      )}
    </>
  );
}
