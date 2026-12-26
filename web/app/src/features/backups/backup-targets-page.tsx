// `/admin/backups/targets` (SPEC-0006 AC-29, P-INFRA-06, D2, D16, D62, D87):
// where backups go. Create and edit with the S3 secret write-only (S-13), the
// node-local and private-network warnings, the target budgets and their
// measured usage, the probe (test) result and delete (409 when in use).

import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import {
  ArchiveIcon,
  ChevronDownIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  PencilIcon,
  PlayIcon,
  PlusIcon,
  ShieldAlertIcon,
  Trash2Icon,
} from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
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
import { Mono } from "@/features/admin/admin-ui";
import { AdminBackupsFrame, useBackupTargets } from "@/features/backups/admin-backups-nav";
import { backupTableStack as stack } from "@/features/backups/admin-backups-table";
import {
  type BackupTarget,
  type BackupTargetKind,
  backupKeys,
  bytesToGibField,
  errorCode,
  GIB,
  parseGib,
} from "@/features/backups/backup-model";
import { NodeLocalWarning, useTargetKindLabel } from "@/features/backups/backup-ui";
import { firstSheetField, revealFocused } from "@/features/backups/sheet-focus";
import { Fact, Facts } from "@/features/eggs/egg-preview";
import { checkboxClass, selectClass, textareaClass } from "@/features/eggs/form-fields";
import { Pill } from "@/features/resources/resource-ui";
import { Meter } from "@/features/servers/server-usage";
import {
  pageHeading,
  type RemovalFocus,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, isApiError, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes, formatDateTime, inputUnits } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const KINDS: readonly BackupTargetKind[] = ["gateway_disk", "gateway_s3", "node_local"];
// The frozen contract allows 191 characters for target names (like backup names).
const NAME_MAX = 191;

export function BackupTargetsPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canManage = canPerform(user, "admin.backup_targets.manage");
  return (
    <AdminBackupsFrame
      title={t`Backup targets`}
      description={<Trans>Where the backups of each node are stored.</Trans>}
      action={canManage ? <TargetDialog /> : undefined}
      allowed={canPerform(user, "admin.backup_targets.read")}
      noPermission={t`You do not have permission to see backup targets.`}
    >
      <TargetList canManage={canManage} />
    </AdminBackupsFrame>
  );
}

