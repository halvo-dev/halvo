// Resource edit dialog on the admin server page (SPEC-0004 D41, § Behavior 17,
// AC-53; TASK-0034). Sends `PATCH /api/application/servers/{id}/resources`
// with only the parts that changed (a non-null part replaces that part). The
// unlimited flags are shown only with admin.servers.unlimited; the panel
// checks every field again (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, SlidersHorizontalIcon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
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
import { firstSheetField, revealFocused } from "@/features/backups/sheet-focus";
import { nodeKeys, nodeQueryOptions } from "@/features/nodes/node-queries";
import {
  ContentionField,
  CpuFields,
  type CpuMode,
  type FieldErrors,
  JvmFields,
  RESOURCE_LIMITS,
  type ResourceField,
  readCpu,
  readJvm,
  readUnlimited,
  resourceFieldForPointer,
  UnlimitedFields,
  useExtraFlagsProblemText,
  useResourceFieldText,
} from "@/features/resources/resource-fields";
import { isUpdateOpen } from "@/features/resources/resource-model";
import { serverKeys } from "@/features/servers/server-queries";
import {
  type AdminServer,
  ApiError,
  api,
  type Schemas,
  type ServerCpuRequest,
  type ServerJvmSettings,
  type ServerLimits,
  unwrap,
} from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { inputUnits } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

type LimitField = "memory_mib" | "cpu_percent" | "disk_mib";
const LIMIT_FIELDS: readonly LimitField[] = ["memory_mib", "cpu_percent", "disk_mib"];

function sameLimits(a: ServerLimits, b: ServerLimits): boolean {
  return (
    a.memory_mib === b.memory_mib &&
    a.cpu_percent === b.cpu_percent &&
    a.disk_mib === b.disk_mib &&
    (a.unlimited?.disk ?? false) === (b.unlimited?.disk ?? false) &&
    (a.unlimited?.cpu ?? false) === (b.unlimited?.cpu ?? false)
  );
}

function sameJvm(a: ServerJvmSettings, b: ServerJvmSettings): boolean {
  return (
    a.mode === b.mode &&
    a.profile === b.profile &&
    a.extra_flags.length === b.extra_flags.length &&
    a.extra_flags.every((flag, index) => flag === b.extra_flags[index])
  );
}

