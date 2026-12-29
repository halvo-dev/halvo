// The settings card "API compatibility" (SPEC-0016 D37, TASK-0614): what it is
// for and where the keys are made. Its rows are the compat.* keys of the catalog.
import { Trans } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const linkClass = "text-primary underline underline-offset-4";

export function CompatDescription() {
  const mayReadKeys = canPerform(useCurrentUser(), "admin.api_keys.read");
  return (
    <>
      <Trans>
        Tools made for Pterodactyl or Pelican, for example billing modules and bots, can use this
        panel with a key in the format of their panel.
      </Trans>{" "}
      {mayReadKeys ? (
        <Trans>
          Create one under{" "}
          <Link to="/account/api-keys" className={linkClass}>
            your API keys
          </Link>{" "}
          or, for tools that manage the panel, under{" "}
          <Link to="/admin/api-keys" className={linkClass}>
            application API keys
          </Link>
          .
        </Trans>
      ) : (
        <Trans>
          Create one under{" "}
          <Link to="/account/api-keys" className={linkClass}>
            your API keys
          </Link>
          .
        </Trans>
      )}
    </>
  );
}
