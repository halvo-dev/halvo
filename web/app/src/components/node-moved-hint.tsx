// The page cannot connect to a node that got another address after the page was
// loaded (TASK-0704, lib/node-trust.ts): only loading the page again helps.
import { Trans } from "@lingui/react/macro";
import { RotateCwIcon } from "lucide-react";
import { useSyncExternalStore } from "react";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { isNewNodeOrigin, subscribeNewNodeOrigins } from "@/lib/node-trust";
import { reloadPage } from "@/lib/reload-page";

/** Whether the node at `origin` got this address after the page was loaded. */
export function useNewNodeOrigin(origin: string | undefined): boolean {
  return useSyncExternalStore(
    subscribeNewNodeOrigins,
    () => origin !== undefined && isNewNodeOrigin(origin),
  );
}

export function NodeMovedHint() {
  return (
    <Callout
      variant="warning"
      role="alert"
      data-node-moved-hint=""
      icon={<RotateCwIcon aria-hidden="true" />}
      title={<Trans>The node has a new address</Trans>}
      description={
        <Trans>
          It changed after this page was opened. Your browser can connect to the node again once you
          reload the page.
        </Trans>
      }
      actions={
        <Button type="button" variant="outline" size="wrap" onClick={reloadPage}>
          <Trans>Reload the page</Trans>
        </Button>
      }
    />
  );
}
