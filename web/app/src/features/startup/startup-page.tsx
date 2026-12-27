// `/servers/$serverId/startup` (SPEC-0005 D26/D27, P-UI-11, AC-33/34): the one
// startup editor for owners, subusers and admins (TASK-0435 AC-02).
// - Owner and subusers (client API): the image (a select only with
//   server.startup.image), the startup command read-only, the read and write
//   variables. Hidden variables are never sent by the panel.
// - Admins (`admin.servers.startup` and `admin.eggs.read`, application API):
//   the egg (only while the server is offline), the startup command, an image
//   of the egg or a custom one, every variable (hidden ones included), the
//   network mode (SPEC-0013 D1, D3) and "reinstall after saving". Values live
//   only in this tab's state (S-13).
// Fields the viewer may not change stay visible, read-only, with the reason.
// The command template is one wrapped monospace block with its placeholders
// highlighted; the panel never renders templates for display, and neither does
// the UI (D51). One sticky save bar (`SettingsSaveBar`) like other settings.
// Below, for admins: resources and limits and the crash policy. On a server of
// their own an admin edits as the owner until "Show admin sections" is on.

import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, TriangleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { type SaveBarStatus, SettingsSaveBar } from "@/components/layout/settings-layout";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { AdminResourcesSection } from "@/features/admin-servers/admin-resources-section";
import { AdminServerSection, AdminTag } from "@/features/admin-servers/admin-server-sections";
import { type NetworkMode, networkModes } from "@/features/admin-servers/lifecycle-model";
import { lifecycleSupported } from "@/features/admin-servers/lifecycle-support";
import { NetworkModeField } from "@/features/admin-servers/network-mode";
import { CheckRow } from "@/features/admin-servers/runtime-fields";
import { RuntimePolicySection } from "@/features/admin-servers/runtime-policy";
import { useServerNode } from "@/features/admin-servers/server-node";
import {
  AdminGroup,
  type AdminView,
  TechnicalDetails,
  useAdminView,
} from "@/features/eggs/admin-server-page";
import { Fact, PreviewSection, useAccessLabel } from "@/features/eggs/egg-preview";
import { eggOptionsQueryOptions, eggQueryOptions } from "@/features/eggs/egg-queries";
import { checkboxClass, selectClass } from "@/features/eggs/form-fields";
import { isShellMode } from "@/features/eggs/shell-mode";
import { argvToLine } from "@/features/resources/resource-model";
import { ServerFrame } from "@/features/servers/server-frame";
import { serverKeys, useAllPages } from "@/features/servers/server-queries";
import { SECRET_ENVS } from "@/features/servers/velocity-network";
import { CommandLine } from "@/features/startup/command-template";
import { OwnCommandField, useLineProblemText } from "@/features/startup/own-command";
import { knownServerValue, knownVariable, lineProblem } from "@/features/startup/shell-line";
import { VariableInput, type VariableLike } from "@/features/startup/variable-input";
import { useFocusKeeper } from "@/lib/action-focus";
import {
  type AdminServer,
  ApiError,
  api,
  type EggDefinition,
  type Server,
  type ServerStartup,
  unwrap,
} from "@/lib/api";
import { regionFocusClass } from "@/lib/focus";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

/** Shown as text, never as a message placeholder (ICU braces). */
const PLACEHOLDER_EXAMPLE = "{{var.NAME}}";

export const startupKeys = {
  server: (serverId: string) => [...serverKeys.detail(serverId), "startup"] as const,
};

export function StartupPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>
      {(server) => <ServerStartupView server={server} />}
    </ServerFrame>
  );
}

function ServerStartupView({ server }: { server: Server }) {
  const user = useCurrentUser();
  const view = useAdminView(server);
  // The admin edits with the application API; that needs the egg (its images,
  // commands and variables), so it also needs admin.eggs.read.
  const adminEdit =
    view.enabled &&
    canPerform(user, "admin.servers.startup", server) &&
    canPerform(user, "admin.eggs.read");
  return (
    <div className="flex flex-col gap-6">
      {adminEdit ? (
        <AdminStartup server={server} view={view} />
      ) : view.allowed && !canPerform(user, "server.startup.read", server) ? null : (
        <ClientStartup server={server} />
      )}
      <AdminGroup view={view}>
        {(admin) => (
          <>
            {/* Without the startup key (or the eggs) an admin still reads every
                value, hidden ones included (the former admin page, AC-38). */}
            {!adminEdit && <AdminVariables admin={admin} />}
            <AdminResourcesSection
              admin={admin}
              deleting={view.deleting}
              onChanged={view.onChanged}
              report={view.report}
            />
            <AdminServerSection id="server-crash" report={view.report}>
              <RuntimePolicySection
                admin={admin}
                deleting={view.deleting}
                onChanged={view.onChanged}
              />
            </AdminServerSection>
          </>
        )}
      </AdminGroup>
    </div>
  );
}

