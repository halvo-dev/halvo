// TASK-0443: the Wegweiser palette (wow mockup 05 "Wegweiser-Palette", 2026-12-05 design archive).
// Mounted on the first Ctrl/⌘K or trigger press (`palette-trigger.tsx`); it ships
// in the signed-in route chunk, outside the sign-in budget of TASK-0437.
//
// A Base UI Dialog (focus trapped, Escape, focus back to where it was) holding
// a Base UI Autocomplete rendered inline: the input is a combobox whose
// highlighted option is `aria-activedescendant`, the list a listbox with groups,
// and a polite status names the number of results. It reads only the server
// list the panel already serves (refreshed while the palette is open, never
// per keystroke) and the viewer's permissions; the panel decides every request.
import { Autocomplete } from "@base-ui/react/autocomplete";
import { Dialog } from "@base-ui/react/dialog";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useRouterState } from "@tanstack/react-router";
import {
  ActivityIcon,
  ArchiveIcon,
  CalendarClockIcon,
  CircleAlertIcon,
  DatabaseIcon,
  FolderIcon,
  FolderSymlinkIcon,
  type LucideIcon,
  PlayIcon,
  PlugIcon,
  RotateCwIcon,
  SearchIcon,
  SettingsIcon,
  SlidersHorizontalIcon,
  SquareIcon,
  TerminalIcon,
  UsersIcon,
  WebhookIcon,
} from "lucide-react";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";
import { Kbd } from "@/components/command-palette/kbd";
import {
  buildItems,
  highlight,
  type PaletteGroup,
  type PaletteItem,
  type PaletteLabels,
  type PaletteSection,
  type PowerAction,
  readRecent,
  rememberRecent,
  type ServerSection,
  sectionsForQuery,
  serverIdOfPath,
  tokensOf,
} from "@/components/command-palette/palette-model";
import { ConfirmDialog } from "@/components/confirm-dialog";
import type { NavEntry } from "@/components/layout/main-nav";
import { browserStorage } from "@/components/layout/nav-model";
import { LoadError } from "@/components/load-error";
import { dialogBackdropClass } from "@/components/ui/dialog-layout";
import { type MapState, StateMark } from "@/components/ui/state-mark";
import {
  dropDeliberateStop,
  dropStart,
  noteDeliberateStop,
  noteStart,
} from "@/features/console/power-intent";
import {
  isPowerPending,
  sendPower as requestPower,
  usePowerRequest,
} from "@/features/servers/power-request";
import {
  mayRestartByItself,
  serverKeys,
  serverListQueryOptions,
  useAllPages,
} from "@/features/servers/server-queries";
import { ApiError, type Server } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** How often the server states refresh while the palette is open. */
export const PALETTE_REFRESH_MS = 10_000;

const SECTION_ICON: Record<ServerSection, LucideIcon> = {
  console: TerminalIcon,
  files: FolderIcon,
  backups: ArchiveIcon,
  schedules: CalendarClockIcon,
  databases: DatabaseIcon,
  network: PlugIcon,
  subusers: UsersIcon,
  mounts: FolderSymlinkIcon,
  startup: SlidersHorizontalIcon,
  activity: ActivityIcon,
  webhooks: WebhookIcon,
  settings: SettingsIcon,
};

const POWER_ICON: Record<PowerAction, LucideIcon> = {
  start: PlayIcon,
  restart: RotateCwIcon,
  stop: SquareIcon,
};

/** The server's map symbol and the words for it (as `ServerStateBadge`). */
function useServerState(): (server: Server) => { mark: MapState; label: string } {
  const { t } = useLingui();
  return (server) => {
    if (server.provisioning === "pending") return { mark: "starting", label: t`Setting up` };
    if (server.provisioning === "failed") return { mark: "error", label: t`Setup failed` };
    switch (server.runtime_state) {
      case "running":
        return { mark: "running", label: t`Running` };
      case "starting":
        return { mark: "starting", label: t`Starting` };
      case "stopping":
        return { mark: "starting", label: t`Stopping` };
      case "offline":
        return { mark: "offline", label: t`Offline` };
      case "unknown":
        return { mark: "offline", label: t`State unknown` };
    }
  };
}

