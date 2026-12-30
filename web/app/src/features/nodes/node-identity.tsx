// The name and the address of a node (TASK-0704). The address decides where the
// browsers send their access to the servers, so only a root admin changes it,
// in sudo mode; the name needs admin.nodes.manage on the node. The row shows
// both, the dialog changes them.
import { Trans, useLingui } from "@lingui/react/macro";
import { useRef, useState } from "react";
import { SettingsRow } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { useMayManageNode } from "@/features/nodes/node-access";
import { NodeAddress } from "@/features/nodes/node-address";
import { NodeIdentityDialog } from "@/features/nodes/node-identity-dialog";
import type { Node } from "@/lib/api";
import { useCurrentUser } from "@/lib/session";

export function NodeIdentity({ node }: { node: Node }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const mayManage = useMayManageNode(node.id);
  const mayMove = mayManage && user?.root_admin === true;
  const button = useRef<HTMLButtonElement>(null);
  const [changing, setChanging] = useState(false);
  const [status, setStatus] = useState("");
  return (
    <SettingsRow
      data-node-identity=""
      label={<h3 className="text-sm leading-snug font-medium">{t`Name and address`}</h3>}
      description={
        <>
          <Trans>
            Browsers open the console and the files of this node's servers at its address.
          </Trans>
          {mayManage && !mayMove && (
            <>
              {" "}
              <Trans>
                Only a root admin can change the address, because browsers send it the access of the
                users to their servers.
              </Trans>
            </>
          )}
        </>
      }
    >
      <dl className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm">
        <dt className="text-muted-foreground">
          <Trans>Name</Trans>
        </dt>
        <dd translate="no" className="min-w-0 wrap-anywhere">
          {node.name}
        </dd>
        <dt className="text-muted-foreground">
          <Trans>Address</Trans>
        </dt>
        <dd className="min-w-0">
          <NodeAddress address={node.public_url} />
        </dd>
      </dl>
      {mayManage && (
        <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
          <Button
            ref={button}
            type="button"
            variant="outline"
            size="wrap"
            aria-haspopup="dialog"
            onClick={() => {
              setStatus("");
              setChanging(true);
            }}
          >
            {mayMove ? t`Change name and address…` : t`Change name…`}
          </Button>
          <p role="status" className="text-sm break-words empty:sr-only">
            {status}
          </p>
        </div>
      )}
      {changing && (
        <NodeIdentityDialog
          node={node}
          mayMove={mayMove}
          returnFocus={button}
          onSaved={setStatus}
          onClosed={() => setChanging(false)}
        />
      )}
    </SettingsRow>
  );
}
