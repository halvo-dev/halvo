// TASK-0597 AC-02: crash handling, autostart and time zone of one server
// (admin.servers.details), with the defaults of its node. Only what changed is
// sent, so a value left alone keeps following the node.
import { Trans, useLingui } from "@lingui/react/macro";
import { type FormEvent, useId, useState } from "react";
import { Button } from "@/components/ui/button";
import {
  AdminServerSaveRow,
  useSectionDirty,
} from "@/features/admin-servers/admin-server-sections";
import {
  CrashFields,
  crashFieldForPointer,
  useCrashErrorText,
} from "@/features/admin-servers/crash-fields";
import {
  type CrashDraft,
  type CrashNumberField,
  crashDraft,
  crashOverrides,
  crashProblems,
  nodeCrashDefaults,
  nodeGap,
} from "@/features/admin-servers/lifecycle-model";
import {
  AutostartField,
  OomKillerFact,
  ServerTimezoneField,
} from "@/features/admin-servers/runtime-fields";
import { useServerNode } from "@/features/admin-servers/server-node";
import { Fact, Facts } from "@/features/eggs/egg-preview";
import { type AdminServer, ApiError, api, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";

interface Draft {
  crash: CrashDraft;
  autostart: boolean;
  timezone: string;
}
type Field = keyof CrashDraft | "autostart" | "timezone";

function draftOf(
  admin: Pick<AdminServer, "crash_policy" | "crash_policy_sources" | "autostart" | "timezone">,
): Draft {
  return {
    crash: crashDraft(admin),
    autostart: admin.autostart ?? true,
    timezone: admin.timezone ?? "",
  };
}

export function RuntimeSettingsForm({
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
  const crashText = useCrashErrorText();
  const node = useServerNode(admin.server);
  const defaults = nodeCrashDefaults(node?.settings);
  const gap = nodeGap(node);
  const stored = draftOf(admin);
  const [draft, setDraft] = useState(stored);
  const [errors, setErrors] = useState<Partial<Record<Field, string>>>({});
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);

  const crash = crashOverrides(stored.crash, draft.crash);
  const changes = {
    ...(crash !== undefined ? { crash_overrides: crash } : {}),
    ...(draft.autostart !== stored.autostart ? { autostart: draft.autostart } : {}),
    ...(draft.timezone !== stored.timezone
      ? { timezone: draft.timezone === "" ? null : draft.timezone }
      : {}),
  };
  const dirty = Object.keys(changes).length > 0;
  useSectionDirty(editable && dirty);

  if (!editable) return <RuntimeFacts admin={admin} />;

  function edit(next: Partial<Draft>) {
    setDraft({ ...draft, ...next });
    setStatus("");
  }
  function focusField(field: Field | undefined) {
    if (field === undefined) return;
    document.getElementById(`${id}-${field}`)?.focus();
  }
  function showFailure(failure: unknown) {
    const found: Partial<Record<Field, string>> = {};
    let unmapped = true;
    if (failure instanceof ApiError && failure.fieldErrors.length > 0) {
      unmapped = false;
      for (const { pointer } of failure.fieldErrors) {
        const field = crashFieldForPointer(pointer);
        if (field !== undefined) found[field] = crashText(field);
        else if (pointer === "/timezone") found.timezone = t`Choose a time zone from the list.`;
        else unmapped = true;
      }
    }
    setErrors(found);
    focusField(Object.keys(found)[0] as Field | undefined);
    if (!unmapped) return;
    setError(
      failure instanceof ApiError && failure.code === "feature_unavailable"
        ? t`The node's daemon is too old for these settings. Update the node and try again; nothing was saved.`
        : failureText(i18n, failure, t`The settings could not be saved. Try again.`),
    );
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setError(undefined);
    const problems: CrashNumberField[] = crashProblems(draft.crash);
    setErrors(Object.fromEntries(problems.map((field) => [field, crashText(field)])));
    if (problems.length > 0) {
      focusField(problems[0]);
      return;
    }
    if (!dirty) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    await attempt(
      async () => {
        const saved = await unwrap(
          api.PATCH("/api/application/servers/{server_id}/details", {
            params: { path: { server_id: admin.server.id } },
            body: changes,
          }),
        );
        setDraft(draftOf(saved));
        setStatus(
          changes.timezone !== undefined
            ? t`Settings saved. The time zone applies at the next start of the server.`
            : t`Settings saved.`,
        );
        await onChanged();
      },
      { onError: showFailure, onSettled: () => setPending(false) },
    );
  }

  return (
    <form
      className="flex min-w-0 max-w-2xl flex-col gap-6"
      onSubmit={(event) => void submit(event)}
      noValidate
      data-runtime-settings=""
    >
      <CrashFields
        id={id}
        draft={draft.crash}
        onChange={(next) => edit({ crash: next })}
        defaults={defaults}
        gap={gap}
        errors={errors}
      />
      <AutostartField
        id={`${id}-autostart`}
        checked={draft.autostart}
        onChange={(autostart) => edit({ autostart })}
        gap={gap}
        error={errors.autostart}
      />
      <ServerTimezoneField
        id={`${id}-timezone`}
        value={draft.timezone}
        onChange={(timezone) => edit({ timezone })}
        gap={gap}
        error={errors.timezone}
      />
      <OomKillerFact id={`${id}-oom`} requested={admin.server.oom_killer !== false} />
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
          {pending ? <Trans>Saving…</Trans> : <Trans>Save runtime settings</Trans>}
        </Button>
        <p role="status" className="text-sm empty:sr-only">
          {status}
        </p>
      </AdminServerSaveRow>
    </form>
  );
}

/** What applies now and where it comes from, for a viewer who may not change it. */
function RuntimeFacts({ admin }: { admin: AdminServer }) {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const { crash_policy: policy, crash_policy_sources: sources } = admin;
  const source = (field: keyof CrashDraft) =>
    sources === undefined ? null : (
      <span className="block text-muted-foreground">
        {sources[field] === "node" ? t`From the node` : t`Set for this server`}
      </span>
    );
  return (
    <Facts>
      {policy !== undefined && (
        <>
          <Fact label={t`Restart after a crash`}>
            {policy.enabled ? t`On` : t`Off`}
            {source("enabled")}
          </Fact>
          <Fact label={t`Exit code 0 counts as a crash`}>
            {policy.clean_exit_is_crash ? t`Yes` : t`No`}
            {source("clean_exit_is_crash")}
          </Fact>
          {policy.lock_seconds !== undefined && (
            <Fact label={t`Seconds between two crashes`}>
              {n(policy.lock_seconds)}
              {source("lock_seconds")}
            </Fact>
          )}
          {policy.excerpt_lines !== undefined && (
            <Fact label={t`Console lines after a crash`}>
              {n(policy.excerpt_lines)}
              {source("excerpt_lines")}
            </Fact>
          )}
        </>
      )}
      <Fact label={t`Start again after the node restarts`}>
        {(admin.autostart ?? true) ? t`Yes` : t`No`}
      </Fact>
      <Fact label={t`Time zone`}>
        {admin.timezone == null ? t`From the node` : <span translate="no">{admin.timezone}</span>}
      </Fact>
    </Facts>
  );
}
