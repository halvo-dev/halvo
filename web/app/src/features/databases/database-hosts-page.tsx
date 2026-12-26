// `/admin/database-hosts` (SPEC-0007 AC-15, P-INFRA-05, D14, D15, D21, D43,
// D47, D51, D56): the MySQL/MariaDB hosts with engine, version and grant
// escaping, TLS mode warnings, node bindings and container access; create and
// edit with the admin password write-only (S-13), the connection test, and
// delete (409 while databases exist). Host and port are fixed while the host
// has databases (D43).

import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import {
  ChevronDownIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  DatabaseIcon,
  PencilIcon,
  PlayIcon,
  PlusIcon,
  ShieldAlertIcon,
  Trash2Icon,
} from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { RowMenu } from "@/components/ui/row-menu";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { stackedLines } from "@/features/admin/admin-ui";
import { firstSheetField, revealFocused } from "@/features/backups/sheet-focus";
import { DatabaseAdminFrame } from "@/features/databases/database-admin-nav";
import {
  ADMIN_PAGE_SIZE,
  CONTAINER_ACCESS_MAX,
  type DatabaseContainerAccess,
  type DatabaseHost,
  type DatabaseHostTestResult,
  type DatabaseTLSMode,
  databaseKeys,
  HOST_NAME_MAX,
  hostPort,
  PORT_MAX,
  PORT_MIN,
  parseWhole,
  TLS_MODES,
} from "@/features/databases/database-model";
import { HostDatabases } from "@/features/databases/host-databases";
import { Fact, Facts } from "@/features/eggs/egg-preview";
import { checkboxClass, selectClass, textareaClass } from "@/features/eggs/form-fields";
import { useAllNodes } from "@/features/nodes/node-queries";
import { Pill } from "@/features/resources/resource-ui";
import { Meter } from "@/features/servers/server-usage";
import {
  pageHeading,
  type RemovalFocus,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, problemCodeFromType, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const stack = stackedLines;

type NodeOption = Pick<Schemas["Node"], "id" | "name">;

export function useDatabaseHosts(enabled: boolean) {
  return useInfiniteQuery({
    queryKey: databaseKeys.hosts(),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/database-hosts", {
          params: {
            query: {
              limit: ADMIN_PAGE_SIZE,
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_cursor ?? undefined,
    enabled,
    retry: false,
  });
}

export function useTlsLabel() {
  const { t } = useLingui();
  return (mode: DatabaseTLSMode): string => {
    switch (mode) {
      case "verify_identity":
        return t`Encrypted, certificate and host name checked`;
      case "verify_ca":
        return t`Encrypted, certificate checked`;
      case "required":
        return t`Encrypted, not verified`;
      case "disabled":
        return t`Not encrypted`;
    }
  };
}

export function DatabaseHostsPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canManage = canPerform(user, "admin.database_hosts.manage");
  const [status, setStatus] = useState("");
  return (
    <DatabaseAdminFrame
      title={t`Database hosts`}
      description={
        <Trans>MySQL and MariaDB servers on which game servers get their databases.</Trans>
      }
      action={
        canManage ? (
          <HostDialog onSaved={(host) => setStatus(t`The host “${host.name}” was added.`)} />
        ) : undefined
      }
      allowed={canPerform(user, "admin.database_hosts.read")}
      noPermission={t`You do not have permission to see database hosts.`}
    >
      <p role="status" className="mb-4 text-sm empty:sr-only">
        {status}
      </p>
      <HostList canManage={canManage} onStatus={setStatus} />
    </DatabaseAdminFrame>
  );
}

function HostList({
  canManage,
  onStatus,
}: {
  canManage: boolean;
  onStatus: (status: string) => void;
}) {
  const { t } = useLingui();
  const query = useDatabaseHosts(true);
  const nodes = useAllNodes();
  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading database hosts…`}
        </p>
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The database hosts could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const hosts = query.data.pages.flatMap((page) => page.data);
  if (hosts.length === 0) {
    return (
      <EmptyState
        data-empty="database-hosts"
        icon={<DatabaseIcon />}
        title={<Trans>No database host yet</Trans>}
        description={
          canManage ? (
            <Trans>
              Servers cannot get databases until a host exists. Add a MySQL 8.0 or MariaDB 10.6 (or
              newer) server with an admin user that may create users and databases.
            </Trans>
          ) : (
            <Trans>Servers cannot get databases until a host exists.</Trans>
          )
        }
      />
    );
  }
  const nodeList: readonly NodeOption[] = nodes.nodes;
  return (
    <div className="flex flex-col gap-3">
      <HostTable hosts={hosts} nodes={nodeList} canManage={canManage} onStatus={onStatus} />
      {query.hasNextPage && (
        <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
          <Trans>Load more hosts</Trans>
        </LoadMoreButton>
      )}
    </div>
  );
}

function nodeName(nodes: readonly NodeOption[], id: string): string {
  return nodes.find((node) => node.id === id)?.name ?? id;
}

/**
 * TASK-0311 (density rules 4 and 5): one table row per host — name with
 * engine, the address game servers use, TLS, databases, nodes, one primary
 * action (Edit) and the row menu (Test, Delete); every other setting, the
 * TLS warning and the test result sit in the row's expansion.
 */
function HostTable({
  hosts,
  nodes,
  canManage,
  onStatus,
}: {
  hosts: readonly DatabaseHost[];
  nodes: readonly NodeOption[];
  canManage: boolean;
  onStatus: (status: string) => void;
}) {
  const { t } = useLingui();
  const captionId = useId();
  const removal = useRemovalFocus(pageHeading);
  return (
    <div className={stack.container}>
      <TableFrame aria-labelledby={captionId}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {t`Database hosts`}
          </TableCaption>
          <TableHeader sticky className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`Name`}</TableHead>
              <TableHead scope="col">{t`Address for game servers`}</TableHead>
              <TableHead scope="col">{t`TLS`}</TableHead>
              <TableHead scope="col">{t`Databases`}</TableHead>
              <TableHead scope="col">{t`Nodes`}</TableHead>
              <TableHead scope="col">
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {hosts.map((host) => (
              <HostRow
                key={host.id}
                host={host}
                nodes={nodes}
                removal={removal}
                canManage={canManage}
                onStatus={onStatus}
              />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

function HostRow({
  host,
  nodes,
  removal,
  canManage,
  onStatus,
}: {
  host: DatabaseHost;
  nodes: readonly NodeOption[];
  removal: RemovalFocus;
  /** Without it the row only shows the host: no edit, test or delete. */
  canManage: boolean;
  onStatus: (status: string) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const tlsLabel = useTlsLabel();
  const inUseId = useId();
  const detailsId = useId();
  const menuRef = useRef<HTMLButtonElement>(null);
  const finalFocus = useRowRemovalFocus(removal, menuRef);
  const [expanded, setExpanded] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [test, setTest] = useState<
    | { state: "idle" }
    | { state: "running" }
    | { state: "done"; result: DatabaseHostTestResult }
    | { state: "error"; message: string }
  >({ state: "idle" });
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const name = host.name;
  const inUse = host.database_count > 0;
  const engine = host.engine === "mariadb" ? "MariaDB" : "MySQL";

  async function runTest() {
    // The result shows in the expansion.
    setExpanded(true);
    setTest({ state: "running" });
    try {
      const result = await unwrap(
        api.POST("/api/application/database-hosts/{host_id}/test", {
          params: { path: { host_id: host.id } },
        }),
      );
      setTest({ state: "done", result });
    } catch (error) {
      setTest({
        state: "error",
        message: failureText(i18n, error, t`The test could not be run. Try again.`),
      });
    }
  }

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/application/database-hosts/{host_id}", {
          params: { path: { host_id: host.id } },
        }),
      );
      removal.removed(host.id);
      onStatus(t`The host “${name}” was deleted.`);
      await queryClient.invalidateQueries({ queryKey: databaseKeys.hosts() });
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The host could not be deleted. Try again.`);
    }
  }

  const testCode =
    test.state === "done" && test.result.error_type !== null
      ? problemCodeFromType(test.result.error_type)
      : undefined;
  const weakTls = host.tls_mode === "required" || host.tls_mode === "disabled";
  // The TLS column already marks weak TLS in the warning colour; the flag is
  // for a failed test, whose reason sits in the expansion.
  const flagged = test.state === "done" && !test.result.ok;
  return (
    <>
      <TableRow data-host={host.id} className={cn(stack.row, expanded && "border-b-0")}>
        <TableHead
          scope="row"
          className={cn(
            stack.cell,
            stack.name,
            canManage ? stack.besideThree : stack.besideOne,
            "min-w-40 py-2 text-sm font-normal whitespace-normal text-foreground",
          )}
        >
          <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <span className="font-semibold break-words" data-host-name="">
              {host.name}
            </span>
            {flagged && (
              <span className="inline-flex items-center" data-row-flag="">
                <CircleAlertIcon aria-hidden="true" className="size-4 text-destructive" />
                <span className="sr-only">{t`The details say why the test failed.`}</span>
              </span>
            )}
          </span>
          <span className="block text-xs text-muted-foreground">{`${engine} ${host.version}`}</span>
          {canManage && inUse && (
            <span id={inUseId} className="sr-only">
              <Trans>The host still has databases; delete them first.</Trans>
            </span>
          )}
        </TableHead>
        <TableCell className={cn(stack.cell, "min-w-36")}>
          <code translate="no" className="font-mono text-xs wrap-anywhere">
            {hostPort(host.display_address, host.port)}
          </code>
        </TableCell>
        <TableCell className={cn(stack.cell, "min-w-32")}>
          <span className={cn(weakTls && "text-warning")} data-tls={host.tls_mode}>
            {tlsLabel(host.tls_mode)}
          </span>
        </TableCell>
        <TableCell
          data-label={t`Databases`}
          className={cn(stack.cell, stack.named, "whitespace-nowrap")}
        >
          <span className="tabular-nums">
            {host.max_databases === null
              ? t`${n(host.database_count)} (no limit)`
              : t`${n(host.database_count)} of ${n(host.max_databases)}`}
          </span>
          {/* P-12 (TASK-0298): the usage bar repeats the figure (decorative). */}
          {host.max_databases !== null && host.max_databases > 0 && (
            <Meter
              value={(host.database_count / host.max_databases) * 100}
              className="mt-1 w-24 @max-3xl/rows:hidden"
            />
          )}
        </TableCell>
        <TableCell className={cn(stack.cell, "whitespace-nowrap")}>
          {host.node_ids.length === 0
            ? t`All nodes`
            : host.node_ids.length === 1
              ? nodeName(nodes, host.node_ids[0] ?? "")
              : t`${n(host.node_ids.length)} nodes`}
        </TableCell>
        <TableCell className={cn(stack.cell, stack.actions)}>
          <span className={stack.actionsRow}>
            {canManage && (
              <HostDialog
                host={host}
                compact
                onSaved={(saved) => onStatus(t`The host “${saved.name}” was saved.`)}
              />
            )}
            <button
              type="button"
              aria-expanded={expanded}
              aria-controls={detailsId}
              aria-label={t`Details of ${name}`}
              onClick={() => setExpanded((open) => !open)}
              className={cn(buttonVariants({ variant: "ghost", size: "icon" }), stack.toggle)}
            >
              <ChevronDownIcon
                aria-hidden="true"
                className={cn(
                  "transition-transform duration-200 motion-reduce:transition-none",
                  expanded && "rotate-180",
                )}
              />
              <span aria-hidden="true" className={stack.toggleLabel}>
                {t`Details`}
              </span>
            </button>
            {canManage && (
              <span className="contents" {...removal.control(host.id)}>
                <RowMenu label={t`More actions for ${name}`} triggerRef={menuRef}>
                  <DropdownMenuItem
                    disabled={test.state === "running"}
                    onClick={() => void runTest()}
                  >
                    <PlayIcon aria-hidden="true" />
                    {test.state === "running" ? <Trans>Testing…</Trans> : <Trans>Test</Trans>}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem
                    variant="destructive"
                    disabled={inUse}
                    aria-describedby={inUse ? inUseId : undefined}
                    onClick={() => setDeleting(true)}
                  >
                    <Trash2Icon aria-hidden="true" />
                    <Trans>Delete</Trans>
                  </DropdownMenuItem>
                </RowMenu>
              </span>
            )}
          </span>
          <ConfirmDialog
            open={deleting}
            onOpenChange={setDeleting}
            finalFocus={finalFocus}
            title={t`Delete ${name}?`}
            description={
              <Trans>
                The host is removed from the panel. Nothing on the database server changes.
              </Trans>
            }
            confirmLabel={t`Delete host`}
            pendingLabel={t`Deleting…`}
            destructive
            onConfirm={remove}
          />
        </TableCell>
      </TableRow>
      <TableRow
        id={detailsId}
        hidden={!expanded}
        data-host-details={host.id}
        className={stack.details}
      >
        <TableCell colSpan={6} className={stack.detailsCell}>
          <div className="flex min-w-0 flex-col gap-3 whitespace-normal">
            {/* The test result is announced even while the row is folded. */}
            <div role="status" className="text-sm empty:sr-only">
              {test.state === "running" && (
                <p className="text-muted-foreground">
                  <Trans>Testing the connection…</Trans>
                </p>
              )}
              {test.state === "done" &&
                (test.result.ok ? (
                  <p className="flex items-start gap-2" data-test-result="ok">
                    <CircleCheckIcon
                      aria-hidden="true"
                      className="mt-0.5 size-4 shrink-0 text-success"
                    />
                    <span className="min-w-0 break-words">
                      {test.result.engine !== null && test.result.version !== null
                        ? t`The connection works: ${test.result.engine === "mariadb" ? "MariaDB" : "MySQL"} ${test.result.version}.`
                        : t`The connection works.`}
                    </span>
                  </p>
                ) : (
                  <p className="flex items-start gap-2 text-destructive" data-test-result="failed">
                    <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                    <span className="min-w-0 break-words">
                      {testCode !== undefined
                        ? problemMessage(i18n, testCode)
                        : t`The test failed.`}
                    </span>
                  </p>
                ))}
              {test.state === "error" && <p className="text-destructive">{test.message}</p>}
            </div>
            {expanded && (
              <>
                {host.tls_mode === "disabled" && <TlsWarning mode="disabled" />}
                {host.tls_mode === "required" && <TlsWarning mode="required" />}
                {host.allow_private_network && (
                  <p className="text-sm" data-badge="private-network">
                    <Pill>{t`Private network allowed`}</Pill>
                  </p>
                )}
                {canManage && inUse && (
                  <p className="text-sm text-muted-foreground">
                    <Trans>The host still has databases; delete them first.</Trans>
                  </p>
                )}
                <HostFacts host={host} nodes={nodes} />
                <HostDatabases host={host} />
              </>
            )}
          </div>
        </TableCell>
      </TableRow>
    </>
  );
}

