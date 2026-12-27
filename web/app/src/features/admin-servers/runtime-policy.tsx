// SPEC-0014 D1, D23, D37, D38, D49, D56 (TASK-0137): the admin's runtime
// policy of a server — the crash policy (admin.servers.details) and the IO
// weight (admin.servers.resources) with the state the node reports.
import { Trans, useLingui } from "@lingui/react/macro";
import { TriangleAlertIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  AdminServerSaveRow,
  useSectionDirty,
} from "@/features/admin-servers/admin-server-sections";
import { lifecycleSupported } from "@/features/admin-servers/lifecycle-support";
import { RuntimeSettingsForm } from "@/features/admin-servers/runtime-settings";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { CrashFacts } from "@/features/servers/runtime-notices";
import { type AdminServer, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** D23: the IO weight range and default. */
export const IO_WEIGHT = { min: 10, max: 1000, default: 500 } as const;

export function RuntimePolicySection({
  admin,
  deleting,
  onChanged,
}: {
  admin: AdminServer;
  deleting: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const server = admin.server;
  const canDetails = !deleting && canPerform(user, "admin.servers.details", server);
  const canResources = !deleting && canPerform(user, "admin.servers.resources", server);
  const lifecycle = lifecycleSupported();
  return (
    <PreviewSection
      title={lifecycle ? t`Runtime` : t`Crash handling and IO weight`}
      className="overflow-visible"
    >
      {server.node_outdated === true && (
        <Alert>
          <TriangleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>
              The node of this server runs an older version: the crash policy and the IO weight are
              stored but not applied until the node is updated.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      {server.last_crash !== null && server.last_crash !== undefined && (
        <CrashFacts crash={server.last_crash} />
      )}
      {/* The two independent forms side by side from 1280 px (density rule 3). */}
      <div className="grid min-w-0 gap-6 xl:grid-cols-2 xl:gap-x-8">
        {lifecycle ? (
          <RuntimeSettingsForm admin={admin} editable={canDetails} onChanged={onChanged} />
        ) : (
          <CrashPolicyForm admin={admin} editable={canDetails} onChanged={onChanged} />
        )}
        <IoWeightForm admin={admin} editable={canResources} onChanged={onChanged} />
      </div>
    </PreviewSection>
  );
}

function CrashPolicyForm({
  admin,
  editable,
  onChanged,
}: {
  admin: AdminServer;
  editable: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const policy = admin.crash_policy ?? { enabled: true, clean_exit_is_crash: true };
  const [enabled, setEnabled] = useState(policy.enabled);
  const [cleanExit, setCleanExit] = useState(policy.clean_exit_is_crash);
  const [status, setStatus] = useState("");
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const dirty = enabled !== policy.enabled || cleanExit !== policy.clean_exit_is_crash;
  useSectionDirty(editable && dirty);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setError(undefined);
    if (!dirty) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/application/servers/{server_id}/details", {
          params: { path: { server_id: admin.server.id } },
          body: { crash_policy: { enabled, clean_exit_is_crash: cleanExit } },
        }),
      );
      setStatus(t`Crash policy saved.`);
      await onChanged();
    } catch (failure) {
      setError(failureText(i18n, failure, t`The crash policy could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  if (!editable) {
    return (
      <Facts>
        <Fact label={t`Restart after a crash`}>{policy.enabled ? t`On` : t`Off`}</Fact>
        <Fact label={t`Exit code 0 counts as a crash`}>
          {policy.clean_exit_is_crash ? t`Yes` : t`No`}
        </Fact>
      </Facts>
    );
  }
  return (
    <form
      className="flex max-w-2xl flex-col gap-3"
      onSubmit={(event) => void submit(event)}
      noValidate
      data-crash-policy=""
    >
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-2 text-sm leading-none font-medium">{t`Crash policy`}</legend>
        <label className="flex min-h-10 items-start gap-2 text-sm">
          <input
            type="checkbox"
            className="mt-0.5 size-4 shrink-0 accent-primary"
            checked={enabled}
            onChange={(event) => setEnabled(event.currentTarget.checked)}
          />
          <span>
            <Trans>
              Restart the server after a crash. A second crash within 60 seconds stops the restarts
              (crash loop) until someone starts the server by hand.
            </Trans>
          </span>
        </label>
        <label className="flex min-h-10 items-start gap-2 text-sm">
          <input
            type="checkbox"
            className="mt-0.5 size-4 shrink-0 accent-primary"
            checked={cleanExit}
            onChange={(event) => setCleanExit(event.currentTarget.checked)}
          />
          <span>
            <Trans>
              Count an exit with code 0 as a crash too. Stops requested through Halvo are never
              crashes.
            </Trans>
          </span>
        </label>
      </fieldset>
      {error !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      <AdminServerSaveRow dirty={dirty}>
        <Button
          type="submit"
          variant={dirty ? "default" : "outline"}
          aria-busy={pending}
          aria-disabled={pending}
        >
          {pending ? <Trans>Saving…</Trans> : <Trans>Save crash policy</Trans>}
        </Button>
        <p role="status" className="text-sm empty:sr-only">
          {status}
        </p>
      </AdminServerSaveRow>
    </form>
  );
}

function useIoWeightStateText() {
  const { t } = useLingui();
  return (state: AdminServer["server"]["io_weight_state"]): string => {
    switch (state) {
      case "applied":
        return t`In force`;
      case "pending":
        return t`Applied at the next start`;
      case "unsupported":
        return t`IO weight not supported on this node`;
      default:
        return t`Not reported yet`;
    }
  };
}

function IoWeightForm({
  admin,
  editable,
  onChanged,
}: {
  admin: AdminServer;
  editable: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const stateText = useIoWeightStateText();
  const server = admin.server;
  const current = admin.io_weight ?? IO_WEIGHT.default;
  const [value, setValue] = useState(String(current));
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const lowest = IO_WEIGHT.min;
  const highest = IO_WEIGHT.max;
  const range = t`Enter a whole number from ${lowest} to ${highest}.`;
  const unsupported = server.io_weight_state === "unsupported";
  useSectionDirty(editable && value.trim() !== String(current));

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setError(undefined);
    const parsed = Number(value.trim());
    if (
      value.trim() === "" ||
      !Number.isInteger(parsed) ||
      parsed < IO_WEIGHT.min ||
      parsed > IO_WEIGHT.max
    ) {
      setFieldError(range);
      inputRef.current?.focus();
      return;
    }
    setFieldError(undefined);
    if (parsed === current) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/application/servers/{server_id}/resources", {
          params: { path: { server_id: server.id } },
          body: {
            // The same generation source as the other editors of this page (review N2).
            expected_generation: admin.generation ?? server.generation ?? 1,
            limits: null,
            cpu: null,
            jvm: null,
            io_weight: parsed,
            confirm_unlimited_cpu_contention: false,
          },
        }),
      );
      setStatus(t`IO weight saved. It applies at the next start of the server.`);
      await onChanged();
    } catch (failure) {
      setError(failureText(i18n, failure, t`The IO weight could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex max-w-2xl flex-col gap-3" data-io-weight={server.io_weight_state ?? ""}>
      <Facts>
        <Fact label={t`IO weight`}>{String(current)}</Fact>
        <Fact label={t`IO weight state`}>{stateText(server.io_weight_state)}</Fact>
      </Facts>
      {unsupported && (
        <p className="text-sm text-muted-foreground">
          <Trans>
            The node's data disk supports neither the BFQ scheduler nor iocost, so the value is
            stored but ignored.
          </Trans>
        </p>
      )}
      {editable && (
        <form className="flex flex-col gap-2" onSubmit={(event) => void submit(event)} noValidate>
          <Label htmlFor={`${id}-io`}>{t`IO weight (10–1000, default 500)`}</Label>
          <div className="flex flex-wrap gap-2">
            <Input
              ref={inputRef}
              id={`${id}-io`}
              inputMode="numeric"
              value={value}
              onChange={(event) => setValue(event.currentTarget.value)}
              className="h-10 w-32"
              aria-invalid={fieldError !== undefined}
              aria-describedby={fieldError !== undefined ? `${id}-io-error` : `${id}-io-hint`}
            />
            <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Saving…</Trans> : <Trans>Save IO weight</Trans>}
            </Button>
          </div>
          {fieldError !== undefined ? (
            <p id={`${id}-io-error`} className="text-sm text-destructive">
              {fieldError}
            </p>
          ) : (
            <p id={`${id}-io-hint`} className="text-xs text-muted-foreground">
              <Trans>
                A higher weight gives this server a larger share of disk access when servers compete
                for it. A change applies at the next start.
              </Trans>
            </p>
          )}
          {error !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {error}
            </p>
          )}
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </form>
      )}
    </div>
  );
}
