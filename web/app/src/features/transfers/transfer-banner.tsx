// P-SRV-04 for users (SPEC-0011 D1, D29): while a server moves to another node,
// power, files, startup, backups and the other changes answer 409
// server_transferring; reading and the console output keep working. The
// banner says why instead of letting each action fail.
import { Trans } from "@lingui/react/macro";
import { ArrowRightLeftIcon } from "lucide-react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import type { Server } from "@/lib/api";

export function TransferringBanner({ server }: { server: Pick<Server, "transferring"> }) {
  if (server.transferring !== true) return null;
  return (
    <Alert className="mb-3 bg-panel md:mb-4" data-banner="transferring">
      <ArrowRightLeftIcon aria-hidden="true" />
      <AlertTitle>
        <Trans>This server is being moved to another node</Trans>
      </AlertTitle>
      <AlertDescription>
        <Trans>
          It is stopped until the move has finished. You can look at it and read the console, but
          not start it or change files, settings or backups in the meantime.
        </Trans>
      </AlertDescription>
    </Alert>
  );
}
