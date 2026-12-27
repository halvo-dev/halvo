import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  CopyIcon,
  EllipsisIcon,
  KeyRoundIcon,
  PlayIcon,
  RotateCwIcon,
  ShieldIcon,
  SkullIcon,
  SquareIcon,
} from "lucide-react";
import { type RefObject, useEffect, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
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
import { useCommandText } from "@/features/servers/power-command-text";
import {
  isPowerPending,
  type PowerAction,
  sendPower,
  usePowerRequest,
} from "@/features/servers/power-request";
import {
  mayRestartByItself,
  type PowerBlock,
  powerBlocks,
  serverKeys,
} from "@/features/servers/server-queries";
import { pageHeading, useFocusKeeper } from "@/lib/action-focus";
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
function usePowerCommand(server: Server, options: { header?: boolean } = {}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  // This component's own request. `locked`: any request for this server that is
  // still unanswered, also one sent on the tab before this one.
  const [own, setOwn] = useState<PowerAction | undefined>(undefined);
  const request = usePowerRequest(server.id);
  const locked = request?.status === "pending";
  // The header that mounts while a request is unanswered takes it over: it
  // names the action (`PowerFailure` says when it was refused). Its sender is gone.
  const [adopted] = useState(() =>
    options.header === true && locked ? request.submittedAt : undefined,
  );
  const taken = locked && request.submittedAt === adopted ? request : undefined;
  const pending = own ?? taken?.action;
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
        const accepted = await sendPower(queryClient, server.id, action, {
          header: options.header === true,
          previousId,
        });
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

  return { pending, locked, error, sent, send };
}

/** How long a finished command is confirmed. The state pill keeps saying where the server is. */
export const SUCCESS_SHOWN_MS = 10_000;

/**
 * TASK-0433 (AC-04): what the power group's one status line says about a
 * command. After this page sent one it says so ("Stop command sent …") and then
 * names the state the server reached; a command from elsewhere is followed by
 * its progress (D18). A success is said for a moment and then makes room; a
 * failure is not said here but in the notice below the tabs (`PowerFailure`).
 */
function useCommandLine(server: Server, sent: SentCommand | undefined): string | undefined {
  const { t } = useLingui();
  const commandText = useCommandText();
  const command = server.last_command;
  // Commands this page saw on their way: only their success is news.
  const [followed, setFollowed] = useState<string | undefined>(undefined);
  const moving =
    command !== null &&
    (command.status === "pending" ||
      command.status === "sent" ||
      command.status === "accepted" ||
      // Provisional: a late result may still arrive (D18).
      (command.status === "failed" &&
        command.error_type !== null &&
        problemCodeFromType(command.error_type) === "command_lost"));
  if (moving && followed !== command.id) setFollowed(command.id);
  // Matched by ID (review should-fix 4): until the resource shows our command
  // (it still shows the one before), say that it was sent; then its progress
  // (D18); once it succeeded, the state it reached. A newer command from
  // elsewhere takes over the line.
  const ours = sent !== undefined && command !== null && command.id === sent.id;
  const waiting = sent !== undefined && (command === null || command.id === sent.previousId);
  const done =
    command?.status === "succeeded" && !waiting && (ours || followed === command.id)
      ? command.id
      : undefined;
  const [told, setTold] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (done === undefined) return;
    const timer = setTimeout(() => setTold(done), SUCCESS_SHOWN_MS);
    return () => clearTimeout(timer);
  }, [done]);

  if (waiting) {
    switch (sent.action) {
      case "start":
        return t`Start command sent. Waiting for the server…`;
      case "stop":
        return t`Stop command sent. Waiting for the server…`;
      case "restart":
        return t`Restart command sent. Waiting for the server…`;
      case "kill":
        return t`Kill command sent. Waiting for the server…`;
    }
  }
  if (command === null) return undefined;
  if (command.status === "succeeded") {
    if (done === undefined || told === done) return undefined;
    if (ours) {
      // The start time limit ended the command, not the start.
      if (
        (sent.action === "start" || sent.action === "restart") &&
        server.runtime_state === "starting"
      ) {
        return t`The server is still starting.`;
      }
      switch (sent.action) {
        case "start":
          return t`The server is running.`;
        case "stop":
          return t`The server is stopped.`;
        case "restart":
          return t`The server was restarted.`;
        case "kill":
          return t`The server process was ended.`;
      }
    }
  } else if (command.status === "failed" || command.status === "expired") {
    return undefined;
  }
  return commandText(command.action, command.status);
}

