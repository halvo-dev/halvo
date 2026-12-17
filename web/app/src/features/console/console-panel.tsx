import type { ServerStatusState } from "@halvo/ws-types";
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import {
  ArrowDownIcon,
  ArrowDownToLineIcon,
  ChevronDownIcon,
  ChevronUpIcon,
  CircleAlertIcon,
  CopyIcon,
  DownloadIcon,
  KeyRoundIcon,
  PauseIcon,
  RotateCwIcon,
  ScrollTextIcon,
  SearchIcon,
  SendHorizontalIcon,
  UnplugIcon,
} from "lucide-react";
import {
  type CSSProperties,
  type FormEvent,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { NodeTrustHint } from "@/components/node-trust-hint";
import { FirstLightSweep, useFirstLight } from "@/components/state-transition";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { CopyButton, useMenuCopy } from "@/components/ui/copy-button";
import { DropdownMenuItem } from "@/components/ui/dropdown-menu";
import { FilterChip, FilterChipGroup } from "@/components/ui/filter-chips";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RowMenu } from "@/components/ui/row-menu";
import { type MapState, StateMark } from "@/components/ui/state-mark";
import { useGraphPeriodMinutes } from "@/features/account/applied-preferences";
import { consoleLogFileName } from "@/features/console/console-export";
import { ConsoleResizeHandle, useConsoleHeight } from "@/features/console/console-height";
import { useCommandHistory } from "@/features/console/console-history";
import type { ConsoleFilter } from "@/features/console/console-log";
import { CpuProfile } from "@/features/console/cpu-profile";
import { consumeDeliberateStop, dropStart, peekStart } from "@/features/console/power-intent";
import { TerminalView } from "@/features/console/terminal-view";
import { type ConsoleEvent, useConsole } from "@/features/console/use-console";
import { type ConsoleView, useConsoleView } from "@/features/console/use-console-view";
import { FeatureNotices } from "@/features/egg-features/feature-dialogs";
import { useExitReasonLabel } from "@/features/resources/resource-ui";
import { ErrorCodeDisclosure, RestartAfterCrashAction } from "@/features/servers/power-controls";
import { serverKeys } from "@/features/servers/server-queries";
import { isApiError, type Server } from "@/lib/api";
import { saveTextFile } from "@/lib/download";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";
import type { CommandProblem, ConnectionState } from "@/lib/ws";

/**
 * The live console connection of the open server page (one socket per page).
 * `onStatus` sees every status frame (TASK-0473, see useConsole).
 */
export function useServerConsole(
  serverId: string,
  options: { onStatus?: (state: ServerStatusState) => void } = {},
) {
  const graphPeriodMinutes = useGraphPeriodMinutes();
  return useConsole(serverId, { ...options, graphPeriodMinutes });
}

export type LiveConsole = ReturnType<typeof useConsole>;

/**
 * Browser console of one server (SPEC-0001 § Behavior 6, 05 §3). With the
 * server resource it also shows the egg features the daemon detected
 * (SPEC-0013 D11, D34), each with its dialog. TASK-0292 (P-02): the page owns
 * the connection, so the rail's meters read the same `stats` frames; `notice`
 * is shown inside the frame above the log (the offline start call).
 * TASK-0322: the frame fills the page down to the bottom of the viewport and
 * its bottom edge resizes it (console-height.tsx).
 * TASK-0433: a toolbar above the log (find, level filter, follow, copy) and a
 * crash summary in place of the notice when a running server stops by itself.
 * TASK-0485: `onCrashSummary` tells the page whether that summary is shown,
 * so the page does not repeat the last exit above the console meanwhile.
 * TASK-0586: "Copy all" and "Download" in the toolbar, a command history
 * that survives a reload (console-history.ts), links in the output.
 */