function TargetList({ canManage }: { canManage: boolean }) {
  const { t } = useLingui();
  const query = useBackupTargets();
  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading backup targets…`}
        </p>
        <Skeleton className="h-32 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The backup targets could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const targets = query.data.data;
  if (targets.length === 0) {
    return (
      <EmptyState
        data-empty="targets"
        icon={<ArchiveIcon />}
        title={<Trans>No backup target yet</Trans>}
        description={
          canManage ? (
            <Trans>
              Backups are unavailable until a target exists. Add one and make it the default, or
              bind it to nodes on their node pages.
            </Trans>
          ) : (
            <Trans>Backups are unavailable until a target exists.</Trans>
          )
        }
      />
    );
  }
  return <TargetTable targets={targets} canManage={canManage} />;
}

/**
 * TASK-0306 (density rules 4 and 5): one table row per target — name, kind,
 * usage, repositories, bound nodes, one primary action (edit) and
 * the row menu (test, delete), like the backups tables. Warnings, the
 * location, the S3 and gateway details and the reserve sit in the row's
 * expansion. Below a 48 rem
 * wide container the table stacks (MWG responsive-table).
 */
function TargetTable({
  targets,
  canManage,
}: {
  targets: readonly BackupTarget[];
  canManage: boolean;
}) {
  const { t } = useLingui();
  const removal = useRemovalFocus(pageHeading);
  const captionId = useId();
  return (
    <div className="@container/backups min-w-0">
      <TableFrame aria-labelledby={captionId}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {t`Backup targets`}
          </TableCaption>
          <TableHeader sticky className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`Name`}</TableHead>
              <TableHead scope="col">{t`Kind`}</TableHead>
              <TableHead scope="col">{t`Used`}</TableHead>
              <TableHead scope="col" numeric>
                {t`Repositories`}
              </TableHead>
              <TableHead scope="col" numeric>
                {t`Bound nodes`}
              </TableHead>
              <TableHead scope="col">
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {targets.map((target) => (
              <TargetRow key={target.id} target={target} removal={removal} canManage={canManage} />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

type TestState =
  | { state: "idle" }
  | { state: "running" }
  | { state: "done"; result: Schemas["BackupTargetTestResult"] }
  | { state: "error"; message: string };

function TargetRow({
  target,
  removal,
  canManage,
}: {
  target: BackupTarget;
  removal: RemovalFocus;
  /** Without it the row only shows the target: no edit, test or delete. */
  canManage: boolean;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const kindLabel = useTargetKindLabel();
  const detailsId = useId();
  const menuRef = useRef<HTMLButtonElement>(null);
  const finalFocus = useRowRemovalFocus(removal, menuRef);
  const [expanded, setExpanded] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [test, setTest] = useState<TestState>({ state: "idle" });
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  const name = target.name;
  const warning = target.kind === "node_local" || target.allow_private_network;

  async function runTest() {
    setTest({ state: "running" });
    try {
      const result = await unwrap(
        api.POST("/api/application/backup-targets/{target_id}/test", {
          params: { path: { target_id: target.id } },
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
        api.DELETE("/api/application/backup-targets/{target_id}", {
          params: { path: { target_id: target.id } },
        }),
      );
      removal.removed(target.id);
      await queryClient.invalidateQueries({ queryKey: backupKeys.targets() });
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The target could not be deleted. Try again.`);
    }
  }

  return (
    <>
      <TableRow data-target={target.id} className={cn(stack.row, expanded && "border-b-0")}>
        <TableHead
          scope="row"
          className={cn(
            stack.cell,
            stack.name,
            // Three actions stand beside the name here.
            canManage &&
              "@max-3xl/backups:min-h-7 @max-3xl/backups:pr-34 pointer-coarse:@max-3xl/backups:min-h-8 pointer-coarse:@max-3xl/backups:pr-37",
            "min-w-44 py-2 text-sm font-normal @max-3xl/backups:text-sm whitespace-normal text-foreground",
          )}
        >
          <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <span className="flex min-w-0 items-start gap-1.5">
              <span className="min-w-0 font-semibold break-words" data-target-name="">
                {name}
              </span>
              {warning && (
                <span className="inline-flex h-5 shrink-0 items-center" data-row-flag="">
                  <ShieldAlertIcon aria-hidden="true" className="size-4 text-warning" />
                  <span className="sr-only">{t`The details hold a warning.`}</span>
                </span>
              )}
            </span>
            {target.is_default && <Pill data-badge="default">{t`Default`}</Pill>}
          </span>
          <TestResult test={test} />
        </TableHead>
        <TableCell className={cn(stack.cell, "whitespace-nowrap text-muted-foreground")}>
          {kindLabel(target.kind)}
        </TableCell>
        <TableCell className={cn(stack.cell, "whitespace-nowrap")}>
          {target.used_bytes !== null ? (
            <span className="flex flex-col gap-1">
              <span className="text-balance tabular-nums">
                {target.max_bytes !== null
                  ? t`${bytes(target.used_bytes)} of ${bytes(target.max_bytes)}`
                  : bytes(target.used_bytes)}
              </span>
              {/* P-12 (TASK-0298): the usage bar repeats the figure (decorative). */}
              {target.max_bytes !== null && target.max_bytes > 0 && (
                <Meter
                  value={(target.used_bytes / target.max_bytes) * 100}
                  className="w-24 @max-3xl/backups:hidden"
                />
              )}
            </span>
          ) : (
            <span className="text-muted-foreground">{t`Not measured yet`}</span>
          )}
        </TableCell>
        <TableCell numeric className={cn(stack.cell, stack.away)}>
          {n(target.repository_count)}
        </TableCell>
        <TableCell numeric className={cn(stack.cell, stack.away)}>
          {n(target.node_ids.length)}
        </TableCell>
        <TableCell className={cn(stack.cell, stack.actions, "w-0 py-1.5")}>
          <span className="flex items-center justify-end gap-1">
            {canManage && <TargetDialog target={target} />}
            <button
              type="button"
              aria-expanded={expanded}
              aria-controls={detailsId}
              aria-label={t`Details of ${name}`}
              onClick={() => setExpanded((open) => !open)}
              className={cn(buttonVariants({ variant: "ghost", size: "icon" }), "size-10")}
            >
              <ChevronDownIcon
                aria-hidden="true"
                className={cn(
                  "transition-transform duration-200 motion-reduce:transition-none",
                  expanded && "rotate-180",
                )}
              />
            </button>
            {canManage && (
              <span className="contents" {...removal.control(target.id)}>
                <RowMenu
                  label={t`More actions for ${name}`}
                  triggerRef={menuRef}
                  contentClassName="min-w-44"
                >
                  <DropdownMenuItem
                    disabled={test.state === "running"}
                    onClick={() => void runTest()}
                  >
                    <PlayIcon aria-hidden="true" />
                    {test.state === "running" ? <Trans>Testing…</Trans> : <Trans>Test</Trans>}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem variant="destructive" onClick={() => setConfirmDelete(true)}>
                    <Trash2Icon aria-hidden="true" />
                    <Trans>Delete</Trans>
                  </DropdownMenuItem>
                </RowMenu>
              </span>
            )}
          </span>
          <ConfirmDialog
            open={confirmDelete}
            onOpenChange={setConfirmDelete}
            finalFocus={finalFocus}
            title={t`Delete ${name}?`}
            description={
              target.repository_count > 0 ? (
                <Trans>
                  The target still holds backup repositories; the panel refuses to delete it until
                  they are gone.
                </Trans>
              ) : (
                <Trans>
                  The target is removed. Nodes bound to it use the default target again.
                </Trans>
              )
            }
            confirmLabel={t`Delete target`}
            pendingLabel={t`Deleting…`}
            destructive
            onConfirm={remove}
          />
        </TableCell>
      </TableRow>
      <TableRow
        id={detailsId}
        hidden={!expanded}
        data-target-details={target.id}
        className="bg-subtle hover:bg-subtle @max-3xl/backups:block"
      >
        <TableCell colSpan={6} className="pt-3 pb-4 @max-3xl/backups:block @max-3xl/backups:px-4">
          {expanded && <TargetDetails target={target} />}
        </TableCell>
      </TableRow>
    </>
  );
}

