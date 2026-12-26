// `/servers/$serverId/settings` (SPEC-0005 D25, P-UI-13, AC-34): name and
// description (server.settings.rename) and reinstall with a confirmation
// (server.settings.reinstall). The description is rendered as text (T-B07).
// Page audit P-03 (TASK-0294): "Über diesen Server" facts on top (with
// the server ID and, TASK-0322, the SFTP connection), the form as
// settings rows and a separated danger zone. TASK-0435: the admin sections (details
// with owner and external ID, placement, install, lifecycle) on the same tab.

import { Trans, useLingui } from "@lingui/react/macro";
import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import { RotateCcwIcon, TriangleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { SettingsPanel, SettingsRow } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { AdminServerOverview } from "@/features/admin-servers/admin-server-overview";
import { AdminServerSection } from "@/features/admin-servers/admin-server-sections";
import { DetailsForm } from "@/features/admin-servers/details-form";
import { DeletionNotice, LifecycleSection } from "@/features/admin-servers/lifecycle-section";
import {
  CopyRow,
  SftpConnectionFacts,
  SftpSignInHint,
  usableSftp,
} from "@/features/console/server-overview-connect";
import { AdminGroup, AdminInstallSection, useAdminView } from "@/features/eggs/admin-server-page";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { textareaClass } from "@/features/eggs/form-fields";
import { fileErrorMessage } from "@/features/files/file-messages";
import { type SftpDetails, sftpQueryOptions } from "@/features/files/sftp-panel";
import { ServerPictureSection } from "@/features/icons/server-picture";
import { ServerFrame } from "@/features/servers/server-frame";
import { serverKeys } from "@/features/servers/server-queries";
import { formatAddress } from "@/features/servers/server-ui";
import { checkDetails, NAME_MAX, useDetailsErrorText } from "@/features/settings/details-rules";
import { TransferSection } from "@/features/transfers/transfer-section";
import { type AdminServer, ApiError, api, isApiError, type Server, unwrap } from "@/lib/api";
import { regionFocusClass } from "@/lib/focus";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { formatDateTime, formatMiB } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

export function SettingsPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>{(server) => <ServerSettings server={server} />}</ServerFrame>
  );
}

function ServerSettings({ server }: { server: Server }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canRename = canPerform(user, "server.settings.rename", server);
  const canReinstall = canPerform(user, "server.settings.reinstall", server);
  const canPicture = canPerform(user, "server.settings.change_icon", server);
  // TASK-0435 (AC-01): the admin sections of this tab (owner and external ID,
  // placement, install, lifecycle) for admins only.
  const view = useAdminView(server);
  const admin = view.state.data;
  const canAdminDetails =
    admin !== undefined && !view.deleting && canPerform(user, "admin.servers.details", server);
  const canAdminReinstall =
    admin !== undefined && !view.deleting && canPerform(user, "admin.servers.reinstall", server);
  const reinstall: ReinstallVia | undefined = canReinstall
    ? { kind: "client" }
    : canAdminReinstall
      ? { kind: "admin", installState: admin.install.state, onChanged: view.onChanged }
      : undefined;
  return (
    <div className="flex flex-col gap-5">
      {admin !== undefined && <DeletionNotice admin={admin} />}
      <AboutServer server={server} />
      {/* Name and description: the owner's form; an admin without the owner's
          rights edits them with the admin details below instead. */}
      {canRename ? (
        <RenameForm server={server} />
      ) : !canAdminDetails ? (
        <NameAndDescription server={server} />
      ) : null}
      {canPicture && <ServerPictureSection server={server} />}
      {reinstall !== undefined && <DangerZone server={server} via={reinstall} />}
      {!canRename && !canPicture && !canReinstall && !view.allowed && (
        <p className="text-sm text-muted-foreground">
          <Trans>You do not have permission to change the settings of this server.</Trans>
        </p>
      )}
      <AdminGroup view={view}>
        {(loaded) => (
          <>
            <AdminServerOverview admin={loaded} />
            {canAdminDetails && (
              <AdminServerSection id="server-details" report={view.report}>
                <DetailsForm
                  admin={loaded}
                  onChanged={view.onChanged}
                  fields={canRename ? "ownership" : "all"}
                />
              </AdminServerSection>
            )}
            <AdminInstallSection admin={loaded} report={view.report} />
            {/* Suspend, transfer between nodes (SPEC-0011) and delete: the danger zone. */}
            <AdminServerSection
              id="server-lifecycle"
              report={view.report}
              danger
              title={t`Lifecycle`}
              description={t`Suspending, moving or deleting the server affects its players right away.`}
            >
              <TransferSection admin={loaded} deleting={view.deleting} onChanged={view.onChanged} />
              <LifecycleSection admin={loaded} onChanged={view.onChanged} />
            </AdminServerSection>
          </>
        )}
      </AdminGroup>
    </div>
  );
}