export function ConsolePanel({
  server,
  live,
  notice,
  onCrashSummary,
}: {
  server?: Server;
  live: LiveConsole;
  notice?: ReactNode;
  onCrashSummary?: (shown: boolean) => void;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const connected = live.connection.kind === "open";
  // SPEC-0014 D2: the daemon's console_state wins once it arrived; before that
  // the server resource's console_detached (NodeLink ServerRuntimeReport).
  const detached =
    live.attach !== undefined ? live.attach === "detached" : server?.console_detached === true;
  // TASK-0292: an offline server reads no commands; the daemon's state wins.
  const offline = live.state === "offline";
  const commandsEnabled = connected && live.canCommand && !detached && !offline;
  const sectionRef = useRef<HTMLElement>(null);
  const boxRef = useRef<HTMLDivElement>(null);
  const findRef = useRef<HTMLInputElement>(null);
  const boxId = useId();
  const size = useConsoleHeight(boxRef, sectionRef);
  const view = useConsoleView(live.attachTerminal);
  const crash = useUnexpectedStop(server, live.state, view.lastError);
  const history = useCommandHistory(useCurrentUser()?.id, server?.id);
  const logFileName = () => consoleLogFileName(server?.name, server?.id ?? "server", new Date());
  // TASK-0442 "Erstes Licht": this viewer's start (power-intent.ts) brought
  // the server up while the console watched; the head marks it once.
  const serverId = server?.id;
  const light = useFirstLight(live.state === "running", () =>
    serverId !== undefined ? peekStart(serverId) : undefined,
  );
  useEffect(() => {
    if (light.moment > 0 && serverId !== undefined) dropStart(serverId);
  }, [light.moment, serverId]);

  const crashShown = crash !== undefined && server !== undefined;
  // A layout effect: the page re-renders before the browser paints or runs
  // another task, so no script ever sees the last exit twice.
  useLayoutEffect(() => {
    if (onCrashSummary === undefined) return;
    onCrashSummary(crashShown);
    return () => onCrashSummary(false);
  }, [crashShown, onCrashSummary]);

  // Narrow consoles (phones) show the find field only on request (TASK-0433).
  const [findOpen, setFindOpen] = useState(false);

  function handleKeyDown(event: KeyboardEvent<HTMLElement>) {
    // Ctrl/⌘+F inside the console finds in its output, not in the page.
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.key.toLowerCase() === "f") {
      event.preventDefault();
      setFindOpen(true);
      // After the field is shown (it is hidden in a narrow console until opened).
      requestAnimationFrame(() => {
        findRef.current?.focus();
        findRef.current?.select();
      });
    }
  }

  const shownNotice =
    crash !== undefined && server !== undefined ? (
      <CrashSummary
        server={server}
        crash={crash}
        onShowLog={() => {
          if (crash.line !== undefined) view.reveal(crash.line);
        }}
      />
    ) : (
      notice
    );

  return (
    <section
      ref={sectionRef}
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col gap-2 md:gap-3"
      onKeyDown={handleKeyDown}
    >
      {server !== undefined && (
        // The feature area is a live region that is always there; while it is
        // empty it takes back the section's gap, so the console lines up with the rail.
        <div className="has-[[data-feature-area]:empty]:-mb-2 md:has-[[data-feature-area]:empty]:-mb-3">
          <FeatureNotices
            server={server}
            state={live.state}
            features={live.features}
            onDismiss={live.dismissFeature}
          />
        </div>
      )}
      {live.connection.kind === "closed" && live.connection.untrustedNode !== undefined && (
        <NodeTrustHint origin={live.connection.untrustedNode.origin} onRetry={live.reconnect} />
      )}
      {detached && <DetachedNotice />}
      <div
        ref={boxRef}
        id={boxId}
        // A custom property set through the CSSOM (not an inline style
        // attribute), so the strict CSP allows it.
        style={{ "--console-height": `${size.height}px` } as CSSProperties}
        className="@container flex h-(--console-height) min-w-0 flex-col overflow-hidden rounded-xl border bg-card shadow-sm"
        data-console-box=""
      >
        {/* TASK-0433: one row in a narrow console too; the status wraps inside
            that row, never truncated (TASK-0441: 320 px German reflow).
            On phones a healthy connection hides the row visually (the state
            row above says the same); the heading and status stay for screen
            readers, and any connection problem shows the row again. */}
        <div
          className={cn(
            "relative flex items-center justify-between gap-x-4 gap-y-2 border-b px-4 py-2 @md:flex-wrap @md:py-2.5",
            connected && !detached && "max-md:sr-only",
          )}
          data-console-header=""
        >
          <FirstLightSweep moment={light.moment} />
          <h2 id={headingId} className="flex shrink-0 items-center gap-2 text-sm font-semibold">
            <StateMark
              state={
                detached && live.connection.kind === "open"
                  ? "starting"
                  : connectionMark(live.connection, live.state)
              }
            />
            <Trans>Console</Trans>
          </h2>
          <CpuProfile
            samples={live.samples}
            windowMs={live.windowMs}
            stale={!connected}
            className="hidden max-w-72 min-w-16 flex-1 sm:block"
          />
          <ConnectionStatus
            connection={live.connection}
            state={live.state}
            detached={detached}
            fresh={light.fresh}
            onReconnect={live.reconnect}
          />
        </div>
        {shownNotice !== undefined && shownNotice !== null && (
          <div className="border-b bg-subtle px-4 py-3" data-console-notice="">
            {shownNotice}
          </div>
        )}
        <ConsoleToolbar
          view={view}
          findRef={findRef}
          findOpen={findOpen}
          onFindOpenChange={setFindOpen}
          fileName={logFileName}
        />
        <TerminalView label={t`Console output`} onReady={view.onTerminal}>
          <MatchHighlight view={view} markKey={view.markKey} />
          {!view.following && view.newLines > 0 && (
            <div className="pointer-events-none absolute inset-x-0 bottom-3 flex justify-center">
              <Button
                variant="outline"
                size="sm"
                className="pointer-events-auto h-8 shadow-md"
                onClick={() => view.setFollow(true)}
                data-new-lines={view.newLines}
              >
                <ArrowDownIcon aria-hidden="true" />
                <Plural value={view.newLines} one="# new line" other="# new lines" />
              </Button>
            </div>
          )}
        </TerminalView>
        <ConsoleEvents events={live.events} />
        <CommandInput
          enabled={commandsEnabled}
          disabledReason={
            !connected
              ? t`Commands can be sent once the console is connected.`
              : !live.canCommand
                ? t`You can read this console but not send commands.`
                : detached
                  ? t`Commands cannot be sent while the console output is paused.`
                  : offline
                    ? t`Start the server to send commands.`
                    : undefined
          }
          onSend={live.sendCommand}
          history={history}
          secret={view.passwordPrompt}
          actions={view.hasOutput && <ConsoleActionsMenu view={view} fileName={logFileName} />}
        />
      </div>
      <ConsoleResizeHandle
        height={size.height}
        controls={boxId}
        onChange={size.setStored}
        onReset={() => size.setStored(undefined)}
      />
    </section>
  );
}

