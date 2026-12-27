import { useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CopyIcon, FolderIcon, PlayIcon, SquareIcon, TerminalIcon } from "lucide-react";
import { type ReactNode, useEffect, useState } from "react";
import { Button, buttonVariants } from "@/components/ui/button";
import { useMenuCopy } from "@/components/ui/copy-button";
import {
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuLinkItem,
} from "@/components/ui/dropdown-menu";
import { RowMenu } from "@/components/ui/row-menu";
import { dropStart, noteStart, peekStart } from "@/features/console/power-intent";
import { LastCommandStatus } from "@/features/servers/power-controls";
import { isPowerPending, sendPower, usePowerRequest } from "@/features/servers/power-request";
import { type AddressAllocation, gameAddress } from "@/features/servers/server-address";
import {
  mayRestartByItself,
  powerBlocks,
  serverKeys,
  serverQueryOptions,
} from "@/features/servers/server-queries";
import { AdvisoryMenuGroup, type ServerAdvisory } from "@/features/servers/server-ui";
import { ApiError, type Server } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

// TASK-0278 AC-02: the three things people open a server for, right in the
// list: the console, start or stop, and the files. Each one is hidden without
// its permission (the panel still checks every request, S-01) and start/stop
// follow the same panel rules as the server page (`powerBlocks`).
//
// TASK-0432 AC-02: the row says what happened. The power button stays
// focusable while its command is pending or blocked (`aria-disabled`, patterns
// "Keyboard and focus"), so the focus never falls to the page; a status line
// in the row reads "Start command sent …", then the new state. A failed
// command reuses the server page's `LastCommandStatus`; a refused request is
// an alert line as before. The same actions sit in the row menu.

type PowerAction = "start" | "stop";

/** How long the row keeps asking for the new state after a command was sent. */
const FOLLOW_MS = 60_000;
const FOLLOW_EVERY_MS = 2_500;

type Phase =
  | { kind: "idle" }
  | { kind: "sending"; action: PowerAction; id: number }
  | {
      kind: "sent";
      action: PowerAction;
      /** The same ID as the `sending` phase: one command of this viewer. */
      id: number;
      commandId: string | undefined;
      at: number;
      /** Sent to an offline server (TASK-0643): only the command's result says that it is done. */
      offline: boolean;
      /** The row stopped following after FOLLOW_MS without a result. */
      timedOut: boolean;
      /** The held button was handed back (focus moved first if needed). */
      released: boolean;
    }
  | { kind: "refused"; message: string };

export interface QuickPower {
  /** The action the toggle shows: the tracked one, else stop for a live server, start otherwise. */
  action: PowerAction;
  allowed: boolean;
  /** Pending, followed or blocked: the button stays focusable but does nothing. */
  inert: boolean;
  /** The command is being sent or followed: the button names it ("Starting…"). */
  pending: boolean;
  phase: Phase;
  send: () => void;
  /**
   * TASK-0643: Stop beside Start for an offline server that may start again by
   * itself; undefined where the server page would not offer it either.
   */
  stop: (() => void) | undefined;
}

/**
 * One server's start/stop toggle with its pending state and its follow-up
 * (AC-02). While a command is sent and followed, the toggle keeps showing that
 * command, disabled with `aria-disabled`, even when the new state would offer
 * an action the viewer may not take (start-only or stop-only rights). Once the
 * status line has resolved, a toggle that is no longer allowed goes away, and
 * if it held the focus, the focus moves to the row menu first.
 */