/** Every setting of a host, in its row's expansion. */
function HostFacts({ host, nodes }: { host: DatabaseHost; nodes: readonly NodeOption[] }) {
  const { t, i18n } = useLingui();
  const tlsLabel = useTlsLabel();
  return (
    <Facts>
      <Fact label={t`Panel connects to`}>
        <code translate="no" className="font-mono text-xs break-all">
          {hostPort(host.host, host.port)}
        </code>
      </Fact>
      <Fact label={t`Admin user`}>
        <code translate="no" className="font-mono text-xs break-all">
          {host.admin_user}
        </code>{" "}
        <span className="text-muted-foreground">
          {host.has_password ? t`(password stored)` : t`(no password stored)`}
        </span>
      </Fact>
      <Fact label={t`TLS`}>{tlsLabel(host.tls_mode)}</Fact>
      <Fact label={t`Nodes`}>
        {host.node_ids.length === 0 ? (
          t`All nodes`
        ) : (
          <ul className="flex flex-col gap-0.5">
            {host.node_ids.map((id) => (
              <li key={id} className="break-words">
                {nodeName(nodes, id)}
              </li>
            ))}
          </ul>
        )}
      </Fact>
      <Fact label={t`Container access`}>
        {host.container_access.length === 0 ? (
          t`None`
        ) : (
          <ul className="flex flex-col gap-0.5">
            {host.container_access.map((entry) => (
              <li key={`${entry.node_id}-${entry.address}-${entry.port}`} className="break-words">
                {nodeName(nodes, entry.node_id)}:{" "}
                <code translate="no" className="font-mono text-xs break-all">
                  {hostPort(entry.address, entry.port)}
                </code>
              </li>
            ))}
          </ul>
        )}
      </Fact>
      <Fact label={t`Underscores in grants`}>
        {host.grant_escape === "escaped"
          ? t`Escaped (no wildcards)`
          : t`Literal (partial_revokes on)`}
      </Fact>
      <Fact label={t`Added`}>{formatDateTime(host.created_at, i18n.locale)}</Fact>
    </Facts>
  );
}