/** One fact of the grid: a short term above its value. */
function Fact({
  term,
  children,
  wide: wideProp,
}: {
  term: string;
  children: ReactNode;
  /** Long values (mono identifiers) take two columns. */
  wide?: boolean;
}) {
  const wide = wideProp ?? false;
  return (
    <div
      className={wide ? "col-span-2 flex min-w-0 flex-col gap-1" : "flex min-w-0 flex-col gap-1"}
    >
      <dt className="text-xs font-medium text-muted-foreground">{term}</dt>
      <dd className="min-w-0 text-sm font-medium break-words tabular-nums">{children}</dd>
    </div>
  );
}

function Mono({ children }: { children: ReactNode }) {
  return (
    <span translate="no" className="font-mono text-[0.8125rem] break-all select-all">
      {children}
    </span>
  );
}

/** "Über diesen Server": what the server is and where it runs (P-03). */
function AboutServer({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const headingId = useId();
  const canSftp = canPerform(user, "server.files.sftp", server);
  const sftp = useQuery({ ...sftpQueryOptions(server.id), enabled: canSftp });
  const primary = server.primary_allocation;
  const unlimited = server.limits.unlimited;
  const node: { state: MapState; label: string } =
    server.node_maintenance === true
      ? { state: "starting", label: t`In maintenance` }
      : server.node_online
        ? { state: "running", label: t`Online` }
        : { state: "offline", label: t`Offline` };
  const access =
    server.access === "owner"
      ? t`You own this server`
      : server.access === "subuser"
        ? t`Subuser`
        : server.access === "admin"
          ? t`Admin`
          : undefined;
  const cores = new Intl.NumberFormat(i18n.locale, { maximumFractionDigits: 2 }).format(
    server.limits.cpu_percent / 100,
  );
  const cpuPercent = server.limits.cpu_percent;
  const count = (value: number | undefined) =>
    value === undefined ? undefined : value === 0 ? t`Off` : String(value);
  const backups = count(server.backup_limit);
  const databases = count(server.database_limit);

  return (
    <Card role="region" aria-labelledby={headingId}>
      <CardHeader>
        <CardTitle>
          <h2 id={headingId} className="text-section">
            {t`About this server`}
          </h2>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-5">
        <dl className="grid grid-cols-2 gap-x-6 gap-y-4 max-[22.4375rem]:gap-x-3 sm:gap-x-8 md:grid-cols-4">
          <Fact term={t`Address`}>
            {primary !== null && primary !== undefined ? (
              <span
                translate="no"
                className="break-all select-all max-[22.4375rem]:text-[0.8125rem]"
              >
                {formatAddress(primary.ip, primary.port)}
              </span>
            ) : (
              <span className="text-muted-foreground">{t`No port assigned`}</span>
            )}
          </Fact>
          <Fact term={t`Node`}>
            <StateLabel state={node.state} pulse={false}>
              {node.label}
            </StateLabel>
          </Fact>
          <Fact term={t`Image`}>
            {server.image_label !== undefined && server.image_label !== "" ? (
              <span translate="no">{server.image_label}</span>
            ) : (
              <span className="text-muted-foreground">{t`Not reported`}</span>
            )}
          </Fact>
          <Fact term={t`Created`}>
            <time dateTime={server.created_at}>
              {formatDateTime(server.created_at, i18n.locale)}
            </time>
          </Fact>
          <Fact term={t`Memory`}>{formatMiB(server.limits.memory_mib, i18n.locale)}</Fact>
          <Fact term={t`CPU`}>
            {unlimited?.cpu === true ? t`Unlimited` : t`${cpuPercent} % (${cores} cores)`}
          </Fact>
          <Fact term={t`Disk`}>
            {unlimited?.disk === true
              ? t`Unlimited`
              : formatMiB(server.limits.disk_mib, i18n.locale)}
          </Fact>
          {access !== undefined && <Fact term={t`Your access`}>{access}</Fact>}
          {backups !== undefined && <Fact term={t`Backup slots`}>{backups}</Fact>}
          {databases !== undefined && <Fact term={t`Databases`}>{databases}</Fact>}
          {/* TASK-0322 (AC-04): the one place for the server ID (API and support
              requests); node, owner and egg IDs are on the admin server page. */}
          <Fact term={t`Server ID`} wide>
            <span className="flex min-w-0 items-center gap-2">
              <Mono>{server.id}</Mono>
              <CopyButton iconOnly value={server.id} label={t`Copy the server ID`} />
            </span>
          </Fact>
        </dl>
        {canSftp && <AboutSftp sftp={sftp} />}
      </CardContent>
    </Card>
  );
}

/**
 * TASK-0439 (AC-03): the one SFTP connection, including host-key verification,
 * using the shared copy rows and sign-in hint (SPEC-0003 § 7.8).
 */
function AboutSftp({ sftp }: { sftp: UseQueryResult<SftpDetails> }) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  let body: ReactNode;
  if (sftp.isPending) {
    body = (
      <div aria-busy="true">
        <p role="status" className="sr-only">{t`Loading the SFTP details…`}</p>
        <Skeleton aria-hidden="true" className="h-10 w-full max-w-xl" />
      </div>
    );
  } else if (sftp.isError) {
    body = (
      <p role="alert" className="text-sm text-destructive">
        {isApiError(sftp.error, "forbidden")
          ? t`You do not have permission to connect with SFTP.`
          : fileErrorMessage(i18n, sftp.error)}
      </p>
    );
  } else {
    const details = usableSftp(sftp.data);
    body =
      details === undefined ? (
        <p className="text-sm text-muted-foreground">
          <Trans>SFTP is disabled on this server's node.</Trans>
        </p>
      ) : (
        <>
          <SftpConnectionFacts
            details={details}
            facts={["address", "host", "port", "username"]}
            className="grid min-w-0 grid-cols-1 gap-x-8 gap-y-3 sm:grid-cols-2 min-[85rem]:grid-cols-[repeat(3,auto)_minmax(0,1fr)]"
          />
          {details.host_key_fingerprint !== null && (
            <dl>
              <CopyRow
                term={t`Host key fingerprint`}
                value={details.host_key_fingerprint}
                copyLabel={t`Copy host key fingerprint`}
              />
            </dl>
          )}
          <SftpSignInHint />
          <p className="text-xs text-muted-foreground">
            <Trans>
              Compare the host key fingerprint when your SFTP client connects for the first time.
            </Trans>
          </p>
        </>
      );
  }
  return (
    <section
      id="sftp"
      tabIndex={-1}
      aria-labelledby={headingId}
      className={cn("flex min-w-0 scroll-mt-6 flex-col gap-3 border-t pt-4", regionFocusClass)}
    >
      <h3 id={headingId} className="text-sm font-semibold">
        <Trans>SFTP</Trans>
      </h3>
      {body}
    </section>
  );
}

