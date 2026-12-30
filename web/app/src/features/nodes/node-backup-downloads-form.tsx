// TASK-0708 (SPEC-0006 D124, D125): the archives a node builds so that a
// download of a backup can be resumed and has a SHA-256: how much space they
// may take, and when the node builds them. The node applies both from NodeLink
// v1.13 on; the panel refuses a value for an older node and saves nothing then.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Input } from "@/components/ui/input";
import { nodeGap } from "@/features/admin-servers/lifecycle-model";
import { bytesToGibField, GIB } from "@/features/backups/backup-model";
import { selectClass } from "@/features/eggs/form-fields";
import { NodeGapNote } from "@/features/nodes/locked-fields";
import { useMayManageNode } from "@/features/nodes/node-access";
import { unappliedReason } from "@/features/nodes/node-container-model";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { nodeKeys } from "@/features/nodes/node-queries";
import {
  FieldRow,
  numberFieldClass,
  SaveFooter,
  settingsFormClass,
} from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, type NodeSettings, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { inputUnits } from "@/lib/format";

type Digest = Schemas["BackupArchiveDigest"];
type Field = "backup_export_max_bytes" | "backup_archive_digest";

const DIGESTS: readonly Digest[] = ["on_download", "after_backup"];
/** 1 PiB: far above any disk, and an exact number of bytes in JavaScript. */
const MAX_GIB = 1_048_576;

interface Draft {
  /** GiB as typed; empty is the default of the node. */
  space: string;
  digest: Digest;
}

function draftOf(settings: NodeSettings | undefined): Draft {
  return {
    space: bytesToGibField(settings?.backup_export_max_bytes),
    digest: settings?.backup_archive_digest ?? "on_download",
  };
}

/** A whole number of GiB as bytes, or undefined. */
function spaceBytes(text: string): number | undefined {
  const value = Number(text);
  return /^\d+$/.test(text) && value <= MAX_GIB ? value * GIB : undefined;
}