/**
 * TASK-0433 (AC-02): find (with its count as the only live text), the level
 * filter, "Follow" and copying the selection. The view controls are one
 * WAI-ARIA toolbar (one tab stop, arrow keys inside), so the way from the
 * page title to the command field stays short.
 */
function ConsoleToolbar({
  view,
  findRef,
  findOpen,
  onFindOpenChange,
  fileName,
}: {
  view: ConsoleView;
  findRef: RefObject<HTMLInputElement | null>;
  /** Below 448 px of console width the find field shows only when opened. */
  findOpen: boolean;
  onFindOpenChange: (open: boolean) => void;
  /** The name of a downloaded log, made when it is saved (it holds the time). */
  fileName: () => string;
}) {
  const { t } = useLingui();
  const id = useId();
  const toggleRef = useRef<HTMLButtonElement>(null);
  const toolbarRef = useRef<HTMLDivElement>(null);
  const active = useRef(0);
  const { find } = view;

  // Roving tab index: only the active control of the toolbar is a tab stop.
  useLayoutEffect(() => {
    const items = toolbarItems(toolbarRef.current);
    const current = Math.min(active.current, items.length - 1);
    items.forEach((item, index) => {
      item.tabIndex = index === current ? 0 : -1;
    });
  });

  function handleToolbarKey(event: KeyboardEvent<HTMLDivElement>) {
    const items = toolbarItems(toolbarRef.current);
    const index = event.target instanceof HTMLButtonElement ? items.indexOf(event.target) : -1;
    if (index < 0) return;
    let next: number;
    switch (event.key) {
      case "ArrowRight":
        next = (index + 1) % items.length;
        break;
      case "ArrowLeft":
        next = (index - 1 + items.length) % items.length;
        break;
      case "Home":
        next = 0;
        break;
      case "End":
        next = items.length - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    focusItem(items, next);
  }

  function focusItem(items: HTMLButtonElement[], index: number) {
    active.current = index;
    items.forEach((item, position) => {
      item.tabIndex = position === index ? 0 : -1;
    });
    items[index]?.focus();
  }

  function handleFindKey(event: KeyboardEvent<HTMLInputElement>) {
    if (event.key === "Enter") {
      event.preventDefault();
      if (event.shiftKey) view.findPrevious();
      else view.findNext();
    } else if (event.key === "Escape" && find.query !== "") {
      event.preventDefault();
      view.setQuery("");
    } else if (event.key === "Escape" && findOpen) {
      // An empty field closes again in a narrow console; the toggle takes the focus.
      event.preventDefault();
      onFindOpenChange(false);
      toggleRef.current?.focus();
    }
  }

  const filterName: Record<ConsoleFilter, string> = {
    all: t`All`,
    warnings: t`Warnings`,
    errors: t`Errors`,
  };
  const count =
    find.query === ""
      ? ""
      : find.total === 0
        ? t`No matches`
        : t`${find.current + 1} of ${find.total}`;

  return (
    <div
      className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b px-3 py-1.5 @md:py-2"
      data-console-toolbar=""
    >
      <search
        id={`${id}-search`}
        aria-label={t`Find in the console output`}
        className={cn(
          "flex min-w-0 items-center gap-1",
          !findOpen && find.query === "" && "@max-md:hidden",
        )}
      >
        <Label htmlFor={`${id}-find`} className="sr-only">
          <Trans>Find in the console output</Trans>
        </Label>
        <div className="relative min-w-0">
          <SearchIcon
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            ref={findRef}
            id={`${id}-find`}
            type="search"
            value={find.query}
            onChange={(event) => view.setQuery(event.target.value)}
            onKeyDown={handleFindKey}
            placeholder={t`Find…`}
            autoComplete="off"
            spellCheck={false}
            aria-describedby={`${id}-count`}
            aria-keyshortcuts="Control+F Meta+F"
            className="h-8 w-40 pl-8 text-sm sm:w-48"
            data-console-find=""
          />
        </div>
        {find.query !== "" && (
          <>
            <Button
              variant="ghost"
              size="icon"
              aria-label={t`Previous match`}
              title={t`Previous match (Shift+Enter)`}
              onClick={view.findPrevious}
              disabled={find.total === 0}
            >
              <ChevronUpIcon aria-hidden="true" />
            </Button>
            <Button
              variant="ghost"
              size="icon"
              aria-label={t`Next match`}
              title={t`Next match (Enter)`}
              onClick={view.findNext}
              disabled={find.total === 0}
            >
              <ChevronDownIcon aria-hidden="true" />
            </Button>
          </>
        )}
        <span
          id={`${id}-count`}
          aria-live="polite"
          className="px-1 text-xs whitespace-nowrap text-muted-foreground tabular-nums"
          data-find-count=""
        >
          {count}
        </span>
      </search>
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 @max-md:w-full">
        <div
          ref={toolbarRef}
          role="toolbar"
          aria-label={t`Console view`}
          // Narrow: the chips wrap inside their group, the buttons stay beside it.
          className="flex min-w-0 items-center gap-1 @max-md:w-full @md:flex-wrap"
          onKeyDown={handleToolbarKey}
          onFocus={(event) => {
            if (!(event.target instanceof HTMLButtonElement)) return;
            const index = toolbarItems(toolbarRef.current).indexOf(event.target);
            if (index >= 0) active.current = index;
          }}
        >
          <Button
            ref={toggleRef}
            variant="ghost"
            size="icon"
            className="@md:hidden"
            aria-label={t`Find in the console output`}
            title={t`Find in the console output`}
            aria-expanded={findOpen || find.query !== ""}
            aria-controls={`${id}-search`}
            onClick={() => {
              const open = !(findOpen || find.query !== "");
              onFindOpenChange(open);
              if (open) requestAnimationFrame(() => findRef.current?.focus());
              else view.setQuery("");
            }}
            data-console-find-toggle=""
          >
            <SearchIcon aria-hidden="true" />
          </Button>
          <FilterChipGroup label={t`Show lines`} className="@max-md:flex-1">
            {CONSOLE_FILTERS.map((item) => (
              <FilterChip
                key={item}
                pressed={view.filter === item}
                onClick={() => view.setFilter(item)}
              >
                {filterName[item]}
              </FilterChip>
            ))}
          </FilterChipGroup>
          <Button
            variant="ghost"
            size="sm"
            className="h-8"
            aria-pressed={view.following}
            title={t`Follow new output`}
            onClick={() => view.setFollow(!view.following)}
            data-console-follow={view.following ? "on" : "off"}
          >
            {view.following ? (
              <ArrowDownToLineIcon aria-hidden="true" />
            ) : (
              <PauseIcon aria-hidden="true" />
            )}
            <span className="@max-2xl:sr-only">
              <Trans>Follow</Trans>
            </span>
          </Button>
          {/* Only with a selection: the shared copy button and its status line. */}
          {view.selectionText !== "" && (
            <CopyButton variant="ghost" value={view.selectionText}>
              <span className="@max-2xl:sr-only">
                <Trans>Copy selection</Trans>
              </span>
            </CopyButton>
          )}
          {/* TASK-0586 (AC-01): only with output, like "Copy selection" only with a selection. */}
          {view.hasOutput && (
            <>
              {/* The text is read on click only: the output can hold thousands of lines. */}
              {/* Below @md both sit in the command row's menu (ConsoleActionsMenu): the
                  chips would wrap and take console height on a phone (TASK-0433 AC-06). */}
              <CopyButton variant="ghost" value={view.shownText} className="@max-md:hidden">
                <span className="@max-2xl:sr-only">
                  <Trans>Copy all</Trans>
                </span>
              </CopyButton>
              <Button
                variant="ghost"
                size="sm"
                className="h-8 @max-md:hidden"
                title={t`Download the console output as a log file`}
                onClick={() =>
                  saveTextFile(fileName(), view.shownText(), "text/plain;charset=utf-8")
                }
                data-console-download=""
              >
                <DownloadIcon aria-hidden="true" />
                <span className="@max-2xl:sr-only">
                  <Trans>Download</Trans>
                </span>
              </Button>
            </>
          )}
        </div>
      </div>
    </div>
  );
}

/**
 * TASK-0433: the current find match, drawn over the output. Positioned
 * through the CSSOM (not a style attribute), so the strict CSP allows it.
 */
function MatchHighlight({ view, markKey }: { view: ConsoleView; markKey: string }) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    // markKey names what moves the mark: the match, the scroll position, a resize.
    void markKey;
    const element = ref.current;
    if (element === null) return;
    // The output region (positioned); offsetParent is null while hidden.
    const box = view.matchBox(element.parentElement);
    element.hidden = box === undefined;
    if (box === undefined) return;
    element.style.left = `${box.left}px`;
    element.style.top = `${box.top}px`;
    element.style.width = `${box.width}px`;
    element.style.height = `${box.height}px`;
  }, [view, markKey]);
  return (
    <div
      ref={ref}
      aria-hidden="true"
      hidden
      className="pointer-events-none absolute rounded-[2px] bg-primary/35 outline outline-1 outline-primary"
      data-find-match=""
    />
  );
}