function TlsWarning({ mode }: { mode: "required" | "disabled" }) {
  return (
    <p className="flex items-start gap-2 text-sm" data-warning={`tls-${mode}`}>
      <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
      <span className="min-w-0 break-words">
        {mode === "required" ? (
          <Trans>
            The connection is encrypted, but the certificate is not checked: someone in between
            could read the admin password.
          </Trans>
        ) : (
          <Trans>
            The connection is not encrypted. Use this only for a host on the same machine or reached
            through container access.
          </Trans>
        )}
      </span>
    </p>
  );
}

type FieldName =
  | "name"
  | "host"
  | "port"
  | "display_address"
  | "admin_user"
  | "admin_password"
  | "max_databases"
  | "tls_mode"
  | "ca_pem"
  | "node_ids"
  | "container_access";

/** The frozen contract's bound for DatabaseHost.max_databases (int32). */
const MAX_DATABASES_MAX = 2_147_483_647;

const FIELDS: readonly FieldName[] = [
  "name",
  "host",
  "port",
  "display_address",
  "admin_user",
  "admin_password",
  "max_databases",
  "tls_mode",
  "ca_pem",
  "node_ids",
  "container_access",
];

interface AccessDraft {
  key: number;
  node_id: string;
  address: string;
  port: string;
}

