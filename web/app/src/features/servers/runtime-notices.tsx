// SPEC-0014 D1, D37, D56, D63 (TASK-0137): the runtime states of a server
// that the panel reports from the node: the crash loop (crash_locked), the
// last crash and the outdated node (v1.9), whose daemon applies neither the
// file denylist nor the crash policy nor the IO weight.
import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, TriangleAlertIcon } from "lucide-react";
import { buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import type { Schemas, Server } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

type Crash = Schemas["ServerCrash"];

export function useCrashDecisionLabel() {
  const { t } = useLingui();
  return (decision: Crash["decision"]): string => {
    switch (decision) {
      case "restarted":
        // The daemon records this before it tries the start (restartOutcome).
        return t`Automatic restart scheduled`;
      case "crash_locked":
        return t`not restarted: crash loop`;
      case "policy_disabled":
        return t`not restarted: automatic restart is turned off`;
    }
  };
}

/** One line about the last crash: time, exit code, out of memory, decision. */
export function CrashFacts({ crash }: { crash: Crash }) {
  const { t, i18n } = useLingui();
  const decisionLabel = useCrashDecisionLabel();
  const at = formatDateTime(crash.at, i18n.locale);
  const code = crash.exit_code;
  const decision = decisionLabel(crash.decision);
  return (
    <p className="text-sm" data-last-crash={crash.decision}>
      {crash.oom
        ? t`Last crash at ${at}: out of memory (exit code ${code}), ${decision}.`
        : t`Last crash at ${at}: exit code ${code}, ${decision}.`}
    </p>
  );
}

/** The gap every banner above a server page keeps to what follows. */
const bannerGap = "mb-3 md:mb-4";

export function RuntimeNotices({ server }: { server: Server }) {
  const user = useCurrentUser();
  // TASK-0309 (density rule 10): the next step stays visible; the
  // explanation sits behind "Details". Both are states the
  // page loads, not reactions to an action: no live region.
  return (
    <>
      {server.crash_locked === true && (
        <Callout
          variant="destructive"
          className={bannerGap}
          data-crash-loop=""
          icon={<CircleAlertIcon aria-hidden="true" />}
          title={<Trans>Crash loop: the server stays offline</Trans>}
          description={<Trans>Find the cause in the console, then start the server by hand.</Trans>}
          detailsLabel={<Trans>Details</Trans>}
          details={
            <p>
              <Trans>
                The server crashed twice within a minute, so it was not restarted again. Find the
                cause in the console, then start the server by hand. Scheduled starts are skipped
                until then.
              </Trans>
            </p>
          }
        />
      )}
      {server.install_state === "failed" && (
        <Callout
          variant="destructive"
          className={bannerGap}
          data-install-failed=""
          icon={<CircleAlertIcon aria-hidden="true" />}
          title={<Trans>The installation failed</Trans>}
          description={<Trans>The server cannot start until it is reinstalled.</Trans>}
          {...(canPerform(user, "server.settings.reinstall", server)
            ? {
                actions: (
                  <Link
                    to="/servers/$serverId/settings"
                    params={{ serverId: server.id }}
                    className={buttonVariants({ variant: "outline", size: "sm" })}
                  >
                    <Trans>Open the settings</Trans>
                  </Link>
                ),
              }
            : {})}
        />
      )}
      {server.node_outdated === true && (
        <Callout
          className={bannerGap}
          data-node-outdated=""
          icon={<TriangleAlertIcon aria-hidden="true" />}
          title={<Trans>Node outdated: denylist, crash policy and IO weight are not applied</Trans>}
          description={
            <Trans>Some file actions are not available until an admin updates the node.</Trans>
          }
          detailsLabel={<Trans>Details</Trans>}
          details={
            <p>
              <Trans>
                The node of this server runs an older Halvo version. Copying, searching and pulling
                files, archive downloads and resumable downloads are not available until an admin
                updates the node.
              </Trans>
            </p>
          }
        />
      )}
    </>
  );
}