const CONSOLE_FILTERS: readonly ConsoleFilter[] = ["all", "warnings", "errors"];

function toolbarItems(toolbar: HTMLElement | null): HTMLButtonElement[] {
  if (toolbar === null) return [];
  // Hidden controls (the find toggle in a wide console) are no stops.
  return Array.from(toolbar.querySelectorAll<HTMLButtonElement>("button")).filter(
    (button) => typeof button.checkVisibility !== "function" || button.checkVisibility(),
  );
}

/** A running server that went offline without a stop, restart or kill from the panel. */
interface UnexpectedStop {
  /** When the console saw the change (ms since the epoch). */
  at: number;
  /** The newest error line of the output (else the newest line). */
  line: string | undefined;
  /** The server's last command when the change happened. */
  commandId: string | null;
}

/** How close to the change a stop, restart or kill from elsewhere still explains it. */
const COMMAND_WINDOW_MS = 60_000;

/** A stop, restart or kill: commands that take a running server offline on purpose. */
function stopsOnPurpose(action: string): boolean {
  return action === "stop" || action === "restart" || action === "kill";
}

/**
 * TASK-0433 (AC-03, review B1/B2): watches the daemon's state frames. A
 * direct change from running to offline is unexpected unless this browser
 * just asked for it (power-intent.ts, noted before the request is sent) or
 * the server resource shows such a command still in flight. "stopping" is
 * always on purpose (crashes skip it). The intent belongs to one shutdown, so
 * a later crash, also right after a restart, is classified on its own. The
 * summary lasts until the server starts again; a stop, restart or kill
 * command or a last exit "stopped"/"killed" from around the change that
 * arrives later (another tab, a schedule) withdraws it. The server is
 * reloaded so its last exit (with the exit code) arrives.
 */