/** The result of the last test, under the target's name; always mounted for screen readers. */
function TestResult({ test }: { test: TestState }) {
  const { t, i18n } = useLingui();
  const code = test.state === "done" ? errorCode(test.result.error_type) : undefined;
  return (
    <div role="status" className="text-xs empty:sr-only">
      {test.state === "done" &&
        (test.result.ok ? (
          <p className="mt-1 flex items-start gap-1.5" data-test-result="ok">
            <CircleCheckIcon aria-hidden="true" className="mt-px size-3.5 shrink-0 text-success" />
            <span>
              <Trans>
                The test succeeded: the gateway is reachable and a repository could be created.
              </Trans>
            </span>
          </p>
        ) : (
          <p className="mt-1 flex items-start gap-1.5 text-destructive" data-test-result="failed">
            <CircleAlertIcon aria-hidden="true" className="mt-px size-3.5 shrink-0" />
            <span className="min-w-0 break-words">
              {code !== undefined ? problemMessage(i18n, code) : t`The test failed.`}
              {test.result.detail !== "" && (
                <>
                  {" "}
                  <span className="text-foreground">({test.result.detail})</span>
                </>
              )}
            </span>
          </p>
        ))}
      {test.state === "error" && <p className="mt-1 text-destructive">{test.message}</p>}
    </div>
  );
}

