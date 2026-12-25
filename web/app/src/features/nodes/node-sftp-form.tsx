// TASK-0593 (F2-FS-05, F2-FS-08, F2-FS-09): the per-node upload limit, the
// SFTP session limits and the key-only mode of NodeSettings (TASK-0509). The
// node applies them from NodeLink v1.12; the panel refuses a non-default value
// for an older node (503 feature_unavailable) and saves nothing then. A stored
// override the node does not apply is listed in NodeSettings.unapplied_fields.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, InfoIcon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { checkboxClass } from "@/features/eggs/form-fields";
import {
  SFTP_PREAUTH_MAX,
  SFTP_PREAUTH_MIN,
  SFTP_SESSIONS_MAX,
  SFTP_SESSIONS_MIN,
  type SftpField,
  type SftpNumberField,
  sftpNumber,
  UPLOAD_LIMIT_MAX_MIB,
  unappliedReason,
} from "@/features/nodes/node-field-model";
import { nodeKeys } from "@/features/nodes/node-queries";
import { ApiError, api, type Node, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { inputUnits } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

type Errors = Partial<Record<SftpField, string>>;

const NUMBER_FIELDS: readonly SftpNumberField[] = [
  "upload_limit_mib",
  "sftp_max_sessions_per_user_server",
  "sftp_max_authenticating_connections_per_ip",
];

const BOUNDS: Record<SftpNumberField, { min: number; max: number }> = {
  upload_limit_mib: { min: 0, max: UPLOAD_LIMIT_MAX_MIB },
  sftp_max_sessions_per_user_server: { min: SFTP_SESSIONS_MIN, max: SFTP_SESSIONS_MAX },
  sftp_max_authenticating_connections_per_ip: { min: SFTP_PREAUTH_MIN, max: SFTP_PREAUTH_MAX },
};

export function NodeSftpForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const settings = node.settings;
  const [values, setValues] = useState<Record<SftpNumberField, string>>(() => ({
    upload_limit_mib: String(sftpNumber(settings, "upload_limit_mib")),
    sftp_max_sessions_per_user_server: String(
      sftpNumber(settings, "sftp_max_sessions_per_user_server"),
    ),
    sftp_max_authenticating_connections_per_ip: String(
      sftpNumber(settings, "sftp_max_authenticating_connections_per_ip"),
    ),
  }));
  const [keyOnly, setKeyOnly] = useState(settings?.sftp_key_only ?? false);
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusRequest]);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const mib = inputUnits.mib();

  function label(field: SftpNumberField): string {
    switch (field) {
      case "upload_limit_mib":
        return t`Upload limit per file (${mib})`;
      case "sftp_max_sessions_per_user_server":
        return t`SFTP sessions per user and server`;
      case "sftp_max_authenticating_connections_per_ip":
        return t`SFTP logins in progress per IP address`;
    }
  }

  function hint(field: SftpNumberField): string {
    const { min, max } = BOUNDS[field];
    switch (field) {
      case "upload_limit_mib":
        return t`0 to ${n(max)}. Largest file a user can upload in the file manager; 0 sets no limit for this node.`;
      case "sftp_max_sessions_per_user_server":
        return t`${n(min)} to ${n(max)}, default 4. Open SFTP connections of one user on one server.`;
      case "sftp_max_authenticating_connections_per_ip":
        return t`${n(min)} to ${n(max)}, default 8. Connections that have not logged in yet, per IPv4 address or IPv6 /64.`;
    }
  }

  function rangeError(field: SftpNumberField): string {
    const { min, max } = BOUNDS[field];
    return t`Enter a whole number from ${n(min)} to ${n(max)}.`;
  }

  function unappliedText(field: SftpField): string | undefined {
    switch (unappliedReason(settings, field)) {
      case "node_outdated":
        return t`Not applied: the node's daemon is too old for this setting.`;
      case "feature_unavailable":
        return t`Not applied: the node's daemon does not support this setting.`;
      case undefined:
        return undefined;
    }
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setFormError(undefined);
    const next: Errors = {};
    const body: Schemas["NodeSettingsUpdate"] = {
      disk_overallocation_percent: null,
      memory_overallocation_percent: null,
      reserved_shared_cores: null,
      memory_reserve_mib: null,
    };
    let changed = false;
    for (const field of NUMBER_FIELDS) {
      const raw = values[field].trim();
      const value = Number(raw);
      const stored = sftpNumber(settings, field);
      if (raw !== "" && value === stored) continue;
      const { min, max } = BOUNDS[field];
      if (!/^\d+$/.test(raw) || value < min || value > max) {
        next[field] = rangeError(field);
        continue;
      }
      body[field] = value;
      changed = true;
    }
    if (keyOnly !== (settings?.sftp_key_only ?? false)) {
      body.sftp_key_only = keyOnly;
      changed = true;
    }
    setErrors(next);
    if (Object.keys(next).length > 0) {
      setFocusRequest((count) => count + 1);
      return;
    }
    if (!changed) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    await attempt(
      async () => {
        const updated = await unwrap(
          api.PATCH("/api/application/nodes/{node_id}", {
            params: { path: { node_id: node.id } },
            body,
          }),
        );
        queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
        void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
        setValues({
          upload_limit_mib: String(sftpNumber(updated.settings, "upload_limit_mib")),
          sftp_max_sessions_per_user_server: String(
            sftpNumber(updated.settings, "sftp_max_sessions_per_user_server"),
          ),
          sftp_max_authenticating_connections_per_ip: String(
            sftpNumber(updated.settings, "sftp_max_authenticating_connections_per_ip"),
          ),
        });
        setKeyOnly(updated.settings?.sftp_key_only ?? false);
        setStatus(t`The SFTP and upload settings were saved.`);
      },
      {
        onError: (error) => {
          if (error instanceof ApiError && error.code === "feature_unavailable") {
            setFormError(
              t`The node's daemon cannot apply these settings yet. Update the node and try again; nothing was saved.`,
            );
          } else if (error instanceof ApiError && error.code === "validation_failed") {
            const mapped: Errors = {};
            let unmapped = error.fieldErrors.length === 0;
            for (const fieldError of error.fieldErrors) {
              const field = NUMBER_FIELDS.find((name) => fieldError.pointer === `/${name}`);
              if (field === undefined) unmapped = true;
              else mapped[field] = rangeError(field);
            }
            setErrors(mapped);
            if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
            setFocusRequest((count) => count + 1);
          } else {
            setFormError(
              failureText(
                i18n,
                error,
                t`The SFTP and upload settings could not be saved. Try again.`,
              ),
            );
          }
        },
        onSettled: () => {
          setPending(false);
        },
      },
    );
  }

  const keyOnlyUnapplied = unappliedText("sftp_key_only");
  return (
    <PreviewSection title={t`SFTP and uploads`}>
      <form
        ref={formRef}
        noValidate
        onSubmit={(event) => void submit(event)}
        className="flex max-w-3xl flex-col gap-4"
        data-node-sftp=""
      >
        <p className="flex items-start gap-2 text-sm text-muted-foreground">
          <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span className="min-w-0 break-words">
            <Trans>
              The node applies these settings from daemon protocol version 1.12. For an older node,
              only the default values can be saved.
            </Trans>
          </span>
        </p>
        {formError !== undefined && (
          <Alert variant="destructive">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>{formError}</AlertDescription>
          </Alert>
        )}
        <div className="grid gap-4 sm:grid-cols-2">
          {NUMBER_FIELDS.map((field) => {
            const fieldId = `${id}-${field}`;
            const error = errors[field];
            const unapplied = unappliedText(field);
            return (
              <div key={field} className="flex min-w-0 flex-col gap-2">
                <Label htmlFor={fieldId} className="leading-snug">
                  {label(field)}
                </Label>
                <Input
                  id={fieldId}
                  name={field}
                  type="number"
                  inputMode="numeric"
                  min={BOUNDS[field].min}
                  max={BOUNDS[field].max}
                  step={1}
                  value={values[field]}
                  onChange={(event) => {
                    const value = event.currentTarget.value;
                    setValues((current) => ({ ...current, [field]: value }));
                  }}
                  autoComplete="off"
                  className="h-10 tabular-nums"
                  aria-invalid={error !== undefined}
                  aria-describedby={[
                    `${fieldId}-hint`,
                    unapplied !== undefined ? `${fieldId}-unapplied` : "",
                    error !== undefined ? `${fieldId}-error` : "",
                  ]
                    .filter((part) => part !== "")
                    .join(" ")}
                />
                <p id={`${fieldId}-hint`} className="text-sm break-words text-muted-foreground">
                  {hint(field)}
                </p>
                {unapplied !== undefined && (
                  <p
                    id={`${fieldId}-unapplied`}
                    className="text-sm font-medium break-words text-warning"
                    data-unapplied={field}
                  >
                    {unapplied}
                  </p>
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
        <div className="flex min-w-0 flex-col gap-1">
          <Label htmlFor={`${id}-key-only`} className="w-fit cursor-pointer leading-snug">
            <input
              id={`${id}-key-only`}
              name="sftp_key_only"
              type="checkbox"
              className={checkboxClass}
              checked={keyOnly}
              onChange={(event) => setKeyOnly(event.currentTarget.checked)}
              aria-describedby={`${id}-key-only-hint${keyOnlyUnapplied !== undefined ? ` ${id}-key-only-unapplied` : ""}`}
            />
            <Trans>SFTP with SSH keys only</Trans>
          </Label>
          <p id={`${id}-key-only-hint`} className="text-sm break-words text-muted-foreground">
            <Trans>
              Refuses SFTP logins with a password on this node. Users need an SSH key in their
              account.
            </Trans>
          </p>
          {keyOnlyUnapplied !== undefined && (
            <p
              id={`${id}-key-only-unapplied`}
              className="text-sm font-medium break-words text-warning"
              data-unapplied="sftp_key_only"
            >
              {keyOnlyUnapplied}
            </p>
          )}
        </div>
        <div>
          <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
            {pending ? <Trans>Saving…</Trans> : <Trans>Save SFTP and uploads</Trans>}
          </Button>
        </div>
        <p role="status" className="text-sm empty:sr-only">
          {status}
        </p>
      </form>
    </PreviewSection>
  );
}