export function useQuickPower(server: Server): QuickPower {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const [phase, setPhase] = useState<Phase>({ kind: "idle" });
  const live = server.runtime_state === "running" || server.runtime_state === "starting";
  const current: PowerAction = live ? "stop" : "start";
  const allowedNow = canPerform(user, live ? "server.power.stop" : "server.power.start", server);
  const resolved =
    phase.kind === "sent" &&
    (reached(server, phase) || failed(server, phase.commandId) || phase.timedOut);
  const tracking = phase.kind === "sending" || (phase.kind === "sent" && !resolved);
  const holding = tracking || (phase.kind === "sent" && !phase.released);
  const action: PowerAction =
    holding && (phase.kind === "sending" || phase.kind === "sent") ? phase.action : current;
  const allowed = holding || allowedNow;
  const blocked = powerBlocks(server)[action] !== undefined;
  const mayStop =
    !holding && mayRestartByItself(server) && canPerform(user, "server.power.stop", server);
  // A request sent on the server's own page is still unanswered.
  const locked = usePowerRequest(server.id)?.status === "pending";

  // The list has no live channel: while a sent command has not reached its
  // state, the row reads the server and the list now and then, for at most a
  // minute.
  useEffect(() => {
    if (phase.kind !== "sent" || resolved) return;
    const timer = window.setInterval(() => {
      if (Date.now() - phase.at > FOLLOW_MS) {
        window.clearInterval(timer);
        setPhase({ ...phase, timedOut: true });
        return;
      }
      // The server's own resource first (the panel's freshest view of it),
      // then the list the row is drawn from.
      void queryClient
        .fetchQuery({ ...serverQueryOptions(server.id), staleTime: 0 })
        .catch(() => undefined)
        .then(() => queryClient.invalidateQueries({ queryKey: serverKeys.list() }));
    }, FOLLOW_EVERY_MS);
    return () => window.clearInterval(timer);
  }, [resolved, phase, queryClient, server.id]);

  // TASK-0442 review B1: a start that failed, expired or was given up no
  // longer explains a later start; its shared note goes (power-intent.ts).
  const startGaveUp =
    phase.kind === "sent" &&
    phase.action === "start" &&
    (failed(server, phase.commandId) || phase.timedOut);
  useEffect(() => {
    if (startGaveUp) dropStart(server.id);
  }, [startGaveUp, server.id]);

  // Hand the held toggle back once the status line has resolved. If it held
  // the focus and the viewer may not take the next action, the focus goes to
  // the row menu before the button disappears (never to the page).
  useEffect(() => {
    if (phase.kind !== "sent" || !resolved || phase.released) return;
    const id = CSS.escape(server.id);
    const row = document.querySelector(`[data-server-row="${id}"], [data-server-card="${id}"]`);
    const held = row?.querySelector("[data-power]");
    if (!allowedNow && held !== undefined && held !== null && document.activeElement === held) {
      row?.querySelector<HTMLElement>("[data-row-menu]")?.focus();
    }
    setPhase({ ...phase, released: true });
  }, [phase, resolved, allowedNow, server.id]);

  function send(chosen: PowerAction) {
    if (holding || isPowerPending(queryClient, server.id)) return;
    const offline = server.runtime_state === "offline";
    // TASK-0442: the shared start note (power-intent.ts), so the console head
    // also knows this viewer started it; its ID arms the row's first light.
    const id = chosen === "start" ? noteStart(server.id) : Date.now();
    setPhase({ kind: "sending", action: chosen, id });
    void attempt(
      async () => {
        const answer = await sendPower(queryClient, server.id, chosen);
        setPhase({
          kind: "sent",
          action: chosen,
          id,
          commandId: answer.command_id,
          at: Date.now(),
          offline,
          timedOut: false,
          released: false,
        });
      },
      {
        onError: (failure) => {
          if (chosen === "start") dropStart(server.id);
          const code = failure instanceof ApiError ? failure.code : undefined;
          setPhase({
            kind: "refused",
            message:
              code !== undefined
                ? problemMessage(i18n, code)
                : t`The command could not be sent. Try again.`,
          });
        },
        onSettled: async () => {
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: serverKeys.list() }),
            queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) }),
          ]);
        },
      },
    );
  }

  return {
    action,
    allowed,
    inert: tracking || blocked || locked,
    pending: tracking,
    phase,
    send: () => {
      if (!blocked && allowed) send(action);
    },
    stop: mayStop && !locked ? () => send("stop") : undefined,
  };
}

/**
 * TASK-0442: the ID of this viewer's start command while it is sent or
 * followed, for the row's "first light" (`useFirstLight`); undefined
 * otherwise.
 */
export function startCommandId(phase: Phase, serverId: string): number | undefined {
  if ((phase.kind !== "sending" && phase.kind !== "sent") || phase.action !== "start") {
    return undefined;
  }
  // Only while the shared note of this very command is fresh (review B1/B2):
  // a failed, expired or given-up start has dropped it, a late one has aged.
  return peekStart(serverId) === phase.id ? phase.id : undefined;
}

