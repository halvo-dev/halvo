import type { ServerStatusState } from "@halvo/ws-types";
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import {
  ArrowDownIcon,
  ChevronDownIcon,
  ChevronUpIcon,
  CircleAlertIcon,
  CopyIcon,
  CornerDownLeftIcon,
  DownloadIcon,
  KeyRoundIcon,
  Maximize2Icon,
  PauseIcon,
  PlayIcon,
  RotateCwIcon,
  ScrollTextIcon,
  SearchIcon,
  TerminalIcon,
  UnplugIcon,
} from "lucide-react";
import {
  type CSSProperties,
  type FormEvent,
  type KeyboardEvent,
  type MouseEvent,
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
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RowMenu } from "@/components/ui/row-menu";
import { SegmentedControl } from "@/components/ui/segmented";
import { type MapState, StateMark } from "@/components/ui/state-mark";
import { useGraphPeriodMinutes } from "@/features/account/applied-preferences";
import { consoleLogFileName } from "@/features/console/console-export";
import { ConsoleResizeHandle, useConsoleHeight } from "@/features/console/console-height";
import { useCommandHistory } from "@/features/console/console-history";
import type { ConsoleFilter } from "@/features/console/console-log";
import { CpuProfile } from "@/features/console/cpu-profile";
import { consumeDeliberateStop, dropStart, peekStart } from "@/features/console/power-intent";
import { TerminalView } from "@/features/console/terminal-view";
import {
  type ConsoleEvent,
  type ConsoleStats,
  useConsole,
  useConsoleStats,
} from "@/features/console/use-console";
import { type ConsoleView, useConsoleView } from "@/features/console/use-console-view";
import { FeatureNotices } from "@/features/egg-features/feature-dialogs";
import { useExitReasonLabel } from "@/features/resources/resource-ui";
import { ErrorCodeDisclosure, RestartAfterCrashAction } from "@/features/servers/power-controls";
import { serverKeys } from "@/features/servers/server-queries";
import { isApiError, type Server } from "@/lib/api";
import { saveTextFile } from "@/lib/download";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { useHighContrast } from "@/lib/theme";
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
 * the connection, so the tiles above read the same `stats` frames;
 * `startAction` stands in the command row of an offline server.
 * Alpenglow: one head row names the connection to the log stream (the process
 * state is the pill in the page header) and holds the view controls;
 * `history` is the one line about the last exit or crash above the console.
 * TASK-0322: the frame fills the page down to the bottom of the viewport and
 * its bottom edge resizes it (console-height.tsx).
 * TASK-0433: a toolbar above the log (find, level filter, follow, copy) and a
 * crash summary in place of the history line when a running server stops by
 * itself.
 * TASK-0586: "Copy all" and "Download" in the toolbar, a command history
 * that survives a reload (console-history.ts), links in the output.
 */
