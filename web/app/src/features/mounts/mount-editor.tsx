// The mount editor (SPEC-0011 AC-07, D15–D17, D32, D47(5); P-INFRA-07): name,
// description, host and container path with their byte bounds, read-only,
// user-mountable and the node and egg restrictions (empty = all). Local checks
// point at the field first; the panel's 409/422 answers land on the same
// fields. The daemon re-validates the host path against its own mount roots at
// every start (D16, D33): the editor says so instead of promising a mount.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { SaveRow } from "@/components/layout/settings-layout";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { SectionCard } from "@/features/account/account-ui";
import { eggOptionsQueryOptions } from "@/features/eggs/egg-queries";
import {
  CheckboxField,
  checkboxClass,
  FieldErrorsContext,
  fieldId,
  TextAreaField,
  TextField,
} from "@/features/eggs/form-fields";
import {
  checkMountDraft,
  type DraftField,
  type DraftProblem,
  MOUNT_LIMITS,
  type Mount,
  type MountDraft,
  mountUpdate,
  narrowsAssignments,
  nodesSkippingTarget,
  type PathProblem,
  pathBytes,
  pathProblem,
} from "@/features/mounts/mount-model";
import { useAllNodes } from "@/features/nodes/node-queries";
import { useAllPages } from "@/features/servers/server-queries";
import { useSaveRowInView } from "@/lib/action-focus";
import { ApiError } from "@/lib/api";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

const POINTERS: Record<DraftField, string> = {
  name: "/name",
  description: "/description",
  source_path: "/source_path",
  target_path: "/target_path",
};

export function usePathProblemText() {
  const { t } = useLingui();
  return (problem: PathProblem, kind: "source" | "target"): string => {
    switch (problem) {
      case "required":
        return kind === "source" ? t`Enter the host directory.` : t`Enter the container path.`;
      case "not_absolute":
        return t`The path must start with “/”.`;
      case "empty_segment":
        return t`The path must not contain “//”.`;
      case "trailing_slash":
        return t`The path must not end with “/”.`;
      case "dot_segment":
        return t`The path must not contain “.” or “..” as a part.`;
      case "control":
        return t`The path must not contain control characters.`;
      case "segment_too_long":
        return t`Each part between two slashes may have at most 255 bytes.`;
      case "too_long":
        return t`The path may have at most 4096 bytes.`;
      case "reserved":
        return t`This path belongs to the system or to Halvo. Choose another one, for example /mnt/maps.`;
    }
  };
}

function useDraftProblemText() {
  const { t } = useLingui();
  const pathText = usePathProblemText();
  return (problem: DraftProblem): string => {
    switch (problem.field) {
      case "name":
        return problem.kind === "required"
          ? t`Enter a name.`
          : problem.kind === "too_long"
            ? t`The name may have at most 64 characters.`
            : t`The name must not contain control characters.`;
      case "description":
        return problem.kind === "too_long"
          ? t`The description may have at most 512 characters.`
          : t`The description must not contain a NUL character.`;
      case "source_path":
        return pathText(problem.kind, "source");
      case "target_path":
        return pathText(problem.kind, "target");
    }
  };
}

/** The byte bounds of a path input with the current counts (D47(5)). */
function PathHint({ path, children }: { path: string; children: ReactNode }) {
  const { t, i18n } = useLingui();
  const bytes = pathBytes(path);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (
    <span className="flex flex-col gap-1">
      <span>{children}</span>
      <span className="text-xs tabular-nums" data-bytes={bytes.total}>
        {t`Longest part: ${n(bytes.longestSegment)} of ${n(MOUNT_LIMITS.segmentBytes)} bytes · whole path: ${n(bytes.total)} of ${n(MOUNT_LIMITS.pathBytes)} bytes`}
        {/* Only a path with such letters needs the explanation. */}
        {bytes.total !== path.length && <> {t`(letters outside ASCII count as 2 to 4 bytes)`}</>}
      </span>
    </span>
  );
}