function useUnexpectedStop(
  server: Server | undefined,
  state: ServerStatusState | undefined,
  lastError: () => string | undefined,
): UnexpectedStop | undefined {
  const queryClient = useQueryClient();
  const [stop, setStop] = useState<UnexpectedStop | undefined>(undefined);
  const previous = useRef(state);
  const serverId = server?.id;
  const command = server?.last_command ?? null;

  useEffect(() => {
    const before = previous.current;
    previous.current = state;
    if (before === state) return;
    if (state === "starting" || state === "running") {
      setStop(undefined);
      return;
    }
    if ((before !== "running" && before !== "starting") || serverId === undefined) return;
    // Leaving running (or a start): a noted intent is used up by this shutdown.
    const intended = consumeDeliberateStop(serverId);
    if (before !== "running" || state !== "offline" || intended) return;
    const inFlight =
      command !== null &&
      stopsOnPurpose(command.action) &&
      (command.status === "pending" || command.status === "sent" || command.status === "accepted");
    if (inFlight) return;
    setStop({ at: Date.now(), line: lastError(), commandId: command?.id ?? null });
    void queryClient.invalidateQueries({ queryKey: serverKeys.detail(serverId) });
  }, [state, serverId, command, lastError, queryClient]);

  if (stop === undefined) return undefined;
  // Withdrawn when the reloaded server shows the stop was deliberate after all:
  // a command that was not known yet at the change (a known one, such as the
  // restart that preceded a crash, explains nothing).
  const near = (at: string) => Math.abs(Date.parse(at) - stop.at) <= COMMAND_WINDOW_MS;
  if (
    command !== null &&
    command.id !== stop.commandId &&
    stopsOnPurpose(command.action) &&
    command.status !== "failed" &&
    command.status !== "expired" &&
    near(command.created_at)
  ) {
    return undefined;
  }
  const exit = server?.last_exit;
  if (
    exit !== null &&
    exit !== undefined &&
    (exit.reason === "stopped" || exit.reason === "killed") &&
    near(exit.occurred_at)
  ) {
    return undefined;
  }
  return stop;
}

/**
 * TASK-0433 (AC-03): the compact crash callout in the console header: when,
 * the exit code once the panel reports it, the last error line, and the next
 * steps. No motion (it simply appears), so reduced motion needs no variant.
 */
