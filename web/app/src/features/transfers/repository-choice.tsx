import { Trans, useLingui } from "@lingui/react/macro";
import { TriangleAlertIcon } from "lucide-react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { CheckboxField } from "@/features/eggs/form-fields";
import { deletesNodeLocalBackups } from "@/features/transfers/transfer-model";

/** The repository switch with its deletion warning (D7, D26). */
export function RepositoryChoice({
  pointer,
  checked,
  onChange,
}: {
  pointer: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
}) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <CheckboxField
        pointer={pointer}
        label={t`Move the node-local backups along`}
        hint={t`Backups on a gateway backup target always move with the server.`}
        checked={checked}
        onChange={onChange}
      />
      {deletesNodeLocalBackups(checked) && (
        <Alert role="note" data-warning="node-local-deleted">
          <TriangleAlertIcon aria-hidden="true" />
          <AlertTitle className="break-words">
            <Trans>Node-local backups will be deleted</Trans>
          </AlertTitle>
          <AlertDescription className="break-words">
            <Trans>
              Backups stored on the source node itself are deleted with the server's data there once
              the transfer has finished. Select the option above to keep them.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
    </div>
  );
}