function useLabels(): PaletteLabels {
  const { t } = useLingui();
  return {
    section: {
      console: t`Console`,
      files: t`Files`,
      backups: t`Backups`,
      schedules: t`Schedules`,
      databases: t`Databases`,
      network: t`Network`,
      subusers: t`Subusers`,
      mounts: t`Mounts`,
      startup: t({ message: "Startup", context: "server tab" }),
      activity: t`Activity`,
      webhooks: t`Webhooks`,
      settings: t`Settings`,
    },
    power: {
      start: (name) => t({ message: `Start ${name}`, context: "palette action" }),
      restart: (name) => t({ message: `Restart ${name}`, context: "palette action" }),
      stop: (name) => t({ message: `Stop ${name}`, context: "palette action" }),
    },
  };
}

function useGroupLabel(): (group: PaletteGroup) => string {
  const { t } = useLingui();
  return (group) => {
    switch (group) {
      case "recent":
        return t({ message: "Recent", context: "palette group" });
      case "goto":
        return t({ message: "Go to", context: "palette group" });
      case "servers":
        return t({ message: "Servers", context: "palette group" });
      case "pages":
        return t({ message: "Pages", context: "palette group" });
      case "actions":
        return t({ message: "Actions", context: "palette group" });
    }
  };
}

/** The title with the matched word prefixes in bold and "›" between server and section. */
function Title({
  item,
  tokens,
  comma,
}: {
  item: PaletteItem;
  tokens: string[];
  /** Ends the name with ", " before the state: "Lobby › Console, Running". */
  comma: boolean;
}) {
  const [head, section] = item.parts;
  return (
    <span className="min-w-0 truncate font-medium" data-palette-title="">
      <Runs text={head ?? ""} tokens={tokens} />
      {section !== undefined && (
        <>
          {/* Spaces in the text, so the option's name reads "Lobby › Console". */}
          <span className="mx-0.5 whitespace-pre text-faint-foreground">{" › "}</span>
          <Runs text={section} tokens={tokens} />
        </>
      )}
      {comma && <span className="sr-only">,</span>}
    </span>
  );
}

/** One title part, its matched word prefixes in bold; runs are keyed by their offset. */
function Runs({ text, tokens }: { text: string; tokens: string[] }) {
  return highlight(text, tokens).map((run) =>
    run.hit ? (
      <mark key={run.start} className="bg-transparent font-[750] text-inherit">
        {run.text}
      </mark>
    ) : (
      <span key={run.start}>{run.text}</span>
    ),
  );
}

export interface CommandPaletteProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** The main navigation's entries the viewer may open (`useNavSections`). */
  pages: NavEntry[];
  /** Where the focus returns when the palette closes without navigating. */
  returnFocus: RefObject<HTMLElement | null>;
}

type Pending = { key: string } | undefined;