/** The expansion of one target: its warnings and every stored detail. */
function TargetDetails({ target }: { target: BackupTarget }) {
  const { t, i18n } = useLingui();
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (
    <div className="flex min-w-0 flex-col gap-3 text-sm" data-slot="target-details">
      {target.kind === "node_local" && <NodeLocalWarning />}
      {target.allow_private_network && <PrivateNetworkWarning />}
      {/* The stacked list leaves these two columns to the details. */}
      <div className="@3xl/backups:hidden">
        <Facts>
          <Fact label={t`Repositories`}>{n(target.repository_count)}</Fact>
          <Fact label={t`Bound nodes`}>{n(target.node_ids.length)}</Fact>
        </Facts>
      </div>
      <Facts>
        {target.root !== null && (
          <Fact label={t`Directory`}>
            <Mono>{target.root}</Mono>
          </Fact>
        )}
        {target.s3 !== null && (
          <>
            <Fact label={t`S3 endpoint`}>
              <span className="break-all" translate="no">
                {target.s3.endpoint}
              </span>
            </Fact>
            <Fact label={t`Bucket`}>
              <span className="break-all" translate="no">
                {target.s3.bucket}
                {target.s3.prefix !== "" ? `/${target.s3.prefix}` : ""}
              </span>
            </Fact>
            <Fact label={t`Access key`}>
              <span className="break-all" translate="no">
                {target.s3.access_key_id}
              </span>{" "}
              <span className="text-muted-foreground">
                {target.s3.has_secret ? t`(secret stored)` : t`(no secret stored)`}
              </span>
            </Fact>
          </>
        )}
        {target.gateway_url !== null && (
          <Fact label={t`Gateway`}>
            <span className="break-all" translate="no">
              {target.gateway_url}
            </span>
          </Fact>
        )}
        {target.gateway_ca_fingerprint !== null && (
          <Fact label={t`Gateway CA`}>
            <Mono>{target.gateway_ca_fingerprint}</Mono>
          </Fact>
        )}
        <Fact label={t`Used`}>
          {target.used_bytes !== null ? (
            <span className="tabular-nums">
              {target.max_bytes !== null
                ? t`${bytes(target.used_bytes)} of ${bytes(target.max_bytes)}`
                : t`${bytes(target.used_bytes)} (no limit for the target)`}
              {target.used_measured_at !== null && (
                <span className="text-muted-foreground">
                  {" "}
                  {t`(measured ${formatDateTime(target.used_measured_at, i18n.locale)})`}
                </span>
              )}
            </span>
          ) : (
            t`Not measured yet`
          )}
        </Fact>
        {target.kind === "gateway_disk" && (
          <Fact label={t`Kept free`}>
            {target.min_free_bytes !== null
              ? bytes(target.min_free_bytes)
              : t`5 % of the file system`}
          </Fact>
        )}
      </Facts>
    </div>
  );
}

function PrivateNetworkWarning() {
  return (
    <p className="flex items-start gap-2 text-sm" data-warning="private-network">
      <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
      <span className="min-w-0 break-words">
        <Trans>
          Private network addresses are allowed for this target: the panel may connect to the
          addresses its endpoint resolves to inside your network. Use it only for storage you run
          yourself.
        </Trans>
      </span>
    </p>
  );
}

type FieldName =
  | "name"
  | "root"
  | "gateway_url"
  | "gateway_ca_pem"
  | "endpoint"
  | "region"
  | "bucket"
  | "prefix"
  | "access_key_id"
  | "secret_access_key"
  | "max_bytes"
  | "min_free_bytes";

const POINTER_FIELDS: Record<string, FieldName> = {
  "/name": "name",
  "/root": "root",
  "/gateway_url": "gateway_url",
  "/gateway_ca_pem": "gateway_ca_pem",
  "/s3/endpoint": "endpoint",
  "/s3/region": "region",
  "/s3/bucket": "bucket",
  "/s3/prefix": "prefix",
  "/s3/access_key_id": "access_key_id",
  "/s3/secret_access_key": "secret_access_key",
  "/max_bytes": "max_bytes",
  "/min_free_bytes": "min_free_bytes",
};

