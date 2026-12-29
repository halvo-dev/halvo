// TASK-0692 (SPEC-0014 D78): what downloads from a URL may reach on this node.
// The list opens the node's own network to everyone with a server on it, so the
// page says that beside the field. The node applies the values from NodeLink
// v1.13 on; the panel refuses a value for an older node and saves nothing then.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { SettingsRow } from "@/components/layout/settings-layout";
import { Input } from "@/components/ui/input";
import { selectClass } from "@/features/eggs/form-fields";
import { LockedNote, lockedFieldsOf } from "@/features/nodes/locked-fields";
import { useMayManageNode } from "@/features/nodes/node-access";
import { unappliedReason } from "@/features/nodes/node-container-model";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { PullEntryList } from "@/features/nodes/node-pull-list";
import {
  type EntryErrors,
  errorsOf,
  type PlainHttpMode,
  PULL_DEFAULTS,
  PULL_ENTRIES_MAX,
  PULL_REDIRECTS_MAX,
  type PullDraft,
  type PullField,
  pullDraftOf,
  pullRequest,
  refusedEntries,
  sameEntries,
} from "@/features/nodes/node-pull-model";
import { nodeKeys } from "@/features/nodes/node-queries";
import {
  FieldRow,
  numberFieldClass,
  SaveFooter,
  settingsFormClass,
} from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";

const FIELDS = Object.keys(PULL_DEFAULTS) as PullField[];
const MODES: readonly PlainHttpMode[] = ["off", "private", "all"];

