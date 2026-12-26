import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  CircleAlertIcon,
  CopyIcon,
  EllipsisIcon,
  KeyRoundIcon,
  PlayIcon,
  RotateCwIcon,
  ShieldIcon,
  SkullIcon,
  SquareIcon,
} from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { useMenuCopy } from "@/components/ui/copy-button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLinkItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  dropDeliberateStop,
  dropStart,
  noteDeliberateStop,
  noteStart,
} from "@/features/console/power-intent";
import {
  isPowerPending,
  type PowerAction,
  sendPower,
  usePowerRequest,
} from "@/features/servers/power-request";
import { type PowerBlock, powerBlocks, serverKeys } from "@/features/servers/server-queries";
import { ApiError, type LastCommand, problemCodeFromType, type Server } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** A command this page sent: its action, the ID the panel returned, and the last command before it. */
interface SentCommand {
  action: PowerAction;
  id: string;
  previousId: string | null;
}

/**
 * Sends one power action and keeps its pending state and error text. Every
 * answer (202 and each 409) changes the server resource, so it is reloaded.
 */
function usePowerCommand(server: Server, options: { adopt?: boolean } = {}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  // This component's own request. `locked`: any request for this server that is
  // still unanswered, also one sent on the tab before this one.
  const [own, setOwn] = useState<PowerAction | undefined>(undefined);
  const request = usePowerRequest(server.id);
  const locked = request?.status === "pending";
  // The header that mounts while a request is unanswered takes it over: it
  // names the action and says when it was refused. Its sender is gone.
  const [adopted] = useState(() =>
    options.adopt === true && locked ? request.submittedAt : undefined,
  );
  const taken = request !== undefined && request.submittedAt === adopted ? request : undefined;
  const pending = own ?? (taken?.status === "pending" ? taken.action : undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  // TASK-0433 (AC-04): the command this page sent last, for the status line.
  const [sent, setSent] = useState<SentCommand | undefined>(undefined);

  function refusal(failure: unknown): string {
    const code = failure instanceof ApiError ? failure.code : undefined;
    return code !== undefined
      ? problemMessage(i18n, code)
      : t`The command could not be sent. Try again.`;
  }

  async function send(action: PowerAction): Promise<string | undefined> {
    // aria-disabled buttons stay clickable: one command at a time.
    if (isPowerPending(queryClient, server.id)) return undefined;
    setOwn(action);
    setError(undefined);
    setSent(undefined);
    const previousId = server.last_command?.id ?? null;
    // TASK-0433 (review B1/B2): the console must know before the state frame
    // arrives that this shutdown is on purpose.
    if (action !== "start") noteDeliberateStop(server.id);
    // TASK-0442: the console head marks the moment this start brings it up.
    if (action === "start" || action === "restart") noteStart(server.id);
    return attempt(
      async (): Promise<string | undefined> => {
        const accepted = await sendPower(queryClient, server.id, action);
        setSent({ action, id: accepted.command_id, previousId });
        return undefined;
      },
      {
        onError: (failure) => {
          if (action !== "start") dropDeliberateStop(server.id);
          if (action === "start" || action === "restart") dropStart(server.id);
          const failureMessage = refusal(failure);
          setError(failureMessage);
          return failureMessage;
        },
        onSettled: async () => {
          setOwn(undefined);
          await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
        },
      },
    );
  }

  // TASK-0442 review B1: a start or restart that failed or expired no longer
  // explains a later start (the console head's first light, power-intent.ts).
  const command = server.last_command;
  const startGaveUp =
    sent !== undefined &&
    (sent.action === "start" || sent.action === "restart") &&
    command !== null &&
    command.id === sent.id &&
    (command.status === "failed" || command.status === "expired");
  useEffect(() => {
    if (startGaveUp) dropStart(server.id);
  }, [startGaveUp, server.id]);

  return {
    pending,
    locked,
    error: error ?? (taken?.status === "error" ? refusal(taken.error) : undefined),
    sent,
    send,
  };
}

/**
 * TASK-0433 (AC-04): the one status line of the power group. After this page
 * sent a command it says so ("Stop command sent …") and then names the state
 * the server reached; otherwise it reports the server's last command (D18).
 */
function PowerStatus({ server, sent }: { server: Server; sent: SentCommand | undefined }) {
  const { t } = useLingui();
  const command = server.last_command;
  const failed = command !== null && (command.status === "failed" || command.status === "expired");
  let feedback: string | undefined;
  // Matched by ID (review should-fix 4): until the resource shows our command
  // (it still shows the one before), say that it was sent; then its progress
  // (D18); once it succeeded, the state it reached. A newer command from
  // elsewhere takes over the line.
  const ours = sent !== undefined && command !== null && command.id === sent.id;
  const waiting = sent !== undefined && (command === null || command.id === sent.previousId);
  if (sent !== undefined && !failed && (ours || waiting)) {
    const done = ours && command.status === "succeeded";
    switch (sent.action) {
      case "start":
        feedback = done
          ? t`The server is running.`
          : ours
            ? undefined
            : t`Start command sent. Waiting for the server…`;
        break;
      case "stop":
        feedback = done
          ? t`The server is stopped.`
          : ours
            ? undefined
            : t`Stop command sent. Waiting for the server…`;
        break;
      case "restart":
        feedback = done
          ? t`The server was restarted.`
          : ours
            ? undefined
            : t`Restart command sent. Waiting for the server…`;
        break;
      case "kill":
        feedback = done
          ? t`The server process was ended.`
          : ours
            ? undefined
            : t`Kill command sent. Waiting for the server…`;
        break;
    }
  }
  return <LastCommandStatus command={command} feedback={feedback} />;
}

/**
 * Start/stop buttons (SPEC-0001 § Behavior 5, § State machine panel rules),
 * restart and kill (SPEC-0005 D31, P-UI-02; kill asks for confirmation).
 * Alpenglow: one group at the end of the page header; the next step carries
 * the accent, kill sits in the overflow menu with the other rare actions. Buttons are hidden without
 * permission and disabled by the panel rules, but every request still handles
 * the panel's 403/404/409 answers (S-01).
 */
export function PowerControls({ server, header }: { server: Server; header?: boolean }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const reasonId = useId();
  const { pending, locked, error, sent, send } = usePowerCommand(server, { adopt: true });

  const canStart = canPerform(user, "server.power.start", server);
  const canStop = canPerform(user, "server.power.stop", server);
  const canRestart = canPerform(user, "server.power.restart", server);
  const canReinstall = canPerform(user, "server.settings.reinstall", server);
  // D31: kill is server.power.stop.
  const canKill = canStop;
  const blocks = powerBlocks(server);

  function blockText(block: PowerBlock): string {
    switch (block) {
      case "node_offline": {
        if (server.node_last_seen_at === null) {
          return t`The node is offline and has never connected. Power actions are unavailable.`;
        }
        const seen = formatDateTime(server.node_last_seen_at, i18n.locale);
        return t`The node is offline (last seen ${seen}). Power actions are unavailable.`;
      }
      case "provisioning_pending":
        return t`The server is still being set up on the node.`;
      case "provisioning_failed": {
        const code =
          server.provisioning_error_type !== null
            ? problemCodeFromType(server.provisioning_error_type)
            : undefined;
        const reason = code !== undefined ? problemMessage(i18n, code) : t`Unknown error.`;
        return t`Setting up the server failed: ${reason}`;
      }
      case "installing":
        return t`The server is being installed. You can start it when the install has finished.`;
      case "install_failed": {
        const code =
          server.install_error_type != null
            ? problemCodeFromType(server.install_error_type)
            : undefined;
        const reason = code !== undefined ? problemMessage(i18n, code) : t`Unknown error.`;
        // Audit J-14: whoever holds server.settings.reinstall (the owner too) can recover.
        return canReinstall
          ? t`The install failed, so the server cannot start: ${reason} You can reinstall it under Settings.`
          : t`The install failed, so the server cannot start: ${reason} Ask the server owner or an admin to reinstall it.`;
      }
      case "stopping":
        return t`The server is stopping. You can start it again when it is offline.`;
      case "starting":
        return t`The server is starting. You can restart it when it is running.`;
      case "offline":
        return t`The server is offline; there is nothing to kill.`;
      case "restoring":
        // The restore banner on the same page names the cause; saying it here too
        // would announce it twice (and wrongly while the restore only waits).
        return header === true
          ? t`Power actions are available again when the restore has finished.`
          : t`A backup is being restored. Power actions are available again when the restore has finished.`;
    }
  }

  // One reason covers the toggle; "installing", "install_failed" and "stopping" only block start.
  const toggleStarts = server.runtime_state === "offline" || server.runtime_state === "unknown";
  const reason = toggleStarts ? (blocks.start ?? blocks.stop) : (blocks.stop ?? blocks.start);
  // Restart and kill get their own line when their reason differs.
  const restartReason =
    canRestart && blocks.restart !== undefined && blocks.restart !== reason
      ? blocks.restart
      : undefined;
  const killReason =
    canKill && blocks.kill !== undefined && blocks.kill !== reason ? blocks.kill : undefined;
  const restartReasonId = `${reasonId}-restart`;
  const killReasonId = `${reasonId}-kill`;

  const hasPower = canStart || canStop || canRestart;
  const hasSftp = header === true && canPerform(user, "server.files.sftp", server);
  const hasAdmin = header === true && canPerform(user, "admin.servers.read", server);
  const canCopyId =
    header === true && (hasAdmin || canPerform(user, "server.details.read", server));
  const noPower = (
    <p className="text-sm text-balance text-muted-foreground" data-power="none" role="status">
      <Trans>You do not have permission to start or stop this server.</Trans>
    </p>
  );
  if (!hasPower && !hasSftp && !hasAdmin && !canCopyId) return noPower;

  // P-02 (TASK-0298): Start and Stop are one toggle, the primary action of
  // the group. An offline server offers Start, a running, starting or stopping
  // one Stop. An unknown state (the node has not reported yet) offers both,
  // since either could be the right next step.
  const showStart =
    canStart &&
    server.runtime_state !== "running" &&
    server.runtime_state !== "starting" &&
    server.runtime_state !== "stopping";
  const showStop = canStop && server.runtime_state !== "offline";

  const restartInMenu = header === true && showStart && server.runtime_state === "offline";
  // Below lg the menu stands beside the server's name when it would otherwise
  // sit alone in a row: with no power button at all, and with three of them.
  const inRow = [showStart, canRestart && !restartInMenu, showStop].filter(Boolean).length;
  const menuAside = header === true && (inRow === 0 || inRow === 3);
  const restartDescribedBy =
    blocks.restart === undefined
      ? undefined
      : restartReason !== undefined
        ? restartReasonId
        : reasonId;

  return (
    <div className="flex min-w-0 flex-col gap-1.5 lg:max-w-md lg:items-end lg:text-end">
      <div
        className={cn(
          "flex min-w-0 flex-wrap items-center gap-2",
          // Three buttons keep one row on the narrowest phones without their icons.
          inRow === 3 && "max-[22.4375rem]:[&>button>svg]:hidden",
        )}
        data-power-toggle={showStart ? (showStop ? "both" : "start") : showStop ? "stop" : "none"}
      >
        {showStart && (
          <Button
            // An unavailable start is neutral, so the accent never looks pressable (TASK-0433).
            variant={blocks.start !== undefined ? "outline" : "default"}
            onClick={() => void send("start")}
            disabled={blocks.start !== undefined}
            {...pendingProps(pending, locked, "start")}
            aria-describedby={blocks.start !== undefined ? reasonId : undefined}
          >
            <PlayIcon aria-hidden="true" />
            {pending === "start" ? <Trans>Starting…</Trans> : <Trans>Start</Trans>}
          </Button>
        )}
        {canRestart && !restartInMenu && (
          <Button
            variant="outline"
            onClick={() => void send("restart")}
            disabled={blocks.restart !== undefined}
            {...pendingProps(pending, locked, "restart")}
            aria-describedby={restartDescribedBy}
          >
            <RotateCwIcon aria-hidden="true" />
            {pending === "restart" ? <Trans>Restarting…</Trans> : <Trans>Restart</Trans>}
          </Button>
        )}
        {showStop && (
          <Button
            variant="outline"
            className={header === true ? "text-destructive" : undefined}
            onClick={() => void send("stop")}
            disabled={blocks.stop !== undefined}
            {...pendingProps(pending, locked, "stop")}
            aria-describedby={blocks.stop !== undefined ? reasonId : undefined}
          >
            <SquareIcon aria-hidden="true" />
            {pending === "stop" ? <Trans>Stopping…</Trans> : <Trans>Stop</Trans>}
          </Button>
        )}
        {(canKill || (canRestart && restartInMenu) || canCopyId || hasAdmin || hasSftp) && (
          <ServerActionMenu
            server={server}
            header={header === true}
            aside={menuAside}
            canKill={canKill}
            killDisabled={blocks.kill !== undefined || locked}
            killDescribedBy={
              blocks.kill === undefined
                ? undefined
                : killReason !== undefined
                  ? killReasonId
                  : reasonId
            }
            onKill={() => send("kill")}
            onRestart={canRestart && restartInMenu ? () => void send("restart") : undefined}
            restartDisabled={blocks.restart !== undefined || locked}
            restartDescribedBy={restartDescribedBy}
            canCopyId={canCopyId}
            hasAdmin={hasAdmin}
            hasSftp={hasSftp}
          />
        )}
      </div>
      <div className="contents">
        {!hasPower && noPower}
        {hasPower && reason !== undefined && (
          <p
            id={reasonId}
            role="status"
            className={cn(
              "text-sm text-balance text-muted-foreground",
              // On a phone the incident callout right below says the same with
              // the next step; here the sentence stays as the buttons' description.
              header === true &&
                reason === "node_offline" &&
                server.node_maintenance !== true &&
                "max-sm:sr-only",
            )}
          >
            {blockText(reason)}
          </p>
        )}
        {restartReason !== undefined && (
          <p id={restartReasonId} role="status" className="text-sm text-muted-foreground">
            {blockText(restartReason)}
          </p>
        )}
        {/* Kill lives in the menu; its own reason is the menu item's description only. */}
        {killReason !== undefined && (
          <p id={killReasonId} className="sr-only">
            {blockText(killReason)}
          </p>
        )}
        {error !== undefined && (
          <Alert variant="destructive">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        {/* What became of a power command is for whoever may give one. */}
        {hasPower && <PowerStatus server={server} sent={sent} />}
      </div>
    </div>
  );
}

/**
 * TASK-0433 (AC-04, patterns.md "Keyboard and focus"): while a command is
 * pending the buttons stay focusable with `aria-disabled` (the focus does not
 * fall to the page); the pressed one is also `aria-busy`.
 */
function pendingProps(
  pending: PowerAction | undefined,
  locked: boolean,
  action: PowerAction,
): { "aria-disabled"?: true; "aria-busy"?: true } {
  if (!locked && pending === undefined) return {};
  return pending === action
    ? { "aria-disabled": true, "aria-busy": true }
    : { "aria-disabled": true };
}

/**
 * The overflow of the power group (MWG `menu`): "Kill" as a menu item that
 * opens the confirmation. The dialog returns the focus to the menu button.
 */
function ServerActionMenu({
  server,
  header,
  aside,
  canKill,
  killDisabled,
  killDescribedBy,
  onKill,
  onRestart,
  restartDisabled,
  restartDescribedBy,
  canCopyId,
  hasAdmin,
  hasSftp,
}: {
  server: Server;
  header: boolean;
  /** Below lg: at the end of the title row instead of after the buttons. */
  aside: boolean;
  canKill: boolean;
  killDisabled: boolean;
  killDescribedBy: string | undefined;
  onKill: () => Promise<string | undefined>;
  onRestart: (() => void) | undefined;
  restartDisabled: boolean;
  restartDescribedBy: string | undefined;
  canCopyId: boolean;
  hasAdmin: boolean;
  hasSftp: boolean;
}) {
  const { t } = useLingui();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const { copy, status } = useMenuCopy();
  const label = canKill ? t`More power actions` : t`More server actions`;
  const params = { serverId: server.id };

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger
          ref={triggerRef}
          render={
            <Button
              variant={header ? "ghost" : "outline"}
              size="icon"
              className={cn("size-10", aside && "max-lg:absolute max-lg:top-0 max-lg:right-0")}
              data-menu-aside={aside ? "" : undefined}
              aria-label={label}
              title={label}
            />
          }
        >
          <EllipsisIcon aria-hidden="true" />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-auto min-w-48">
          {onRestart !== undefined && (
            <DropdownMenuItem
              onClick={onRestart}
              disabled={restartDisabled}
              aria-describedby={restartDescribedBy}
            >
              <RotateCwIcon aria-hidden="true" />
              <Trans>Restart</Trans>
            </DropdownMenuItem>
          )}
          {canKill && (
            <DropdownMenuItem
              variant="destructive"
              disabled={killDisabled}
              aria-describedby={killDescribedBy}
              onClick={() => setOpen(true)}
            >
              <SkullIcon aria-hidden="true" />
              <Trans>Kill</Trans>
            </DropdownMenuItem>
          )}
          {canCopyId && (
            <DropdownMenuItem onClick={() => copy(server.id)}>
              <CopyIcon aria-hidden="true" />
              <Trans>Copy the server ID</Trans>
            </DropdownMenuItem>
          )}
          {hasSftp && (
            <DropdownMenuLinkItem
              render={<Link to="/servers/$serverId/settings" params={params} />}
              data-rail-link="sftp"
            >
              <KeyRoundIcon aria-hidden="true" />
              <Trans>Connection (SFTP)</Trans>
            </DropdownMenuLinkItem>
          )}
          {hasAdmin && (
            <DropdownMenuLinkItem
              render={
                <Link to="/servers/$serverId/settings" params={params} hash="server-install" />
              }
              data-rail-link="admin"
            >
              <ShieldIcon aria-hidden="true" />
              <Trans>Install and lifecycle (admin)</Trans>
            </DropdownMenuLinkItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      {canCopyId && status}
      {canKill && (
        <ConfirmDialog
          open={open}
          onOpenChange={setOpen}
          finalFocus={triggerRef}
          title={t`Kill ${server.name}?`}
          description={
            <Trans>
              The server process ends at once, without saving. Use it only when a normal stop does
              not work; unsaved progress is lost.
            </Trans>
          }
          confirmLabel={t`Kill now`}
          pendingLabel={t`Killing…`}
          destructive
          onConfirm={onKill}
        />
      )}
    </>
  );
}

/**
 * TASK-0292 (P-02): the start call to action inside an offline console, at the
 * end of its command row. Shown only while starting is the obvious next step
 * (not in a crash loop); its name differs from the group's "Start" so both
 * stay findable.
 */
export function StartServerAction({ server }: { server: Server }) {
  const user = useCurrentUser();
  const { pending, locked, error, send } = usePowerCommand(server);
  const blocks = powerBlocks(server);
  if (
    !canPerform(user, "server.power.start", server) ||
    blocks.start !== undefined ||
    server.crash_locked === true ||
    server.runtime_state !== "offline"
  ) {
    return null;
  }
  return (
    <div className="flex shrink-0 flex-col items-end gap-1">
      {/* Outline: the power group's Start already carries the page's one accent. */}
      <Button
        variant="outline"
        size="sm"
        className="h-8"
        onClick={() => void send("start")}
        {...pendingProps(pending, locked, "start")}
      >
        <PlayIcon aria-hidden="true" />
        {pending === "start" ? <Trans>Starting…</Trans> : <Trans>Start the server</Trans>}
      </Button>
      {error !== undefined && (
        <p role="alert" className="text-sm text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

/**
 * TASK-0433 (AC-03): "Restart" in the console's crash summary. The server is
 * offline after the crash, so this sends a start. Outline, like
 * StartServerAction: the power group's Start already carries the one accent.
 */
export function RestartAfterCrashAction({ server }: { server: Server }) {
  const user = useCurrentUser();
  const { pending, locked, error, send } = usePowerCommand(server);
  const blocks = powerBlocks(server);
  if (!canPerform(user, "server.power.start", server) || blocks.start !== undefined) return null;
  return (
    <>
      <Button
        variant="outline"
        onClick={() => void send("start")}
        {...pendingProps(pending, locked, "start")}
      >
        <RotateCwIcon aria-hidden="true" />
        {pending === "start" ? <Trans>Starting…</Trans> : <Trans>Restart</Trans>}
      </Button>
      {error !== undefined && (
        <p role="alert" className="w-full text-sm text-destructive">
          {error}
        </p>
      )}
    </>
  );
}

/** `last_command` with its status until it resolves, including the failure type (D18). */
export function LastCommandStatus({
  command,
  feedback,
}: {
  command: LastCommand | null;
  /** TASK-0433: this page's own words for the command it sent, in the same status line. */
  feedback?: string | undefined;
}) {
  const { t, i18n } = useLingui();
  if (feedback !== undefined) {
    return (
      <p role="status" data-power-status="" className="w-full text-sm text-muted-foreground">
        {feedback}
      </p>
    );
  }
  if (command === null) {
    return <p role="status" className="sr-only" />;
  }

  let action: string;
  switch (command.action) {
    case "start":
      action = t`Start`;
      break;
    case "stop":
      action = t`Stop`;
      break;
    case "create":
      action = t`Create`;
      break;
    case "install":
      action = t`Install`;
      break;
    case "reinstall":
      action = t`Reinstall`;
      break;
    case "restart":
      action = t`Restart`;
      break;
    case "kill":
      action = t`Kill`;
      break;
  }
  let status: string;
  switch (command.status) {
    case "pending":
      status = t`waiting to be sent`;
      break;
    case "sent":
      status = t`sent to the node`;
      break;
    case "accepted":
      status = t`accepted by the node`;
      break;
    case "succeeded":
      status = t`succeeded`;
      break;
    case "failed":
      status = t`failed`;
      break;
    case "expired":
      status = t`expired`;
      break;
  }
  const code = command.error_type !== null ? problemCodeFromType(command.error_type) : undefined;
  const failed = command.status === "failed" || command.status === "expired";
  const detail =
    code !== undefined
      ? problemMessage(i18n, code)
      : command.status === "expired"
        ? problemMessage(i18n, "command_expired")
        : undefined;

  return (
    <p
      role="status"
      data-command-status={command.status}
      className={cn(
        "w-full text-sm text-balance",
        failed ? "text-destructive" : "text-muted-foreground",
      )}
    >
      <span className="font-medium">{t`Last command: ${action}, ${status}.`}</span>
      {failed && detail !== undefined && (
        <>
          {" "}
          <span>{detail}</span> {code !== undefined && <ErrorCodeDisclosure code={code} />}
          {code === "command_lost" && <> {t`Still checking for a late result.`}</>}
        </>
      )}
    </p>
  );
}

/**
 * TASK-0292 (AC-02): a problem code is machine data, so it sits behind a small
 * disclosure button after the readable message (inline, so it fits in a <p>).
 */
export function ErrorCodeDisclosure({ code }: { code: string }) {
  const { t } = useLingui();
  const id = useId();
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => setOpen((value) => !value)}
        className="relative rounded-sm text-xs text-muted-foreground underline decoration-dotted after:absolute after:-inset-x-2 after:-inset-y-1.5 pointer-coarse:after:-inset-y-3.5 underline-offset-4 hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring"
      >
        {t`Error code`}
      </button>{" "}
      <code id={id} hidden={!open} translate="no" className="text-xs">
        ({code})
      </code>
    </>
  );
}
