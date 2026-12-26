// The backups part of `/admin/nodes/$nodeId` (SPEC-0006 AC-29, D2, D23, D62,
// D81, D87, § Behavior 1.3): the node's backups directory usage, which target
// the node writes to (its own binding or the instance default) and the backup
// settings of the node (bandwidth limits, the node-local budget). A binding
// change affects only new repositories.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ShieldAlertIcon } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { SettingsPanel, SettingsSection } from "@/components/layout/settings-layout";
import { buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { FactCell, FactGrid } from "@/features/admin/admin-ui";
import { useBackupTargets } from "@/features/backups/admin-backups-nav";
import { backupKeys, bytesToGibField, GIB } from "@/features/backups/backup-model";
import { NodeLocalWarning } from "@/features/backups/backup-ui";
import { selectClass } from "@/features/eggs/form-fields";
import { LockedNote, lockedFieldsOf } from "@/features/nodes/locked-fields";
import { useMayManageNode } from "@/features/nodes/node-access";
import { hasUnsavedInput, useNodeDraft } from "@/features/nodes/node-drafts";
import { nodeKeys } from "@/features/nodes/node-queries";
import {
  FieldRow,
  numberFieldClass,
  plainRowClass,
  SaveFooter,
  settingsFormClass,
} from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes, formatDateTime, inputUnits } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** D23, D81: 0–10 000 000 KiB/s (0 = no limit); local budget 0 (= 50 %) or ≥ 1 GiB. */
const KIB_MAX = 10_000_000;

export function NodeBackups({ node }: { node: Node }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  return (
    // Two requests, so two forms, each with its own save and its own result.
    <SettingsSection id="node-backups" title={t`Backups`} framed={false}>
      <SettingsPanel>
        <div className={cn(plainRowClass, "flex flex-col gap-4")}>
          <BackupsDirFacts node={node} />
          {canPerform(user, "admin.backups.read") && (
            <div className="flex flex-wrap gap-2">
              <Link
                to="/admin/backups"
                search={{ node_id: node.id }}
                className={buttonVariants({ variant: "outline" })}
              >
                <Trans>Backups on this node</Trans>
              </Link>
              <Link
                to="/admin/backups/suspicious"
                search={{ node_id: node.id }}
                className={buttonVariants({ variant: "outline" })}
              >
                <Trans>Suspicious data of this node</Trans>
              </Link>
            </div>
          )}
        </div>
      </SettingsPanel>
      {canPerform(user, "admin.backup_targets.manage") && <TargetBinding node={node} />}
      <NodeBackupSettings node={node} />
    </SettingsSection>
  );
}