function StartupLoading() {
  const { t } = useLingui();
  return (
    <div aria-busy="true" className="card-row grid min-w-0 grid-cols-1 gap-5 xl:grid-cols-2">
      <p role="status" className="sr-only">
        {t`Loading the startup settings…`}
      </p>
      {["image", "variables"].map((panel) => (
        <div
          key={panel}
          aria-hidden="true"
          className="flex min-w-0 flex-col gap-5 rounded-xl border bg-card px-4 py-5 sm:px-[1.4375rem]"
        >
          <Skeleton className="h-5 w-32" />
          {[0, 1, 2].map((field) => (
            <div key={field} className="flex flex-col gap-2">
              <Skeleton className="h-3 w-24" />
              <Skeleton className="h-10 w-full" />
            </div>
          ))}
        </div>
      ))}
    </div>
  );
}

/** The owner's and subusers' view (client API). */
function ClientStartup({ server }: { server: Server }) {
  const user = useCurrentUser();
  const canRead = canPerform(user, "server.startup.read", server);
  const query = useQuery({
    queryKey: startupKeys.server(server.id),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/startup", {
          params: { path: { server_id: server.id } },
        }),
      ),
    enabled: canRead,
    retry: false,
  });

  if (!canRead) {
    return (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to see the startup settings of this server.</Trans>
        </AlertDescription>
      </Alert>
    );
  }
  if (query.isPending) return <StartupLoading />;
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The startup settings could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  // After a save the refetched values equal the draft, so the form is clean again.
  return <StartupEditor source={{ kind: "client", server, startup: query.data }} />;
}

/** The admin's view: the server's egg (or the chosen one) and its definition. */
function AdminStartup({ server, view }: { server: Server; view: AdminView }) {
  const { t } = useLingui();
  const admin = view.state.data;
  const currentEggId = admin?.server.egg_id ?? "";
  const [chosenEggId, setEggId] = useState<string | undefined>(undefined);
  const eggId = chosenEggId ?? currentEggId;
  // Every page of the egg list, not only the first 100 (the select needs them all).
  const eggs = useAllPages(useInfiniteQuery({ ...eggOptionsQueryOptions, enabled: true }));
  const egg = useQuery({ ...eggQueryOptions(eggId), enabled: eggId !== "" });
  const currentEgg = useQuery({ ...eggQueryOptions(currentEggId), enabled: currentEggId !== "" });
  const definition = egg.data?.id === eggId ? egg.data.definition : undefined;

  if (view.state.isPending) return <StartupLoading />;
  if (admin === undefined) {
    // The admin group below says why the admin view failed; the owner's view
    // is not a fallback for an admin (it would hide hidden variables).
    return null;
  }
  if (view.deleting) {
    return (
      <p className="text-sm text-muted-foreground">
        <Trans>The server is being deleted; its startup settings can no longer be changed.</Trans>
      </p>
    );
  }
  if (definition === undefined) {
    if (egg.isError) {
      return <LoadError title={t`The egg could not be loaded.`} onRetry={() => egg.refetch()} />;
    }
    return <StartupLoading />;
  }
  const listed = (eggs.data?.pages.flatMap((page) => page.data) ?? []).map((option) => ({
    id: option.id,
    name: option.name,
  }));
  // The server's current egg (and the chosen one) stay selectable while the
  // list is still loading or does not contain them.
  const eggOptions = [...listed];
  for (const [id, name] of [
    [currentEggId, currentEgg.data?.definition.name],
    [eggId, definition.name],
  ] as const) {
    if (id !== "" && !eggOptions.some((option) => option.id === id)) {
      eggOptions.unshift({ id, name: name ?? id });
    }
  }
  return (
    // Remount per egg: image, command and variables start from the egg's values.
    <StartupEditor
      key={eggId}
      source={{
        kind: "admin",
        server,
        admin,
        definition,
        eggId,
        eggOptions,
        onEggChange: (id) => setEggId(id === currentEggId ? undefined : id),
        onChanged: view.onChanged,
      }}
    />
  );
}

type Source =
  | { kind: "client"; server: Server; startup: ServerStartup }
  | {
      kind: "admin";
      server: Server;
      admin: AdminServer;
      definition: EggDefinition;
      eggId: string;
      eggOptions: { id: string; name: string }[];
      onEggChange: (eggId: string) => void;
      onChanged: () => Promise<void>;
    };

/** The draft as it was saved. */
interface SavedDraft {
  values: Record<string, string>;
  image: string;
  custom: string | null;
  startup: string;
  own: string | null;
  network: NetworkMode;
  networkName: string;
  skipInstall: boolean;
}

interface VariableRow {
  variable: VariableLike;
  /** The saved value (the egg's default for a variable new under another egg). */
  initial: string;
  editable: boolean;
  note: string | undefined;
  /** Hidden from the owner: only admins see it. */
  adminOnly: boolean;
}