/** Create (no `target`) or edit one target. The S3 secret is never shown; empty keeps it. */
function TargetDialog({ target }: { target?: BackupTarget }) {
  const { t, i18n } = useLingui();
  const gib = inputUnits.gib();
  const id = useId();
  const queryClient = useQueryClient();
  const kindLabel = useTargetKindLabel();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const formRef = useRef<HTMLFormElement>(null);
  const [open, setOpen] = useState(false);
  const [kind, setKind] = useState<BackupTargetKind>(target?.kind ?? "gateway_disk");
  const [privateNetwork, setPrivateNetwork] = useState(target?.allow_private_network ?? false);
  const [errors, setErrors] = useState<Partial<Record<FieldName, string>>>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const editing = target !== undefined;
  const name = target?.name ?? "";

  function text(field: FieldName): string {
    switch (field) {
      case "name":
        return t`Enter a name with 1 to 191 characters.`;
      case "root":
        return t`Enter an absolute directory path.`;
      case "gateway_url":
        return t`Enter the https URL of the gateway.`;
      case "gateway_ca_pem":
        return t`Paste a PEM certificate or leave it empty.`;
      case "endpoint":
        return t`Enter the https URL of the S3 endpoint.`;
      case "region":
        return t`Enter the region of the bucket.`;
      case "bucket":
        return t`Enter the bucket name.`;
      case "prefix":
        return t`The prefix is not valid.`;
      case "access_key_id":
        return t`Enter the access key ID.`;
      case "secret_access_key":
        return t`Enter the secret access key.`;
      case "max_bytes":
        return t`Enter whole ${gib}, at least 1, or leave it empty for no limit.`;
      case "min_free_bytes":
        return t`Enter whole ${gib}, or leave it empty for 5 % of the file system.`;
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const value = (field: string) => String(data.get(field) ?? "").trim();
    const next: Partial<Record<FieldName, string>> = {};
    const targetName = value("name");
    if (targetName === "" || [...targetName].length > NAME_MAX) next.name = text("name");
    const root = value("root");
    if (kind === "gateway_disk" && !root.startsWith("/")) next.root = text("root");
    const gatewayUrl = value("gateway_url");
    if (kind !== "node_local" && !/^https?:\/\//.test(gatewayUrl))
      next.gateway_url = text("gateway_url");
    const ca = value("gateway_ca_pem");
    if (ca !== "" && !ca.includes("-----BEGIN CERTIFICATE-----"))
      next.gateway_ca_pem = text("gateway_ca_pem");
    // A budget field left as shown is not sent: stored bytes are never rounded.
    const maxUnchanged =
      target !== undefined && value("max_bytes") === bytesToGibField(target.max_bytes);
    const minFreeUnchanged =
      kind !== "gateway_disk" ||
      (target !== undefined && value("min_free_bytes") === bytesToGibField(target.min_free_bytes));
    const maxGib = maxUnchanged ? null : parseGib(value("max_bytes"));
    if (maxGib !== null && (Number.isNaN(maxGib) || maxGib < 1)) next.max_bytes = text("max_bytes");
    const minFreeGib = minFreeUnchanged ? null : parseGib(value("min_free_bytes"));
    if (minFreeGib !== null && Number.isNaN(minFreeGib))
      next.min_free_bytes = text("min_free_bytes");
    let s3: Schemas["BackupTargetS3Update"] | undefined;
    if (kind === "gateway_s3") {
      const endpoint = value("endpoint");
      if (!/^https?:\/\//.test(endpoint)) next.endpoint = text("endpoint");
      if (value("region") === "") next.region = text("region");
      if (value("bucket") === "") next.bucket = text("bucket");
      if (value("access_key_id") === "") next.access_key_id = text("access_key_id");
      // The secret is write-only (S-13): required when there is none, empty keeps it.
      const secret = String(data.get("secret_access_key") ?? "");
      const hasSecret = target?.s3?.has_secret === true;
      if (secret === "" && !hasSecret) next.secret_access_key = text("secret_access_key");
      s3 = {
        endpoint,
        region: value("region"),
        bucket: value("bucket"),
        prefix: value("prefix"),
        path_style: data.get("path_style") === "on",
        access_key_id: value("access_key_id"),
        ...(secret !== "" ? { secret_access_key: secret } : {}),
      };
    }
    setErrors(next);
    setFormError(undefined);
    if (Object.keys(next).length > 0) {
      const first = Object.keys(next)[0];
      formRef.current?.querySelector<HTMLElement>(`[name="${first}"]`)?.focus();
      return;
    }
    const body = {
      name: targetName,
      kind,
      root: kind === "gateway_disk" ? root : null,
      gateway_url: kind === "node_local" ? null : gatewayUrl,
      gateway_ca_pem: kind === "node_local" || ca === "" ? null : ca,
      allow_private_network: kind === "gateway_s3" && privateNetwork,
      is_default: data.get("is_default") === "on",
      ...(maxUnchanged ? {} : { max_bytes: maxGib === null ? null : maxGib * GIB }),
      ...(minFreeUnchanged && target !== undefined
        ? {}
        : { min_free_bytes: minFreeGib === null ? null : minFreeGib * GIB }),
    };
    setPending(true);
    try {
      if (target === undefined) {
        const create: Schemas["BackupTargetCreate"] = {
          ...body,
          s3: s3 !== undefined ? { ...s3, secret_access_key: s3.secret_access_key ?? "" } : null,
        };
        await unwrap(api.POST("/api/application/backup-targets", { body: create }));
      } else {
        // Only a changed kind is sent (D99); an empty CA field keeps a stored CA.
        const { kind: _kind, gateway_ca_pem: caPem, ...rest } = body;
        const keepCa = ca === "" && target.gateway_ca_fingerprint !== null;
        const update: Schemas["BackupTargetUpdate"] = {
          ...rest,
          ...(kind !== target.kind ? { kind } : {}),
          ...(keepCa ? {} : { gateway_ca_pem: caPem }),
          s3: s3 ?? null,
        };
        await unwrap(
          api.PATCH("/api/application/backup-targets/{target_id}", {
            params: { path: { target_id: target.id } },
            body: update,
          }),
        );
      }
      setOpen(false);
      await queryClient.invalidateQueries({ queryKey: backupKeys.targets() });
    } catch (error) {
      if (
        error instanceof ApiError &&
        error.code === "validation_failed" &&
        error.fieldErrors.length > 0
      ) {
        const mapped: Partial<Record<FieldName, string>> = {};
        let unmapped = false;
        for (const fieldError of error.fieldErrors) {
          const field = POINTER_FIELDS[fieldError.pointer];
          if (field === undefined) unmapped = true;
          else mapped[field] = text(field);
        }
        setErrors(mapped);
        if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
      } else if (error instanceof ApiError && error.code === "conflict" && editing) {
        setFormError(
          t`The kind cannot be changed while the target holds repositories, or someone else changed the target. Reload and try again.`,
        );
      } else if (isApiError(error, "conflict")) {
        setFormError(
          t`The target was not created: a target with the same details exists already. Check your entries.`,
        );
      } else {
        setFormError(
          failureText(
            i18n,
            error,
            t`The target could not be saved. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  const field = (
    fieldName: FieldName,
    label: string,
    options: { hint?: string; defaultValue?: string; type?: string; autoComplete?: string } = {},
  ) => {
    const fieldId = `${id}-${fieldName}`;
    const error = errors[fieldName];
    const described = [
      options.hint !== undefined ? `${fieldId}-hint` : undefined,
      error !== undefined ? `${fieldId}-error` : undefined,
    ]
      .filter((part) => part !== undefined)
      .join(" ");
    return (
      <div className="flex min-w-0 flex-col gap-1.5">
        <Label htmlFor={fieldId}>{label}</Label>
        <Input
          id={fieldId}
          name={fieldName}
          type={options.type ?? "text"}
          defaultValue={options.defaultValue}
          autoComplete={options.autoComplete ?? "off"}
          spellCheck={false}
          className="h-10"
          aria-invalid={error !== undefined}
          aria-describedby={described === "" ? undefined : described}
        />
        {options.hint !== undefined && (
          <p id={`${fieldId}-hint`} className="text-sm break-words text-muted-foreground">
            {options.hint}
          </p>
        )}
        {error !== undefined && (
          <p id={`${fieldId}-error`} className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
      </div>
    );
  };

  return (
    <SideSheet
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (next) {
          setKind(target?.kind ?? "gateway_disk");
          setPrivateNetwork(target?.allow_private_network ?? false);
          setErrors({});
          setFormError(undefined);
        }
      }}
    >
      <SideSheetTrigger
        ref={triggerRef}
        {...(editing ? { "aria-label": t`Edit ${name}` } : {})}
        render={
          editing ? (
            <Button
              variant="outline"
              size="sm"
              className="pointer-coarse:h-11 @max-3xl/backups:size-10 @max-3xl/backups:border-transparent @max-3xl/backups:bg-transparent @max-3xl/backups:px-0 pointer-coarse:@max-3xl/backups:size-11"
            />
          ) : (
            <Button />
          )
        }
      >
        {editing ? (
          <>
            <PencilIcon aria-hidden="true" />
            <span className="@max-3xl/backups:hidden">
              <Trans>Edit</Trans>
            </span>
          </>
        ) : (
          <>
            <PlusIcon aria-hidden="true" />
            <Trans>Add a target</Trans>
          </>
        )}
      </SideSheetTrigger>
      {/* TASK-0306 (density rule 7): kind, location, credentials and limits are
          longer than the lg dialog, so a target opens in a side sheet. */}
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
            <SideSheetTitle>{editing ? t`Edit ${name}` : t`Add a backup target`}</SideSheetTitle>
            <SideSheetDescription>
              <Trans>
                Nodes write through the append-only gateway and can never delete backups. Changes
                apply to new repositories; existing ones stay where they are.
              </Trans>
            </SideSheetDescription>
          </SideSheetHeader>
          <SideSheetBody className="gap-5" onFocus={revealFocused}>
            {formError !== undefined && (
              <Alert variant="destructive">
                <CircleAlertIcon aria-hidden="true" />
                <AlertDescription>{formError}</AlertDescription>
              </Alert>
            )}
            {field("name", t`Name`, { defaultValue: target?.name ?? "" })}
            <div className="flex min-w-0 flex-col gap-1.5">
              <Label htmlFor={`${id}-kind`}>{t`Kind`}</Label>
              <select
                id={`${id}-kind`}
                name="kind"
                className={selectClass}
                value={kind}
                onChange={(event) => {
                  const value = event.currentTarget.value;
                  const found = KINDS.find((candidate) => candidate === value);
                  if (found !== undefined) setKind(found);
                }}
                aria-describedby={`${id}-kind-hint`}
              >
                {KINDS.map((candidate) => (
                  <option key={candidate} value={candidate}>
                    {kindLabel(candidate)}
                  </option>
                ))}
              </select>
              <p id={`${id}-kind-hint`} className="text-sm text-muted-foreground">
                {kind === "gateway_disk"
                  ? t`A directory on the gateway host, next to the panel.`
                  : kind === "gateway_s3"
                    ? t`An S3-compatible bucket behind the gateway.`
                    : t`A directory on each node (the node's backups directory).`}
              </p>
            </div>
            {kind === "node_local" && <NodeLocalWarning />}
            {kind === "gateway_disk" &&
              field("root", t`Directory on the gateway host`, {
                defaultValue: target?.root ?? "",
                hint: t`Absolute path, for example /var/lib/halvo/backups.`,
              })}
            {kind !== "node_local" &&
              field("gateway_url", t`Gateway URL`, {
                defaultValue: target?.gateway_url ?? "",
                type: "url",
                hint: t`The address nodes use to reach the gateway.`,
              })}
            {kind !== "node_local" && (
              <div className="flex min-w-0 flex-col gap-1.5">
                <Label
                  htmlFor={`${id}-gateway_ca_pem`}
                >{t`Gateway CA certificate (optional)`}</Label>
                <textarea
                  id={`${id}-gateway_ca_pem`}
                  name="gateway_ca_pem"
                  rows={3}
                  autoComplete="off"
                  spellCheck={false}
                  translate="no"
                  className={`${textareaClass} font-mono text-xs`}
                  aria-invalid={errors.gateway_ca_pem !== undefined}
                  aria-describedby={`${id}-gateway_ca_pem-hint${errors.gateway_ca_pem !== undefined ? ` ${id}-gateway_ca_pem-error` : ""}`}
                />
                <p
                  id={`${id}-gateway_ca_pem-hint`}
                  className="text-sm break-words text-muted-foreground"
                >
                  {target?.gateway_ca_fingerprint !== null &&
                  target?.gateway_ca_fingerprint !== undefined
                    ? t`A certificate is stored (${target.gateway_ca_fingerprint}). Leave empty to keep it.`
                    : t`Only needed when the gateway uses a certificate of your own CA.`}
                </p>
                {errors.gateway_ca_pem !== undefined && (
                  <p id={`${id}-gateway_ca_pem-error`} className="text-sm text-destructive">
                    {errors.gateway_ca_pem}
                  </p>
                )}
              </div>
            )}
            {kind === "gateway_s3" && (
              <fieldset className="flex flex-col gap-3 rounded-lg border p-3">
                <legend className="px-1 font-medium">{t`S3 bucket`}</legend>
                {field("endpoint", t`Endpoint`, {
                  defaultValue: target?.s3?.endpoint ?? "",
                  type: "url",
                })}
                <div className="grid gap-3 sm:grid-cols-2">
                  {field("region", t`Region`, { defaultValue: target?.s3?.region ?? "" })}
                  {field("bucket", t`Bucket`, { defaultValue: target?.s3?.bucket ?? "" })}
                </div>
                {field("prefix", t`Prefix (optional)`, { defaultValue: target?.s3?.prefix ?? "" })}
                <Label htmlFor={`${id}-path_style`} className="w-fit cursor-pointer leading-snug">
                  <input
                    id={`${id}-path_style`}
                    name="path_style"
                    type="checkbox"
                    defaultChecked={target?.s3?.path_style ?? false}
                    className={checkboxClass}
                  />
                  {t`Path-style addresses (needed by MinIO and some providers)`}
                </Label>
                {field("access_key_id", t`Access key ID`, {
                  defaultValue: target?.s3?.access_key_id ?? "",
                })}
                {field("secret_access_key", t`Secret access key`, {
                  type: "password",
                  autoComplete: "new-password",
                  hint:
                    target?.s3?.has_secret === true
                      ? t`A secret is stored and never shown. Leave empty to keep it.`
                      : t`Stored encrypted and never shown again.`,
                })}
                <div className="flex flex-col gap-1">
                  <Label htmlFor={`${id}-private`} className="w-fit cursor-pointer leading-snug">
                    <input
                      id={`${id}-private`}
                      type="checkbox"
                      checked={privateNetwork}
                      onChange={(event) => setPrivateNetwork(event.currentTarget.checked)}
                      className={checkboxClass}
                    />
                    {t`Allow a private network address`}
                  </Label>
                  {privateNetwork && <PrivateNetworkWarning />}
                </div>
              </fieldset>
            )}
            <div className="grid gap-3 sm:grid-cols-2">
              {field("max_bytes", t`Limit for the target (${gib}, optional)`, {
                defaultValue: bytesToGibField(target?.max_bytes),
                hint: t`Uploads beyond it are refused by the gateway. Empty: no limit for the whole target.`,
              })}
              {kind === "gateway_disk" &&
                field("min_free_bytes", t`Keep free (${gib}, optional)`, {
                  defaultValue: bytesToGibField(target?.min_free_bytes),
                  hint: t`Empty: 5 % of the file system.`,
                })}
            </div>
            <Label htmlFor={`${id}-default`} className="w-fit cursor-pointer leading-snug">
              <input
                id={`${id}-default`}
                name="is_default"
                type="checkbox"
                defaultChecked={target?.is_default ?? false}
                className={checkboxClass}
              />
              {t`Default target for nodes without their own`}
            </Label>
          </SideSheetBody>
          <SideSheetFooter>
            <SideSheetClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </SideSheetClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? (
                <Trans>Saving…</Trans>
              ) : editing ? (
                <Trans>Save</Trans>
              ) : (
                <Trans>Add target</Trans>
              )}
            </Button>
          </SideSheetFooter>
        </form>
      </SideSheetContent>
    </SideSheet>
  );
}