function reached(server: Server, sent: Extract<Phase, { kind: "sent" }>): boolean {
  if (sent.action === "start") return server.runtime_state === "running";
  if (server.runtime_state !== "offline") return false;
  // It was offline before, so that state alone does not say that the stop ran.
  const command = server.last_command;
  return !sent.offline || (command?.id === sent.commandId && command?.status === "succeeded");
}

function failed(server: Server, commandId: string | undefined): boolean {
  const command = server.last_command;
  return (
    command !== null &&
    command.id === commandId &&
    (command.status === "failed" || command.status === "expired")
  );
}

/**
 * The row's status line (`role="status"`, always in the DOM so the first
 * message is announced) and the refusal as an alert line.
 */
export function QuickPowerStatus({
  server,
  phase,
  quiet,
}: {
  server: Server;
  phase: QuickPower["phase"];
  /**
   * TASK-0442: the row shows the result in its own words ("Running since
   * just now"), so the line is only read, not shown. It stays the one
   * announcement (no second live region).
   */
  quiet?: boolean;
}) {
  const { t } = useLingui();
  if (phase.kind === "refused") {
    return (
      <p role="alert" className="relative z-10 text-xs break-words text-destructive">
        {phase.message}
      </p>
    );
  }
  if (phase.kind === "sent" && failed(server, phase.commandId)) {
    return (
      <div className="relative z-10 text-xs [&_p]:text-xs" data-power-status="failed">
        <LastCommandStatus command={server.last_command} />
      </div>
    );
  }
  let text = "";
  if (phase.kind === "sending") {
    text =
      phase.action === "start" ? t`Sending the start command …` : t`Sending the stop command …`;
  } else if (phase.kind === "sent") {
    if (reached(server, phase)) {
      text = phase.action === "start" ? t`Running now.` : t`Stopped.`;
    } else {
      text = phase.action === "start" ? t`Start command sent …` : t`Stop command sent …`;
    }
  }
  return (
    <p
      role="status"
      data-power-status={phase.kind}
      className={cn(
        "relative z-10 text-xs break-words text-muted-foreground empty:sr-only",
        quiet === true && "sr-only",
      )}
    >
      {text}
    </p>
  );
}

/** Pending and blocked look like `disabled`, but stay in the tab order. */
const inertClass = "aria-disabled:cursor-not-allowed aria-disabled:opacity-55";

/**
 * The row's action group: icon buttons named by their action inside a group
 * named after the server. Hidden until the row is hovered or holds focus on
 * devices that hover; always shown on touch screens (the caller decides).
 */
