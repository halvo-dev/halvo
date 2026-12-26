// TASK-0593 (F2-AO-01, F2-FS-10): the node's description, whether automatic
// placement may pick it ("public") and the SFTP display host. Only changed
// fields are sent; a cleared description or alias is sent as null, which the
// contract defines as "clear" for both. The panel checks every value again.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { SettingsToggle } from "@/components/layout/settings-layout";
import { Input } from "@/components/ui/input";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import {
  checkDescription,
  checkSftpAlias,
  DESCRIPTION_MAX,
  SFTP_ALIAS_MAX,
  sftpHost,
} from "@/features/nodes/node-field-model";
import { nodeKeys } from "@/features/nodes/node-queries";
import { FieldRow, SaveFooter, settingsFormClass } from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

type Field = "description" | "public" | "sftp_alias";
type Errors = Partial<Record<Field, string>>;

const FIELDS: readonly Field[] = ["description", "public", "sftp_alias"];

/** The hint, then the error when there is one (outside the component for React Compiler). */
function describedByIds(id: string, field: Field, invalid: boolean): string {
  const hint = `${id}-${field}-hint`;
  return invalid ? `${hint} ${id}-${field}-error` : hint;
}

export function NodeGeneralForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const editable = canPerform(user, "admin.nodes.manage", { nodeId: node.id });
  const formRef = useRef<HTMLFormElement>(null);
  const [description, setDescription] = useState(node.description ?? "");
  const [isPublic, setPublic] = useState(node.public ?? true);
  const [alias, setAlias] = useState(node.sftp_alias ?? "");
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  const dirty =
    description !== (node.description ?? "") ||
    isPublic !== (node.public ?? true) ||
    alias !== (node.sftp_alias ?? "");
  useNodeDraft(dirty && !pending);
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusRequest]);

  const descriptionError = t`Enter at most 500 characters on one line, without control characters.`;
  const aliasError = t`Enter a host name or an IP address of at most 253 characters, or leave it empty.`;
  const port = node.sftp_port;
  const previewHost = sftpHost({
    public_url: node.public_url,
    sftp_alias: alias.trim() === "" ? null : alias.trim(),
  });

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || !editable) return;
    setStatus("");
    setFormError(undefined);
    const next: Errors = {};
    const nextDescription = description.trim();
    const nextAlias = alias.trim();
    if (!checkDescription(nextDescription)) next.description = descriptionError;
    if (nextAlias !== "" && !checkSftpAlias(nextAlias)) next.sftp_alias = aliasError;
    setErrors(next);
    if (Object.keys(next).length > 0) {
      setFocusRequest((count) => count + 1);
      return;
    }
    const body: Schemas["NodeSettingsUpdate"] = {
      disk_overallocation_percent: null,
      memory_overallocation_percent: null,
      reserved_shared_cores: null,
      memory_reserve_mib: null,
    };
    let changed = false;
    if (nextDescription !== (node.description ?? "")) {
      body.description = nextDescription === "" ? null : nextDescription;
      changed = true;
    }
    if (isPublic !== (node.public ?? true)) {
      body.public = isPublic;
      changed = true;
    }
    if (nextAlias !== (node.sftp_alias ?? "")) {
      body.sftp_alias = nextAlias === "" ? null : nextAlias;
      changed = true;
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
        setDescription(updated.description ?? "");
        setPublic(updated.public ?? true);
        setAlias(updated.sftp_alias ?? "");
        setStatus(t`The details were saved.`);
      },
      {
        onError: (error) => {
          if (error instanceof ApiError && error.code === "validation_failed") {
            const mapped: Errors = {};
            let unmapped = error.fieldErrors.length === 0;
            for (const fieldError of error.fieldErrors) {
              const field = FIELDS.find((name) => fieldError.pointer === `/${name}`);
              if (field === "description") mapped.description = descriptionError;
              else if (field === "sftp_alias") mapped.sftp_alias = aliasError;
              else unmapped = true;
            }
            setErrors(mapped);
            if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
            setFocusRequest((count) => count + 1);
          } else {
            setFormError(failureText(i18n, error, t`The details could not be saved. Try again.`));
          }
        },
        onSettled: () => {
          setPending(false);
        },
      },
    );
  }

  const describedBy = (field: Field) => describedByIds(id, field, errors[field] !== undefined);

  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className={settingsFormClass}
      data-node-general=""
    >
      <FieldRow
        fieldId={`${id}-description`}
        label={t`Description`}
        hint={<Trans>Only admins see it, for example the location or the hardware.</Trans>}
        error={errors.description}
      >
        <Input
          id={`${id}-description`}
          name="description"
          value={description}
          onChange={(event) => setDescription(event.currentTarget.value)}
          maxLength={DESCRIPTION_MAX}
          readOnly={!editable}
          autoComplete="off"
          className="h-10 read-only:bg-muted"
          aria-invalid={errors.description !== undefined}
          aria-describedby={describedBy("description")}
        />
      </FieldRow>
      <FieldRow
        fieldId={`${id}-public`}
        label={<Trans>Public: automatic placement may use this node</Trans>}
        hint={
          <Trans>
            A node that is not public only gets servers that an admin places on it by hand. Existing
            servers stay where they are.
          </Trans>
        }
        toggle={
          <SettingsToggle
            id={`${id}-public`}
            name="public"
            checked={isPublic}
            disabled={!editable}
            onChange={(event) => setPublic(event.currentTarget.checked)}
            aria-describedby={`${id}-public-hint`}
          />
        }
      />
      <FieldRow
        fieldId={`${id}-sftp_alias`}
        label={t`SFTP alias`}
        hint={
          port !== null && port !== undefined ? (
            <Trans>
              Users see this host for SFTP instead of the node's address. Port and host key stay the
              same. SFTP address:{" "}
              <code translate="no" className="font-mono text-xs break-all">
                {previewHost}:{port}
              </code>
            </Trans>
          ) : (
            <Trans>
              Users see this host for SFTP instead of the node's address. Port and host key stay the
              same. Leave it empty to use the node's address.
            </Trans>
          )
        }
        error={errors.sftp_alias}
      >
        <Input
          id={`${id}-sftp_alias`}
          name="sftp_alias"
          value={alias}
          onChange={(event) => setAlias(event.currentTarget.value)}
          maxLength={SFTP_ALIAS_MAX}
          readOnly={!editable}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          translate="no"
          className="h-10 font-mono read-only:bg-muted"
          aria-invalid={errors.sftp_alias !== undefined}
          aria-describedby={describedBy("sftp_alias")}
        />
      </FieldRow>
      {editable && (
        <SaveFooter label={<Trans>Save details</Trans>} pending={pending} error={formError}>
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </SaveFooter>
      )}
    </form>
  );
}