function BackupsDirFacts({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const usage = node.backups_dir;
  if (usage === null || usage === undefined) {
    return (
      <p className="text-sm text-muted-foreground" data-fact="backups-dir">
        <Trans>The node has not reported its backups directory yet.</Trans>
      </p>
    );
  }
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  return (
    <FactGrid>
      <FactCell label={t`Backups directory`}>
        <span className="tabular-nums" data-fact="backups-dir">
          {t`${bytes(usage.used_bytes)} of ${bytes(usage.max_bytes)} used, ${bytes(usage.free_bytes)} free`}
        </span>
      </FactCell>
      <FactCell label={t`Repositories on the node`}>
        {new Intl.NumberFormat(i18n.locale).format(usage.repository_count)}
      </FactCell>
      <FactCell label={t`Limit`}>
        {usage.quota_enforced
          ? t`Enforced by a hard disk quota`
          : t`Measured every minute; backups are stopped when it is reached`}
      </FactCell>
      <FactCell label={t`Measured`}>{formatDateTime(usage.measured_at, i18n.locale)}</FactCell>
    </FactGrid>
  );
}

function TargetBinding({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const targets = useBackupTargets();
  const [choice, setChoice] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [message, setMessage] = useState<{ error: boolean; text: string } | undefined>(undefined);
  const stored = targets.data?.data.find((target) => target.node_ids.includes(node.id))?.id ?? "";
  useNodeDraft(choice !== undefined && choice !== stored && !pending);
  if (!targets.isSuccess) {
    return targets.isError ? (
      <p className="text-sm text-destructive">
        {failureText(i18n, targets.error, t`The backup targets could not be loaded.`)}
      </p>
    ) : null;
  }
  const list = targets.data.data;
  const bound = list.find((target) => target.node_ids.includes(node.id));
  const fallback = list.find((target) => target.is_default);
  const selected = choice ?? bound?.id ?? "";
  const effective = selected === "" ? fallback : list.find((target) => target.id === selected);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setPending(true);
    setMessage(undefined);
    try {
      await unwrap(
        api.PUT("/api/application/nodes/{node_id}/backup-target", {
          params: { path: { node_id: node.id } },
          body: { target_id: selected === "" ? null : selected },
        }),
      );
      await queryClient.invalidateQueries({ queryKey: backupKeys.targets() });
      setChoice(undefined);
      setMessage({ error: false, text: t`Saved. New repositories of this node use the target.` });
    } catch (error) {
      setMessage({
        error: true,
        text: failureText(i18n, error, t`The target could not be saved. Try again.`),
      });
    } finally {
      setPending(false);
    }
  }

  return (
    <SettingsPanel>
      <form onSubmit={(event) => void submit(event)} className={settingsFormClass}>
        <FieldRow
          fieldId={`${id}-target`}
          label={t`Backup target of this node`}
          hint={
            <Trans>
              A change affects only new repositories; existing backups stay where they are and stay
              restorable.
            </Trans>
          }
        >
          <select
            id={`${id}-target`}
            className={selectClass}
            value={selected}
            onChange={(event) => setChoice(event.currentTarget.value)}
            aria-describedby={`${id}-target-hint`}
          >
            <option value="">
              {fallback !== undefined
                ? t`Instance default (${fallback.name})`
                : t`Instance default (none set)`}
            </option>
            {list.map((target) => (
              <option key={target.id} value={target.id}>
                {target.name}
              </option>
            ))}
          </select>
          {effective === undefined && (
            <p
              className="flex items-start gap-2 text-sm text-destructive"
              data-notice="node-no-target"
            >
              <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              <Trans>Servers on this node cannot create backups: no target applies.</Trans>
            </p>
          )}
          {effective?.kind === "node_local" && <NodeLocalWarning />}
        </FieldRow>
        <SaveFooter label={<Trans>Save the target</Trans>} pending={pending}>
          <ResultLine message={message} />
        </SaveFooter>
      </form>
    </SettingsPanel>
  );
}

/** What the last save did; stays mounted, so the result is announced. */
function ResultLine({ message }: { message: { error: boolean; text: string } | undefined }) {
  return (
    <p
      role="status"
      className={cn("text-sm empty:sr-only", message?.error === true && "text-destructive")}
    >
      {message?.text}
    </p>
  );
}

type SettingField =
  | "backup_upload_limit_kib"
  | "backup_download_limit_kib"
  | "backup_local_max_bytes";

function NodeBackupSettings({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const rate = inputUnits.kibPerSecond();
  const gib = inputUnits.gib();
  const id = useId();
  const queryClient = useQueryClient();
  const editable = useMayManageNode(node.id);
  const settings = node.settings;
  const [errors, setErrors] = useState<Partial<Record<SettingField, string>>>({});
  const [message, setMessage] = useState<{ error: boolean; text: string } | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [dirty, setDirty] = useState(false);
  useNodeDraft(dirty && !pending);
  if (settings === undefined) return null;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  // SPEC-0014 D59: the backup limits are locked fields under --no-remote-settings.
  const locked = lockedFieldsOf(node);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending || !editable || settings === undefined) return;
    const data = new FormData(event.currentTarget);
    const read = (field: SettingField) => String(data.get(field) ?? "").trim();
    const next: Partial<Record<SettingField, string>> = {};
    const kib = (field: "backup_upload_limit_kib" | "backup_download_limit_kib") => {
      if (locked.has(field)) return settings[field] ?? 0;
      const value = Number(read(field));
      if (read(field) === "" || !Number.isInteger(value) || value < 0 || value > KIB_MAX) {
        next[field] = t`Enter a whole number from 0 to ${n(KIB_MAX)}.`;
      }
      return value;
    };
    const upload = kib("backup_upload_limit_kib");
    const download = kib("backup_download_limit_kib");
    const localRaw = read("backup_local_max_bytes");
    // Left as shown: not sent, so a stored byte value is never rounded.
    const localUnchanged =
      locked.has("backup_local_max_bytes") ||
      localRaw === bytesToGibField(settings.backup_local_max_bytes ?? 0);
    const localGib = Number(localRaw);
    if (!localUnchanged && (localRaw === "" || !Number.isInteger(localGib) || localGib < 0)) {
      next.backup_local_max_bytes = t`Enter 0 or a whole number of ${gib}, at least 1.`;
    }
    setErrors(next);
    setMessage(undefined);
    if (Object.keys(next).length > 0) {
      const first = Object.keys(next)[0];
      event.currentTarget.querySelector<HTMLElement>(`[name="${first}"]`)?.focus();
      return;
    }
    // Only changed fields are sent; null keeps every other setting (D94).
    const body: Schemas["NodeSettingsUpdate"] = {
      disk_overallocation_percent: null,
      memory_overallocation_percent: null,
      reserved_shared_cores: null,
      memory_reserve_mib: null,
      // A locked field is never sent (409 remote_settings_disabled otherwise).
      backup_upload_limit_kib:
        !locked.has("backup_upload_limit_kib") && upload !== settings.backup_upload_limit_kib
          ? upload
          : null,
      backup_download_limit_kib:
        !locked.has("backup_download_limit_kib") && download !== settings.backup_download_limit_kib
          ? download
          : null,
      backup_local_max_bytes: localUnchanged ? null : localGib * GIB,
    };
    if (
      body.backup_upload_limit_kib === null &&
      body.backup_download_limit_kib === null &&
      body.backup_local_max_bytes === null
    ) {
      setMessage({ error: true, text: t`Nothing was changed.` });
      return;
    }
    setPending(true);
    try {
      const updated = await unwrap(
        api.PATCH("/api/application/nodes/{node_id}", {
          params: { path: { node_id: node.id } },
          body,
        }),
      );
      queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
      void queryClient.invalidateQueries({ queryKey: nodeKeys.detail(node.id) });
      setDirty(false);
      setMessage({ error: false, text: t`The backup settings were saved.` });
    } catch (error) {
      if (error instanceof ApiError && error.code === "validation_failed") {
        const mapped: Partial<Record<SettingField, string>> = {};
        for (const fieldError of error.fieldErrors) {
          const field = (
            [
              "backup_upload_limit_kib",
              "backup_download_limit_kib",
              "backup_local_max_bytes",
            ] as const
          ).find((name) => fieldError.pointer === `/${name}`);
          if (field === "backup_local_max_bytes") {
            mapped[field] = t`Enter 0 or a whole number of ${gib}, at least 1.`;
          } else if (field !== undefined) {
            mapped[field] = t`Enter a whole number from 0 to ${n(KIB_MAX)}.`;
          }
        }
        setErrors(mapped);
      }
      setMessage({
        error: true,
        text: failureText(i18n, error, t`The settings could not be saved. Try again.`),
      });
    } finally {
      setPending(false);
    }
  }

  const input = (field: SettingField, label: string, hint: string, value: string) => {
    const fieldId = `${id}-${field}`;
    const error = errors[field];
    const isLocked = locked.has(field);
    return (
      <FieldRow fieldId={fieldId} label={label} hint={hint} error={error}>
        <Input
          id={fieldId}
          name={field}
          type="number"
          inputMode="numeric"
          min={0}
          step={1}
          defaultValue={value}
          readOnly={isLocked || !editable}
          autoComplete="off"
          className={numberFieldClass}
          aria-invalid={error !== undefined}
          aria-describedby={`${fieldId}-hint${isLocked ? ` ${fieldId}-locked` : ""}${error !== undefined ? ` ${fieldId}-error` : ""}`}
        />
        {isLocked && <LockedNote id={`${fieldId}-locked`} field={field} />}
      </FieldRow>
    );
  };

  return (
    <section aria-label={t`Backup settings of the node`} className="min-w-0">
      <SettingsPanel>
        <form
          noValidate
          onSubmit={(event) => void submit(event)}
          onInput={(event) => setDirty(hasUnsavedInput(event.currentTarget))}
          className={settingsFormClass}
        >
          {input(
            "backup_upload_limit_kib",
            t`Upload limit (${rate})`,
            t`Bandwidth for backups; 0 means no limit.`,
            String(settings.backup_upload_limit_kib ?? 0),
          )}
          {input(
            "backup_download_limit_kib",
            t`Download limit (${rate})`,
            t`Bandwidth for restores and downloads; 0 means no limit.`,
            String(settings.backup_download_limit_kib ?? 0),
          )}
          {input(
            "backup_local_max_bytes",
            t`Space for backups on the node (${gib})`,
            t`For a target on the node; 0 means half of the backups file system.`,
            bytesToGibField(settings.backup_local_max_bytes ?? 0),
          )}
          {editable && (
            <SaveFooter label={<Trans>Save the backup settings</Trans>} pending={pending}>
              <ResultLine message={message} />
            </SaveFooter>
          )}
        </form>
      </SettingsPanel>
    </section>
  );
}