export function ResourceEditDialog({
  admin,
  onChanged,
}: {
  admin: AdminServer;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const statusRef = useRef<HTMLParagraphElement>(null);
  // Set when the dialog closed after a sent change: the trigger becomes
  // disabled once the pending update is loaded, so focus moves to the note.
  const sent = useRef(false);
  const server = admin.server;
  const busy = isUpdateOpen(server);
  useEffect(() => {
    if (!busy || !sent.current) return;
    sent.current = false;
    const active = document.activeElement;
    if (active === null || active === document.body || active === triggerRef.current) {
      statusRef.current?.focus();
    }
  }, [busy]);
  return (
    <div className="flex flex-col items-start gap-2">
      <SideSheet open={open} onOpenChange={setOpen}>
        <SideSheetTrigger ref={triggerRef} disabled={busy} render={<Button variant="outline" />}>
          <SlidersHorizontalIcon aria-hidden="true" />
          <Trans>Edit resources</Trans>
        </SideSheetTrigger>
        {/* TASK-0306 (density rule 7): limits, CPU and JVM settings are longer
            than the lg dialog, so they open in a side sheet. */}
        <SideSheetContent
          size="lg"
          finalFocus={triggerRef}
          ref={sheetRef}
          initialFocus={() => firstSheetField(sheetRef.current)}
        >
          <SideSheetHeader>
            <SideSheetTitle>{t`Resources of ${server.name}`}</SideSheetTitle>
            <SideSheetDescription>
              <Trans>
                CPU limits, memory increases and the disk limit apply to a running server at once;
                memory decreases, CPU mode, cores and JVM settings apply at the next start.
              </Trans>
            </SideSheetDescription>
          </SideSheetHeader>
          {open && (
            <ResourceForm
              admin={admin}
              onDone={async () => {
                sent.current = true;
                setOpen(false);
                // Every view of this server and its node shows the pending update (M1).
                await Promise.all([
                  onChanged(),
                  queryClient.invalidateQueries({ queryKey: serverKeys.all }),
                  queryClient.invalidateQueries({ queryKey: nodeKeys.detail(server.node_id) }),
                ]);
              }}
            />
          )}
        </SideSheetContent>
      </SideSheet>
      {busy && (
        <p
          ref={statusRef}
          tabIndex={-1}
          className={`text-sm text-muted-foreground ${headingFocusClass}`}
        >
          <Trans>A resource change is still open; edit again when it has finished.</Trans>
        </p>
      )}
    </div>
  );
}

function ResourceForm({ admin, onDone }: { admin: AdminServer; onDone: () => Promise<void> }) {
  const { t, i18n } = useLingui();
  const mib = inputUnits.mib();
  const id = useId();
  const user = useCurrentUser();
  const formRef = useRef<HTMLFormElement>(null);
  const server = admin.server;
  const fieldText = useResourceFieldText();
  const flagsText = useExtraFlagsProblemText();
  // Per the server's node (SPEC-0010 D27, D53): a key held on other nodes only does not count.
  const canUnlimited = canPerform(user, "admin.servers.unlimited", server);
  const hasUnlimited =
    server.limits.unlimited?.disk === true || server.limits.unlimited?.cpu === true;
  // Without admin.servers.unlimited a server with an unlimited flag cannot get
  // new limits: every limits part would change the flag (D40, S-01).
  const limitsLocked = hasUnlimited && !canUnlimited;
  const node = useQuery({
    ...nodeQueryOptions(server.node_id),
    enabled: canPerform(user, "admin.nodes.manage", server),
  });
  const initialMode: CpuMode = server.cpu?.mode ?? "shared";
  const [cpu, setCpu] = useState<{ mode: CpuMode; cores: number }>({
    mode: initialMode,
    cores: server.cpu?.dedicated_cores ?? 1,
  });
  const [unlimitedCpu, setUnlimitedCpu] = useState(server.limits.unlimited?.cpu === true);
  const [errors, setErrorState] = useState<FieldErrors>({});
  const errorsRef = useRef<FieldErrors>({});
  const setErrors = (next: FieldErrors) => {
    errorsRef.current = next;
    setErrorState(next);
  };
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  // Focus the first invalid control; when none is rendered (or it is
  // disabled), the error texts become the form-level message (M2).
  useEffect(() => {
    if (focusRequest === 0) return;
    const target = formRef.current?.querySelector<HTMLElement>(
      '[aria-invalid="true"]:not(:disabled)',
    );
    if (target !== null && target !== undefined) {
      target.focus();
      return;
    }
    const texts = [...new Set(Object.values(errorsRef.current))].filter(
      (text): text is string => text !== undefined,
    );
    if (texts.length > 0) setFormError(texts.join(" "));
  }, [focusRequest]);
  const focusFirstInvalid = () => setFocusRequest((count) => count + 1);

  function label(field: LimitField): string {
    return field === "memory_mib"
      ? t`RAM (container, ${mib})`
      : field === "cpu_percent"
        ? t`CPU (%)`
        : t`Disk (${mib})`;
  }

  function build(data: FormData): { body?: Schemas["ServerResourcesUpdate"]; errors: FieldErrors } {
    const next: FieldErrors = {};
    // A locked form (unlimited server, no admin.servers.unlimited) keeps the CPU part.
    const cpuRequest: ServerCpuRequest = limitsLocked
      ? { mode: server.cpu?.mode ?? "shared", dedicated_cores: server.cpu?.dedicated_cores ?? null }
      : readCpu(data);
    const dedicated = cpuRequest.mode === "dedicated";
    const cores = cpuRequest.dedicated_cores ?? 0;
    if (dedicated && (!Number.isInteger(cores) || cores < 1 || cores > 64)) {
      next.dedicated_cores = fieldText("dedicated_cores");
    }
    let limits: ServerLimits | null = null;
    if (!limitsLocked) {
      const values: Record<LimitField, number> = { memory_mib: 0, cpu_percent: 0, disk_mib: 0 };
      for (const field of LIMIT_FIELDS) {
        if (field === "cpu_percent" && dedicated) {
          values.cpu_percent = cores * 100;
          continue;
        }
        const raw = String(data.get(field) ?? "").trim();
        const value = Number(raw);
        const { min, max } = RESOURCE_LIMITS[field];
        if (raw === "" || !Number.isInteger(value) || value < min || value > max) {
          next[field] = fieldText(field);
        }
        values[field] = value;
      }
      const unlimited = readUnlimited(data, canUnlimited) ?? {
        disk: server.limits.unlimited?.disk === true,
        cpu: server.limits.unlimited?.cpu === true,
      };
      if (dedicated && unlimited.cpu) next.unlimited_cpu = fieldText("unlimited_cpu");
      const candidate: ServerLimits = {
        ...values,
        ...(unlimited.disk || unlimited.cpu ? { unlimited } : {}),
      };
      limits = sameLimits(candidate, server.limits) ? null : candidate;
    }
    const currentCpu = {
      mode: server.cpu?.mode ?? "shared",
      dedicated_cores: server.cpu?.dedicated_cores ?? null,
    };
    const cpuChanged =
      cpuRequest.mode !== currentCpu.mode ||
      (dedicated && cpuRequest.dedicated_cores !== currentCpu.dedicated_cores);
    let jvm: ServerJvmSettings | null = null;
    if (admin.jvm !== undefined) {
      const read = readJvm(data);
      if (read.problem !== undefined) next.jvm_extra_flags = flagsText(read.problem);
      jvm = sameJvm(read.jvm, admin.jvm) ? null : read.jvm;
    }
    if (Object.keys(next).length > 0) return { errors: next };
    if (limits === null && !cpuChanged && jvm === null) return { errors: {} };
    return {
      errors: {},
      body: {
        expected_generation: server.generation ?? 1,
        limits,
        cpu: cpuChanged ? cpuRequest : null,
        jvm,
        confirm_unlimited_cpu_contention: data.get("confirm_unlimited_cpu_contention") === "on",
      },
    };
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const { body, errors: clientErrors } = build(new FormData(event.currentTarget));
    setErrors(clientErrors);
    setFormError(undefined);
    if (Object.keys(clientErrors).length > 0) return focusFirstInvalid();
    if (body === undefined) {
      setFormError(t`Nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/application/servers/{server_id}/resources", {
          params: { path: { server_id: server.id } },
          body,
        }),
      );
      await onDone();
    } catch (error) {
      if (!(error instanceof ApiError)) {
        setFormError(t`The change could not be sent. Check your connection and try again.`);
        return;
      }
      const mapField = (field: ResourceField, text?: string) => {
        setErrors({ [field]: text ?? fieldText(field) });
        focusFirstInvalid();
      };
      switch (error.code) {
        case "validation_failed": {
          const mapped: FieldErrors = {};
          let unmapped = error.fieldErrors.length === 0;
          for (const fieldError of error.fieldErrors) {
            const field = resourceFieldForPointer(fieldError.pointer);
            if (field === undefined) unmapped = true;
            else mapped[field] = fieldText(field);
          }
          setErrors(mapped);
          if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
          focusFirstInvalid();
          break;
        }
        case "cpu_cores_unavailable":
          // The mode the form shows now, not the server's stored mode (M2).
          mapField(
            cpu.mode === "dedicated" ? "dedicated_cores" : "cpu_percent",
            problemMessage(i18n, "cpu_cores_unavailable"),
          );
          break;
        case "node_capacity_exceeded":
          mapField("memory_mib", problemMessage(i18n, "node_capacity_exceeded"));
          break;
        case "disk_allocation_exceeded":
          mapField("disk_mib", problemMessage(i18n, "disk_allocation_exceeded"));
          break;
        case "conflict":
          setFormError(
            t`The server was changed in the meantime. Close the dialog, check the new values and try again.`,
          );
          break;
        case "feature_unavailable":
          setFormError(
            t`The node's daemon is too old for these limits. Update the node and try again; nothing was saved.`,
          );
          break;
        case "server_busy":
          setFormError(t`Another resource change of this server is still open.`);
          break;
        case "node_offline":
          setFormError(t`The node is offline. Change the resources when it is back online.`);
          break;
        case "server_not_ready":
          setFormError(t`The server is not set up on the node yet.`);
          break;
        case undefined:
          setFormError(t`The change could not be sent. Try again.`);
          break;
        default:
          setFormError(problemMessage(i18n, error.code));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex min-h-0 min-w-0 flex-1 flex-col"
    >
      <SideSheetBody className="gap-6" onFocus={revealFocused}>
        {formError !== undefined && (
          <Alert variant="destructive">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>{formError}</AlertDescription>
          </Alert>
        )}
        <fieldset className="flex min-w-0 flex-col gap-4">
          <legend className="mb-3 text-sm font-medium">
            <Trans>Limits</Trans>
          </legend>
          {limitsLocked && (
            <p className="text-sm text-muted-foreground">
              <Trans>
                This server has an unlimited value. Changing its limits, CPU mode or cores needs the
                permission to give servers unlimited resources.
              </Trans>
            </p>
          )}
          <CpuFields
            formId={id}
            node={node.data}
            nodeLoading={node.isFetching}
            errors={errors}
            initialMode={initialMode}
            initialCores={server.cpu?.dedicated_cores ?? null}
            ownCores={server.cpu?.core_indexes.length ?? 0}
            nodeAccess={canPerform(user, "admin.nodes.manage", server)}
            disabled={limitsLocked}
            onChange={(mode, cores) => setCpu({ mode, cores })}
          />
          <div className="grid gap-4 sm:grid-cols-3">
            {LIMIT_FIELDS.map((field) => {
              const fieldId = `${id}-${field}`;
              const error = errors[field];
              const dedicatedCpu = field === "cpu_percent" && cpu.mode === "dedicated";
              return (
                <div
                  key={dedicatedCpu ? "cpu-dedicated" : field}
                  className="flex min-w-0 flex-col gap-2"
                >
                  <Label htmlFor={fieldId}>{label(field)}</Label>
                  {dedicatedCpu ? (
                    <>
                      <Input
                        id={fieldId}
                        type="number"
                        readOnly
                        autoComplete="off"
                        value={Number.isFinite(cpu.cores) ? cpu.cores * 100 : ""}
                        className="h-10 tabular-nums"
                        aria-invalid={error !== undefined}
                        aria-describedby={`${fieldId}-hint${error !== undefined ? ` ${fieldId}-error` : ""}`}
                      />
                      <p id={`${fieldId}-hint`} className="text-sm text-muted-foreground">
                        <Trans>Set by the dedicated cores.</Trans>
                      </p>
                    </>
                  ) : (
                    <Input
                      id={fieldId}
                      name={field}
                      type="number"
                      inputMode="numeric"
                      min={RESOURCE_LIMITS[field].min}
                      max={RESOURCE_LIMITS[field].max}
                      step={1}
                      defaultValue={server.limits[field]}
                      disabled={limitsLocked}
                      autoComplete="off"
                      className="h-10 tabular-nums"
                      aria-invalid={error !== undefined}
                      aria-describedby={error !== undefined ? `${fieldId}-error` : undefined}
                    />
                  )}
                  {error !== undefined && (
                    <p id={`${fieldId}-error`} className="text-sm break-words text-destructive">
                      {error}
                    </p>
                  )}
                </div>
              );
            })}
          </div>
          {canUnlimited && (
            <UnlimitedFields
              formId={id}
              errors={errors}
              initial={{
                disk: server.limits.unlimited?.disk === true,
                cpu: server.limits.unlimited?.cpu === true,
              }}
              onCpuChange={setUnlimitedCpu}
            />
          )}
          {(unlimitedCpu || cpu.mode === "dedicated") && (
            <ContentionField formId={id} errors={errors} />
          )}
        </fieldset>
        {admin.jvm !== undefined && (
          <JvmFields
            formId={id}
            errors={errors}
            initial={admin.jvm}
            heapHint={<Trans>The panel computes the heap and profile from the new values.</Trans>}
          />
        )}
      </SideSheetBody>
      <SideSheetFooter>
        <SideSheetClose render={<Button type="button" variant="outline" />}>
          <Trans>Cancel</Trans>
        </SideSheetClose>
        <Button type="submit" aria-busy={pending} aria-disabled={pending}>
          {pending ? <Trans>Sending…</Trans> : <Trans>Apply</Trans>}
        </Button>
      </SideSheetFooter>
    </form>
  );
}