function ChoiceList({
  id,
  legend,
  hint,
  options,
  selected,
  onChange,
  loading,
  failed,
  retry,
  forbidden,
  missingLabel,
}: {
  id: string;
  legend: string;
  hint: string;
  options: readonly { id: string; label: string }[];
  selected: readonly string[];
  onChange: (next: string[]) => void;
  /** The first or a later page is still loading (every page is loaded, review F3). */
  loading: boolean;
  failed: boolean;
  retry: () => void;
  /** Set when the caller may not list these: the chosen IDs stay visible. */
  forbidden?: string | undefined;
  /**
   * The name of a chosen ID the complete list does not contain (a deleted
   * egg, TASK-0106 F4); without it the ID alone is shown.
   */
  missingLabel?: string | undefined;
}) {
  const { t } = useLingui();
  return (
    <fieldset
      id={id}
      tabIndex={-1}
      aria-describedby={`${id}-hint`}
      className="flex min-w-0 flex-col gap-2 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
    >
      <legend className="mb-2 text-sm leading-none font-medium">{legend}</legend>
      <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
        {hint}
      </p>
      {forbidden !== undefined && (
        <p className="text-sm break-words text-muted-foreground" data-choices="forbidden">
          {forbidden}
        </p>
      )}
      {loading ? (
        <p role="status" className="text-sm text-muted-foreground">
          {t`Loading…`}
        </p>
      ) : failed ? (
        <LoadError compact title={t`The list could not be loaded.`} onRetry={retry} />
      ) : (
        <ul className="flex max-h-60 min-w-0 flex-col gap-2 overflow-y-auto">
          {options.map((option) => (
            <li key={option.id} className="min-w-0">
              <label className="flex min-w-0 items-start gap-2 text-sm">
                <input
                  type="checkbox"
                  className={`${checkboxClass} mt-0.5`}
                  checked={selected.includes(option.id)}
                  onChange={(event) =>
                    onChange(
                      event.currentTarget.checked
                        ? [...selected, option.id]
                        : selected.filter((value) => value !== option.id),
                    )
                  }
                />
                <span className="min-w-0 break-words">{option.label}</span>
              </label>
            </li>
          ))}
          {/* An ID of a node or egg that is no longer listed stays selected and visible. */}
          {selected
            .filter((value) => !options.some((option) => option.id === value))
            .map((value) => (
              <li key={value} className="min-w-0">
                <label className="flex min-w-0 items-start gap-2 text-sm">
                  <input
                    type="checkbox"
                    className={`${checkboxClass} mt-0.5`}
                    checked
                    onChange={() => onChange(selected.filter((other) => other !== value))}
                  />
                  <span className="flex min-w-0 flex-col gap-0.5" data-choice-missing={value}>
                    {missingLabel !== undefined && forbidden === undefined && (
                      <span className="break-words">{missingLabel}</span>
                    )}
                    <code className="min-w-0 font-mono text-xs break-all">{value}</code>
                  </span>
                </label>
              </li>
            ))}
        </ul>
      )}
    </fieldset>
  );
}