export function ServerQuickActions({
  server,
  power,
  named,
}: {
  server: Server;
  power: QuickPower;
  /** A card: the console is a text link, the other actions stay icons. */
  named?: boolean;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canConsole = canPerform(user, "server.console.read", server);
  const canFiles = canPerform(user, "server.files.read", server);
  if (!canConsole && !canFiles && !power.allowed) return null;

  const name = server.name;
  const linkClass = cn(buttonVariants({ variant: "ghost", size: "icon" }), "relative z-10 size-8");
  const powerLabel = power.pending
    ? power.action === "stop"
      ? t`Stopping…`
      : t`Starting…`
    : power.action === "stop"
      ? t`Stop`
      : t`Start`;
  return (
    // The group names the server, so each action keeps its short name.
    <fieldset
      aria-label={t`Actions for ${name}`}
      className="m-0 flex min-w-0 items-center gap-0.5 border-0 p-0"
      data-quick-actions="row"
    >
      {canConsole && named === true && (
        <Link
          to="/servers/$serverId"
          params={{ serverId: server.id }}
          className={cn(
            buttonVariants({ variant: "link", size: "sm" }),
            "relative z-10 mr-1 -ml-1.5 h-8 gap-1.5 px-1.5 text-sm [&_svg:not([class*='size-'])]:size-4",
          )}
        >
          <TerminalIcon aria-hidden="true" />
          {t`Open console`}
        </Link>
      )}
      {canConsole && named !== true && (
        <Link
          to="/servers/$serverId"
          params={{ serverId: server.id }}
          className={linkClass}
          aria-label={t`Console`}
          title={t`Console`}
        >
          <TerminalIcon aria-hidden="true" />
        </Link>
      )}
      {power.allowed && (
        <Button
          variant="ghost"
          size="icon"
          className={cn("relative z-10 size-8", inertClass)}
          aria-disabled={power.inert || undefined}
          aria-busy={power.pending || undefined}
          aria-label={powerLabel}
          title={powerLabel}
          onClick={power.send}
          data-power={power.action}
        >
          {power.action === "stop" ? (
            <SquareIcon aria-hidden="true" />
          ) : (
            <PlayIcon aria-hidden="true" />
          )}
        </Button>
      )}
      {canFiles && (
        <Link
          to="/servers/$serverId/files"
          params={{ serverId: server.id }}
          search={{ path: "." }}
          className={linkClass}
          aria-label={t`Files`}
          title={t`Files`}
        >
          <FolderIcon aria-hidden="true" />
        </Link>
      )}
    </fieldset>
  );
}

/**
 * The same actions in the row menu (patterns.md "Table rows and row
 * actions"), for phones and for anyone who prefers the menu.
 */
export function ServerRowMenu({
  server,
  power,
  label,
  advisories,
  shortNotices,
}: {
  server: Server;
  power: QuickPower;
  label: string;
  /** Notices the row shows only in short on a phone. */
  advisories?: readonly ServerAdvisory[];
  /** The row shows its notices in short at every width (long lists). */
  shortNotices?: boolean | undefined;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canConsole = canPerform(user, "server.console.read", server);
  const canFiles = canPerform(user, "server.files.read", server);
  const copyAddress = useCopyAddressItem(server.primary_allocation);
  return (
    <span className="relative inline-flex">
      {copyAddress.status}
      <RowMenu label={label}>
        <AdvisoryMenuGroup advisories={advisories ?? []} everywhere={shortNotices} />
        <DropdownMenuLinkItem
          render={<Link to="/servers/$serverId" params={{ serverId: server.id }} />}
        >
          <TerminalIcon aria-hidden="true" />
          {canConsole ? t`Open console` : t`Open server`}
        </DropdownMenuLinkItem>
        {power.allowed && (
          <DropdownMenuItem
            disabled={power.inert}
            onClick={power.send}
            data-power-item={power.action}
          >
            {power.action === "stop" ? (
              <SquareIcon aria-hidden="true" />
            ) : (
              <PlayIcon aria-hidden="true" />
            )}
            {power.action === "stop" ? t`Stop` : t`Start`}
          </DropdownMenuItem>
        )}
        {power.stop !== undefined && (
          <DropdownMenuItem onClick={power.stop} data-power-item="stop">
            <SquareIcon aria-hidden="true" />
            {t`Stop`}
          </DropdownMenuItem>
        )}
        {canFiles && (
          <DropdownMenuLinkItem
            render={
              <Link
                to="/servers/$serverId/files"
                params={{ serverId: server.id }}
                search={{ path: "." }}
              />
            }
          >
            <FolderIcon aria-hidden="true" />
            {t`Open files`}
          </DropdownMenuLinkItem>
        )}
        {copyAddress.item}
      </RowMenu>
    </span>
  );
}

/** The outcome of copying from a row menu (`useMenuCopy`), left of the menu button. */
export function RowCopyStatus({ children }: { children: ReactNode }) {
  return (
    <span className="absolute top-1/2 right-full z-10 mr-1 w-max max-w-40 -translate-y-1/2 rounded-md bg-card text-right has-[>span:empty]:sr-only">
      {children}
    </span>
  );
}

/**
 * "Copy address" for a row menu, with its feedback left of the menu button.
 * A narrow table shows no address, so it stays reachable here. No item
 * without an address to connect to.
 */
export function useCopyAddressItem(allocation: AddressAllocation | null | undefined): {
  item: ReactNode;
  status: ReactNode;
} {
  const { t } = useLingui();
  const { copy, status } = useMenuCopy();
  const address = gameAddress(allocation);
  if (address.kind !== "address") return { item: undefined, status: undefined };
  return {
    item: (
      // The group names the address (and its alias), which a narrow row hides.
      <DropdownMenuGroup>
        <DropdownMenuLabel translate="no" className="max-w-60 break-all" data-menu-address="">
          {[address.text, allocation?.alias ?? ""].filter((text) => text !== "").join(" · ")}
        </DropdownMenuLabel>
        <DropdownMenuItem onClick={() => copy(address.text)}>
          <CopyIcon aria-hidden="true" />
          {t`Copy address`}
        </DropdownMenuItem>
      </DropdownMenuGroup>
    ),
    status: <RowCopyStatus>{status}</RowCopyStatus>,
  };
}
