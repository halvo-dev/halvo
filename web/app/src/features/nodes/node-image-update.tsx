// TASK-0685 (SPEC-0017 D14): a node whose daemon runs from the container image
// (`Node.deployment`). The panel never updates it, so the node page shows the
// Compose commands, and the pages with node updates offer none for it.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { ContainerIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import { CommandBlock } from "@/features/nodes/enrollment-panel";
import { ImageUpdateLink } from "@/features/updates/node-self-update";
import { DAEMON_IMAGE_COMMANDS, daemonImageLine } from "@/features/updates/update-model";
import { updatesQueryOptions } from "@/features/updates/update-queries";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** The node page's notice (density rule 10): the next step, the commands behind a disclosure. */
export function NodeImageCallout() {
  const { t } = useLingui();
  const user = useCurrentUser();
  // The nodes follow the panel, so the version to name is the panel's. Who may
  // not read it gets a placeholder.
  const overview = useQuery({
    ...updatesQueryOptions,
    enabled: canPerform(user, "admin.updates.read"),
  });
  return (
    <Callout
      data-deployment="image"
      icon={<ContainerIcon aria-hidden="true" />}
      title={<Trans>This node runs as a Docker image</Trans>}
      description={
        <Trans>The panel cannot update it. Update it with Docker Compose on its host.</Trans>
      }
      actions={<ImageUpdateLink />}
      detailsLabel={<Trans>Show the commands</Trans>}
      details={
        <>
          <CommandBlock
            heading="h2"
            title={t`1. Name the new image`}
            hint={t`In the file .env next to compose.yaml, use the version of this panel. The guide shows how to find the digest of the image.`}
            command={daemonImageLine(overview.data?.current.version)}
            copyLabel={t`Copy the line`}
            testId="image-line"
          />
          <CommandBlock
            heading="h2"
            title={t`2. Replace the container`}
            hint={t`Run this in the same directory. Leave out the first line if you loaded the image from an archive. The game servers keep running.`}
            command={DAEMON_IMAGE_COMMANDS}
            copyLabel={t`Copy the commands`}
            testId="image-command"
          />
        </>
      }
    />
  );
}