export default function CommandPalette({
  open,
  onOpenChange,
  pages,
  returnFocus,
}: CommandPaletteProps) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const labels = useLabels();
  const groupLabel = useGroupLabel();
  const stateOf = useServerState();
  const [query, setQuery] = useState("");
  const [recent, setRecent] = useState<string[]>(() =>
    user === undefined ? [] : readRecent(browserStorage(), user.id),
  );
  const [pending, setPending] = useState<Pending>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [confirmStop, setConfirmStop] = useState<Server | undefined>(undefined);
  /**
   * Set when a choice navigates: the new page's heading takes the focus then
   * (lib/focus.ts). It covers one opening only: every opening starts afresh,
   * so a later dismissal returns the focus to the trigger (review B1).
   */
  const navigated = useRef(false);
  /** Set when "Stop" hands over to its confirmation, which takes the focus itself. */
  const confirming = useRef(false);
  useEffect(() => {
    if (!open) return;
    navigated.current = false;
    confirming.current = false;
  }, [open]);

  // The list the server pages already read; while the palette is open its
  // states refresh now and then (never per keystroke). All pages, so a large
  // network finds its 30th server too.
  const list = useAllPages(
    useInfiniteQuery({
      ...serverListQueryOptions,
      enabled: open,
      refetchInterval: open ? PALETTE_REFRESH_MS : false,
    }),
  );
  // The React Compiler memoizes these per input (compiler-check).
  const servers = list.data?.pages.flatMap((page) => page.data) ?? [];
  const items = buildItems(
    user,
    servers,
    pages.map((page) => ({ to: page.to, label: page.label })),
    labels,
  );
  const pageIcon = new Map(pages.map((page) => [page.to, page.icon]));
  const currentServerId = serverIdOfPath(pathname);
  const sections: PaletteSection[] = sectionsForQuery(items, query, recent, currentServerId);
  const tokens = tokensOf(query);
  const count = sections.reduce((sum, section) => sum + section.items.length, 0);

  function close(byNavigation: boolean) {
    navigated.current = byNavigation;
    onOpenChange(false);
  }

  function remember(item: PaletteItem) {
    if (user === undefined || item.target.kind === "power") return;
    setRecent(rememberRecent(browserStorage(), user.id, item.key));
  }

  function go(item: PaletteItem) {
    const target = item.target;
    remember(item);
    close(true);
    if (target.kind === "page") {
      void navigate({ to: target.to });
      return;
    }
    const params = { serverId: target.serverId };
    const section = target.kind === "section" ? target.section : "console";
    switch (section) {
      case "console":
        void navigate({ to: "/servers/$serverId", params });
        return;
      case "files":
        void navigate({ to: "/servers/$serverId/files", params, search: { path: "." } });
        return;
      case "backups":
        void navigate({ to: "/servers/$serverId/backups", params });
        return;
      case "schedules":
        void navigate({ to: "/servers/$serverId/schedules", params });
        return;
      case "databases":
        void navigate({ to: "/servers/$serverId/databases", params });
        return;
      case "network":
        void navigate({ to: "/servers/$serverId/network", params });
        return;
      case "subusers":
        void navigate({ to: "/servers/$serverId/subusers", params });
        return;
      case "mounts":
        void navigate({ to: "/servers/$serverId/mounts", params });
        return;
      case "startup":
        void navigate({ to: "/servers/$serverId/startup", params });
        return;
      case "activity":
        void navigate({ to: "/servers/$serverId/activity", params });
        return;
      case "webhooks":
        void navigate({ to: "/servers/$serverId/webhooks", params });
        return;
      case "settings":
        void navigate({ to: "/servers/$serverId/settings", params });
        return;
    }
  }

  /**
   * Sends a power command like the power controls do. The server page shows
   * what follows (its state and the command's status line), so a sent command
   * opens it; a refusal stays in the palette as an alert line.
   */
  async function sendPower(server: Server, action: PowerAction): Promise<string | undefined> {
    // One command per server at a time, also when the server page sent the other
    // one while this confirmation was open (power-request.ts).
    if (isPowerPending(queryClient, server.id)) {
      return t`The command could not be sent. Try again.`;
    }
    if (action !== "start") noteDeliberateStop(server.id);
    // TASK-0442: the server page this opens marks the moment the start brings
    // the server up (console head), as for every other start entry point.
    const starts = action === "start" || action === "restart";
    if (starts) noteStart(server.id);
    return attempt(
      async (): Promise<string | undefined> => {
        await requestPower(queryClient, server.id, action);
        navigated.current = true;
        void navigate({ to: "/servers/$serverId", params: { serverId: server.id } });
        return undefined;
      },
      {
        onError: (error) => {
          if (action !== "start") dropDeliberateStop(server.id);
          if (starts) dropStart(server.id);
          const code = error instanceof ApiError ? error.code : undefined;
          return code !== undefined
            ? problemMessage(i18n, code)
            : t`The command could not be sent. Try again.`;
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

  function choose(item: PaletteItem) {
    const target = item.target;
    if (target.kind !== "power") {
      go(item);
      return;
    }
    const server = item.server;
    if (server === undefined || pending !== undefined) return;
    if (isPowerPending(queryClient, server.id)) return;
    // Stop asks first, in the shared confirmation: the palette never runs a
    // stop on a single keystroke.
    if (target.action === "stop") {
      confirming.current = true;
      close(false);
      setConfirmStop(server);
      return;
    }
    setPending({ key: item.key });
    setFailure(undefined);
    void sendPower(server, target.action).then((message) => {
      setPending(undefined);
      if (message === undefined) close(true);
      else setFailure(message);
    });
  }

  function onOpenChangeComplete(isOpen: boolean) {
    if (isOpen) return;
    setQuery("");
    setFailure(undefined);
  }

  return (
    <>
      <Dialog.Root
        open={open}
        onOpenChange={(next) => onOpenChange(next)}
        onOpenChangeComplete={onOpenChangeComplete}
      >
        <Dialog.Portal>
          <Dialog.Backdrop className={dialogBackdropClass} />
          <Dialog.Popup
            data-command-palette=""
            aria-label={t`Jump to`}
            finalFocus={() =>
              navigated.current || confirming.current ? false : (returnFocus.current ?? true)
            }
            className={cn(
              // Phones: a full-height sheet from the top (AC-04).
              "fixed inset-0 z-50 flex h-dvh flex-col overflow-hidden bg-popover text-sm text-popover-foreground outline-none",
              // From md: 640 px under the header, the list scrolls inside (mockup).
              "md:inset-x-auto md:top-22 md:bottom-auto md:left-1/2 md:h-auto md:max-h-[calc(100dvh-7rem)] md:w-[min(40rem,calc(100vw-2rem))] md:-translate-x-1/2 md:rounded-xl md:border md:shadow-lg",
              "data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0 max-md:data-open:slide-in-from-top-4 md:data-open:zoom-in-[0.98] motion-reduce:animate-none",
            )}
          >
            <Autocomplete.Root
              inline
              open
              items={sections}
              filteredItems={sections}
              value={query}
              onValueChange={(next) => {
                setQuery(next);
                setFailure(undefined);
              }}
              itemToStringValue={(item: PaletteItem) => item.parts.join(" ")}
              autoHighlight="always"
              keepHighlight
            >
              <div className="flex h-14 shrink-0 items-center gap-3 border-b pe-3 ps-4.5">
                <SearchIcon
                  aria-hidden="true"
                  className="size-[18px] shrink-0 text-muted-foreground"
                />
                <Autocomplete.Input
                  aria-label={t`Server, page or action`}
                  placeholder={t`Server, page or action`}
                  autoComplete="off"
                  spellCheck={false}
                  enterKeyHint="go"
                  data-palette-input=""
                  className="h-full min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-faint-foreground focus-visible:outline-none"
                />
                {/* The visible Esc doubles as the close button on touch screens. */}
                <Dialog.Close className="flex size-10 shrink-0 cursor-pointer items-center justify-center rounded-md focus-visible:-outline-offset-2 md:size-auto">
                  {/* Named "Close Esc": the visible key stays part of the name. */}
                  <span className="sr-only">{t`Close`} </span>
                  <Kbd>Esc</Kbd>
                </Dialog.Close>
              </div>
              {list.isError && (
                // The pages and their targets stay usable; only the servers are missing.
                <LoadError
                  compact
                  className="border-b px-3.5 py-2.5"
                  title={t`Servers could not be loaded.`}
                  description={t`Servers could not be loaded.`}
                  onRetry={() => list.refetch()}
                  data-palette-error=""
                />
              )}
              {failure !== undefined && (
                <p
                  role="alert"
                  className="flex items-start gap-2 border-b bg-danger-soft px-3.5 py-2 text-[0.8125rem] break-words text-destructive"
                >
                  <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                  {failure}
                </p>
              )}
              <Autocomplete.Status className="sr-only">
                {count > 0
                  ? t({ message: `${count} results`, context: "palette" })
                  : list.isPending
                    ? t`Loading servers …`
                    : tokens.length > 0 && list.isSuccess
                      ? t`No results`
                      : ""}
              </Autocomplete.Status>
              <Autocomplete.Empty>
                {list.isPending ? (
                  // Never a false "No results" while the servers are still on their way.
                  <p className="px-4 pt-7 pb-8 text-muted-foreground" data-palette-empty="">
                    <Trans>Loading servers …</Trans>
                  </p>
                ) : list.isError ? null : tokens.length > 0 ? (
                  <div className="grid gap-1 px-4 pt-7 pb-8" data-palette-empty="">
                    <p className="font-semibold break-words">
                      <Trans>No results for “{query}”</Trans>
                    </p>
                    <p className="text-muted-foreground">
                      <Trans>
                        The palette searches servers, pages and actions. Try the start of a word,
                        for example “surv”.
                      </Trans>
                    </p>
                  </div>
                ) : (
                  <p className="px-4 pt-7 pb-8 text-muted-foreground" data-palette-empty="">
                    <Trans>Type the start of a server, page or action.</Trans>
                  </p>
                )}
              </Autocomplete.Empty>
              <Autocomplete.List
                aria-label={t`Results`}
                className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-2 pt-1 pb-2 outline-none data-empty:hidden md:max-h-[26.25rem]"
              >
                {(section: PaletteSection) => (
                  <Autocomplete.Group key={section.group} items={section.items}>
                    <Autocomplete.GroupLabel className="px-2.5 pt-3 pb-1.5 text-xs font-medium tracking-[0.07em] text-muted-foreground uppercase">
                      {groupLabel(section.group)}
                    </Autocomplete.GroupLabel>
                    <Autocomplete.Collection>
                      {(item: PaletteItem) => (
                        <PaletteRow
                          key={item.key}
                          item={item}
                          tokens={tokens}
                          pendingKey={pending?.key}
                          stateOf={stateOf}
                          icon={
                            item.target.kind === "page"
                              ? pageIcon.get(item.target.to)
                              : item.target.kind === "section"
                                ? SECTION_ICON[item.target.section]
                                : item.target.kind === "power"
                                  ? POWER_ICON[item.target.action]
                                  : undefined
                          }
                          onChoose={() => choose(item)}
                        />
                      )}
                    </Autocomplete.Collection>
                  </Autocomplete.Group>
                )}
              </Autocomplete.List>
              <div
                aria-hidden="true"
                className="mt-auto flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1.5 border-t px-4.5 py-2.5 text-xs text-muted-foreground"
              >
                <span className="inline-flex items-center gap-1.5">
                  <Kbd>↑</Kbd>
                  <Kbd>↓</Kbd>
                  {t({ message: "select", context: "palette key hint" })}
                </span>
                <span className="inline-flex items-center gap-1.5">
                  <Kbd>↵</Kbd>
                  {t({ message: "open", context: "palette key hint" })}
                </span>
                <span className="hidden items-center gap-1.5 md:inline-flex">
                  <Kbd>Esc</Kbd>
                  {t({ message: "close", context: "palette key hint" })}
                </span>
                <span className="ms-auto hidden md:inline">
                  <Trans>States update live</Trans>
                </span>
              </div>
            </Autocomplete.Root>
          </Dialog.Popup>
        </Dialog.Portal>
      </Dialog.Root>
      {confirmStop !== undefined && (
        <StopConfirmation
          server={confirmStop}
          returnFocus={returnFocus}
          onClose={() => setConfirmStop(undefined)}
          onConfirm={() => sendPower(confirmStop, "stop")}
        />
      )}
    </>
  );
}

/** "Stop" asks first, in the shared confirmation (patterns: confirmations). */
function StopConfirmation({
  server,
  returnFocus,
  onClose,
  onConfirm,
}: {
  server: Server;
  returnFocus: RefObject<HTMLElement | null>;
  onClose: () => void;
  onConfirm: () => Promise<string | undefined>;
}) {
  const { t } = useLingui();
  const name = server.name;
  return (
    <ConfirmDialog
      open
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
      finalFocus={returnFocus}
      title={t`Stop ${name}?`}
      // TASK-0660: a crashed server has no players; the same sentence as beside
      // Stop on the server page (power-controls.tsx).
      description={
        mayRestartByItself(server)
          ? t`Stop cancels an automatic restart that is still waiting.`
          : t`Players on the server are disconnected. You can start it again at any time.`
      }
      confirmLabel={t`Stop`}
      pendingLabel={t`Stopping…`}
      onConfirm={onConfirm}
    />
  );
}

function PaletteRow({
  item,
  tokens,
  pendingKey,
  stateOf,
  icon: Icon,
  onChoose,
}: {
  item: PaletteItem;
  tokens: string[];
  /** The palette's own command that is on its way. */
  pendingKey: string | undefined;
  stateOf: (server: Server) => { mark: MapState; label: string };
  icon: LucideIcon | undefined;
  onChoose: () => void;
}) {
  const { t } = useLingui();
  const server = item.server;
  const state = server === undefined ? undefined : stateOf(server);
  // A command the server page or the list sent blocks this one until it is answered.
  const request = usePowerRequest(server?.id ?? "");
  const locked = item.target.kind === "power" && request?.status === "pending";
  const pending = pendingKey === undefined ? locked : pendingKey === item.key;
  const busy = pendingKey !== undefined || locked;
  const danger = item.target.kind === "power" && item.target.action === "stop";
  let lead: ReactNode;
  if (item.target.kind === "server" && state !== undefined) {
    lead = <StateMark state={state.mark} pulse={state.mark === "starting"} />;
  } else if (Icon !== undefined) {
    lead = (
      <Icon
        aria-hidden="true"
        strokeWidth={1.75}
        className="size-4 text-muted-foreground group-data-highlighted:text-primary"
      />
    );
  }
  let meta: ReactNode = null;
  let metaText = "";
  if (item.target.kind === "power") {
    if (pending) metaText = t`Sending …`;
    else if (danger) metaText = t`with confirmation`;
    meta = metaText === "" ? null : <span>{metaText}</span>;
  } else if (state !== undefined) {
    meta = (
      <>
        {item.target.kind !== "server" && (
          <StateMark state={state.mark} pulse={state.mark === "starting"} />
        )}
        {state.label}
      </>
    );
  }
  return (
    <Autocomplete.Item
      value={item}
      aria-disabled={busy || undefined}
      data-palette-item={item.key}
      data-danger={danger ? "" : undefined}
      onClick={onChoose}
      className={cn(
        "group grid min-h-10 cursor-pointer grid-cols-[1.25rem_minmax(0,1fr)_auto_auto] items-center gap-2.5 rounded-md px-2.5 py-1.5 outline-none select-none pointer-coarse:min-h-11",
        "data-highlighted:bg-accent forced-colors:data-highlighted:outline-2 forced-colors:data-highlighted:-outline-offset-2",
        danger && "[&_[data-palette-title]]:text-destructive",
        busy && "cursor-progress",
      )}
    >
      <span className="flex items-center justify-center">{lead}</span>
      <Title item={item} tokens={tokens} comma={meta !== null} />
      <span className="inline-flex items-center gap-1.5 text-[0.8125rem] whitespace-nowrap text-muted-foreground">
        {meta}
      </span>
      <Kbd aria-hidden="true" className="invisible group-data-highlighted:visible">
        ↵
      </Kbd>
    </Autocomplete.Item>
  );
}