function CrashSummary({
  server,
  crash,
  onShowLog,
}: {
  server: Server;
  crash: UnexpectedStop;
  onShowLog: () => void;
}) {
  const { t, i18n } = useLingui();
  const exitLabel = useExitReasonLabel();
  const time = new Intl.DateTimeFormat(i18n.locale, { timeStyle: "medium" }).format(crash.at);
  // The exit of this stop: reported after the change, so newer than a minute before it.
  const exit =
    server.last_exit !== null &&
    server.last_exit !== undefined &&
    Date.parse(server.last_exit.occurred_at) >= crash.at - 60_000
      ? server.last_exit
      : undefined;
  const code = exit?.exit_code ?? null;
  // TASK-0485: every reason is named, in LastExitSummary's words, so the text
  // and the data-last-exit hook below always say the same.
  let facts: string;
  if (exit === undefined) {
    facts = t`At ${time}.`;
  } else {
    const reason = exitLabel(exit.reason);
    facts =
      code !== null
        ? t`Last exit: ${reason} (${time}, exit code ${code}).`
        : t`Last exit: ${reason} (${time}).`;
  }
  return (
    <div className="flex flex-col gap-2" data-crash-summary="">
      <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-2">
        <div className="flex min-w-0 items-start gap-2">
          <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-destructive" />
          <div className="flex min-w-0 flex-col gap-0.5">
            <p className="text-sm font-semibold">
              <Trans>The server stopped unexpectedly</Trans>
            </p>
            {/* data-last-exit: the same machine-readable hook as LastExitSummary,
                which this card replaces while the crash is fresh (TASK-0485). */}
            <p
              className="text-sm text-muted-foreground"
              data-crash-facts=""
              data-last-exit={exit?.reason}
            >
              {facts}
            </p>
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <RestartAfterCrashAction server={server} />
          {crash.line !== undefined && (
            <Button variant="outline" onClick={onShowLog}>
              <ScrollTextIcon aria-hidden="true" />
              <Trans>Show in log</Trans>
            </Button>
          )}
        </div>
      </div>
      {crash.line !== undefined && (
        <p className="min-w-0 pl-6 text-sm">
          <span className="sr-only">
            <Trans>Last error line:</Trans>{" "}
          </span>
          <code
            translate="no"
            className="line-clamp-2 font-mono text-xs break-all text-foreground"
            data-crash-line=""
          >
            {crash.line}
          </code>
        </p>
      )}
    </div>
  );
}

/** The header symbol: the server's state while connected, otherwise the link's. */
function connectionMark(
  connection: ConnectionState,
  state: ServerStatusState | undefined,
): MapState {
  if (connection.kind === "connecting" || connection.kind === "reconnecting") return "starting";
  if (connection.kind === "closed") return "error";
  switch (state) {
    case "running":
      return "running";
    case "starting":
    case "stopping":
      return "starting";
    default:
      return "offline";
  }
}

/**
 * SPEC-0014 D2: the attach stream is lost while the container runs.
 * TASK-0309 (density rule 10): a lost connection, so role="alert" (as the
 * node trust hint); what still works and when it resumes sits behind
 * "Details".
 */
function DetachedNotice() {
  return (
    <Callout
      role="alert"
      data-console-detached=""
      icon={<UnplugIcon aria-hidden="true" />}
      title={<Trans>Console output is paused</Trans>}
      description={<Trans>Commands cannot reach the server until the node reattaches.</Trans>}
      detailsLabel={<Trans>Details</Trans>}
      details={
        <p>
          <Trans>
            The node lost the connection to the server's output and could not reattach. The server
            keeps running and its state stays up to date, but commands cannot reach it. Output and
            commands resume when the node reattaches, at the latest after the next restart of the
            server.
          </Trans>
        </p>
      }
    />
  );
}

/**
 * The console section of a server that is not (yet) on its node. No token is
 * requested and no socket is opened; the page polls the server and mounts
 * the live console once provisioning is ready.
 */
export function ConsoleUnavailable({
  reason,
  notice,
}: {
  reason: "pending" | "failed" | "forbidden";
  notice?: ReactNode;
}) {
  const headingId = useId();
  return (
    <section
      aria-labelledby={headingId}
      className="min-w-0 overflow-hidden rounded-xl border bg-card shadow-sm"
    >
      <h2
        id={headingId}
        className="flex items-center gap-2 border-b px-4 py-2.5 text-sm font-semibold"
      >
        <StateMark
          state={reason === "pending" ? "installing" : reason === "failed" ? "error" : "offline"}
        />
        <Trans>Console</Trans>
      </h2>
      {notice !== undefined && notice !== null && (
        <div className="border-b bg-subtle px-4 py-3" data-console-notice="">
          {notice}
        </div>
      )}
      <p role="status" className="px-4 py-5 text-sm text-muted-foreground">
        {reason === "pending" ? (
          <Trans>The console is available once the server is set up on the node.</Trans>
        ) : reason === "failed" ? (
          <Trans>The console is unavailable because setting up the server failed.</Trans>
        ) : (
          <Trans>You do not have permission to read the console of this server.</Trans>
        )}
      </p>
    </section>
  );
}

