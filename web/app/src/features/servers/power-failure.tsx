// What stands in the way of this server's power actions: one notice below the
// tabs of every server page, so the buttons and tabs above it never move. In
// this order: the setup or the install failed (a state; it goes when it is
// repaired), the panel refused the last request, the last command failed. The
// last two stay until they are dismissed or a newer command replaces them.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import { useState } from "react";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { useCommandText } from "@/features/servers/power-command-text";
import { ErrorCodeDisclosure } from "@/features/servers/power-controls";
import { dropPowerRequests, usePowerRequest } from "@/features/servers/power-request";
import { ApiError, problemCodeFromType, type Server } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

const noticeGap = "mb-3 md:mb-4";

/** Where this browser remembers dismissed failures (a viewer convenience). */
const DISMISSED_KEY = "halvo.dismissed-power-failures";
const DISMISSED_MAX = 50;

function readDismissed(): readonly string[] {
  try {
    const parsed: unknown = JSON.parse(window.localStorage.getItem(DISMISSED_KEY) ?? "[]");
    return Array.isArray(parsed) ? parsed.filter((entry) => typeof entry === "string") : [];
  } catch {
    return [];
  }
}

function writeDismissed(ids: readonly string[]): void {
  try {
    window.localStorage.setItem(DISMISSED_KEY, JSON.stringify(ids.slice(-DISMISSED_MAX)));
  } catch {
    // Storage blocked: the notice stays dismissed until the page is left.
  }
}

export function PowerFailure({ server }: { server: Server }) {
  const user = useCurrentUser();
  const mayPower =
    canPerform(user, "server.power.start", server) ||
    canPerform(user, "server.power.stop", server) ||
    canPerform(user, "server.power.restart", server);
  if (server.provisioning === "failed") {
    return <SetupFailed errorType={server.provisioning_error_type} />;
  }
  return (
    <>
      {server.install_state === "failed" && <InstallFailed server={server} />}
      {/* What became of a power command is for whoever may give one. */}
      {mayPower && <CommandFailure key={server.id} server={server} />}
    </>
  );
}

/** The problem's message, and its code behind a small disclosure. */
function Reason({ code }: { code: string | undefined }) {
  const { i18n } = useLingui();
  if (code === undefined) return <Trans>Unknown error.</Trans>;
  return (
    <>
      {problemMessage(i18n, code)} <ErrorCodeDisclosure code={code} />
    </>
  );
}

function SetupFailed({ errorType }: { errorType: string | null }) {
  const code = errorType !== null ? problemCodeFromType(errorType) : undefined;
  return (
    <Callout
      variant="destructive"
      className={noticeGap}
      data-setup-failed=""
      icon={<CircleAlertIcon aria-hidden="true" />}
      title={<Trans>Setting up the server failed</Trans>}
      description={<Reason code={code} />}
    />
  );
}

function InstallFailed({ server }: { server: Server }) {
  const user = useCurrentUser();
  const code =
    server.install_error_type != null ? problemCodeFromType(server.install_error_type) : undefined;
  return (
    <Callout
      variant="destructive"
      className={noticeGap}
      data-install-failed=""
      icon={<CircleAlertIcon aria-hidden="true" />}
      title={<Trans>The installation failed</Trans>}
      description={
        <>
          <Reason code={code} /> <Trans>The server cannot start until it is reinstalled.</Trans>
        </>
      }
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
  );
}

function CommandFailure({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const commandText = useCommandText();
  const request = usePowerRequest(server.id);
  const [dismissed, setDismissed] = useState<readonly string[]>(readDismissed);
  // The list, the palette and the console say their own refusals; one that was
  // still open when this page mounted lost its sender and is said here.
  const [adopted] = useState(() =>
    request?.status === "pending" ? request.submittedAt : undefined,
  );

  const refused =
    request?.status === "error" &&
    (request.header || request.submittedAt === adopted) &&
    // A command from elsewhere since then replaces it.
    (request.previousId === undefined || request.previousId === (server.last_command?.id ?? null))
      ? request
      : undefined;
  if (refused !== undefined) {
    const code = refused.error instanceof ApiError ? refused.error.code : undefined;
    return (
      <Callout
        role="alert"
        variant="destructive"
        className={noticeGap}
        data-power-refused=""
        icon={<CircleAlertIcon aria-hidden="true" />}
        title={commandText(refused.action, "failed")}
        description={
          code !== undefined ? <Reason code={code} /> : t`The command could not be sent. Try again.`
        }
        actions={<Dismiss onClick={() => dropPowerRequests(queryClient, server.id)} />}
      />
    );
  }

  const command = server.last_command;
  const failed =
    command !== null &&
    (command.status === "failed" || command.status === "expired") &&
    // The install's own notice above says it, with the way out.
    !(
      server.install_state === "failed" &&
      (command.action === "install" || command.action === "reinstall")
    ) &&
    // A newer request replaces it at once, before the server resource shows it.
    !(request !== undefined && request.previousId === command.id) &&
    !dismissed.includes(command.id)
      ? command
      : undefined;
  const code =
    failed === undefined
      ? undefined
      : failed.error_type !== null
        ? problemCodeFromType(failed.error_type)
        : failed.status === "expired"
          ? "command_expired"
          : undefined;
  return (
    // The live region is there before the notice, so the notice is announced.
    <div role="status" data-power-failure="">
      {failed !== undefined && (
        <Callout
          variant="destructive"
          className={noticeGap}
          data-command-status={failed.status}
          icon={<CircleAlertIcon aria-hidden="true" />}
          title={commandText(failed.action, failed.status)}
          description={
            code !== undefined ? (
              <>
                {problemMessage(i18n, code)}{" "}
                {failed.error_type !== null && <ErrorCodeDisclosure code={code} />}
                {code === "command_lost" && <> {t`Still checking for a late result.`}</>}
              </>
            ) : undefined
          }
          actions={
            <Dismiss
              onClick={() => {
                // Read again: another tab may have added its own meanwhile.
                const next = [...readDismissed(), failed.id];
                writeDismissed(next);
                setDismissed([...dismissed, failed.id]);
              }}
            />
          }
        />
      )}
    </div>
  );
}

function Dismiss({ onClick }: { onClick: () => void }) {
  return (
    // In a narrow callout the button stands below the text, on its edge.
    <Button
      type="button"
      variant="ghost"
      size="sm"
      className="-ms-2.5 @xl/callout:ms-0"
      onClick={onClick}
    >
      <Trans>Dismiss</Trans>
    </Button>
  );
}