/** One editor for both permission levels (AC-02). */
function StartupEditor({ source }: { source: Source }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const accessLabel = useAccessLabel();
  const queryClient = useQueryClient();
  const formId = useId();
  const server = source.server;
  const isAdmin = source.kind === "admin";
  const offline = server.runtime_state === "offline";
  const lifecycle = isAdmin && lifecycleSupported();
  // A line of the server's own exists only for an egg in shell mode (AC-01).
  const shell = source.kind === "admin" && isShellMode(source.definition);
  const node = useServerNode(server);
  const lineText = useLineProblemText();

  // What the server has now, per field.
  let rows: VariableRow[];
  let initialImage: string;
  let initialStartup: string;
  let initialCustom: string | null;
  let canImage: boolean;
  let canVariables: boolean;
  if (source.kind === "admin") {
    const { admin, definition } = source;
    const sameEgg = source.eggId === admin.server.egg_id;
    const stored = new Map(admin.variables.map((variable) => [variable.env_name, variable.value]));
    // D26: values are kept per env name under a new egg (the panel re-validates them).
    rows = definition.variables.map((variable) => ({
      variable,
      initial: stored.get(variable.env_name) ?? variable.default,
      editable: true,
      note:
        variable.user_access === "hidden"
          ? t`Owner access: ${accessLabel(variable.user_access)} · shown to admins only`
          : t`Owner access: ${accessLabel(variable.user_access)}`,
      adminOnly: variable.user_access === "hidden",
    }));
    initialImage = sameEgg ? (admin.server.image_label ?? "") : (definition.images[0]?.label ?? "");
    initialStartup = sameEgg
      ? (admin.server.startup_label ?? "")
      : (definition.startup[0]?.label ?? "");
    initialCustom = sameEgg ? (admin.custom_image ?? null) : null;
    canImage = true;
    canVariables = true;
  } else {
    const { startup } = source;
    const canUpdate = canPerform(user, "server.startup.update", server);
    rows = startup.variables.map((variable) => ({
      variable,
      initial: variable.value,
      editable: canUpdate && variable.user_access === "write",
      note:
        variable.user_access === "read"
          ? t`Read only: set by an admin.`
          : !canUpdate
            ? t`Read only: you do not have permission to change variables.`
            : undefined,
      adminOnly: false,
    }));
    initialImage = startup.image_label ?? "";
    initialStartup = startup.startup_label;
    initialCustom = null;
    canImage = canPerform(user, "server.startup.image", server) && !startup.custom_image;
    canVariables = canUpdate;
  }
  let initialNetwork: NetworkMode =
    source.kind === "admin"
      ? (source.admin.network_mode ?? server.network_mode ?? "bridge")
      : (server.network_mode ?? "bridge");
  let initialOwn =
    source.kind === "admin" && source.eggId === source.admin.server.egg_id
      ? (source.admin.startup_command ?? null)
      : null;
  let initialNetworkName = source.kind === "admin" ? (source.admin.network_name ?? "") : "";
  let initialSkipInstall = source.kind === "admin" && source.admin.skip_install === true;
  // After a save the saved draft is the new baseline, until the refetched
  // server says the same (or the editor remounts).
  const [saved, setSaved] = useState<SavedDraft | undefined>(undefined);
  if (saved !== undefined) {
    rows = rows.map((row) => ({
      ...row,
      initial: saved.values[row.variable.env_name] ?? row.initial,
    }));
    initialImage = saved.image;
    initialCustom = saved.custom;
    initialStartup = saved.startup;
    initialOwn = saved.own;
    initialNetwork = saved.network;
    initialNetworkName = saved.networkName;
    initialSkipInstall = saved.skipInstall;
  }
  const initialValues = Object.fromEntries(rows.map((row) => [row.variable.env_name, row.initial]));

  const [values, setValues] = useState<Record<string, string>>(initialValues);
  const [image, setImage] = useState(initialImage);
  const [useCustom, setUseCustom] = useState(initialCustom !== null);
  const [customImage, setCustomImage] = useState(initialCustom ?? "");
  const [startup, setStartup] = useState(initialStartup);
  const [own, setOwn] = useState(initialOwn);
  const [network, setNetwork] = useState<NetworkMode>(initialNetwork);
  const [networkName, setNetworkName] = useState(initialNetworkName);
  const [skipInstall, setSkipInstall] = useState(initialSkipInstall);
  const [reinstall, setReinstall] = useState(false);
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [status, setStatus] = useState<SaveBarStatus>({ kind: "idle" });
  const [pending, setPending] = useState(false);

  const eggChanged = source.kind === "admin" && source.eggId !== source.admin.server.egg_id;
  const changedVariables = Object.fromEntries(
    rows
      .filter(
        (row) =>
          row.editable &&
          (eggChanged ||
            values[row.variable.env_name] !== (initialValues[row.variable.env_name] ?? "")),
      )
      .map((row) => [row.variable.env_name, values[row.variable.env_name] ?? ""]),
  );
  const variableChanges = rows.filter(
    (row) => row.editable && values[row.variable.env_name] !== row.initial,
  ).length;
  const imageChanged = useCustom
    ? customImage !== (initialCustom ?? "")
    : canImage && (image !== initialImage || initialCustom !== null);
  const startupChanged = isAdmin && startup !== initialStartup;
  const ownChanged = own !== initialOwn;
  const networkChanged =
    network !== initialNetwork || (network === "custom" && networkName !== initialNetworkName);
  const skipInstallChanged = skipInstall !== initialSkipInstall;
  const changes =
    (eggChanged ? 1 : 0) +
    (imageChanged ? 1 : 0) +
    (startupChanged ? 1 : 0) +
    (ownChanged ? 1 : 0) +
    (networkChanged ? 1 : 0) +
    (skipInstallChanged ? 1 : 0) +
    (reinstall ? 1 : 0) +
    variableChanges;
  useUnsavedChangesGuard(changes > 0 && !pending);
  // The save bar closes after a save or a discard, together with its buttons.
  const headingRef = useRef<HTMLHeadingElement>(null);
  const keepFocus = useFocusKeeper(headingRef);

  function discard() {
    setValues(initialValues);
    setImage(initialImage);
    setUseCustom(initialCustom !== null);
    setCustomImage(initialCustom ?? "");
    setStartup(initialStartup);
    setOwn(initialOwn);
    setNetwork(initialNetwork);
    setNetworkName(initialNetworkName);
    setSkipInstall(initialSkipInstall);
    setReinstall(false);
    setErrors(new Map());
    setStatus({ kind: "idle" });
    if (source.kind === "admin" && eggChanged) source.onEggChange(source.admin.server.egg_id ?? "");
  }

  function errorText(pointer: string, forbidden: boolean): string | undefined {
    if (pointer === "/egg_id") return t`Choose an existing egg.`;
    if (pointer === "/image_label") {
      return forbidden
        ? t`You do not have permission to change the image.`
        : t`Choose one of the egg's images.`;
    }
    if (pointer === "/custom_image")
      return t`Enter a valid image reference such as ghcr.io/owner/image:tag.`;
    if (pointer === "/startup_label") return t`Choose one of the egg's startup commands.`;
    if (pointer === "/startup_command")
      return t`The panel refused this command. Check its placeholders.`;
    if (pointer === "/network_mode") {
      return forbidden
        ? t`Changing the network mode needs the permission to change the allocations of servers.`
        : t`The node does not allow this network mode.`;
    }
    if (pointer === "/network_name") return t`The node does not allow this network.`;
    if (pointer === "/skip_install") return t`This choice is not accepted.`;
    if (pointer.startsWith("/variables/")) {
      return forbidden
        ? t`You cannot change this variable.`
        : t`The value does not match the rules of this variable.`;
    }
    return undefined;
  }

  /** The control of each pointer; variables have their own names. */
  const targets: Record<string, string> = {
    "/egg_id": `${formId}-egg`,
    "/image_label": `${formId}-image`,
    "/custom_image": `${formId}-custom`,
    "/startup_label": `${formId}-startup`,
    "/startup_command": `${formId}-own`,
    "/network_mode": `${formId}-network-${network}`,
    "/network_name": `${formId}-network-network`,
    "/skip_install": `${formId}-skip`,
  };

  function focusFirst(found: ReadonlyMap<string, string>) {
    const first = [...found.keys()][0];
    if (first === undefined) return;
    const target = first.startsWith("/variables/")
      ? `${formId}-var-${first.slice("/variables/".length)}`
      : (targets[first] ?? "");
    document.getElementById(target)?.focus();
  }

  async function save() {
    if (pending || changes === 0) return;
    if (source.kind === "admin" && own !== null && ownChanged) {
      const problem = lineProblem(
        own,
        source.definition.variables.map((variable) => variable.env_name),
      );
      if (problem !== undefined) {
        const found = new Map([["/startup_command", lineText(problem)]]);
        setErrors(found);
        focusFirst(found);
        setStatus({ kind: "failed", text: t`Check the marked fields.` });
        return;
      }
    }
    setPending(true);
    setErrors(new Map());
    setStatus({ kind: "idle" });
    try {
      let savedText: string;
      if (source.kind === "admin") {
        const { admin } = source;
        const result = await unwrap(
          api.PATCH("/api/application/servers/{server_id}/startup", {
            params: { path: { server_id: server.id } },
            body: {
              expected_generation: admin.generation ?? admin.server.generation ?? 0,
              ...(eggChanged ? { egg_id: source.eggId } : {}),
              // Review B2: a new egg always takes the image the editor shows
              // (the panel would otherwise keep an old custom image or label).
              ...(imageChanged || eggChanged
                ? useCustom
                  ? { custom_image: customImage.trim() }
                  : { image_label: image }
                : {}),
              ...(eggChanged || startupChanged ? { startup_label: startup } : {}),
              ...(Object.keys(changedVariables).length > 0 ? { variables: changedVariables } : {}),
              ...(reinstall ? { reinstall: true } : {}),
              ...(ownChanged ? { startup_command: own } : {}),
              ...(skipInstallChanged ? { skip_install: skipInstall } : {}),
              ...(network !== initialNetwork ? { network_mode: network } : {}),
              ...(networkChanged && network === "custom" ? { network_name: networkName } : {}),
            },
          }),
        );
        savedText =
          result.reinstall_command_id !== null
            ? t`Startup saved; the reinstall was queued.`
            : offline
              ? t`Startup saved. It applies at the next start.`
              : t`Startup saved. Restart the server to apply it.`;
        setReinstall(false);
        await source.onChanged();
      } else {
        await unwrap(
          api.PATCH("/api/client/servers/{server_id}/startup", {
            params: { path: { server_id: server.id } },
            body: {
              ...(Object.keys(changedVariables).length > 0 ? { variables: changedVariables } : {}),
              ...(imageChanged ? { image_label: image } : {}),
            },
          }),
        );
        savedText =
          server.runtime_state === "running" || server.runtime_state === "starting"
            ? t`Saved. The changes apply at the next restart.`
            : t`Saved. The changes apply at the next start.`;
        await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
      }
      setSaved({
        values: { ...values },
        image: (imageChanged || eggChanged) && !useCustom ? image : initialImage,
        custom:
          imageChanged || eggChanged ? (useCustom ? customImage.trim() : null) : initialCustom,
        startup,
        own,
        network,
        networkName,
        skipInstall,
      });
      setStatus({ kind: "saved", text: savedText });
    } catch (error) {
      const forbidden = error instanceof ApiError && error.status === 403;
      const mapped = pointerErrors(error, (pointer) => errorText(pointer, forbidden));
      setErrors(mapped.errors);
      focusFirst(mapped.errors);
      const code = error instanceof ApiError ? error.code : undefined;
      let text: string | undefined;
      if (code === "server_must_be_offline") {
        text = networkChanged
          ? t`Stop the server before changing its egg or network mode.`
          : t`Stop the server before changing its egg.`;
      } else if (code === "macvlan_unavailable") {
        text = t`The server's node has no macvlan pool. Set up the pool on the node page first.`;
      } else if (code === "allocation_unavailable") {
        text = t`The macvlan pool of the node has no free address left.`;
      } else if (code === "force_outgoing_ip_macvlan") {
        text = t`The server forces its outgoing IP. Turn that off in the allocations first; a macvlan server has its own address.`;
      } else if (
        error instanceof ApiError &&
        error.fieldErrors.some(({ pointer }) => pointer === "/force_outgoing_ip")
      ) {
        text = t`The server forces its outgoing IP, which this network mode does not allow. Turn that off in the allocations first.`;
      } else if (code === "conflict") {
        text = t`The server was changed in the meantime. Reload the page and try again.`;
      } else if (mapped.unmapped || mapped.errors.size === 0) {
        text = failureText(i18n, error, t`The startup settings could not be saved. Try again.`);
      } else {
        text = t`Check the marked fields.`;
      }
      setStatus({ kind: "failed", text });
    } finally {
      setPending(false);
    }
  }

  function submit(event: FormEvent) {
    event.preventDefault();
    void save();
  }

  const fieldError = (pointer: string, id: string) =>
    errors.has(pointer) ? (
      <p id={`${id}-error`} className="text-sm break-words text-destructive">
        {errors.get(pointer)}
      </p>
    ) : null;
  const describedBy = (pointer: string, id: string, hint?: string) =>
    [hint, errors.has(pointer) ? `${id}-error` : undefined].filter(Boolean).join(" ") || undefined;

  // The template of the chosen startup command.
  const argv =
    source.kind === "admin"
      ? (source.definition.startup.find((option) => option.label === startup)?.argv ?? [])
      : source.startup.startup_argv;
  const effective = server.effective_startup;
  const eggId = `${formId}-egg`;
  const startupId = `${formId}-startup`;
  const imageId = `${formId}-image`;
  const customId = `${formId}-custom`;
  const reinstallId = `${formId}-reinstall`;
  const networkHint = !offline
    ? t`The network mode can be changed only while the server is offline. Stop it first.`
    : lifecycle
      ? t`Macvlan and custom networks with the driver macvlan or ipvlan give the server an address of its own and replace its allocations. The other modes keep them.`
      : t`Switching takes an address from the node's macvlan pool or gives it back, and replaces the server's allocations.`;

  let imageField: ReactNode;
  if (source.kind === "admin") {
    imageField = (
      <fieldset className="flex min-w-0 flex-col gap-3">
        <legend className="mb-1 text-sm font-medium">{t`Docker image`}</legend>
        <label className="flex items-center gap-2 text-sm">
          <input
            type="radio"
            name={`${formId}-image-kind`}
            className={checkboxClass}
            checked={!useCustom}
            onChange={() => setUseCustom(false)}
          />
          {t`An image of the egg`}
        </label>
        {!useCustom && (
          <div className="flex min-w-0 flex-col gap-2 pl-6">
            <Label htmlFor={imageId}>{t`Image`}</Label>
            <select
              id={imageId}
              className={selectClass}
              value={image}
              onChange={(event) => setImage(event.currentTarget.value)}
              aria-invalid={errors.has("/image_label")}
              aria-describedby={describedBy("/image_label", imageId)}
            >
              {source.definition.images.map((option) => (
                <option key={option.label} value={option.label}>
                  {option.label}
                </option>
              ))}
            </select>
            {fieldError("/image_label", imageId)}
          </div>
        )}
        <label className="flex items-center gap-2 text-sm">
          <input
            type="radio"
            name={`${formId}-image-kind`}
            className={checkboxClass}
            checked={useCustom}
            onChange={() => setUseCustom(true)}
          />
          {t`A custom image`}
        </label>
        {useCustom && (
          <div className="flex flex-col gap-2 pl-6">
            <Label htmlFor={customId}>{t`Image reference`}</Label>
            <Input
              id={customId}
              value={customImage}
              onChange={(event) => setCustomImage(event.currentTarget.value)}
              maxLength={255}
              autoComplete="off"
              spellCheck={false}
              className="h-10 font-mono"
              aria-invalid={errors.has("/custom_image")}
              aria-describedby={describedBy("/custom_image", customId, `${customId}-warning`)}
            />
            <Alert id={`${customId}-warning`}>
              <TriangleAlertIcon aria-hidden="true" />
              <AlertDescription>
                <Trans>
                  The node pulls only images from its trusted image list. An image that is not on
                  the list fails the next start with “image not allowed”.
                </Trans>
              </AlertDescription>
            </Alert>
            {fieldError("/custom_image", customId)}
          </div>
        )}
      </fieldset>
    );
  } else if (canImage) {
    imageField = (
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={imageId}>{t`Docker image`}</Label>
        <select
          id={imageId}
          value={image}
          onChange={(event) => setImage(event.currentTarget.value)}
          className={selectClass}
          aria-invalid={errors.has("/image_label")}
          aria-describedby={describedBy("/image_label", imageId)}
        >
          {source.startup.images.map((option) => (
            <option key={option.label} value={option.label}>
              {option.label}
            </option>
          ))}
        </select>
        {fieldError("/image_label", imageId)}
      </div>
    );
  } else {
    imageField = (
      <ReadOnlyField label={t`Docker image`}>
        {source.startup.custom_image ? (
          t`A custom image set by an admin`
        ) : (
          <>
            {source.startup.image_label ?? "–"}
            <span className="block text-xs font-normal text-muted-foreground">
              {t`Read only: you do not have permission to change the image.`}
            </span>
          </>
        )}
      </ReadOnlyField>
    );
  }

  /** The egg's command; with an egg in shell mode the server can have its own. */
  function commandField(select: ReactNode) {
    if (source.kind !== "admin" || !(shell && lifecycle)) {
      return (
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={startupId}>{t`Startup command`}</Label>
          {select}
          {fieldError("/startup_label", startupId)}
        </div>
      );
    }
    const { definition } = source;
    return (
      <OwnCommandField
        id={`${formId}-own`}
        own={own}
        eggLine={argv.join(" ")}
        onChange={setOwn}
        error={errors.get("/startup_command")}
        known={(key) =>
          key.startsWith("var.")
            ? knownVariable(key, definition.variables, values, SECRET_ENVS)
            : knownServerValue(key, server)
        }
      >
        <Label htmlFor={startupId}>{t`Command`}</Label>
        {select}
        {fieldError("/startup_label", startupId)}
      </OwnCommandField>
    );
  }

  return (
    <form
      id="server-startup"
      tabIndex={-1}
      className={cn("flex min-w-0 scroll-mt-6 flex-col gap-6", regionFocusClass)}
      onSubmit={submit}
      noValidate
      {...keepFocus}
    >
      {/* TASK-0303 (density rule 3): command beside the variables from 1280 px on.
          TASK-0441: grid-cols-1 lets the one column shrink below the egg
          select's longest option (320 px reflow on the admin view, TASK-0435). */}
      <div className="card-row grid min-w-0 grid-cols-1 gap-5 xl:grid-cols-2">
        <PreviewSection
          title={t`Image and command`}
          headingRef={headingRef}
          className="overflow-visible"
        >
          {source.kind === "admin" && (
            <AdminFieldsNote>
              <Trans>Only admins can change the egg and the startup command.</Trans>
            </AdminFieldsNote>
          )}
          {source.kind === "admin" && (
            <div className="flex min-w-0 flex-col gap-2">
              <Label htmlFor={eggId}>{t`Egg`}</Label>
              <select
                id={eggId}
                className={selectClass}
                value={source.eggId}
                disabled={!offline}
                onChange={(event) => source.onEggChange(event.currentTarget.value)}
                aria-invalid={errors.has("/egg_id")}
                aria-describedby={describedBy("/egg_id", eggId, `${eggId}-hint`)}
              >
                {source.eggOptions.map((option) => (
                  <option key={option.id} value={option.id}>
                    {option.name}
                  </option>
                ))}
              </select>
              <p id={`${eggId}-hint`} className="text-sm text-muted-foreground">
                {offline
                  ? t`Changing the egg keeps variable values with the same name when they are valid under the new egg.`
                  : t`The egg can be changed only while the server is offline. Stop it first.`}
              </p>
              {fieldError("/egg_id", eggId)}
              {eggChanged && (
                <p role="status" className="text-sm break-words" data-egg-change="">
                  {source.definition.install === null
                    ? t`The files of the server stay as they are. The new egg has no install script.`
                    : !reinstall
                      ? t`The files of the server stay as they are, and the install script of the new egg does not run. Select "Reinstall the server after saving" to run it.`
                      : skipInstall
                        ? t`The files of the server stay as they are. The reinstall runs no script, because install scripts are skipped on this server.`
                        : t`The install script of the new egg runs after saving. Files it does not replace stay as they are.`}
                </p>
              )}
              <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
                <Link
                  to="/admin/eggs/$eggId"
                  params={{ eggId: source.eggId }}
                  className="rounded-sm font-medium text-primary hover:underline hover:underline-offset-4"
                >
                  <Trans>Open egg</Trans>
                </Link>
              </div>
              <TechnicalDetails>
                <Fact label={t`Egg ID`}>
                  <code className="font-mono text-xs break-all">{source.eggId}</code>
                </Fact>
              </TechnicalDetails>
            </div>
          )}
          {source.kind === "admin" ? (
            commandField(
              <select
                id={startupId}
                className={selectClass}
                value={startup}
                onChange={(event) => setStartup(event.currentTarget.value)}
                aria-invalid={errors.has("/startup_label")}
                aria-describedby={describedBy("/startup_label", startupId)}
              >
                {source.definition.startup.map((option) => (
                  <option key={option.label} value={option.label}>
                    {option.label}
                  </option>
                ))}
              </select>,
            )
          ) : (
            <ReadOnlyField label={t`Startup command`}>
              {initialStartup}
              <span className="block text-xs font-normal text-muted-foreground">
                {t`Read only: only an admin can change the startup command.`}
              </span>
            </ReadOnlyField>
          )}
          {imageField}
          {/* An egg in shell mode has its preview beside the choice of the command. */}
          {!(shell && lifecycle) && (
            <div className="flex min-w-0 flex-col gap-2">
              <h3 className="text-sm font-medium">
                <Trans>Command template</Trans>
              </h3>
              <CommandLine argv={argv} shell={shell} />
              <p className="text-sm text-muted-foreground">
                <Trans>
                  Highlighted placeholders such as{" "}
                  <code className="font-mono text-xs">{PLACEHOLDER_EXAMPLE}</code> are filled in by
                  the node at the start.
                </Trans>
              </p>
            </div>
          )}
          <div className="flex min-w-0 flex-col gap-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3 className="text-sm font-medium">
                <Trans>Effective command line</Trans>
              </h3>
              {effective !== null && effective !== undefined && (
                <CopyButton value={argvToLine(effective.argv)} label={t`Copy the command line`} />
              )}
            </div>
            {effective === null || effective === undefined ? (
              <p className="text-sm text-muted-foreground">
                <Trans>Shown after the first successful start.</Trans>
              </p>
            ) : (
              <>
                <CommandLine argv={effective.argv} />
                <p className="text-sm text-muted-foreground">
                  <Trans>
                    From the last start; hidden values are replaced by [redacted]. Saved changes
                    show here after the next start.
                  </Trans>
                </p>
              </>
            )}
          </div>
          {source.kind === "admin" && (
            <>
              <AdminFieldsNote>
                <Trans>Only admins can change the network mode or reinstall the server.</Trans>
              </AdminFieldsNote>
              <NetworkModeField
                id={`${formId}-network`}
                value={network}
                networkName={networkName}
                onChange={(mode, name) => {
                  if (mode === "node") return;
                  setNetwork(mode);
                  setNetworkName(name);
                }}
                options={networkModes({
                  node,
                  lifecycle,
                  mayAllocate: canPerform(user, "admin.servers.allocations", server),
                  current: initialNetwork,
                })}
                networks={node?.custom_networks}
                locked={!offline}
                hint={networkHint}
                error={errors.get("/network_mode")}
                networkError={errors.get("/network_name")}
              >
                {network !== "bridge" && source.admin.force_outgoing_ip === true && (
                  <p className="text-sm break-words text-destructive">
                    {network === "macvlan" ? (
                      <Trans>
                        The server forces its outgoing IP, which macvlan does not allow. Turn it off
                        in the allocations first.
                      </Trans>
                    ) : (
                      <Trans>
                        The server forces its outgoing IP, which this network mode does not allow.
                        Turn it off in the allocations first.
                      </Trans>
                    )}
                  </p>
                )}
              </NetworkModeField>
              <div className="flex flex-col gap-1">
                <Label htmlFor={reinstallId} className="w-fit cursor-pointer leading-snug">
                  <input
                    id={reinstallId}
                    type="checkbox"
                    className={checkboxClass}
                    checked={reinstall}
                    onChange={(event) => setReinstall(event.currentTarget.checked)}
                    aria-describedby={`${reinstallId}-hint`}
                  />
                  {t`Reinstall the server after saving`}
                </Label>
                <p id={`${reinstallId}-hint`} className="text-sm text-muted-foreground">
                  <Trans>
                    Runs the install script of the egg again; a running server is stopped first.
                  </Trans>
                </p>
              </div>
              {lifecycle && (
                <CheckRow
                  id={`${formId}-skip`}
                  label={t`Skip install scripts on this server`}
                  hint={t`An installation or reinstallation then runs no script and leaves the files as they are. Changing this starts nothing.`}
                  checked={skipInstall}
                  onChange={setSkipInstall}
                  error={errors.get("/skip_install")}
                />
              )}
            </>
          )}
        </PreviewSection>

        <PreviewSection title={t`Variables`}>
          {rows.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              {isAdmin ? (
                <Trans>This egg has no variables.</Trans>
              ) : (
                <Trans>This server has no variables you can see.</Trans>
              )}
            </p>
          ) : (
            <div className="flex flex-col gap-5">
              {rows.map((row) => (
                <VariableInput
                  key={row.variable.env_name}
                  id={`${formId}-var-${row.variable.env_name}`}
                  variable={row.variable}
                  value={values[row.variable.env_name] ?? ""}
                  onChange={(value) => setValues({ ...values, [row.variable.env_name]: value })}
                  readOnly={!row.editable || !canVariables}
                  error={errors.get(`/variables/${row.variable.env_name}`)}
                  note={
                    row.adminOnly ? (
                      <span className="inline-flex flex-wrap items-center gap-2">
                        {row.note}
                        <AdminTag />
                      </span>
                    ) : (
                      row.note
                    )
                  }
                />
              ))}
            </div>
          )}
        </PreviewSection>
      </div>
      <SettingsSaveBar
        changes={changes}
        pending={pending}
        status={status}
        onSave={() => void save()}
        onDiscard={discard}
        saveLabel={t`Save startup settings`}
      />
    </form>
  );
}