function ConnectionStatus({
  connection,
  state,
  detached,
  fresh,
  onReconnect,
}: {
  connection: ConnectionState;
  state: ServerStatusState | undefined;
  /** SPEC-0014 D2: connected, but the node lost the server's output. */
  detached: boolean;
  /** TASK-0442: within the minute after this viewer's start brought it up. */
  fresh: boolean;
  onReconnect: () => void;
}) {
  const { t } = useLingui();
  const stateLabel =
    state === "offline"
      ? t`Offline`
      : state === "starting"
        ? t`Starting`
        : state === "running"
          ? t`Running`
          : t`Stopping`;
  let text: string;
  switch (connection.kind) {
    case "connecting":
      text = t`Connecting…`;
      break;
    case "open":
      text = detached
        ? t`Connected. Output paused.`
        : state === undefined
          ? t`Connected`
          : t`Connected. Server state: ${stateLabel}`;
      break;
    case "reconnecting": {
      const seconds = Math.ceil(connection.inMs / 1000);
      text = isApiError(connection.cause, "node_offline")
        ? t`The node is offline. Trying again in ${seconds} s…`
        : t`Connection lost. Reconnecting in ${seconds} s…`;
      break;
    }
    case "closed":
      if (connection.untrustedNode !== undefined) {
        text = t`Your browser cannot reach the node securely.`;
      } else if (connection.tokenError !== undefined) {
        text = isApiError(connection.tokenError, "node_offline")
          ? t`The node is offline.`
          : t`You cannot open this console.`;
      } else if (connection.closeCode === 4410) {
        text = t`The server is no longer on this node.`;
      } else {
        text = t`Disconnected.`;
      }
      break;
  }
  // TASK-0442 AC-02/AC-03: for a minute the head says "Running since just
  // now" in words (also without motion). The status line keeps its text, so
  // it is announced once and not again when the minute ends; it is only read.
  const justNow = fresh && connection.kind === "open" && !detached && state === "running";
  return (
    <div className="flex min-w-0 items-center gap-2 @md:flex-wrap">
      <p
        role="status"
        data-connection={connection.kind}
        className={cn("min-w-0 text-sm break-words text-muted-foreground", justNow && "sr-only")}
      >
        {text}
      </p>
      {justNow && (
        <p
          data-first-light-fresh=""
          className="first-light-fresh min-w-0 text-sm break-words text-success-foreground"
        >
          {t`Connected. Running since just now`}
        </p>
      )}
      {connection.kind === "closed" && connection.untrustedNode === undefined && (
        <Button variant="outline" size="sm" onClick={onReconnect}>
          <RotateCwIcon aria-hidden="true" />
          <Trans>Reconnect</Trans>
        </Button>
      )}
    </div>
  );
}