export function NodePullForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const { settings } = node;
  const stored = pullDraftOf(settings);
  const [input, setInput] = useState<PullDraft>(stored);
  // SPEC-0014 D59: a locked field shows the stored value and is never sent.
  const locked = lockedFieldsOf(node);
  const draft: PullDraft = {
    plain: locked.has("pull_plain_http") ? stored.plain : input.plain,
    redirects: locked.has("pull_max_redirects") ? stored.redirects : input.redirects,
    entries: locked.has("pull_private_allowlist") ? stored.entries : input.entries,
  };
  const [redirectsError, setRedirectsError] = useState(false);
  const [entryErrors, setEntryErrors] = useState<EntryErrors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  const mayManage = useMayManageNode(node.id);
  const mayEdit = (field: PullField) => mayManage && !locked.has(field);
  const entriesChanged = !sameEntries(draft.entries, stored.entries);
  useNodeDraft(
    !pending &&
      (draft.plain !== stored.plain || draft.redirects !== stored.redirects || entriesChanged),
  );
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusRequest]);

  const modeText: Record<PlainHttpMode, string> = {
    off: t`Not allowed`,
    private: t`Only from the private addresses in the list`,
    all: t`Allowed`,
  };

  function refuse(redirects: boolean, entries: EntryErrors) {
    setRedirectsError(redirects);
    setEntryErrors(entries);
    setFocusRequest((count) => count + 1);
  }

  function showFailure(error: unknown, keys: readonly number[]) {
    if (error instanceof ApiError && error.code === "feature_unavailable") {
      setFormError(
        t`The node's daemon cannot apply these settings yet. Update the node and try again; nothing was saved.`,
      );
      return;
    }
    if (error instanceof ApiError && error.code === "validation_failed") {
      const pointers = error.fieldErrors.map(({ pointer }) => pointer);
      const others = pointers.filter((pointer) => pointer !== "/pull_max_redirects");
      const entries = refusedEntries(others, keys);
      if (pointers.length === 0 || entries === undefined) {
        setFormError(problemMessage(i18n, "validation_failed"));
      }
      refuse(others.length < pointers.length, entries ?? {});
      return;
    }
    setFormError(
      failureText(i18n, error, t`The settings for downloads could not be saved. Try again.`),
    );
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || !FIELDS.some(mayEdit)) return;
    setStatus("");
    setFormError(undefined);
    const changes: Partial<Schemas["NodeSettingsUpdate"]> = {};
    if (draft.plain !== stored.plain) changes.pull_plain_http = draft.plain;
    const redirects = draft.redirects.trim();
    const redirectsWrong = !/^\d{1,2}$/.test(redirects) || Number(redirects) > PULL_REDIRECTS_MAX;
    if (redirects !== stored.redirects) changes.pull_max_redirects = Number(redirects);
    const { list, keys, errors } = pullRequest(draft.entries);
    if (entriesChanged) changes.pull_private_allowlist = list;
    if (redirectsWrong || Object.keys(errors).length > 0) {
      refuse(redirectsWrong, errors);
      return;
    }
    setRedirectsError(false);
    setEntryErrors({});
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
        setInput(pullDraftOf(updated.settings));
        setStatus(t`The settings for downloads were saved.`);
      },
      { onError: (error) => showFailure(error, keys), onSettled: () => setPending(false) },
    );
  }

  function unappliedText(field: PullField): string | undefined {
    switch (unappliedReason(settings, field)) {
      case "node_outdated":
        return t`Not applied: the node's daemon is too old for this setting.`;
      case "feature_unavailable":
        return t`Not applied: the node's daemon does not support this setting.`;
      case undefined:
        return undefined;
    }
  }

  function notes(field: PullField): ReactNode {
    const unapplied = unappliedText(field);
    return (
      <>
        {unapplied !== undefined && (
          <p
            id={`${id}-${field}-unapplied`}
            className="text-sm font-medium break-words text-warning"
            data-unapplied={field}
          >
            {unapplied}
          </p>
        )}
        {locked.has(field) && <LockedNote id={`${id}-${field}-locked`} field={field} />}
      </>
    );
  }
  const describedBy = (field: PullField, error = false) =>
    [
      `${id}-${field}-hint`,
      ...(unappliedText(field) !== undefined ? [`${id}-${field}-unapplied`] : []),
      ...(locked.has(field) ? [`${id}-${field}-locked`] : []),
      ...(error ? [`${id}-${field}-error`] : []),
    ].join(" ");

  const list = `${id}-pull_private_allowlist`;
  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className={settingsFormClass}
      data-node-pulls=""
    >
      <FieldRow
        fieldId={`${id}-pull_plain_http`}
        label={<Trans>Downloads over http://</Trans>}
        hint={
          <Trans>
            Without encryption, others on the way can read and change a file. A redirect from
            https:// to http:// is always refused.
          </Trans>
        }
      >
        <select
          id={`${id}-pull_plain_http`}
          name="pull_plain_http"
          className={`${selectClass} max-w-md`}
          value={draft.plain}
          disabled={!mayEdit("pull_plain_http")}
          onChange={(event) => {
            const plain = MODES.find((mode) => mode === event.currentTarget.value);
            if (plain !== undefined) setInput((current) => ({ ...current, plain }));
          }}
          aria-describedby={describedBy("pull_plain_http")}
        >
          {MODES.map((mode) => (
            <option key={mode} value={mode}>
              {modeText[mode]}
            </option>
          ))}
        </select>
        {notes("pull_plain_http")}
      </FieldRow>
      <FieldRow
        fieldId={`${id}-pull_max_redirects`}
        label={<Trans>Redirects per download</Trans>}
        hint={
          <Trans>
            0 to {PULL_REDIRECTS_MAX}, default {PULL_DEFAULTS.pull_max_redirects}. The target of
            every redirect is checked like the first address.
          </Trans>
        }
        error={
          redirectsError ? t`Enter a whole number from 0 to ${PULL_REDIRECTS_MAX}.` : undefined
        }
      >
        <Input
          id={`${id}-pull_max_redirects`}
          name="pull_max_redirects"
          type="number"
          inputMode="numeric"
          min={0}
          max={PULL_REDIRECTS_MAX}
          step={1}
          value={draft.redirects}
          onChange={(event) => {
            const redirects = event.currentTarget.value;
            setInput((current) => ({ ...current, redirects }));
          }}
          readOnly={!mayEdit("pull_max_redirects")}
          autoComplete="off"
          className={numberFieldClass}
          aria-invalid={redirectsError}
          aria-describedby={describedBy("pull_max_redirects", redirectsError)}
        />
        {notes("pull_max_redirects")}
      </FieldRow>
      {/* Two fields per entry need the full width, so the list is below its text. */}
      <SettingsRow
        className="@2xl/settings:grid-cols-1"
        label={
          <span id={`${list}-label`} className="text-sm leading-snug font-medium">
            <Trans>Private addresses allowed for downloads</Trans>
          </span>
        }
        description={
          <span id={`${list}-hint`} className="flex max-w-prose flex-col gap-1.5">
            <strong className="font-medium text-foreground">
              <Trans>
                This opens the node's own network: everyone who may download files from a URL on a
                server of this node reaches the addresses in the list and can find out which of them
                answer.
              </Trans>
            </strong>
            <span>
              <Trans>
                Up to {PULL_ENTRIES_MAX} addresses, ranges or DNS names, each with its ports. The
                node always blocks the networks of Docker, but its own addresses and those of the
                panel only as far as it knows them. So list single addresses instead of ranges.
                Public addresses need no entry.
              </Trans>
            </span>
          </span>
        }
      >
        <PullEntryList
          id={list}
          entries={draft.entries}
          errors={entryErrors}
          editable={mayEdit("pull_private_allowlist")}
          labelledBy={`${list}-label`}
          describedBy={describedBy("pull_private_allowlist")}
          onChange={(entries) => {
            setInput((current) => ({ ...current, entries }));
            // A new entry may get the key of a removed one, but not its error.
            setEntryErrors((current) => errorsOf(current, entries));
          }}
        />
        {notes("pull_private_allowlist")}
      </SettingsRow>
      {FIELDS.some(mayEdit) && (
        <SaveFooter
          label={<Trans>Save downloads</Trans>}
          pending={pending}
          error={formError}
          note={
            <Trans>
              The node applies these settings from daemon protocol version 1.13. For an older node,
              only the default values can be saved.
            </Trans>
          }
        >
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </SaveFooter>
      )}
    </form>
  );
}
