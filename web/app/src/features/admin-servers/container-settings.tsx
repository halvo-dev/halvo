// TASK-0592 AC-01, AC-02: the container limits of a server on its startup tab:
// what applies now, with the node's default where the server has no value of
// its own, and the sheet that edits them. They are part of the resource update
// (admin.servers.resources), so the open update and the "Restart required"
// badge of "Resources and limits" cover them too.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { BoxIcon, CircleAlertIcon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
} from "@/components/ui/side-sheet";
import {
  ContainerFields,
  useContainerErrors,
  useContainerProblemText,
} from "@/features/admin-servers/container-fields";
import {
  containerFieldForPointer,
  containerUpdate,
  containerValues,
  type NodeDefaults,
  nodeDefaults,
  readContainer,
} from "@/features/admin-servers/container-model";
import { firstSheetField, revealFocused } from "@/features/backups/sheet-focus";
import { Fact, Facts } from "@/features/eggs/egg-preview";
import { nodeKeys, nodeQueryOptions } from "@/features/nodes/node-queries";
import type { FieldErrors } from "@/features/resources/resource-fields";
import { isUpdateOpen, mibToBytes } from "@/features/resources/resource-model";
import { serverKeys } from "@/features/servers/server-queries";
import { type AdminServer, ApiError, api, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

/** The defaults of the server's node, where the viewer may read it. */
function useServerNodeDefaults(server: AdminServer["server"]) {
  const user = useCurrentUser();
  const node = useQuery({
    ...nodeQueryOptions(server.node_id),
    enabled: canPerform(user, "admin.nodes.read", server),
  });
  return {
    defaults: nodeDefaults(node.data?.settings),
    outdated: node.data?.settings?.node_outdated === true,
  };
}

export function ContainerSettings({
  admin,
  editable,
  onChanged,
}: {
  admin: AdminServer;
  editable: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const { defaults, outdated } = useServerNodeDefaults(admin.server);
  return (
    <section
      aria-label={t`Container limits`}
      className="flex min-w-0 flex-col gap-4 border-t pt-4"
      data-container-limits=""
    >
      <h3 className="text-sm font-medium">
        <Trans>Container limits</Trans>
      </h3>
      <ContainerFacts admin={admin} defaults={defaults} />
      {editable && (
        <ContainerEditSheet
          admin={admin}
          defaults={defaults}
          outdated={outdated}
          onChanged={onChanged}
        />
      )}
    </section>
  );
}

function ContainerFacts({
  admin,
  defaults,
}: {
  admin: AdminServer;
  defaults: NodeDefaults | undefined;
}) {
  const { t, i18n } = useLingui();
  const values = containerValues(admin.server.limits, admin.container_settings);
  const mib = (value: number) => formatBytes(mibToBytes(value), i18n.locale);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const exec = (on: boolean) => (on ? t`Allowed` : t`Not allowed`);
  // The server's own value, or what it gets from the node.
  const value = <T,>(own: T | undefined, fallback: T | undefined, text: (value: T) => string) => {
    if (own !== undefined) return text(own);
    return (
      <>
        {fallback !== undefined && text(fallback)}
        <span className="block text-muted-foreground">
          <Trans>From the node</Trans>
        </span>
      </>
    );
  };
  const swap = values.swap === 0 ? t`Off` : values.swap === -1 ? t`Unlimited` : mib(values.swap);
  return (
    <Facts>
      <Fact label={t`Swap`}>{swap}</Fact>
      <Fact label={t`Process limit`}>{value(values.pids, defaults?.pids, n)}</Fact>
      <Fact label={t`Size of /tmp`}>{value(values.tmpfsSize, defaults?.tmpfs_size_mib, mib)}</Fact>
      <Fact label={t`Run programs from /tmp`}>
        {value(values.tmpfsExec, defaults?.tmpfs_exec, exec)}
      </Fact>
      <Fact label={t`Docker labels`}>
        {values.labels.length === 0 ? (
          t`None`
        ) : (
          <ul className="flex min-w-0 flex-col gap-1" translate="no">
            {values.labels.map((label) => (
              <li key={label.key}>
                <code className="font-mono text-xs break-all">
                  {label.key}={label.value}
                </code>
              </li>
            ))}
          </ul>
        )}
      </Fact>
    </Facts>
  );
}

function ContainerEditSheet({
  admin,
  defaults,
  outdated,
  onChanged,
}: {
  admin: AdminServer;
  defaults: NodeDefaults | undefined;
  outdated: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const id = useId();
  const [open, setOpen] = useState(false);
  const [labelsRemoved, setLabelsRemoved] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const server = admin.server;
  const busy = isUpdateOpen(server);

  function change(next: boolean) {
    setLabelsRemoved(false);
    setOpen(next);
  }

  return (
    <>
      {/* aria-disabled, not disabled: the focus comes back here while the
          sent change is still open. */}
      <Button
        ref={triggerRef}
        type="button"
        variant="outline"
        className="self-start"
        aria-haspopup="dialog"
        aria-disabled={busy}
        aria-describedby={busy ? `${id}-busy` : undefined}
        onClick={() => {
          if (!busy) change(true);
        }}
      >
        <BoxIcon aria-hidden="true" />
        <Trans>Edit container limits</Trans>
      </Button>
      {busy && (
        <span id={`${id}-busy`} className="sr-only">
          <Trans>Available again when the open resource change has finished.</Trans>
        </span>
      )}
      <SideSheet
        open={open}
        onOpenChange={change}
        // Removing a label fires no input event the sheet could notice.
        {...(labelsRemoved ? { dirty: true } : {})}
      >
        <SideSheetContent
          size="lg"
          finalFocus={triggerRef}
          ref={sheetRef}
          initialFocus={() => firstSheetField(sheetRef.current)}
        >
          <SideSheetHeader>
            <SideSheetTitle>{t`Container limits of ${server.name}`}</SideSheetTitle>
            <SideSheetDescription>
              <Trans>Changes apply at the next start of the server.</Trans>
            </SideSheetDescription>
          </SideSheetHeader>
          {open && (
            <ContainerForm
              admin={admin}
              defaults={defaults}
              outdated={outdated}
              onLabelsRemoved={() => setLabelsRemoved(true)}
              onDone={async () => {
                change(false);
                // Every view of this server and its node shows the open update.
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
    </>
  );
}

function ContainerForm({
  admin,
  defaults,
  outdated,
  onLabelsRemoved,
  onDone,
}: {
  admin: AdminServer;
  defaults: NodeDefaults | undefined;
  outdated: boolean;
  onLabelsRemoved: () => void;
  onDone: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const formRef = useRef<HTMLFormElement>(null);
  const problemText = useContainerProblemText();
  const errorTexts = useContainerErrors();
  // What the sheet opened with: an update that finishes meanwhile must not
  // turn its values into changes of this form (the generation check answers).
  const [opened] = useState(admin);
  const server = opened.server;
  const current = containerValues(server.limits, opened.container_settings);
  // Swap and PID limit travel with the limits, whose unlimited flags only a
  // holder of admin.servers.unlimited may send (S-01).
  const { unlimited } = server.limits;
  const limitsLocked =
    (unlimited?.disk === true || unlimited?.cpu === true) &&
    !canPerform(user, "admin.servers.unlimited", server);
  const [errors, setErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const alertRef = useRef<HTMLDivElement>(null);
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current
      ?.querySelector<HTMLElement>('[aria-invalid="true"]:not(:disabled), [data-list-error]')
      ?.focus();
  }, [focusRequest]);
  // On a phone the labels push the message at the top out of view.
  useEffect(() => {
    if (formError !== undefined) alertRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [formError]);

  function showErrors(next: FieldErrors) {
    setErrors(next);
    setFocusRequest((count) => count + 1);
  }

  function showFailure(error: unknown, rows: readonly string[]) {
    if (!(error instanceof ApiError)) {
      setFormError(t`The change could not be sent. Check your connection and try again.`);
      return;
    }
    switch (error.code) {
      case "validation_failed": {
        const mapped: FieldErrors = {};
        let unmapped = error.fieldErrors.length === 0;
        for (const { pointer } of error.fieldErrors) {
          const found = containerFieldForPointer(pointer, rows);
          if (found === undefined) unmapped = true;
          else mapped[found.field] = problemText(found.field, found.problem);
        }
        showErrors(mapped);
        if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
        return;
      }
      case "feature_unavailable":
        setFormError(
          t`The node's daemon is too old for these limits. Update the node and try again; nothing was saved.`,
        );
        return;
      case "conflict":
        setFormError(
          t`The server was changed in the meantime. Close the dialog, check the new values and try again.`,
        );
        return;
      case "server_busy":
        setFormError(t`Another resource change of this server is still open.`);
        return;
      case "node_offline":
        setFormError(t`The node is offline. Change the resources when it is back online.`);
        return;
      default:
        setFormError(failureText(i18n, error, t`The change could not be sent. Try again.`));
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    setFormError(undefined);
    const read = readContainer(new FormData(event.currentTarget), current);
    if (Object.keys(read.problems).length > 0) {
      showErrors(errorTexts(read.problems));
      return;
    }
    setErrors({});
    const parts = containerUpdate(server.limits, current, read.values);
    if (parts === undefined) {
      setFormError(t`Nothing was changed.`);
      return;
    }
    setPending(true);
    await attempt(
      async () => {
        await unwrap(
          api.PATCH("/api/application/servers/{server_id}/resources", {
            params: { path: { server_id: server.id } },
            body: {
              expected_generation: opened.generation ?? server.generation ?? 1,
              cpu: null,
              jvm: null,
              confirm_unlimited_cpu_contention: false,
              ...parts,
            },
          }),
        );
        await onDone();
      },
      {
        onError: (error) => showFailure(error, read.rows),
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className="flex min-h-0 min-w-0 flex-1 flex-col"
    >
      <SideSheetBody className="gap-6" onFocus={revealFocused}>
        {formError !== undefined && (
          <Alert variant="destructive" ref={alertRef}>
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>{formError}</AlertDescription>
          </Alert>
        )}
        {outdated && (
          <Alert>
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>
              <Trans>
                The node of this server runs an older version that cannot apply these limits. Update
                the node before you change them.
              </Trans>
            </AlertDescription>
          </Alert>
        )}
        {limitsLocked && (
          <p className="text-sm text-muted-foreground" id={`${id}-locked`}>
            <Trans>
              This server has an unlimited value. Changing its swap or process limit needs the
              permission to give servers unlimited resources.
            </Trans>
          </p>
        )}
        <ContainerFields
          formId={id}
          errors={errors}
          current={current}
          defaults={defaults}
          limitsLocked={limitsLocked}
          inSheet
          onLabelsRemoved={onLabelsRemoved}
        />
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