/** A value the viewer may not change, set like the fields beside it. */
function ReadOnlyField({ label, children }: { label: string; children: ReactNode }) {
  return (
    <dl className="flex min-w-0 flex-col gap-1 text-sm">
      <dt className="font-medium">{label}</dt>
      <dd className="min-w-0 break-words text-muted-foreground">{children}</dd>
    </dl>
  );
}

/** Marks the start of fields only an admin can change (TASK-0435 AC-01, AC-02). */
function AdminFieldsNote({ children }: { children: ReactNode }) {
  return (
    <div className="flex flex-wrap items-center gap-2 border-t pt-4 first:border-t-0 first:pt-0">
      <AdminTag />
      <p className="min-w-0 text-sm text-muted-foreground">{children}</p>
    </div>
  );
}

/** Every variable of the server with its value and owner access, read-only (S-13: page state only). */
function AdminVariables({ admin }: { admin: AdminServer }) {
  const { t } = useLingui();
  const accessLabel = useAccessLabel();
  return (
    <PreviewSection title={t`Variables`}>
      {admin.variables.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          <Trans>This server has no variables.</Trans>
        </p>
      ) : (
        <ul className="flex flex-col divide-y text-sm">
          {admin.variables.map((variable) => (
            <li
              key={variable.env_name}
              className="grid min-w-0 gap-x-6 gap-y-1 py-2.5 first:pt-0 last:pb-0 sm:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)_minmax(0,1fr)]"
            >
              <div className="flex min-w-0 flex-col">
                <span className="font-medium break-words">{variable.name}</span>
                <span className="sr-only">{t`Environment name`}: </span>
                <code className="font-mono text-xs break-all text-muted-foreground">
                  {variable.env_name}
                </code>
              </div>
              <div className="min-w-0">
                <span className="sr-only">{t`Value`}: </span>
                {variable.value === "" ? (
                  <span className="text-muted-foreground">{t`(empty)`}</span>
                ) : (
                  <code className="font-mono text-xs break-all">{variable.value}</code>
                )}
              </div>
              <div className="min-w-0 break-words text-muted-foreground">
                <span className="sr-only">{t`Access`}: </span>
                {variable.user_access === "hidden"
                  ? t`Owner access: ${accessLabel(variable.user_access)} · shown to admins only`
                  : t`Owner access: ${accessLabel(variable.user_access)}`}
              </div>
            </li>
          ))}
        </ul>
      )}
    </PreviewSection>
  );
}
