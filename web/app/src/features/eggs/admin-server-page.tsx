// TASK-0435 (one server page): the shared admin pieces of the merged server
// page `/servers/$serverId/*`. The admin sections live in the tabs where they
// belong (settings, startup, network, mounts, databases, backups), behind
// `admin.servers.read` and a quiet "Admin" tag. `/admin/servers/$serverId`
// redirects to the matching tab (`ADMIN_TAB_TARGETS` in `routes/-entry-search.ts`).
// S-13: the AdminServer response (hidden variable values) lives only in the
// state of the tab that shows it, never in the shared query cache, and is gone
// when the tab unmounts.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useRouterState } from "@tanstack/react-router";
import { ChevronRightIcon } from "lucide-react";
import {
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { SettingsSwitch } from "@/components/layout/settings-layout";
import { LoadError } from "@/components/load-error";
import { Skeleton } from "@/components/ui/skeleton";
import { FactCell, FactGrid } from "@/features/admin/admin-ui";
import {
  AdminServerSection,
  AdminTag,
  useDirtySections,
} from "@/features/admin-servers/admin-server-sections";
import { canReadInstallLog, InstallOutput } from "@/features/admin-servers/install-output";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { DELETION_POLL_MS, INSTALL_POLL_MS } from "@/features/eggs/egg-queries";
import { RESOURCE_POLL_MS } from "@/features/resources/resource-model";
import { useInstallStateLabel } from "@/features/servers/install-state-badge";
import { serverKeys } from "@/features/servers/server-queries";
import {
  type AdminServer,
  ApiError,
  api,
  isApiError,
  problemCodeFromType,
  type Server,
  unwrap,
} from "@/lib/api";
import { regionFocusClass } from "@/lib/focus";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

type AdminServerState =
  | { status: "pending"; data?: never; error?: never }
  /** `deleted`: a 404 after the page showed the server in a deletion state. */
  | { status: "error"; data?: never; error: unknown; deleted?: boolean }
  | { status: "success"; data: AdminServer; error?: never };

/**
 * Loads `GET /api/application/servers/{id}` into page-local state (S-13: hidden
 * variable values never enter the shared query cache) and polls every
 * INSTALL_POLL_MS while an install is pending or running, and every
 * DELETION_POLL_MS while a deletion is pending or forced, until it fails or the
 * server is gone (404).
 */
function useAdminServer(serverId: string, enabled: boolean) {
  const [state, setState] = useState<AdminServerState>({ status: "pending" });
  // Answers of an older request (or after unmount) are dropped.
  const generation = useRef(0);
  // Whether the last answer showed a deletion in progress, so a 404 means "deleted".
  const deleting = useRef(false);

  const load = useCallback(async () => {
    generation.current += 1;
    const mine = generation.current;
    try {
      const data = await unwrap(
        api.GET("/api/application/servers/{server_id}", {
          params: { path: { server_id: serverId } },
        }),
      );
      if (mine !== generation.current) return;
      deleting.current = (data.deletion ?? null) !== null;
      setState({ status: "success", data });
    } catch (error) {
      if (mine !== generation.current) return;
      const deleted = deleting.current && isApiError(error, "not_found");
      setState({ status: "error", error, deleted });
    }
  }, [serverId]);

  useEffect(() => {
    if (!enabled) return;
    void load();
    return () => {
      // Unmount: forget the response and ignore any answer still in flight.
      generation.current += 1;
      setState({ status: "pending" });
    };
  }, [enabled, load]);

  const installState = state.data?.install.state;
  const installing = installState === "pending" || installState === "running";
  // SPEC-0004: an open resource update (pending/uncertain) is followed too.
  // pending settles within its 60 s deadline (fast poll); uncertain waits for
  // the node's Hello, possibly for days, so it refreshes at the report pace.
  const updateState = state.data?.server.pending_resource_update?.state;
  // D32: pending and forced deletions end in `failed` or a 404 (the server is gone).
  const deletionState = state.data?.deletion?.state;
  const pollMs =
    installing || updateState === "pending"
      ? INSTALL_POLL_MS
      : deletionState === "pending" || deletionState === "forced"
        ? DELETION_POLL_MS
        : updateState === "uncertain"
          ? RESOURCE_POLL_MS
          : undefined;
  useEffect(() => {
    if (!enabled || pollMs === undefined) return;
    const timer = setInterval(() => void load(), pollMs);
    return () => clearInterval(timer);
  }, [enabled, pollMs, load]);

  return {
    ...state,
    isPending: state.status === "pending",
    isError: state.status === "error",
    deleted: state.status === "error" && state.deleted === true,
    refetch: load,
  };
}

/** The tabs of the former admin server page; `?tab=` of old links picks one. */
export const ADMIN_SERVER_TABS = [
  "overview",
  "startup",
  "ports",
  "databases",
  "backups",
  "lifecycle",
] as const;
export type AdminServerTab = (typeof ADMIN_SERVER_TABS)[number];

/** What a tab needs to show its admin sections. */
export interface AdminView {
  /** The viewer may see the admin view of this server (`admin.servers.read`). */
  allowed: boolean;
  /** The admin sections are shown (and loaded). */
  enabled: boolean;
  /** The viewer chooses whether to show them (an admin on a server of their own). */
  canToggle: boolean;
  setEnabled: (enabled: boolean) => void;
  state: ReturnType<typeof useAdminServer>;
  /** Reload after a change. */
  onChanged: () => Promise<void>;
  /** A deletion is pending or forced: nothing can be changed. */
  deleting: boolean;
  report: ReturnType<typeof useDirtySections>["report"];
  dirty: ReadonlySet<string>;
}

/**
 * The admin view of one server for one tab: page-local AdminServer state
 * (S-13), the registry of admin sections with unsaved changes and one guard
 * for them (rule 11). Loads nothing for a viewer without `admin.servers.read`.
 */
export function useAdminView(server: Server): AdminView {
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.servers.read", server);
  const preference = useSyncExternalStore(subscribePreference, readPreference, () => false);
  const hash = useRouterState({ select: (state) => state.location.hash });
  // An admin looking at someone else's server came for the admin sections; on
  // a server of their own (owner or subuser) they stay folded until asked for,
  // so the everyday view stays the owner's. A link to an admin section (the
  // old admin page's tabs redirect with one) opens them too.
  const canToggle = allowed && server.access !== "admin";
  const enabled =
    allowed && (!canToggle || preference || ADMIN_ANCHORS.has(hash.replace(/^#/, "")));
  const state = useAdminServer(server.id, enabled);
  const { dirty, report } = useDirtySections();
  useUnsavedChangesGuard(dirty.size > 0);
  const deleting = state.data !== undefined && (state.data.deletion ?? null) !== null;
  const queryClient = useQueryClient();
  const { refetch } = state;
  // An admin change also renames, suspends or moves the server the tab shows.
  const onChanged = useCallback(async () => {
    await refetch();
    // Not awaited: a slow or failing query of the tab must not hold a dialog open.
    void queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
  }, [refetch, queryClient, server.id]);
  return {
    allowed,
    enabled,
    canToggle,
    setEnabled: writePreference,
    state,
    onChanged,
    deleting,
    report,
    dirty,
  };
}

/** The anchors of admin sections; a link to one opens the admin sections. */
export const ADMIN_ANCHORS: ReadonlySet<string> = new Set([
  "server-admin",
  "server-startup",
  "server-details",
  "server-install",
  "server-lifecycle",
  "server-resources",
  "server-crash",
  "server-ports",
  "server-mounts",
  "server-databases",
  "server-backups",
]);

// "Show admin sections" on servers of one's own: a per-viewer convenience in
// local storage (it survives tab changes; without storage it stays folded).
const PREFERENCE_KEY = "halvo.server-admin-sections";
const preferenceListeners = new Set<() => void>();

function readPreference(): boolean {
  try {
    return window.localStorage.getItem(PREFERENCE_KEY) === "shown";
  } catch {
    return false;
  }
}

function writePreference(shown: boolean) {
  try {
    if (shown) window.localStorage.setItem(PREFERENCE_KEY, "shown");
    else window.localStorage.removeItem(PREFERENCE_KEY);
  } catch {
    // Storage blocked: the choice lasts until the next render only.
  }
  for (const listener of preferenceListeners) listener();
}

function subscribePreference(listener: () => void) {
  preferenceListeners.add(listener);
  window.addEventListener("storage", listener);
  return () => {
    preferenceListeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
}

/**
 * A group of admin sections in a tab: one hairline, the "Admin" tag with one
 * muted line, then the sections, or their loading and error states. Renders
 * nothing for a viewer without the admin view.
 */
export function AdminGroup({
  view,
  first: firstProp,
  children,
}: {
  view: AdminView;
  /** The group opens the tab (nothing above it): no hairline. */
  first?: boolean;
  children: (admin: AdminServer) => ReactNode;
}) {
  const first = firstProp ?? false;
  const { t, i18n } = useLingui();
  const headingId = useId();
  const switchId = useId();
  const loaded = view.state.data !== undefined;
  // A link to an admin section (`#server-lifecycle`, the old admin tabs)
  // arrives before the section exists: go there once it has loaded.
  useEffect(() => {
    if (!loaded) return;
    const id = window.location.hash.slice(1);
    const target = id === "" ? null : document.getElementById(id);
    if (target === null) return;
    target.scrollIntoView({ block: "start" });
    target.focus({ preventScroll: true });
  }, [loaded]);
  if (!view.allowed) return null;
  const { state } = view;
  let body: ReactNode;
  if (!view.enabled) {
    body = null;
  } else if (state.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-4">
        <p role="status" className="sr-only">
          {t`Loading the admin sections…`}
        </p>
        <Skeleton aria-hidden="true" className="h-40 w-full rounded-xl" />
      </div>
    );
  } else if (state.isError) {
    const forbidden = isApiError(state.error, "forbidden");
    const notFound = isApiError(state.error, "not_found");
    body = (
      <LoadError
        title={
          forbidden ? (
            <Trans>You do not have permission to see the admin view of servers.</Trans>
          ) : notFound && state.deleted ? (
            <Trans>The server was deleted.</Trans>
          ) : notFound ? (
            <Trans>This server does not exist.</Trans>
          ) : state.error instanceof ApiError && state.error.code === "feature_unavailable" ? (
            problemMessage(i18n, "feature_unavailable")
          ) : (
            <Trans>The admin sections could not be loaded</Trans>
          )
        }
        {...(!forbidden && !notFound ? { onRetry: () => state.refetch() } : {})}
      />
    );
  } else if (state.data !== undefined) {
    body = children(state.data);
  }
  return (
    <section
      id="server-admin"
      tabIndex={-1}
      aria-labelledby={headingId}
      className={cn(
        "flex min-w-0 scroll-mt-6 flex-col gap-6",
        !first && "border-t pt-6",
        regionFocusClass,
      )}
      data-admin-group=""
    >
      {/* On phones the text has its own row under the tag; the switch follows it. */}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <h2 id={headingId} className="sr-only">
          {t`Admin sections`}
        </h2>
        <AdminTag />
        <p className="min-w-0 flex-1 text-sm text-muted-foreground max-sm:basis-full">
          {view.enabled ? (
            <Trans>Only admins see the sections below.</Trans>
          ) : (
            <Trans>Resources, ports, install and lifecycle of this server.</Trans>
          )}
        </p>
        {view.canToggle && (
          <label
            htmlFor={switchId}
            className="flex min-h-8 items-center gap-2 text-sm font-medium pointer-coarse:min-h-11"
          >
            <SettingsSwitch
              id={switchId}
              checked={view.enabled}
              onChange={(event) => view.setEnabled(event.currentTarget.checked)}
            />
            <Trans>Show admin sections</Trans>
          </label>
        )}
      </div>
      {body}
    </section>
  );
}

/**
 * The admin sections of one tab in their own component, for tabs whose other
 * content does not need the admin view.
 */
export function AdminSections({
  server,
  first,
  children,
}: {
  server: Server;
  first?: boolean;
  children: (admin: AdminServer, view: AdminView) => ReactNode;
}) {
  const view = useAdminView(server);
  return (
    <AdminGroup view={view} {...(first !== undefined ? { first } : {})}>
      {(admin) => children(admin, view)}
    </AdminGroup>
  );
}

/**
 * The install of the server for admins: state, exit code, times, the failure,
 * the kept log tail and the live install output. Reinstall itself sits in the
 * settings' danger zone.
 */
export function AdminInstallSection({
  admin,
  report,
}: {
  admin: AdminServer;
  report: AdminView["report"];
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const stateLabel = useInstallStateLabel();
  const { server, install } = admin;
  const errorCode =
    install.error_type !== null ? problemCodeFromType(install.error_type) : undefined;
  const at = (value: string | null) => (value !== null ? formatDateTime(value, i18n.locale) : "–");
  return (
    <AdminServerSection id="server-install" report={report}>
      <PreviewSection title={t`Install`}>
        <FactGrid className="max-sm:grid-cols-2">
          <FactCell label={t`State`}>{stateLabel(install.state)}</FactCell>
          <FactCell label={t`Exit code`}>{install.exit_code ?? "–"}</FactCell>
          <FactCell label={t`Started`}>{at(install.started_at)}</FactCell>
          <FactCell label={t`Finished`}>{at(install.finished_at)}</FactCell>
          {errorCode !== undefined && (
            <FactCell label={t`Failure`} wide>
              {problemMessage(i18n, errorCode)}
            </FactCell>
          )}
        </FactGrid>
        {(install.attempt_command_id !== null || errorCode !== undefined) && (
          <TechnicalDetails>
            {install.attempt_command_id !== null && (
              <Fact label={t`Attempt`}>
                <code className="font-mono text-xs break-all">{install.attempt_command_id}</code>
              </Fact>
            )}
            {errorCode !== undefined && (
              <Fact label={t`Error code`}>
                <code className="font-mono text-xs break-all">{errorCode}</code>
              </Fact>
            )}
          </TechnicalDetails>
        )}
        {install.log_tail.length > 0 ? (
          <InstallLogTail value={install.log_tail.join("\n")} />
        ) : (
          <p className="text-sm text-muted-foreground">
            <Trans>No install output yet.</Trans>
          </p>
        )}
        {install.log_truncated && (
          <p className="text-sm text-muted-foreground">
            <Trans>
              Only the last lines are kept; earlier output was cut off. Hidden variable values are
              replaced by [redacted].
            </Trans>
          </p>
        )}
        {canReadInstallLog(user, server) && <InstallOutput server={server} />}
      </PreviewSection>
    </AdminServerSection>
  );
}

/** Raw machine data (IDs, error codes) behind a disclosure (audit §3.2). */
export function TechnicalDetails({ children }: { children: ReactNode }) {
  return (
    <details className="group rounded-md text-sm">
      <summary className="flex min-h-10 w-fit cursor-pointer list-none items-center gap-1.5 rounded-md text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
        <ChevronRightIcon
          aria-hidden="true"
          className="size-4 transition-transform group-open:rotate-90 motion-reduce:transition-none"
        />
        <Trans>Technical details</Trans>
      </summary>
      <div className="pt-2 pl-5.5">
        <Facts>{children}</Facts>
      </div>
    </details>
  );
}

/** The kept install log in the console's palette (read-only, never HTML). */
function InstallLogTail({ value }: { value: string }) {
  const { t } = useLingui();
  const id = useId();
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <label htmlFor={id} className="text-sm font-medium">
        {t`Install log (last lines)`}
      </label>
      <textarea
        id={id}
        readOnly
        value={value}
        // As tall as the log, between three and eight lines.
        rows={Math.min(8, Math.max(3, value.split("\n").length))}
        spellCheck={false}
        wrap="off"
        translate="no"
        className="w-full min-w-0 resize-y rounded-lg border border-border-strong bg-[#070b0e] p-3 font-mono text-xs leading-relaxed text-[#d8e2e7] outline-none selection:bg-[#d8e2e7] selection:text-[#070b0e] focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring"
      />
    </div>
  );
}