export function MountEditor({
  initial,
  saved,
  submitLabel,
  pendingLabel,
  status,
  onSubmit,
  onCancel,
}: {
  initial: MountDraft;
  /** The stored mount when editing (narrowing warning). */
  saved?: Mount;
  submitLabel: string;
  pendingLabel: string;
  /** What became of the last save, beside the button that sent it. */
  status?: string;
  onSubmit: (draft: MountDraft) => Promise<void>;
  onCancel: () => void;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const problemText = useDraftProblemText();
  const [draft, setDraft] = useState(initial);
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const dirty =
    saved !== undefined
      ? mountUpdate(saved, draft) !== undefined
      : JSON.stringify(draft) !== JSON.stringify(initial);
  useSaveRowInView(dirty);
  useUnsavedChangesGuard(dirty && !pending);
  const user = useCurrentUser();
  const nodes = useAllNodes();
  const eggsAllowed = canPerform(user, "admin.eggs.read");
  const eggs = useInfiniteQuery({ ...eggOptionsQueryOptions, enabled: eggsAllowed });
  useAllPages(eggs);
  const nodeOptions = nodes.nodes.map((node) => ({
    id: node.id,
    label: node.name,
  }));
  const eggOptions = (eggs.data?.pages.flatMap((page) => page.data) ?? []).map((egg) => ({
    id: egg.id,
    label: egg.name,
  }));
  // Only for a complete path: while it is typed, the note would come and go.
  const skipping =
    pathProblem(draft.targetPath, "target") === undefined
      ? nodesSkippingTarget(
          draft.targetPath,
          nodes.nodes.filter(
            (node) => draft.nodeIds.length === 0 || draft.nodeIds.includes(node.id),
          ),
        )
      : { outdated: [], refusing: [] };
  const listed = (found: readonly { name: string }[]) =>
    new Intl.ListFormat(i18n.locale).format(found.map((node) => node.name));
  const outdatedNames = listed(skipping.outdated);
  const skippingNames = listed(skipping.refusing);
  const narrowing = saved !== undefined && narrowsAssignments(saved, draft);

  function serverText(pointer: string, code: string): string | undefined {
    if (pointer === "/name") {
      return code === "conflict" ? t`Another mount already has this name.` : t`Check the name.`;
    }
    if (pointer === "/description") return t`Check the description.`;
    if (pointer === "/source_path") {
      return t`The panel did not accept this host directory. Check the rules below the field.`;
    }
    if (pointer === "/target_path") {
      return t`The panel did not accept this container path. Check the rules below the field.`;
    }
    if (pointer.startsWith("/node_ids")) return t`One of the chosen nodes does not exist any more.`;
    if (pointer.startsWith("/egg_ids")) return t`One of the chosen eggs does not exist any more.`;
    return undefined;
  }

  function focus(pointer: string) {
    const target = pointer.startsWith("/node_ids")
      ? `${formId}-nodes`
      : pointer.startsWith("/egg_ids")
        ? `${formId}-eggs`
        : fieldId(formId, pointer);
    document.getElementById(target)?.focus();
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setFormError(undefined);
    const local = new Map<string, string>();
    for (const problem of checkMountDraft(draft)) {
      local.set(POINTERS[problem.field], problemText(problem));
    }
    setErrors(local);
    const first = [...local.keys()][0];
    if (first !== undefined) {
      focus(first);
      return;
    }
    setPending(true);
    try {
      await onSubmit(draft);
    } catch (error) {
      const mapped = pointerErrors(error, serverText);
      setErrors(mapped.errors);
      const firstServer = [...mapped.errors.keys()][0];
      if (firstServer !== undefined) focus(firstServer);
      if (error instanceof ApiError && error.code === "conflict" && mapped.errors.size === 0) {
        setFormError(
          t`A mount with this name exists already, or the instance has reached its 256 mounts.`,
        );
      } else if (mapped.errors.size === 0 || mapped.unmapped) {
        setFormError(failureText(i18n, error, t`The mount could not be saved. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  const set = <K extends keyof MountDraft>(key: K, value: MountDraft[K]) =>
    setDraft((current) => ({ ...current, [key]: value }));

  return (
    <FieldErrorsContext.Provider value={{ formId, errors }}>
      <form
        className="card-row grid min-w-0 gap-5 xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]"
        onSubmit={(event) => void submit(event)}
        noValidate
      >
        {/* TASK-0304 (density rule 3): the mount left, its restrictions right from 1280 px. */}
        <SectionCard title={t`Mount`}>
          <TextField
            pointer="/name"
            label={t`Name`}
            value={draft.name}
            onChange={(value) => set("name", value)}
          />
          <TextAreaField
            pointer="/description"
            label={t`Description (optional)`}
            hint={t`Shown to users who may switch the mount on.`}
            value={draft.description}
            onChange={(value) => set("description", value)}
            rows={3}
          />
          <TextField
            pointer="/source_path"
            label={t`Host directory`}
            hint={
              <PathHint path={draft.sourcePath}>
                <Trans>
                  An absolute directory on each node, for example /srv/halvo/mounts/maps. A node
                  mounts it only if it lies below one of the mount roots configured on that node and
                  no part of it is a symbolic link; otherwise the server starts without it.
                </Trans>
              </PathHint>
            }
            value={draft.sourcePath}
            onChange={(value) => set("sourcePath", value)}
            mono
          />
          <TextField
            pointer="/target_path"
            label={t`Path in the container`}
            hint={
              <PathHint path={draft.targetPath}>
                <Trans>
                  For example /mnt/maps. Paths of the system such as /etc, /proc and /tmp are not
                  possible. Below /home/container, the operator of the node has to allow it.
                </Trans>
              </PathHint>
            }
            value={draft.targetPath}
            onChange={(value) => set("targetPath", value)}
            mono
          />
          {skipping.outdated.length > 0 && (
            <p role="status" className="text-sm break-words" data-skipping-nodes="outdated">
              {t`These nodes start their servers without the mount until you update them, because their daemon is too old for a path outside /mnt: ${outdatedNames}`}
            </p>
          )}
          {skipping.refusing.length > 0 && (
            <p role="status" className="text-sm break-words" data-skipping-nodes="refusing">
              {t`These nodes start their servers without the mount, because they do not allow this path: ${skippingNames}`}
            </p>
          )}
        </SectionCard>
        <div className="flex min-w-0 flex-col gap-5">
          <SectionCard title={t`Access`}>
            <CheckboxField
              pointer="/read_only"
              label={t`Read-only`}
              hint={t`A writable mount needs its own filesystem on the node, separate from the server data and backups; the node skips it otherwise.`}
              checked={draft.readOnly}
              onChange={(value) => set("readOnly", value)}
            />
            <CheckboxField
              pointer="/user_mountable"
              label={t`Users may switch it on`}
              hint={t`Owners and subusers with the mount permission can enable it on servers it fits.`}
              checked={draft.userMountable}
              onChange={(value) => set("userMountable", value)}
            />
          </SectionCard>
          <SectionCard
            title={t`Restrictions`}
            description={<Trans>Leave a list empty to allow the mount everywhere.</Trans>}
          >
            <ChoiceList
              id={`${formId}-nodes`}
              legend={t`Nodes`}
              hint={
                draft.nodeIds.length === 0
                  ? t`Allowed on every node.`
                  : t`Allowed only on the chosen nodes.`
              }
              options={nodeOptions}
              selected={draft.nodeIds}
              onChange={(value) => set("nodeIds", value)}
              loading={nodes.loading}
              failed={nodes.failed}
              retry={nodes.retry}
              forbidden={
                nodes.allowed ? undefined : t`Choosing nodes needs the permission to see nodes.`
              }
            />
            <ChoiceList
              id={`${formId}-eggs`}
              legend={t`Eggs`}
              hint={
                draft.eggIds.length === 0
                  ? t`Allowed for every egg.`
                  : t`Allowed only for servers of the chosen eggs.`
              }
              options={eggOptions}
              selected={draft.eggIds}
              onChange={(value) => set("eggIds", value)}
              loading={eggsAllowed && !eggs.isError && (eggs.isPending || eggs.hasNextPage)}
              failed={eggs.isError}
              retry={() => void eggs.refetch()}
              forbidden={
                eggsAllowed ? undefined : t`Choosing eggs needs the permission to see eggs.`
              }
              missingLabel={t`Deleted egg: the mount fits no server until you remove it.`}
            />
          </SectionCard>
        </div>
        {narrowing && (
          <Alert role="note" data-warning="mount-narrowing" className="xl:col-span-2">
            <TriangleAlertIcon aria-hidden="true" />
            <AlertDescription className="break-words">
              <Trans>
                Servers this mount no longer fits lose it when you save. Running servers keep it
                until their next start.
              </Trans>
            </AlertDescription>
          </Alert>
        )}
        <SaveRow
          dirty={dirty}
          className="xl:col-span-2"
          status={
            <p role="status" className="text-sm break-words empty:sr-only">
              {status}
            </p>
          }
        >
          {formError !== undefined && (
            <p role="alert" className="w-full text-sm break-words hyphens-manual text-destructive">
              {formError}
            </p>
          )}
          <Button
            size="wrap"
            type="submit"
            // An existing mount: saving leads only while there is something to save.
            variant={saved !== undefined && !dirty && !pending ? "outline" : "default"}
            aria-busy={pending}
            aria-disabled={pending}
          >
            {pending ? pendingLabel : submitLabel}
          </Button>
          <Button type="button" variant="outline" onClick={onCancel}>
            <Trans>Cancel</Trans>
          </Button>
          <p className="text-sm text-muted-foreground">
            <Trans>Changes apply when a server starts the next time.</Trans>
          </p>
        </SaveRow>
      </form>
    </FieldErrorsContext.Provider>
  );
}