export function ConsolePanel({
  server,
  live,
  startAction,
  history: exitHistory,
}: {
  server?: Server;
  live: LiveConsole;
  startAction?: ReactNode;
  history?: ReactNode;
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
  const unexpectedStop = useUnexpectedStop(server, live.state, view.lastError);
  const crash = server?.crash_locked === true ? undefined : unexpectedStop;
  const user = useCurrentUser();
  const highContrast = useHighContrast();
  const canDetails = server !== undefined && canPerform(user, "server.details.read", server);
  const history = useCommandHistory(user?.id, server?.id);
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

  return (
    <section
      ref={sectionRef}
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col gap-3 md:gap-4"
      onKeyDown={handleKeyDown}
    >
      {server !== undefined && (
        // Preserve the live region before notices arrive without adding a blank row.
        <div className="has-[[data-feature-area]:empty]:-mb-3 md:has-[[data-feature-area]:empty]:-mb-4">
          <FeatureNotices
            server={server}
            state={live.state}
            features={live.features}
            userCode={live.userCode}
            onDismiss={live.dismissFeature}
          />
        </div>
      )}
      {live.connection.kind === "closed" && live.connection.untrustedNode !== undefined && (
        <NodeTrustHint origin={live.connection.untrustedNode.origin} onRetry={live.reconnect} />
      )}
      {crash !== undefined && server !== undefined ? (
        <CrashSummary
          server={server}
          crash={crash}
          canDetails={canDetails}
          onShowLog={() => {
            if (crash.line !== undefined) view.reveal(crash.line);
          }}
        />
      ) : (
        exitHistory
      )}
      <div className="flex min-w-0 flex-col gap-1">
        <div
          ref={boxRef}
          id={boxId}
          // A custom property set through the CSSOM (not an inline style
          // attribute), so the strict CSP allows it.
          style={{ "--console-height": `${size.height}px` } as CSSProperties}
          className="@container flex h-(--console-height) min-w-0 flex-col overflow-hidden rounded-xl border bg-panel"
          data-console-box=""
        >
          {/* One row; the toolbar moves below by itself when it does not fit
            beside the connection (a narrow console, a long message). */}
          <div className="relative flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 px-3 py-2 sm:px-4">
            <div
              className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1"
              data-console-header=""
            >
              {/* Drawn along the top of the whole row (the positioned parent). */}
              <FirstLightSweep moment={light.moment} />
              <h2 id={headingId} className="text-sm font-semibold">
                <Trans>Console</Trans>
              </h2>
              <ConnectionStatus
                connection={live.connection}
                detached={detached}
                fresh={light.fresh}
                onReconnect={live.reconnect}
              />
              <ConsoleCpuProfile stats={live.stats} windowMs={live.windowMs} stale={!connected} />
            </div>
            <ConsoleToolbar
              view={view}
              findRef={findRef}
              findOpen={findOpen}
              onFindOpenChange={setFindOpen}
              fileName={logFileName}
              onFit={size.stored === undefined ? undefined : () => size.setStored(undefined)}
            />
          </div>
          {detached && <DetachedNotice />}
          <TerminalView
            label={t`Console output`}
            onReady={view.onTerminal}
            reading={!view.following || view.selectionText !== ""}
          >
            <MatchHighlight view={view} markKey={view.markKey} />
            {/* Only with a selection. Over the output, never in the toolbar: a
                toolbar that wraps resizes the terminal, and xterm then drops the
                selection together with this button. */}
            {view.selectionText !== "" && (
              <CopyButton
                value={view.selectionText}
                className="absolute right-3 bottom-3 rounded-lg bg-panel text-foreground shadow-md [&>button]:h-8 [&>[role=status]:not(:empty)]:pe-2.5"
              >
                <Trans>Copy selection</Trans>
              </CopyButton>
            )}
            <EmptyFilterNote
              filter={view.nothingShown ? view.filter : "all"}
              highContrast={highContrast}
              onShowAll={() => view.setFilter("all")}
            />
            {!view.following && view.newLines > 0 && (
              <div className="pointer-events-none absolute inset-x-0 bottom-3 flex justify-center">
                <Button
                  variant="outline"
                  size="sm"
                  className="keeps-label pointer-events-auto h-8 shadow-md"
                  onClick={() => view.setFollow(true)}
                  data-new-lines={view.newLines}
                >
                  <ArrowDownIcon aria-hidden="true" />
                  <Plural value={view.newLines} one="# new line" other="# new lines" />
                </Button>
              </div>
            )}
          </TerminalView>
          {/* The log is dark in both themes; its messages and the command row are
              part of it, so they read the dark tokens (of Klarsicht as well). */}
          <div className={cn("dark text-foreground", highContrast && "klarsicht")}>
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
              startAction={crash === undefined ? startAction : undefined}
            />
          </div>
        </div>
        <ConsoleResizeHandle
          height={size.height}
          controls={boxId}
          onChange={size.setStored}
          onReset={() => size.setStored(undefined)}
        />
      </div>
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
  onFit,
}: {
  view: ConsoleView;
  findRef: RefObject<HTMLInputElement | null>;
  /** Below 448 px of console width the find field shows only when opened. */
  findOpen: boolean;
  onFindOpenChange: (open: boolean) => void;
  /** The name of a downloaded log, made when it is saved (it holds the time). */
  fileName: () => string;
  /** Undefined while the console already fills the window. */
  onFit: (() => void) | undefined;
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
    } else if (
      event.key === "Escape" &&
      findOpen &&
      toggleRef.current?.checkVisibility() === true
    ) {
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
      className="flex min-w-0 grow basis-[37rem] flex-wrap items-center gap-x-3 gap-y-1.5"
      data-console-toolbar=""
    >
      <search
        id={`${id}-search`}
        aria-label={t`Find in the console output`}
        className={cn(
          "flex min-w-40 flex-1 items-center gap-1 @max-2xl:basis-full",
          !findOpen && find.query === "" && "@max-2xl:hidden",
        )}
      >
        <Label htmlFor={`${id}-find`} className="sr-only">
          <Trans>Find in the console output</Trans>
        </Label>
        <div className="relative min-w-0 flex-1">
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
            className="h-10 w-full pl-8 text-sm"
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
          className="px-1 text-xs whitespace-nowrap text-muted-foreground tabular-nums empty:p-0"
          data-find-count=""
        >
          {count}
        </span>
      </search>
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <div
          ref={toolbarRef}
          role="toolbar"
          aria-label={t`Console view`}
          className="flex min-w-0 flex-wrap items-center gap-1 @max-md:gap-0.5"
          onKeyDown={handleToolbarKey}
          onMouseDown={(event) => {
            if (
              event.target instanceof Element &&
              event.target.closest("fieldset button, [data-console-follow]") !== null
            )
              retainInputFocus(event);
          }}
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
            className="size-8 @2xl:hidden"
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
          <SegmentedControl
            label={t`Show lines`}
            className="@2xl:me-1 @max-md:[&>button]:px-1.5 @max-md:[&>button]:text-[13px]"
            items={CONSOLE_FILTERS.map((item) => ({ value: item, label: filterName[item] }))}
            value={view.filter}
            onValueChange={view.setFilter}
          />
          <Button
            variant="ghost"
            size="icon"
            className="size-8 @max-md:hidden"
            aria-label={t`Fit console to window`}
            title={t`Fit console to window`}
            aria-disabled={onFit === undefined || undefined}
            onClick={onFit}
          >
            <Maximize2Icon aria-hidden="true" />
          </Button>
          <Button
            variant="ghost"
            size={view.following ? "icon" : "sm"}
            className={view.following ? "size-8" : "h-8"}
            aria-pressed={view.following}
            title={t`Follow new output`}
            onClick={() => view.setFollow(!view.following)}
            data-console-follow={view.following ? "on" : "off"}
          >
            {view.following ? <PauseIcon aria-hidden="true" /> : <PlayIcon aria-hidden="true" />}
            {/* The word shows only while paused, when it is the way back, and
                only where the row has room for it. */}
            <span className={cn(view.following ? "sr-only" : "@max-2xl:sr-only")}>
              <Trans>Follow</Trans>
            </span>
          </Button>
          {/* TASK-0586 (AC-01): only with output, like "Copy selection" only with a selection.
              Icons as in the reference; the names are "Copy all" and "Download". */}
          {view.hasOutput && (
            <>
              {/* The text is read on click only: the output can hold thousands of lines. */}
              {/* Below @md both sit in the command row's menu (ConsoleActionsMenu): the
                  chips would wrap and take console height on a phone (TASK-0433 AC-06). */}
              <CopyButton
                iconOnly
                label={t`Copy all`}
                value={view.shownText}
                // The status hangs under the button, so the toolbar never gets wider.
                className="relative gap-0 @max-md:hidden [&>button]:size-8 [&>[role=status]]:absolute [&>[role=status]]:top-full [&>[role=status]]:right-0 [&>[role=status]]:z-10 [&>[role=status]]:mt-1.5 [&>[role=status]]:whitespace-nowrap [&>[role=status]:not(:empty)]:rounded-md [&>[role=status]:not(:empty)]:border [&>[role=status]:not(:empty)]:bg-popover [&>[role=status]:not(:empty)]:px-2 [&>[role=status]:not(:empty)]:py-1"
              />
              <Button
                variant="ghost"
                size="icon"
                className="size-8 @max-md:hidden"
                aria-label={t`Download`}
                title={t`Download the console output as a log file`}
                onClick={() =>
                  saveTextFile(fileName(), view.shownText(), "text/plain;charset=utf-8")
                }
                data-console-download=""
              >
                <DownloadIcon aria-hidden="true" />
              </Button>
            </>
          )}
          {(view.hasOutput || onFit !== undefined) && (
            <ConsoleActionsMenu view={view} fileName={fileName} onFit={onFit} />
          )}
        </div>
      </div>
    </div>
  );
}

/** Pointer actions can change the view while the command or search field stays active. */
function retainInputFocus(event: MouseEvent<HTMLElement>) {
  if (
    event.button === 0 &&
    document.activeElement?.matches("[data-console-find], [data-console-command]") === true
  )
    event.preventDefault();
}

function ConsoleCpuProfile({
  stats,
  windowMs,
  stale,
}: {
  stats: ConsoleStats;
  windowMs: number;
  stale: boolean;
}) {
  const samples = useConsoleStats(stats);
  return (
    <CpuProfile
      samples={samples}
      windowMs={windowMs}
      stale={stale}
      // Its place is kept while there is nothing to draw, so nothing moves later.
      className="w-16 data-[cpu-profile=empty]:invisible @max-2xl:hidden"
    />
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

/**
 * The level filter hides every line: one quiet line in the output says so,
 * with the way back to all lines. The live region is always there, so the
 * sentence is announced once when it appears; it never takes the focus.
 */
function EmptyFilterNote({
  filter,
  highContrast,
  onShowAll,
}: {
  /** The filter without a matching line; "all" while there is nothing to say. */
  filter: ConsoleFilter;
  highContrast: boolean;
  onShowAll: () => void;
}) {
  const empty = filter !== "all";
  return (
    <div
      // The output is dark in both themes, so its note reads the dark tokens.
      className={cn(
        "pointer-events-none dark",
        highContrast && "klarsicht",
        empty &&
          "absolute inset-0 flex flex-col items-center justify-center gap-1 px-4 text-center",
      )}
    >
      <p
        aria-live="polite"
        className="text-sm text-muted-foreground empty:sr-only"
        data-console-empty-filter={filter}
      >
        {filter === "warnings" ? (
          <Trans>No warnings or errors in the loaded output.</Trans>
        ) : filter === "errors" ? (
          <Trans>No errors in the loaded output.</Trans>
        ) : null}
      </p>
      {empty && <ShowAllLines onClick={onShowAll} />}
    </div>
  );
}

function ShowAllLines({ onClick }: { onClick: () => void }) {
  const ref = useRef<HTMLButtonElement>(null);
  // It disappears when it is used and when a matching line arrives: a focus on
  // it moves to the output around it instead of falling back to the page.
  useLayoutEffect(() => {
    const button = ref.current;
    return () => {
      if (button !== null && document.activeElement === button)
        button.closest("section")?.focus({ preventScroll: true });
    };
  }, []);
  return (
    <Button
      ref={ref}
      variant="ghost"
      size="sm"
      className="pointer-events-auto h-8 text-foreground"
      onMouseDown={retainInputFocus}
      onClick={onClick}
      data-console-show-all=""
    >
      <Trans>Show all lines</Trans>
    </Button>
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
 * TASK-0433 (AC-03): the compact crash callout above the console: when,
 * the exit code once the panel reports it, the last error line, and the next
 * steps. No motion (it simply appears), so reduced motion needs no variant.
 */
function CrashSummary({
  server,
  crash,
  onShowLog,
  canDetails,
}: {
  server: Server;
  crash: UnexpectedStop;
  canDetails: boolean;
  onShowLog: () => void;
}) {
  const { t, i18n } = useLingui();
  const exitLabel = useExitReasonLabel();
  const time = new Intl.DateTimeFormat(i18n.locale, { timeStyle: "medium" }).format(crash.at);
  // The exit of this stop: reported after the change, so newer than a minute before it.
  const exit =
    canDetails &&
    server.last_exit !== null &&
    server.last_exit !== undefined &&
    Math.abs(Date.parse(server.last_exit.occurred_at) - crash.at) <= 60_000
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
    <div
      className="flex flex-col gap-2 rounded-xl border border-danger-solid/30 bg-danger-soft px-4 py-3 klarsicht:border-danger-line"
      data-console-notice=""
      data-crash-summary=""
    >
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

function connectionMark(connection: ConnectionState, detached: boolean): MapState {
  switch (connection.kind) {
    case "connecting":
    case "reconnecting":
      return "starting";
    case "closed":
      return "error";
    case "open":
      return detached ? "starting" : "running";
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
      className="mx-3 mb-2 w-auto sm:mx-4"
      data-console-detached=""
      icon={<UnplugIcon aria-hidden="true" />}
      title={<Trans>Commands cannot reach the server until the node reattaches.</Trans>}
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
  history,
}: {
  reason: "pending" | "failed" | "forbidden";
  history?: ReactNode;
}) {
  const headingId = useId();
  return (
    <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-3 md:gap-4">
      {history}
      <div
        data-console-header=""
        className="flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-xl border bg-panel px-4 py-3"
      >
        <h2 id={headingId} className="text-sm font-semibold">
          <Trans>Console</Trans>
        </h2>
        <p
          role="status"
          className="flex min-w-0 items-center gap-1.5 text-sm text-muted-foreground"
        >
          <StateMark
            state={reason === "pending" ? "installing" : reason === "failed" ? "error" : "offline"}
          />
          {reason === "pending" ? (
            <Trans>The console is available once the server is set up on the node.</Trans>
          ) : reason === "failed" ? (
            <Trans>The console is unavailable because setting up the server failed.</Trans>
          ) : (
            <Trans>You do not have permission to read the console of this server.</Trans>
          )}
        </p>
      </div>
    </section>
  );
}

function ConnectionStatus({
  connection,
  detached,
  fresh,
  onReconnect,
}: {
  connection: ConnectionState;
  /** SPEC-0014 D2: connected, but the node lost the server's output. */
  detached: boolean;
  /** TASK-0442: within the minute after this viewer's start brought it up. */
  fresh: boolean;
  onReconnect: () => void;
}) {
  const { t } = useLingui();
  let text: string;
  switch (connection.kind) {
    case "connecting":
      text = t`Connecting…`;
      break;
    case "open":
      text = detached ? t`Connected. Output paused.` : t`Connected`;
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
  const justNow = fresh && connection.kind === "open" && !detached;
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <StateMark state={connectionMark(connection, detached)} />
      <p
        role="status"
        data-connection={connection.kind}
        data-first-light-fresh={justNow ? "" : undefined}
        className={cn(
          "min-w-0 text-xs break-words",
          justNow ? "first-light-fresh text-success-foreground" : "text-muted-foreground",
        )}
      >
        {text}
      </p>
      {connection.kind === "closed" && connection.untrustedNode === undefined && (
        <Button variant="outline" size="sm" onClick={onReconnect} data-console-reconnect="">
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
      className="border-t bg-panel px-3 py-2 sm:px-4 empty:sr-only empty:border-0 empty:p-0"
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
 * TASK-0586 (AC-01) in a console below @md: "Copy all", "Download" and, once
 * the height was changed, "Fit console to window" in one menu of the toolbar. Wider toolbars show separate buttons.
 */
function ConsoleActionsMenu({
  view,
  fileName,
  onFit,
}: {
  view: ConsoleView;
  fileName: () => string;
  onFit: (() => void) | undefined;
}) {
  const { t } = useLingui();
  const { copy, status } = useMenuCopy();
  return (
    <div className="flex shrink-0 items-center @md:hidden" data-console-actions="">
      {status}
      <RowMenu label={t`More console actions`}>
        {view.hasOutput && (
          <>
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
          </>
        )}
        {onFit !== undefined && (
          <DropdownMenuItem onClick={onFit}>
            <Maximize2Icon aria-hidden="true" />
            <Trans>Fit console to window</Trans>
          </DropdownMenuItem>
        )}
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
  startAction,
}: {
  enabled: boolean;
  disabledReason: string | undefined;
  onSend: (line: string) => CommandProblem | undefined;
  history: ReturnType<typeof useCommandHistory>;
  secret: boolean;
  /** Offline: the start call stands where the command would be typed. */
  startAction: ReactNode;
}) {
  const { t } = useLingui();
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const wantsCommandFocus = useRef(false);
  const [value, setValue] = useState("");
  const history = commandHistory.entries;
  // Position in `history` while browsing with ↑/↓; undefined = editing a new line.
  const [cursor, setCursor] = useState<number | undefined>(undefined);
  const [draft, setDraft] = useState("");
  const [problem, setProblem] = useState<CommandProblem | undefined>(undefined);

  // A lost connection disables the field and drops its focus to the page. Once
  // it is enabled again the focus returns, unless the person went elsewhere
  // meanwhile ("Reconnect" counts as staying).
  useLayoutEffect(() => {
    const input = inputRef.current;
    if (enabled && wantsCommandFocus.current && document.activeElement === document.body) {
      input?.focus({ preventScroll: true });
    }
    function onFocusIn(event: FocusEvent) {
      if (!(event.target instanceof HTMLElement)) return;
      if (event.target === input) wantsCommandFocus.current = true;
      else if (event.target.closest("[data-console-reconnect]") === null)
        wantsCommandFocus.current = false;
    }
    document.addEventListener("focusin", onFocusIn);
    return () => document.removeEventListener("focusin", onFocusIn);
  }, [enabled]);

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
    <form
      noValidate
      onSubmit={handleSubmit}
      className="flex flex-col gap-1 border-t bg-panel px-3 py-1.5 sm:px-4"
    >
      <Label htmlFor={`${id}-command`} className="sr-only">
        <Trans>Console command</Trans>
      </Label>
      <div
        className={cn(
          "relative flex min-w-0 items-center gap-2",
          // A narrow row breaks before the start button, not after every word.
          startAction !== undefined && "@max-md:flex-wrap",
        )}
      >
        <TerminalIcon aria-hidden="true" className="size-4 shrink-0 text-primary" />
        <Input
          ref={inputRef}
          data-console-command=""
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
          // Without commands the reason takes the field's place in the row; the
          // disabled field stays for assistive technology and names the reason.
          className={cn(
            "h-10 min-w-0 flex-1 border-transparent bg-transparent font-mono text-ellipsis placeholder:font-sans dark:bg-transparent klarsicht:border-input",
            disabledReason !== undefined && "sr-only",
          )}
          aria-invalid={problem !== undefined}
          aria-describedby={describedBy === "" ? undefined : describedBy}
        />
        {disabledReason !== undefined && (
          <p
            id={hintId}
            className="min-w-0 flex-1 basis-40 px-1 py-2 text-sm text-muted-foreground"
          >
            {disabledReason}
          </p>
        )}
        {startAction}
        <Button
          type="submit"
          variant="ghost"
          size="icon"
          aria-label={t`Send`}
          title={t`Send`}
          disabled={!enabled}
          // Nothing to send beside "Start server": a narrow row keeps the space for the text.
          className={cn(!enabled && startAction !== undefined && "@max-md:hidden")}
        >
          <CornerDownLeftIcon aria-hidden="true" />
        </Button>
      </div>
      {disabledReason === undefined && (
        <p id={historyId} className="sr-only">
          <Trans>Use the up and down arrow keys to go through previous commands.</Trans>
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