/** Name and description for someone who may only look (rendered as text, T-B07). */
function NameAndDescription({ server }: { server: Server }) {
  const { t } = useLingui();
  const description = server.description ?? "";
  return (
    <PreviewSection title={t`Name and description`}>
      <dl className="flex flex-col gap-4">
        <Fact term={t`Server name`} wide>
          {server.name}
        </Fact>
        <Fact term={t`Server description`} wide>
          {description === "" ? (
            <span className="font-normal text-muted-foreground">{t`No description`}</span>
          ) : (
            <span className="font-normal whitespace-pre-line">{description}</span>
          )}
        </Fact>
      </dl>
    </PreviewSection>
  );
}

/** The head of a panel whose rows reach its edges. */
function PanelHead({ id, children }: { id: string; children: ReactNode }) {
  return (
    <h2
      id={id}
      className="flex items-center gap-2 px-4 py-3.5 text-section sm:px-[1.4375rem] sm:pt-5"
    >
      {children}
    </h2>
  );
}

/** Reinstall, set apart from the everyday form. */
function DangerZone({ server, via }: { server: Server; via: ReinstallVia }) {
  const { t } = useLingui();
  const headingId = useId();
  return (
    <section
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col divide-y rounded-xl border border-danger-line bg-card"
    >
      <PanelHead id={headingId}>
        <TriangleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-destructive" />
        {t`Danger zone`}
      </PanelHead>
      <ReinstallSection server={server} via={via} />
    </section>
  );
}