/** Blocks that another notice on the same page already explains, with the way out. */
const EXPLAINED_BELOW: ReadonlySet<PowerBlock> = new Set([
  "node_offline",
  "restoring",
  "provisioning_failed",
  "install_failed",
]);

/** Blocks that end by themselves in a moment: the button keeps its place and the focus. */
const PASSING: ReadonlySet<PowerBlock> = new Set(["starting", "stopping"]);

/**
 * Start/stop buttons (SPEC-0001 § Behavior 5, § State machine panel rules),
 * restart and kill (SPEC-0005 D31, P-UI-02; kill asks for confirmation).
 * Alpenglow: one group at the end of the page header; the next step carries
 * the accent, kill sits in the overflow menu with the other rare actions. Buttons are hidden without
 * permission and disabled by the panel rules, but every request still handles
 * the panel's 403/404/409 answers (S-01).
 */
export function PowerControls({
  server,
  overview,
}: {
  server: Server;
  /** On the overview: say that the viewer may not use power actions. */
  overview?: boolean | undefined;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const reasonId = useId();
  const { pending, locked, sent, send } = usePowerCommand(server, { header: true });
  const commandLine = useCommandLine(server, sent);
  const toggleRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLButtonElement>(null);
  // A button that leaves the row (no right to start what was stopped, Restart
  // moving into the menu) hands the focus on.
  const keeper = useFocusKeeper(toggleRef, menuRef, pageHeading);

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
        return t`The server is starting. You can restart it when it is running or its startup timeout is over.`;
      case "offline":
        return t`The server is offline; there is nothing to kill.`;
      case "restoring":
        // The restore banner on the same page names the cause.
        return t`Power actions are available again when the restore has finished.`;
    }
  }

  // TASK-0653: why the node starts the server by itself; without the field (an
  // older node) only that it may. A time that has passed says nothing. Who may
  // not stop the server reads the reason alone.
  function pendingStartText(): string {
    const waiting = server.pending_start;
    if (waiting == null) return t`Stop cancels an automatic restart that is still waiting.`;
    const next = waiting.next_attempt_at;
    const time =
      next !== null && Date.parse(next) > Date.now()
        ? formatDateTime(next, i18n.locale)
        : undefined;
    if (!canStop) {
      if (waiting.reason === "host_restart") {
        return time !== undefined
          ? t`The node was restarted. The server starts again at ${time}.`
          : t`The node was restarted. The server starts again by itself.`;
      }
      return time !== undefined
        ? t`The server crashed and starts again at ${time}.`
        : t`The server crashed and starts again by itself.`;
    }
    if (waiting.reason === "host_restart") {
      return time !== undefined
        ? t`The node was restarted. The server starts again at ${time}. Stop cancels this start.`
        : t`The node was restarted. The server starts again by itself. Stop cancels this start.`;
    }
    return time !== undefined
      ? t`The server crashed and starts again at ${time}. Stop cancels this start.`
      : t`The server crashed and starts again by itself. Stop cancels this start.`;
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
  const restartNoteId = `${reasonId}-auto`;

  const hasPower = canStart || canStop || canRestart;
  const hasSftp = canPerform(user, "server.files.sftp", server);
  const hasAdmin = canPerform(user, "admin.servers.read", server);
  const canCopyId = hasAdmin || canPerform(user, "server.details.read", server);
  const hasMenu = canKill || canRestart || canCopyId || hasAdmin || hasSftp;
  if (!hasPower && !hasMenu && overview !== true) return null;

  // P-02 (TASK-0298): Start and Stop are one toggle, the primary action of
  // the group. An offline server offers Start, a running, starting or stopping
  // one Stop. An unknown state (the node has not reported yet) offers both,
  // since either could be the right next step.
  const showStart =
    canStart &&
    server.runtime_state !== "running" &&
    server.runtime_state !== "starting" &&
    server.runtime_state !== "stopping";
  // TASK-0643: after a crash or a restart of its host the node may be about to
  // start it again, so Stop stands beside Start. Start stays the toggle: it is
  // there before the crash is reported and after the stop, and must not turn
  // into Stop under the pointer or the focus.
  const restarts = mayRestartByItself(server);
  const mayRestart = canStop && restarts;
  // TASK-0653: the reported reason is for everybody. Without a power button the
  // overview says it, like the missing permission.
  const showRestartNote =
    mayRestart || (restarts && server.pending_start != null && (hasPower || overview === true));
  const showStop = canStop && (server.runtime_state !== "offline" || mayRestart);
  const startIsToggle = !showStop || mayRestart;

  const restartInMenu = showStart && server.runtime_state === "offline";
  // Below lg the menu stands beside the server's name when it would otherwise
  // sit alone in a row: with no power button at all, and with three of them.
  const inRow = [showStart, canRestart && !restartInMenu, showStop].filter(Boolean).length;
  const menuAside = inRow === 0 || inRow === 3;
  const restartDescribedBy =
    blocks.restart === undefined
      ? undefined
      : restartReason !== undefined
        ? restartReasonId
        : reasonId;

  function buttonState(action: "start" | "stop" | "restart") {
    const block = blocks[action];
    const passing = block !== undefined && PASSING.has(block);
    return {
      disabled: block !== undefined && !passing,
      ...(passing ? ({ "aria-disabled": true } as const) : {}),
      ...pendingProps(pending, locked, action),
      onClick: () => {
        if (block === undefined) void send(action);
      },
    };
  }

  // One line under the buttons: what the command is doing, else why a button
  // is unavailable. The others stay as the buttons' descriptions only.
  const reasons = [
    { id: reasonId, block: hasPower ? reason : undefined },
    { id: restartReasonId, block: restartReason },
  ].flatMap(({ id, block }) => (block !== undefined ? [{ id, block }] : []));
  const shownReason =
    commandLine === undefined
      ? reasons.find(({ block }) => !EXPLAINED_BELOW.has(block))?.id
      : undefined;
  const lineClass = "text-xs text-muted-foreground sm:text-[13px]/5";

  return (
    <div
      className={cn(
        "flex min-w-0 flex-col gap-1 lg:items-end lg:text-end",
        // The column keeps its width whether its line speaks or not: the name
        // beside it never wraps anew, and the text is never squeezed for a frame.
        hasPower && inRow > 0 && "lg:w-[26.5rem]",
        // Between phone and desktop the line has room beside the buttons; zoomed
        // in it goes below them, whether it speaks or not.
        inRow > 0 &&
          "sm:max-lg:grow sm:max-lg:flex-row sm:max-lg:flex-wrap sm:max-lg:items-center sm:max-lg:gap-x-3",
      )}
    >
      <div
        className={cn(
          // The power actions keep their labels with every button style (TASK-0600).
          "keeps-label flex min-w-0 shrink-0 flex-wrap items-center gap-2",
          // Three buttons keep one row on the narrowest phones without their icons.
          inRow === 3 && "max-[22.4375rem]:[&>button>svg]:hidden",
        )}
        {...keeper}
        data-power-toggle={showStart ? (showStop ? "both" : "start") : showStop ? "stop" : "none"}
      >
        {showStart && (
          <Button
            // Start and Stop are one toggle: the same element, so the focus
            // stays on it when the server changes over.
            key={startIsToggle ? "toggle" : "start"}
            ref={startIsToggle ? toggleRef : undefined}
            // An unavailable start is neutral, so the accent never looks pressable (TASK-0433).
            variant={blocks.start !== undefined ? "outline" : "default"}
            {...buttonState("start")}
            aria-describedby={blocks.start !== undefined ? reasonId : undefined}
          >
            <PlayIcon aria-hidden="true" />
            {pending === "start" ? <Trans>Starting…</Trans> : <Trans>Start</Trans>}
          </Button>
        )}
        {canRestart && !restartInMenu && (
          <Button
            key="restart"
            variant="outline"
            {...buttonState("restart")}
            aria-describedby={restartDescribedBy}
          >
            <RotateCwIcon aria-hidden="true" />
            {pending === "restart" ? <Trans>Restarting…</Trans> : <Trans>Restart</Trans>}
          </Button>
        )}
        {showStop && (
          <Button
            key={showStart && startIsToggle ? "stop" : "toggle"}
            ref={showStart && startIsToggle ? undefined : toggleRef}
            variant="outline"
            className="text-destructive"
            {...buttonState("stop")}
            aria-describedby={
              blocks.stop !== undefined ? reasonId : mayRestart ? restartNoteId : undefined
            }
          >
            <SquareIcon aria-hidden="true" />
            {pending === "stop" ? <Trans>Stopping…</Trans> : <Trans>Stop</Trans>}
          </Button>
        )}
        {hasMenu && (
          <ServerActionMenu
            key="menu"
            triggerRef={menuRef}
            server={server}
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
      {/* The line's place is always there, so nothing below moves when it speaks. */}
      <div
        className={cn(
          hasPower && inRow > 0 && "min-h-4 min-w-0 sm:min-h-5 sm:max-lg:flex-[1_1_12rem]",
        )}
        data-power-line=""
      >
        {/* A suspended server's banner says it for everybody. */}
        {!hasPower && overview === true && server.suspended !== true && (
          <p className={lineClass} data-power="none" role="status">
            <Trans>You do not have permission to start or stop this server.</Trans>
          </p>
        )}
        {reasons.map(({ id, block }) => (
          <p key={id} id={id} role="status" className={id === shownReason ? lineClass : "sr-only"}>
            {blockText(block)}
          </p>
        ))}
        {showRestartNote && (
          <p
            id={restartNoteId}
            role="status"
            data-power-note="automatic-restart"
            className={
              (commandLine === undefined || !hasPower) && shownReason === undefined
                ? lineClass
                : "sr-only"
            }
          >
            {pendingStartText()}
          </p>
        )}
        {/* Kill lives in the menu; its own reason is the menu item's description only. */}
        {killReason !== undefined && (
          <p id={killReasonId} className="sr-only">
            {blockText(killReason)}
          </p>
        )}
        {/* What became of a power command is for whoever may give one. */}
        {hasPower && (
          <p
            role="status"
            data-power-status=""
            className={commandLine !== undefined ? lineClass : "sr-only"}
          >
            {commandLine}
          </p>
        )}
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
  triggerRef,
  server,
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
  triggerRef: RefObject<HTMLButtonElement | null>;
  server: Server;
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
  const [open, setOpen] = useState(false);
  const { copy, status } = useMenuCopy();
  // Not only power: the ID, SFTP and the admin's part are here too.
  const label = t`More server actions`;
  const params = { serverId: server.id };

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger
          ref={triggerRef}
          render={
            <Button
              variant="ghost"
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
        className="keeps-label h-8"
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
        className="keeps-label"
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

/**
 * A failed `last_command` in one line, for a row of the server list; the server
 * page says it in the notice below its tabs (`PowerFailure`).
 */
export function LastCommandStatus({ command }: { command: LastCommand | null }) {
  const { t, i18n } = useLingui();
  const commandText = useCommandText();
  if (command === null) return <p role="status" className="sr-only" />;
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
      <span className="font-medium">{commandText(command.action, command.status)}</span>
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