export function NodeBackupDownloadsForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const gib = inputUnits.gib();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const stored = draftOf(node.settings);
  const [draft, setDraft] = useState(stored);
  const [spaceError, setSpaceError] = useState<string | undefined>(undefined);
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  const editable = useMayManageNode(node.id);
  const gap = nodeGap(node);
  // On an older node only the way back to the default is open.
  const fixed: Record<Field, boolean> = {
    backup_export_max_bytes: !editable || gap !== undefined,
    backup_archive_digest: !editable || (gap !== undefined && stored.digest === "on_download"),
  };
  const spaceChanged = !fixed.backup_export_max_bytes && draft.space.trim() !== stored.space;
  const digestChanged = !fixed.backup_archive_digest && draft.digest !== stored.digest;
  useNodeDraft((spaceChanged || digestChanged) && !pending);
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusRequest]);

  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const digestText: Record<Digest, string> = {
    on_download: t`With the first download`,
    after_backup: t`Right after every backup`,
  };

  function refuseSpace(text: string) {
    setSpaceError(text);
    setFocusRequest((count) => count + 1);
  }

  function showFailure(error: unknown) {
    if (error instanceof ApiError && error.code === "feature_unavailable") {
      setFormError(
        t`The node's daemon cannot apply these settings yet. Update the node and try again; nothing was saved.`,
      );
      return;
    }
    if (
      error instanceof ApiError &&
      error.fieldErrors.some(({ pointer }) => pointer === "/backup_export_max_bytes")
    ) {
      refuseSpace(t`Enter a whole number from 0 to ${n(MAX_GIB)}.`);
      return;
    }
    setFormError(failureText(i18n, error, t`The settings could not be saved. Try again.`));
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || !editable) return;
    setStatus("");
    setFormError(undefined);
    setSpaceError(undefined);
    const space = draft.space.trim();
    const bytes = spaceBytes(space);
    if (spaceChanged && bytes === undefined) {
      refuseSpace(
        space === ""
          ? t`Halvo cannot go back to the default by itself. Enter a number; the default is 100 ${gib} or 20 % of the file system, whichever is smaller.`
          : t`Enter a whole number from 0 to ${n(MAX_GIB)}.`,
      );
      return;
    }
    const changes: Partial<Schemas["NodeSettingsUpdate"]> = {
      ...(spaceChanged && bytes !== undefined ? { backup_export_max_bytes: bytes } : {}),
      ...(digestChanged ? { backup_archive_digest: draft.digest } : {}),
    };
    if (Object.keys(changes).length === 0) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    await attempt(
      async () => {
        const updated = await unwrap(
          api.PATCH("/api/application/nodes/{node_id}", {
            params: { path: { node_id: node.id } },
            body: {
              disk_overallocation_percent: null,
              memory_overallocation_percent: null,
              reserved_shared_cores: null,
              memory_reserve_mib: null,
              ...changes,
            },
          }),
        );
        queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
        void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
        setDraft(draftOf(updated.settings));
        setStatus(t`The settings were saved.`);
      },
      { onError: showFailure, onSettled: () => setPending(false) },
    );
  }

  const unapplied = (field: Field) =>
    gap === undefined && unappliedReason(node.settings, field) !== undefined;
  function notes(field: Field): ReactNode {
    return (
      <>
        {gap !== undefined && <NodeGapNote id={`${id}-${field}-gap`} field={field} gap={gap} />}
        {unapplied(field) && (
          <p
            id={`${id}-${field}-unapplied`}
            className="text-sm font-medium break-words text-warning"
            data-unapplied={field}
          >
            <Trans>Not applied: the node's daemon does not support this setting.</Trans>
          </p>
        )}
      </>
    );
  }
  const describedBy = (field: Field, error = false) =>
    [
      `${id}-${field}-hint`,
      ...(gap !== undefined ? [`${id}-${field}-gap`] : []),
      ...(unapplied(field) ? [`${id}-${field}-unapplied`] : []),
      ...(error ? [`${id}-${field}-error`] : []),
    ].join(" ");

  const space = `${id}-backup_export_max_bytes`;
  const digest = `${id}-backup_archive_digest`;
  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className={settingsFormClass}
      data-node-backup-downloads=""
    >
      <FieldRow
        fieldId={space}
        label={t`Space for prepared archives (${gib})`}
        hint={
          stored.space === "" ? (
            <Trans>
              Only a prepared archive can be resumed and has a SHA-256. Empty: 100 {gib} or 20 % of
              the file system with the backups, whichever is smaller. 0: none, every download is
              streamed.
            </Trans>
          ) : (
            <Trans>
              Only a prepared archive can be resumed and has a SHA-256. 0: none, every download is
              streamed.
            </Trans>
          )
        }
        error={spaceError}
      >
        <Input
          id={space}
          name="backup_export_max_bytes"
          inputMode="numeric"
          autoComplete="off"
          value={fixed.backup_export_max_bytes ? stored.space : draft.space}
          onChange={(event) => setDraft({ ...draft, space: event.currentTarget.value })}
          placeholder={t`Default`}
          readOnly={fixed.backup_export_max_bytes}
          className={numberFieldClass}
          aria-invalid={spaceError !== undefined}
          aria-describedby={describedBy("backup_export_max_bytes", spaceError !== undefined)}
        />
        {notes("backup_export_max_bytes")}
      </FieldRow>
      <FieldRow
        fieldId={digest}
        label={t`Prepare the archive and its SHA-256`}
        hint={
          <Trans>
            Right after every backup, the SHA-256 is known before anybody downloads. The node reads
            the whole backup once more for it.
          </Trans>
        }
      >
        <select
          id={digest}
          name="backup_archive_digest"
          className={selectClass}
          value={fixed.backup_archive_digest ? stored.digest : draft.digest}
          disabled={fixed.backup_archive_digest}
          onChange={(event) => {
            const next = DIGESTS.find((value) => value === event.currentTarget.value);
            if (next !== undefined) setDraft({ ...draft, digest: next });
          }}
          aria-describedby={describedBy("backup_archive_digest")}
        >
          {DIGESTS.map((value) => (
            <option key={value} value={value}>
              {digestText[value]}
            </option>
          ))}
        </select>
        {notes("backup_archive_digest")}
      </FieldRow>
      {/* Not for a form without a field to change; it stays to say what it saved. */}
      {(status !== "" || !Object.values(fixed).every(Boolean)) && (
        <SaveFooter
          label={<Trans>Save the download settings</Trans>}
          pending={pending}
          error={formError}
        >
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </SaveFooter>
      )}
    </form>
  );
}