function RenameForm({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const formId = useId();
  const errorText = useDetailsErrorText();
  const [name, setName] = useState(server.name);
  const [description, setDescription] = useState(server.description ?? "");
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const nameRef = useRef<HTMLInputElement>(null);
  const descriptionRef = useRef<HTMLTextAreaElement>(null);
  const dirty = name !== server.name || description !== (server.description ?? "");
  useUnsavedChangesGuard(dirty && !pending);

  function focusFirst(found: ReadonlyMap<string, string>) {
    if (found.has("/name")) nameRef.current?.focus();
    else if (found.has("/description")) descriptionRef.current?.focus();
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setFormError(undefined);
    if (!dirty) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    const local = new Map<string, string>();
    for (const pointer of checkDetails(name, description)) {
      local.set(pointer, errorText(pointer) ?? "");
    }
    setErrors(local);
    if (local.size > 0) {
      focusFirst(local);
      return;
    }
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/client/servers/{server_id}/settings", {
          params: { path: { server_id: server.id } },
          body: {
            ...(name !== server.name ? { name } : {}),
            ...(description !== (server.description ?? "") ? { description } : {}),
          },
        }),
      );
      setStatus(t`Settings saved.`);
      await queryClient.invalidateQueries({ queryKey: serverKeys.all });
    } catch (error) {
      const mapped = pointerErrors(error, (pointer) => errorText(pointer));
      setErrors(mapped.errors);
      focusFirst(mapped.errors);
      if (mapped.unmapped || mapped.errors.size === 0 || !(error instanceof ApiError)) {
        setFormError(failureText(i18n, error, t`The settings could not be saved. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  const headingId = `${formId}-heading`;
  const nameId = `${formId}-name`;
  const descriptionId = `${formId}-description`;
  return (
    <section aria-labelledby={headingId} className="min-w-0">
      <form
        aria-labelledby={headingId}
        onSubmit={(event) => void submit(event)}
        noValidate
        className="min-w-0"
      >
        <SettingsPanel>
          <PanelHead id={headingId}>{t`Name and description`}</PanelHead>
          <SettingsRow label={<Label htmlFor={nameId}>{t`Name`}</Label>}>
            <Input
              ref={nameRef}
              id={nameId}
              name="name"
              required
              value={name}
              onChange={(event) => setName(event.currentTarget.value)}
              maxLength={NAME_MAX}
              autoComplete="off"
              className="h-10"
              aria-invalid={errors.has("/name")}
              aria-describedby={errors.has("/name") ? `${nameId}-error` : undefined}
            />
            {errors.has("/name") && (
              <p id={`${nameId}-error`} className="text-sm text-destructive">
                {errors.get("/name")}
              </p>
            )}
          </SettingsRow>
          <SettingsRow label={<Label htmlFor={descriptionId}>{t`Description`}</Label>}>
            <textarea
              ref={descriptionRef}
              id={descriptionId}
              name="description"
              value={description}
              rows={3}
              onChange={(event) => setDescription(event.currentTarget.value)}
              className={textareaClass}
              aria-invalid={errors.has("/description")}
              aria-describedby={`${descriptionId}-hint${errors.has("/description") ? ` ${descriptionId}-error` : ""}`}
            />
            <p id={`${descriptionId}-hint`} className="text-xs text-muted-foreground tabular-nums">
              {t`${[...description].length} of 500 characters`}
            </p>
            {errors.has("/description") && (
              <p id={`${descriptionId}-error`} className="text-sm break-words text-destructive">
                {errors.get("/description")}
              </p>
            )}
          </SettingsRow>
          <div className="flex flex-col gap-3 px-4 py-3.5 sm:px-[1.4375rem]">
            {formError !== undefined && (
              <p role="alert" className="text-sm break-words text-destructive">
                {formError}
              </p>
            )}
            <div className="flex flex-wrap items-center gap-3">
              {/* The accent marks the save that has something to save (DESIGN.md). */}
              <Button
                type="submit"
                variant={dirty || pending ? "default" : "outline"}
                aria-disabled={pending}
                aria-busy={pending}
              >
                {pending ? <Trans>Saving…</Trans> : <Trans>Save</Trans>}
              </Button>
              <p role="status" className="text-sm">
                {status}
              </p>
            </div>
          </div>
        </SettingsPanel>
      </form>
    </section>
  );
}

/**
 * Which reinstall the viewer may request: their own (server.settings.reinstall)
 * or, without it, the admin one (admin.servers.reinstall), never both.
 */
export type ReinstallVia =
  | { kind: "client" }
  | {
      kind: "admin";
      installState: AdminServer["install"]["state"];
      onChanged: () => Promise<void>;
    };

/** Reinstall (D25): the same rules as the admin reinstall (SPEC-0002 D11). */
export function ReinstallSection({ server, via: viaProp }: { server: Server; via?: ReinstallVia }) {
  const via: ReinstallVia = viaProp ?? { kind: "client" };
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const reasonId = useId();
  const [status, setStatus] = useState("");
  const installState = via.kind === "admin" ? via.installState : server.install_state;
  const installing = installState === "pending" || installState === "running";
  const reason = !server.node_online
    ? t`The node is offline. Reinstall when it is back online.`
    : server.provisioning !== "ready"
      ? t`The server is not set up on the node yet.`
      : installing
        ? t`An install is pending or running; reinstall is possible when it has finished.`
        : undefined;

  async function reinstall(): Promise<string | undefined> {
    try {
      await unwrap(
        via.kind === "admin"
          ? api.POST("/api/application/servers/{server_id}/reinstall", {
              params: { path: { server_id: server.id } },
            })
          : api.POST("/api/client/servers/{server_id}/reinstall", {
              params: { path: { server_id: server.id } },
            }),
      );
      setStatus(t`The reinstall was queued.`);
      return undefined;
    } catch (error) {
      if (error instanceof ApiError && error.code === "server_installing") {
        return t`An install is already pending or running for this server.`;
      }
      return failureText(i18n, error, t`The reinstall could not be requested. Try again.`);
    } finally {
      if (via.kind === "admin") await via.onChanged();
      await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
    }
  }

  return (
    <div
      className="flex min-w-0 flex-col gap-2 px-4 py-4 sm:px-[1.4375rem]"
      data-danger="reinstall"
    >
      {/* What it does on the left, the button on the right, as in the admin's lifecycle. */}
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-8 gap-y-3">
        <div className="flex min-w-0 max-w-prose grow basis-80 flex-col gap-1 max-sm:basis-full">
          <h3 className="text-sm font-semibold">{t`Reinstall`}</h3>
          <p className="text-sm text-muted-foreground">
            <Trans>
              Runs the egg's install script again. A running server is stopped first. Files on the
              server are not deleted, but the script may overwrite some of them.
            </Trans>
          </p>
        </div>
        <ConfirmDialog
          trigger={
            <>
              <RotateCcwIcon aria-hidden="true" />
              <Trans>Reinstall</Trans>
            </>
          }
          triggerDisabled={reason !== undefined}
          triggerDescribedBy={reason !== undefined ? reasonId : undefined}
          title={t`Reinstall ${server.name}?`}
          description={
            <Trans>
              A running server is stopped first, then the egg's install script runs again. Files on
              the server are not deleted.
            </Trans>
          }
          confirmLabel={t`Reinstall`}
          pendingLabel={t`Requesting…`}
          onConfirm={reinstall}
        />
      </div>
      {reason !== undefined && (
        <p id={reasonId} className="text-sm text-muted-foreground">
          {reason}
        </p>
      )}
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
    </div>
  );
}