/** Create (no `host`) or edit one database host; the admin password is never shown. */
function HostDialog({
  host,
  compact: compactProp,
  onSaved,
}: {
  host?: DatabaseHost;
  /** A small trigger, for a table row. */
  compact?: boolean;
  onSaved: (host: DatabaseHost) => void;
}) {
  const { t, i18n } = useLingui();
  const compact = compactProp ?? false;
  const id = useId();
  const queryClient = useQueryClient();
  const tlsLabel = useTlsLabel();
  const nodes = useAllNodes();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const formRef = useRef<HTMLFormElement>(null);
  const accessCounter = useRef(0);
  const [open, setOpen] = useState(false);
  const [tls, setTls] = useState<DatabaseTLSMode>(host?.tls_mode ?? "verify_identity");
  const [privateNetwork, setPrivateNetwork] = useState(host?.allow_private_network ?? false);
  const [nodeIds, setNodeIds] = useState<Set<string>>(new Set(host?.node_ids ?? []));
  const [access, setAccess] = useState<AccessDraft[]>([]);
  const [errors, setErrors] = useState<Partial<Record<FieldName, string>>>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const editing = host !== undefined;
  const fixed = editing && host.database_count > 0;
  const name = host?.name ?? "";
  const nodeList: readonly NodeOption[] = nodes.nodes;

  function reset() {
    setTls(host?.tls_mode ?? "verify_identity");
    setPrivateNetwork(host?.allow_private_network ?? false);
    setNodeIds(new Set(host?.node_ids ?? []));
    setAccess(
      (host?.container_access ?? []).map((entry) => {
        accessCounter.current += 1;
        return {
          key: accessCounter.current,
          node_id: entry.node_id,
          address: entry.address,
          port: String(entry.port),
        };
      }),
    );
    setErrors({});
    setFormError(undefined);
  }

  function text(field: FieldName): string {
    switch (field) {
      case "name":
        return t`Enter a name with 1 to 191 characters.`;
      case "host":
        return t`Enter the host name or IP address the panel connects to.`;
      case "port":
        return t`Enter a port from 1 to 65,535.`;
      case "display_address":
        return t`Enter a host name or IP address, or leave it empty to use the host.`;
      case "admin_user":
        return t`Enter the admin user.`;
      case "admin_password":
        return t`Enter the admin password.`;
      case "max_databases":
        return t`Enter a whole number from 0 to 2,147,483,647, or leave it empty for no limit.`;
      case "tls_mode":
        return t`Choose how the panel secures the connection.`;
      case "ca_pem":
        return t`Paste a PEM certificate or leave it empty.`;
      case "node_ids":
        return t`One of the chosen nodes does not exist.`;
      case "container_access":
        return t`Each entry needs a node, a local IP address of that node and a port. At most 16 entries; with bound nodes only those nodes.`;
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const value = (field: string) => String(data.get(field) ?? "").trim();
    const next: Partial<Record<FieldName, string>> = {};
    const hostName = value("name");
    if (hostName === "" || [...hostName].length > HOST_NAME_MAX) next.name = text("name");
    const address = fixed ? host.host : value("host");
    if (address === "") next.host = text("host");
    const port = fixed ? host.port : parseWhole(value("port"), PORT_MIN, PORT_MAX);
    if (port === undefined) next.port = text("port");
    const adminUser = value("admin_user");
    if (adminUser === "") next.admin_user = text("admin_user");
    const password = String(data.get("admin_password") ?? "");
    if (!editing && password === "") next.admin_password = text("admin_password");
    const maxRaw = value("max_databases");
    const maxDatabases = maxRaw === "" ? null : parseWhole(maxRaw, 0, MAX_DATABASES_MAX);
    if (maxDatabases === undefined) next.max_databases = text("max_databases");
    const ca = value("ca_pem");
    if (ca !== "" && !ca.includes("-----BEGIN CERTIFICATE-----")) next.ca_pem = text("ca_pem");
    const removeCa = data.get("remove_ca") === "on";
    const entries: DatabaseContainerAccess[] = [];
    for (const draft of access) {
      const entryPort = parseWhole(draft.port, PORT_MIN, PORT_MAX);
      if (draft.node_id === "" || draft.address.trim() === "" || entryPort === undefined) {
        next.container_access = text("container_access");
      } else {
        entries.push({ node_id: draft.node_id, address: draft.address.trim(), port: entryPort });
      }
    }
    if (access.length > CONTAINER_ACCESS_MAX) next.container_access = text("container_access");
    if (nodeIds.size > 0 && entries.some((entry) => !nodeIds.has(entry.node_id))) {
      next.container_access = text("container_access");
    }
    setErrors(next);
    setFormError(undefined);
    if (Object.keys(next).length > 0) {
      const first = FIELDS.find((field) => next[field] !== undefined);
      formRef.current?.querySelector<HTMLElement>(`[data-field="${first}"]`)?.focus();
      return;
    }
    const displayAddress = value("display_address");
    const common = {
      name: hostName,
      admin_user: adminUser,
      max_databases: maxDatabases ?? null,
      tls_mode: tls,
      allow_private_network: privateNetwork,
      node_ids: [...nodeIds],
      container_access: entries,
      // Create: empty means "use the host" (the default). Edit: an absent field
      // keeps the stored address, so a cleared field sends the host instead.
      ...(displayAddress !== ""
        ? { display_address: displayAddress }
        : editing
          ? { display_address: address }
          : {}),
    };
    setPending(true);
    try {
      let saved: DatabaseHost;
      if (host === undefined) {
        saved = await unwrap(
          api.POST("/api/application/database-hosts", {
            body: {
              ...common,
              host: address,
              port: port ?? 3306,
              admin_password: password,
              ...(ca !== "" ? { ca_pem: ca } : {}),
            },
          }),
        );
      } else {
        saved = await unwrap(
          api.PATCH("/api/application/database-hosts/{host_id}", {
            params: { path: { host_id: host.id } },
            body: {
              ...common,
              ...(fixed ? {} : { host: address, port: port ?? host.port }),
              ...(password !== "" ? { admin_password: password } : {}),
              ...(ca !== "" ? { ca_pem: ca } : removeCa ? { ca_pem: null } : {}),
            },
          }),
        );
      }
      await queryClient.invalidateQueries({ queryKey: databaseKeys.hosts() });
      setOpen(false);
      onSaved(saved);
    } catch (error) {
      if (error instanceof ApiError && error.code === "container_access_protected") {
        showApiErrors({
          container_access: t`An entry points at a protected port of the panel, its database or the node. Choose another address or port.`,
        });
      } else if (error instanceof ApiError && error.fieldErrors.length > 0) {
        const mapped: Partial<Record<FieldName, string>> = {};
        let unmapped = false;
        for (const fieldError of error.fieldErrors) {
          const field = FIELDS.find(
            (candidate) =>
              fieldError.pointer === `/${candidate}` ||
              fieldError.pointer.startsWith(`/${candidate}/`),
          );
          if (field === undefined) unmapped = true;
          else mapped[field] ??= text(field);
        }
        showApiErrors(mapped, unmapped ? failureText(i18n, error, "") : undefined);
      } else {
        setFormError(
          failureText(
            i18n,
            error,
            t`The host could not be saved. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  // F2: errors the panel returns after Save are announced (the summary is an
  // alert) and the first invalid field or group gets the focus once rendered.
  const focusAfterErrors = useRef<FieldName | undefined>(undefined);
  function showApiErrors(mapped: Partial<Record<FieldName, string>>, summary?: string) {
    setErrors(mapped);
    setFormError(summary ?? t`The panel did not accept the host. Check the marked fields.`);
    focusAfterErrors.current = FIELDS.find((candidate) => mapped[candidate] !== undefined);
  }
  useEffect(() => {
    const target = focusAfterErrors.current;
    if (target === undefined || errors[target] === undefined) return;
    focusAfterErrors.current = undefined;
    formRef.current?.querySelector<HTMLElement>(`[data-field="${target}"]`)?.focus();
  }, [errors]);

  const described = (field: FieldName, hint = false) =>
    [
      hint ? `${id}-${field}-hint` : undefined,
      errors[field] !== undefined ? `${id}-${field}-error` : undefined,
    ]
      .filter((v) => v !== undefined)
      .join(" ") || undefined;
  const errorText = (field: FieldName) =>
    errors[field] !== undefined ? (
      <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
        {errors[field]}
      </p>
    ) : null;
  const field = (key: FieldName, label: string, input: ReactNode, hint?: ReactNode) => (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={`${id}-${key}`}>{label}</Label>
      {input}
      {hint !== undefined && (
        <p id={`${id}-${key}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      )}
      {errorText(key)}
    </div>
  );
  const inputProps = (key: FieldName, hint = false) => ({
    id: `${id}-${key}`,
    name: key,
    "data-field": key,
    autoComplete: "off",
    "aria-invalid": errors[key] !== undefined,
    "aria-describedby": described(key, hint),
  });

  return (
    <SideSheet
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (next) reset();
      }}
    >
      <SideSheetTrigger
        ref={triggerRef}
        {...(editing ? { "aria-label": t`Edit ${name}` } : {})}
        render={
          <Button
            variant={editing ? "outline" : "default"}
            size={compact ? "sm" : "default"}
            className={cn(compact && stack.cornerButton)}
          />
        }
      >
        {editing ? <PencilIcon aria-hidden="true" /> : <PlusIcon aria-hidden="true" />}
        <span className={cn(compact && stack.away)}>
          {editing ? <Trans>Edit</Trans> : <Trans>Add host</Trans>}
        </span>
      </SideSheetTrigger>
      {/* TASK-0306 (density rule 7): connection, nodes and container access are
          longer than the lg dialog, so a host opens in a side sheet; the actions
          stay in view. */}
      <SideSheetContent
        size="lg"
        finalFocus={triggerRef}
        ref={sheetRef}
        initialFocus={() => firstSheetField(sheetRef.current)}
      >
        <form
          ref={formRef}
          noValidate
          onSubmit={(event) => void submit(event)}
          className="flex min-h-0 min-w-0 flex-1 flex-col"
        >
          <SideSheetHeader>
            <SideSheetTitle>{editing ? t`Edit ${name}` : t`Add a database host`}</SideSheetTitle>
            <SideSheetDescription>
              <Trans>
                Saving tests the connection and checks that the admin user may create users and
                databases.
              </Trans>
            </SideSheetDescription>
          </SideSheetHeader>
          <SideSheetBody className="gap-5" onFocus={revealFocused}>
            {formError !== undefined && (
              <Alert variant="destructive">
                <CircleAlertIcon aria-hidden="true" />
                <AlertDescription className="break-words">{formError}</AlertDescription>
              </Alert>
            )}
            {field(
              "name",
              t`Name`,
              <Input {...inputProps("name")} defaultValue={host?.name ?? ""} className="h-10" />,
            )}
            <div className="grid min-w-0 gap-4 sm:grid-cols-[minmax(0,1fr)_8rem]">
              {field(
                "host",
                t`Host`,
                <Input
                  {...inputProps("host", fixed)}
                  defaultValue={host?.host ?? ""}
                  readOnly={fixed}
                  spellCheck={false}
                  translate="no"
                  className="h-10 font-mono"
                />,
                fixed ? <Trans>Fixed while the host has databases.</Trans> : undefined,
              )}
              {field(
                "port",
                t`Port`,
                <Input
                  {...inputProps("port")}
                  type="number"
                  inputMode="numeric"
                  min={PORT_MIN}
                  max={PORT_MAX}
                  defaultValue={host?.port ?? 3306}
                  readOnly={fixed}
                  className="h-10 tabular-nums"
                />,
              )}
            </div>
            {field(
              "display_address",
              t`Address for game servers (optional)`,
              <Input
                {...inputProps("display_address", true)}
                defaultValue={host?.display_address ?? ""}
                spellCheck={false}
                translate="no"
                className="h-10 font-mono"
              />,
              <Trans>Shown to users in the connection details. Empty uses the host.</Trans>,
            )}
            <div className="grid min-w-0 gap-4 sm:grid-cols-2">
              {field(
                "admin_user",
                t`Admin user`,
                <Input
                  {...inputProps("admin_user")}
                  defaultValue={host?.admin_user ?? ""}
                  spellCheck={false}
                  translate="no"
                  className="h-10 font-mono"
                />,
              )}
              {field(
                "admin_password",
                editing ? t`New admin password (optional)` : t`Admin password`,
                <Input
                  {...inputProps("admin_password", editing)}
                  type="password"
                  autoComplete="new-password"
                  className="h-10"
                />,
                editing ? <Trans>Empty keeps the stored password.</Trans> : undefined,
              )}
            </div>
            {field(
              "max_databases",
              t`Maximum databases (optional)`,
              <Input
                {...inputProps("max_databases", true)}
                type="number"
                inputMode="numeric"
                min={0}
                max={MAX_DATABASES_MAX}
                step={1}
                defaultValue={host?.max_databases ?? ""}
                className="h-10 w-40 tabular-nums"
              />,
              <Trans>
                Empty means no limit for this host. 0 keeps its databases but allows no new ones.
              </Trans>,
            )}
            {field(
              "tls_mode",
              t`TLS`,
              <select
                {...inputProps("tls_mode")}
                className={selectClass}
                value={tls}
                onChange={(event) => setTls(event.currentTarget.value as DatabaseTLSMode)}
              >
                {TLS_MODES.map((mode) => (
                  <option key={mode} value={mode}>
                    {tlsLabel(mode)}
                  </option>
                ))}
              </select>,
            )}
            {(tls === "required" || tls === "disabled") && <TlsWarning mode={tls} />}
            {field(
              "ca_pem",
              t`CA certificate (optional)`,
              <textarea
                {...inputProps("ca_pem", true)}
                rows={3}
                spellCheck={false}
                translate="no"
                className={`${textareaClass} font-mono text-xs`}
              />,
              editing ? (
                <Trans>
                  Empty keeps the current certificate setting. Without a custom CA the system roots
                  are used.
                </Trans>
              ) : (
                <Trans>Without a custom CA the system roots are used.</Trans>
              ),
            )}
            {editing && (
              <Label htmlFor={`${id}-remove_ca`} className="w-fit cursor-pointer leading-snug">
                <input
                  id={`${id}-remove_ca`}
                  name="remove_ca"
                  type="checkbox"
                  className={checkboxClass}
                />
                <Trans>Remove a custom CA and use the system roots</Trans>
              </Label>
            )}
            <div className="flex flex-col gap-1">
              <Label htmlFor={`${id}-private`} className="w-fit cursor-pointer leading-snug">
                <input
                  id={`${id}-private`}
                  type="checkbox"
                  className={checkboxClass}
                  checked={privateNetwork}
                  onChange={(event) => setPrivateNetwork(event.currentTarget.checked)}
                  aria-describedby={`${id}-private-hint`}
                />
                <Trans>Allow private and loopback addresses</Trans>
              </Label>
              <p
                id={`${id}-private-hint`}
                className="ps-6 text-sm break-words text-muted-foreground"
              >
                <Trans>
                  Needed when the host is in your own network or on this machine. Link-local and
                  metadata addresses are always refused.
                </Trans>
              </p>
            </div>
            <fieldset
              className="flex min-w-0 flex-col gap-2"
              data-field="node_ids"
              tabIndex={-1}
              aria-describedby={described("node_ids", true)}
            >
              <legend className="mb-2 text-sm leading-none font-medium">
                <Trans>Nodes</Trans>
              </legend>
              <p id={`${id}-node_ids-hint`} className="text-sm text-muted-foreground">
                <Trans>
                  Servers on the chosen nodes may use this host. None chosen: every node.
                </Trans>
              </p>
              {!nodes.allowed ? (
                <p className="text-sm text-muted-foreground">
                  {t`Choosing nodes needs the permission to see nodes.`}
                </p>
              ) : nodes.loading ? (
                <p className="text-sm text-muted-foreground">{t`Loading nodes…`}</p>
              ) : nodes.failed ? (
                <div className="flex flex-col items-start gap-2">
                  <p role="alert" className="text-sm text-destructive">
                    {t`The nodes could not be loaded.`}
                  </p>
                  <Button type="button" variant="outline" onClick={nodes.retry}>
                    <Trans>Load the nodes again</Trans>
                  </Button>
                </div>
              ) : (
                <ul className="flex flex-col gap-1">
                  {nodeList.map((node) => (
                    <li key={node.id}>
                      <Label
                        htmlFor={`${id}-node-${node.id}`}
                        className="w-fit cursor-pointer leading-snug break-words"
                      >
                        <input
                          id={`${id}-node-${node.id}`}
                          type="checkbox"
                          className={checkboxClass}
                          checked={nodeIds.has(node.id)}
                          onChange={(event) => {
                            const next = new Set(nodeIds);
                            if (event.currentTarget.checked) next.add(node.id);
                            else next.delete(node.id);
                            setNodeIds(next);
                          }}
                        />
                        {node.name}
                      </Label>
                    </li>
                  ))}
                </ul>
              )}
              {errorText("node_ids")}
            </fieldset>
            <fieldset
              className="flex min-w-0 flex-col gap-3"
              data-field="container_access"
              tabIndex={-1}
              aria-describedby={described("container_access", true)}
            >
              <legend className="mb-2 text-sm leading-none font-medium">
                <Trans>Container access</Trans>
              </legend>
              <p
                id={`${id}-container_access-hint`}
                className="text-sm break-words text-muted-foreground"
              >
                <Trans>
                  For a database server on a node itself: game containers of that node may then
                  connect to exactly this local address and port. The ports of the panel, its
                  database and the node are always refused.
                </Trans>
              </p>
              {access.length > 0 && (
                <ol className="flex flex-col gap-3">
                  {access.map((draft, index) => {
                    const number = index + 1;
                    const update = (change: Partial<AccessDraft>) =>
                      setAccess((current) =>
                        current.map((entry) =>
                          entry.key === draft.key ? { ...entry, ...change } : entry,
                        ),
                      );
                    const base = `${id}-access-${draft.key}`;
                    return (
                      <li
                        key={draft.key}
                        className="flex min-w-0 flex-col gap-2 rounded-lg border p-3"
                        data-access-row=""
                      >
                        <span className="text-sm font-semibold">{t`Entry ${number}`}</span>
                        <div className="grid min-w-0 gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_7rem]">
                          <div className="flex min-w-0 flex-col gap-1">
                            <Label htmlFor={`${base}-node`}>{t`Node`}</Label>
                            <select
                              id={`${base}-node`}
                              className={selectClass}
                              value={draft.node_id}
                              onChange={(event) => update({ node_id: event.currentTarget.value })}
                            >
                              <option value="">{t`Choose a node`}</option>
                              {nodeList.map((node) => (
                                <option key={node.id} value={node.id}>
                                  {node.name}
                                </option>
                              ))}
                            </select>
                          </div>
                          <div className="flex min-w-0 flex-col gap-1">
                            <Label htmlFor={`${base}-address`}>{t`Local IP address`}</Label>
                            <Input
                              id={`${base}-address`}
                              value={draft.address}
                              onChange={(event) => update({ address: event.currentTarget.value })}
                              autoComplete="off"
                              spellCheck={false}
                              translate="no"
                              className="h-10 font-mono"
                            />
                          </div>
                          <div className="flex min-w-0 flex-col gap-1">
                            <Label htmlFor={`${base}-port`}>{t`Port`}</Label>
                            <Input
                              id={`${base}-port`}
                              type="number"
                              inputMode="numeric"
                              min={PORT_MIN}
                              max={PORT_MAX}
                              value={draft.port}
                              onChange={(event) => update({ port: event.currentTarget.value })}
                              autoComplete="off"
                              className="h-10 tabular-nums"
                            />
                          </div>
                        </div>
                        <Button
                          type="button"
                          variant="outline"
                          className="self-start"
                          aria-label={t`Remove entry ${number}`}
                          onClick={() =>
                            setAccess((current) =>
                              current.filter((entry) => entry.key !== draft.key),
                            )
                          }
                        >
                          <Trash2Icon aria-hidden="true" />
                          <Trans>Remove</Trans>
                        </Button>
                      </li>
                    );
                  })}
                </ol>
              )}
              <Button
                type="button"
                variant="outline"
                className="self-start"
                disabled={access.length >= CONTAINER_ACCESS_MAX}
                onClick={() => {
                  accessCounter.current += 1;
                  setAccess([
                    ...access,
                    { key: accessCounter.current, node_id: "", address: "", port: "3306" },
                  ]);
                }}
              >
                <PlusIcon aria-hidden="true" />
                <Trans>Add container access</Trans>
              </Button>
              {errorText("container_access")}
            </fieldset>
          </SideSheetBody>
          <SideSheetFooter>
            <SideSheetClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </SideSheetClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? (
                <Trans>Testing and saving…</Trans>
              ) : editing ? (
                <Trans>Save host</Trans>
              ) : (
                <Trans>Add host</Trans>
              )}
            </Button>
          </SideSheetFooter>
        </form>
      </SideSheetContent>
    </SideSheet>
  );
}