function ConsoleEvents({ events }: { events: readonly ConsoleEvent[] }) {
  const { t, i18n } = useLingui();
  return (
    <div
      role="log"
      aria-label={t`Console messages`}
      className="border-t px-4 py-2 empty:sr-only empty:border-0 empty:p-0"
    >
      {events.length > 0 && (
        <ul className="flex flex-col gap-1 text-sm">
          {events.map((event) => (
            <li
              key={event.id}
              data-event={event.kind}
              className={event.kind === "error" ? "text-destructive" : "text-muted-foreground"}
            >
              {event.kind === "error" ? (
                <>
                  {problemMessage(i18n, event.code)} <ErrorCodeDisclosure code={event.code} />
                </>
              ) : event.code === "output_dropped" ? (
                <Plural
                  value={event.count}
                  one="# line of output was dropped because the connection could not keep up."
                  other="# lines of output were dropped because the connection could not keep up."
                />
              ) : (
                <Plural
                  value={event.count}
                  one="# line of output was held back because the server printed too fast."
                  other="# lines of output were held back because the server printed too fast."
                />
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/**
 * TASK-0586 (AC-01) in a console below @md: "Copy all" and "Download" in one
 * menu at the end of the command row, because the toolbar row has no room
 * left on a phone (TASK-0433 AC-06). From @md on they are toolbar buttons.
 */
function ConsoleActionsMenu({ view, fileName }: { view: ConsoleView; fileName: () => string }) {
  const { t } = useLingui();
  const { copy, status } = useMenuCopy();
  return (
    <div className="flex shrink-0 items-center @md:hidden" data-console-actions="">
      {status}
      <RowMenu label={t`More console actions`}>
        <DropdownMenuItem onClick={() => copy(view.shownText)}>
          <CopyIcon aria-hidden="true" />
          <Trans>Copy all</Trans>
        </DropdownMenuItem>
        <DropdownMenuItem
          onClick={() => saveTextFile(fileName(), view.shownText(), "text/plain;charset=utf-8")}
          data-console-download=""
        >
          <DownloadIcon aria-hidden="true" />
          <Trans>Download</Trans>
        </DropdownMenuItem>
      </RowMenu>
    </div>
  );
}

/**
 * The command field. TASK-0586: the history is the server's stored one
 * (console-history.ts); while the newest output line asks for a password
 * (`secret`) the field is masked and the entry is never stored.
 */
function CommandInput({
  enabled,
  disabledReason,
  onSend,
  history: commandHistory,
  secret,
  actions,
}: {
  enabled: boolean;
  disabledReason: string | undefined;
  onSend: (line: string) => CommandProblem | undefined;
  history: ReturnType<typeof useCommandHistory>;
  secret: boolean;
  /** Shown after "Send" (the actions menu of a narrow console). */
  actions?: ReactNode;
}) {
  const { t } = useLingui();
  const id = useId();
  const [value, setValue] = useState("");
  const history = commandHistory.entries;
  // Position in `history` while browsing with ↑/↓; undefined = editing a new line.
  const [cursor, setCursor] = useState<number | undefined>(undefined);
  const [draft, setDraft] = useState("");
  const [problem, setProblem] = useState<CommandProblem | undefined>(undefined);

  function problemText(value: CommandProblem): string {
    switch (value) {
      case "empty":
        return t`Enter a command.`;
      case "too_long":
        return t`The command is too long (at most 2,048 bytes).`;
      case "control_characters":
        return t`The command contains control characters, which cannot be sent.`;
      case "not_connected":
        return t`The console is not connected.`;
    }
  }

  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const result = onSend(value);
    setProblem(result);
    if (result !== undefined) return;
    commandHistory.remember(value, { secret });
    setValue("");
    setDraft("");
    setCursor(undefined);
  }

  function handleKeyDown(event: KeyboardEvent<HTMLInputElement>) {
    if (event.key === "ArrowUp") {
      if (history.length === 0) return;
      event.preventDefault();
      const next = cursor === undefined ? history.length - 1 : Math.max(0, cursor - 1);
      if (cursor === undefined) setDraft(value);
      setCursor(next);
      setValue(history[next] ?? "");
    } else if (event.key === "ArrowDown") {
      if (cursor === undefined) return;
      event.preventDefault();
      const next = cursor + 1;
      if (next >= history.length) {
        setCursor(undefined);
        setValue(draft);
      } else {
        setCursor(next);
        setValue(history[next] ?? "");
      }
    }
  }

  const hintId = `${id}-hint`;
  const errorId = `${id}-error`;
  const historyId = `${id}-history`;
  const secretId = `${id}-secret`;
  const masked = secret && enabled;
  const describedBy = [
    disabledReason !== undefined ? hintId : historyId,
    masked ? secretId : undefined,
    problem !== undefined ? errorId : undefined,
  ]
    .filter((part) => part !== undefined)
    .join(" ");

  return (
    <form noValidate onSubmit={handleSubmit} className="flex flex-col gap-2 border-t px-3 py-2.5">
      <Label htmlFor={`${id}-command`} className="sr-only">
        <Trans>Console command</Trans>
      </Label>
      <div className="flex items-center gap-2">
        <span aria-hidden="true" className="pl-1 font-mono text-sm font-semibold text-primary">
          ›
        </span>
        <Input
          id={`${id}-command`}
          name="command"
          type={masked ? "password" : "text"}
          // TASK-0443: Ctrl/⌘ K stays with the console (no palette from here).
          data-shortcuts="local"
          value={value}
          onChange={(event) => {
            setValue(event.target.value);
            setCursor(undefined);
            if (problem !== undefined) setProblem(undefined);
          }}
          onKeyDown={handleKeyDown}
          disabled={!enabled}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          // TASK-0433: the history hint moved from a line under the console
          // into the empty field, so the console keeps the height.
          placeholder={
            masked ? t`Password` : enabled ? t`Command (↑ ↓ for earlier ones)` : undefined
          }
          className="h-10 min-w-0 flex-1 font-mono placeholder:font-sans"
          aria-invalid={problem !== undefined}
          aria-describedby={describedBy === "" ? undefined : describedBy}
        />
        <Button type="submit" variant="outline" disabled={!enabled}>
          <SendHorizontalIcon aria-hidden="true" />
          <Trans>Send</Trans>
        </Button>
        {actions}
      </div>
      {disabledReason === undefined && (
        <p id={historyId} className="sr-only">
          <Trans>Use the up and down arrow keys to go through previous commands.</Trans>
        </p>
      )}
      {disabledReason !== undefined && (
        <p id={hintId} className="px-1 text-sm text-muted-foreground">
          {disabledReason}
        </p>
      )}
      {masked && (
        <p
          id={secretId}
          className="flex items-start gap-1.5 px-1 text-sm text-muted-foreground"
          data-console-secret=""
        >
          <KeyRoundIcon aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
          <Trans>
            The server asks for a password. Your entry is hidden and is not kept in the command
            history.
          </Trans>
        </p>
      )}
      {problem !== undefined && (
        <p id={errorId} role="alert" className="px-1 text-sm text-destructive">
          {problemText(problem)}
        </p>
      )}
    </form>
  );
}
