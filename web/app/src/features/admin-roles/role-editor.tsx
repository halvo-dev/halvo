// The role editor (SPEC-0010 AC-06, D1–D5, D27, D30, D52): name and
// description, the node picker (all nodes, or a set of up to 256 nodes) and
// the admin catalog grouped by catalog group. Implied keys are shown checked
// and explained instead of being stored twice; keys that exist only on all
// nodes (D4: users, roles, eggs, settings, …) cannot be picked for a
// node-restricted role. The panel applies the grant rule and dominance (D5,
// D25, D52); its 403/409/422 answers are shown here.
import { type Permission, permissions } from "@halvo/permissions";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { ChevronRightIcon, InfoIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { SaveRow } from "@/components/layout/settings-layout";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SectionCard } from "@/features/account/account-ui";
import { Disclosure } from "@/features/admin/admin-ui";
import {
  checkRoleDraft,
  impliedBy,
  needsDominanceHint,
  nodeIndependent,
  ROLE_LIMITS,
  type RoleDraft,
  type RoleDraftProblem,
  rolePermissionGroups,
  storedPermissions,
} from "@/features/admin-roles/role-model";
import { checkboxClass, textareaClass } from "@/features/eggs/form-fields";
import { nodeListQueryOptions } from "@/features/nodes/node-queries";
import { permissionDescription } from "@/features/subusers/permission-matrix";
import { useSaveRowInView } from "@/lib/action-focus";
import { ApiError } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

export function useAdminGroupLabel() {
  const { t } = useLingui();
  return (group: string): string => {
    switch (group) {
      case "servers":
        return t`Servers`;
      case "nodes":
        return t`Nodes`;
      case "backups":
        return t`Backups`;
      case "users":
        return t`Users`;
      case "roles":
        return t`Roles`;
      case "eggs":
        return t`Eggs`;
      case "backup_targets":
        return t`Backup targets`;
      case "database_hosts":
        return t`Database hosts`;
      case "webhooks":
        return t`Webhooks`;
      case "api_keys":
        return t`Application API keys`;
      case "settings":
        return t`Settings`;
      case "health":
        return t`Health`;
      case "logs":
        return t`Panel logs`;
      case "audit":
        return t`Audit log`;
      case "activity":
        return t`Activity`;
      case "mounts":
        return t`Mounts`;
      case "updates":
        return t`Updates`;
      default:
        return group;
    }
  };
}

type FieldKey = "name" | "description" | "permissions" | "nodes";

function useProblemText() {
  const { t } = useLingui();
  return (problem: RoleDraftProblem): string => {
    switch (problem.field) {
      case "name":
        if (problem.kind === "empty") return t`Enter a name.`;
        if (problem.kind === "length") return t`Use at most ${ROLE_LIMITS.name} characters.`;
        return t`The name cannot contain control characters.`;
      case "description":
        if (problem.kind === "length") return t`Use at most ${ROLE_LIMITS.description} characters.`;
        return t`The description cannot contain control characters.`;
      case "permissions":
        if (problem.kind === "empty") return t`Choose at least one permission.`;
        return t`A role can hold at most ${ROLE_LIMITS.permissions} permissions.`;
      case "nodes":
        if (problem.kind === "empty") return t`Choose at least one node, or all nodes.`;
        if (problem.kind === "count")
          return t`A role can cover at most ${ROLE_LIMITS.nodes} nodes.`;
        return t`Some chosen permissions exist only on all nodes. Remove them or choose all nodes.`;
    }
  };
}

/** The field of a 422 pointer (`/name`, `/permissions/3`, `/nodes/node_ids/0`, …). */
function pointerField(pointer: string): FieldKey | undefined {
  const head = pointer.split("/")[1];
  return head === "name" || head === "description" || head === "permissions" || head === "nodes"
    ? head
    : undefined;
}

/** The same text for the same role, whatever order its keys were chosen in. */
function draftKey(draft: RoleDraft): string {
  return JSON.stringify([
    draft.name.trim(),
    draft.description,
    [...draft.selected].sort(),
    draft.allNodes || [...draft.nodeIds].sort(),
  ]);
}

export function RoleEditor({
  initial,
  submitLabel,
  pendingLabel,
  holders,
  status,
  onSubmit,
  onCancel,
}: {
  initial: RoleDraft;
  submitLabel: string;
  pendingLabel: string;
  /** Users holding the role (an edit ends their sessions, D6). */
  holders?: number;
  /** What became of the last save, beside the button that sent it. */
  status?: string;
  /** Throws an ApiError to show the panel's answer. */
  onSubmit: (draft: RoleDraft) => Promise<void>;
  onCancel: () => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const groupLabel = useAdminGroupLabel();
  const problemText = useProblemText();
  const [draft, setDraft] = useState<RoleDraft>(initial);
  const [errors, setErrors] = useState<ReadonlyMap<FieldKey, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const dirty = draftKey(draft) !== draftKey(initial);
  // What ends the holders' sessions (D6): other permissions or nodes, not the name.
  const signsOut =
    holders !== undefined &&
    holders > 0 &&
    draftKey({ ...draft, name: initial.name, description: initial.description }) !==
      draftKey(initial);
  useSaveRowInView(dirty);
  useUnsavedChangesGuard(dirty && !pending);
  // Areas the user opened; areas whose chosen keys block saving open by themselves.
  const [openGroups, setOpenGroups] = useState<ReadonlySet<string>>(() => new Set());
  const focusAfterErrors = useRef(false);

  const nodes = useInfiniteQuery(nodeListQueryOptions);
  // The picker lists every node (D24: at most 256 per role); pages load one after another.
  useEffect(() => {
    if (nodes.hasNextPage && !nodes.isFetchingNextPage && !nodes.isError) {
      void nodes.fetchNextPage();
    }
  }, [nodes]);
  const nodeList = nodes.data?.pages.flatMap((page) => page.data) ?? [];

  useEffect(() => {
    if (!focusAfterErrors.current || errors.size === 0) return;
    focusAfterErrors.current = false;
    const order: FieldKey[] = ["name", "description", "nodes", "permissions"];
    const first = order.find((key) => errors.has(key));
    if (first !== undefined) document.getElementById(`${id}-${first}-focus`)?.focus();
  }, [errors, id]);

  const implied = impliedBy(draft.selected);
  const independentChosen = nodeIndependent(draft.selected);
  const stored = storedPermissions(draft.selected);
  const independentText = independentChosen
    .map((key) => permissionDescription(key, i18n.locale).replace(/\.$/, ""))
    .join(", ");
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  function update(next: Partial<RoleDraft>) {
    setDraft((current) => ({ ...current, ...next }));
    setFormError(undefined);
    if (errors.size > 0) setErrors(new Map());
  }

  function toggle(key: Permission, on: boolean) {
    const selected = new Set(draft.selected);
    if (on) selected.add(key);
    else selected.delete(key);
    update({ selected });
  }

  function toggleNode(nodeId: string, on: boolean) {
    const nodeIds = new Set(draft.nodeIds);
    if (on) nodeIds.add(nodeId);
    else nodeIds.delete(nodeId);
    update({ nodeIds });
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    const problems = checkRoleDraft(draft);
    if (problems.length > 0) {
      const found = new Map<FieldKey, string>();
      for (const problem of problems) {
        if (!found.has(problem.field)) found.set(problem.field, problemText(problem));
      }
      focusAfterErrors.current = true;
      setErrors(found);
      setFormError(t`Check the marked fields.`);
      // Open the areas whose chosen keys block a node-restricted role.
      if (found.has("nodes") && independentChosen.length > 0) {
        const blocked = rolePermissionGroups()
          .filter(({ keys }) => keys.some((key) => independentChosen.includes(key)))
          .map(({ group }) => group);
        setOpenGroups((current) => new Set([...current, ...blocked]));
      }
      return;
    }
    setPending(true);
    setFormError(undefined);
    setErrors(new Map());
    try {
      await onSubmit(draft);
    } catch (error) {
      const found = new Map<FieldKey, string>();
      if (error instanceof ApiError) {
        for (const fieldError of error.fieldErrors) {
          const field = pointerField(fieldError.pointer);
          if (field !== undefined && !found.has(field)) {
            found.set(field, problemMessage(i18n, fieldError.code));
          }
        }
        if (error.code === "conflict") found.set("name", t`A role with this name already exists.`);
      }
      if (found.size > 0) {
        focusAfterErrors.current = true;
        setErrors(found);
      }
      setFormError(
        error instanceof ApiError && error.code === "conflict"
          ? t`The role was not saved.`
          : error instanceof ApiError && error.code === "target_not_dominated"
            ? // D52: the refused party is the role's holders, not one user.
              t`A holder of this role has rights that you do not hold. Only an admin with at least the rights of every holder can change this role.`
            : failureText(
                i18n,
                error,
                t`The role could not be saved. Check your connection and try again.`,
              ),
      );
    } finally {
      setPending(false);
    }
  }

  const errorOf = (key: FieldKey) => errors.get(key);
  const errorNode = (key: FieldKey): ReactNode =>
    errorOf(key) === undefined ? null : (
      <p id={`${id}-${key}-error`} className="text-sm break-words text-destructive">
        {errorOf(key)}
      </p>
    );

  function renderKey(key: Permission) {
    const restricted = !draft.allNodes && !permissions[key].nodeScoped;
    const impliedSources = implied.get(key);
    const isImplied = impliedSources !== undefined && !draft.selected.has(key);
    const checked = draft.selected.has(key) || impliedSources !== undefined;
    const disabled = isImplied || (restricted && !draft.selected.has(key));
    const noteId = `${id}-${key}-note`;
    const sources = (impliedSources ?? [])
      .map((source) => permissionDescription(source, i18n.locale).replace(/\.$/, ""))
      .join(", ");
    return (
      <div key={key} className="flex min-w-0 flex-col gap-0.5" data-permission={key}>
        <label
          className="flex min-h-6 w-fit max-w-full cursor-pointer items-start gap-2 text-sm leading-snug break-words aria-disabled:cursor-not-allowed"
          aria-disabled={disabled || undefined}
        >
          <input
            type="checkbox"
            className={`${checkboxClass} mt-0.5`}
            checked={checked}
            aria-disabled={disabled || undefined}
            aria-describedby={isImplied || restricted ? noteId : undefined}
            onChange={(event) => {
              if (isImplied) return;
              if (restricted && event.currentTarget.checked) return;
              toggle(key, event.currentTarget.checked);
            }}
          />
          <span className="min-w-0" title={key}>
            {permissionDescription(key, i18n.locale)}
          </span>
        </label>
        {isImplied ? (
          <p id={noteId} className="ml-6 text-xs break-words text-muted-foreground">
            {t`Included in: ${sources}`}
          </p>
        ) : restricted ? (
          <p id={noteId} className="ml-6 text-xs break-words text-muted-foreground">
            {t`Only for roles on all nodes.`}
          </p>
        ) : null}
      </div>
    );
  }

  return (
    <form
      noValidate
      onSubmit={(event) => void submit(event)}
      className="flex min-w-0 flex-col gap-5"
    >
      {/* TASK-0312 (density rules 3 and 5): from 1280 px the role and its
          nodes sit side by side above the permission matrix, which takes the
          full width with its areas as collapsible groups in two columns. */}
      <div className="card-row grid min-w-0 gap-5 xl:grid-cols-2">
        <SectionCard title={t`Role`}>
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${id}-name-focus`}>{t`Name`}</Label>
            <Input
              id={`${id}-name-focus`}
              className="h-10"
              autoComplete="off"
              value={draft.name}
              maxLength={ROLE_LIMITS.name * 2}
              aria-invalid={errorOf("name") !== undefined}
              aria-describedby={errorOf("name") !== undefined ? `${id}-name-error` : undefined}
              onChange={(event) => update({ name: event.currentTarget.value })}
            />
            {errorNode("name")}
          </div>
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${id}-description-focus`}>{t`Description (optional)`}</Label>
            <textarea
              id={`${id}-description-focus`}
              className={textareaClass}
              value={draft.description}
              aria-invalid={errorOf("description") !== undefined}
              aria-describedby={
                errorOf("description") !== undefined ? `${id}-description-error` : undefined
              }
              onChange={(event) => update({ description: event.currentTarget.value })}
            />
            {errorNode("description")}
          </div>
        </SectionCard>

        <SectionCard
          title={t`Nodes`}
          description={
            <Trans>
              A role limited to nodes grants its permissions only on those nodes and their servers,
              backups and databases.
            </Trans>
          }
        >
          <fieldset
            className="flex min-w-0 flex-col gap-3"
            aria-describedby={errorOf("nodes") !== undefined ? `${id}-nodes-error` : undefined}
          >
            <legend className="sr-only">{t`Nodes of the role`}</legend>
            <label className="flex min-h-6 w-fit cursor-pointer items-center gap-2 text-sm">
              <input
                id={`${id}-nodes-focus`}
                type="radio"
                name={`${id}-scope`}
                className={checkboxClass}
                checked={draft.allNodes}
                onChange={() => update({ allNodes: true })}
              />
              <Trans>All nodes and everything independent of nodes</Trans>
            </label>
            <label className="flex min-h-6 w-fit cursor-pointer items-center gap-2 text-sm">
              <input
                type="radio"
                name={`${id}-scope`}
                className={checkboxClass}
                checked={!draft.allNodes}
                onChange={() => update({ allNodes: false })}
              />
              <Trans>Only the chosen nodes</Trans>
            </label>
            {!draft.allNodes && (
              <div className="ml-6 flex min-w-0 flex-col gap-2" data-node-picker>
                {nodes.isPending ? (
                  <p role="status" className="text-sm text-muted-foreground">
                    {t`Loading nodes…`}
                  </p>
                ) : nodes.isError ? (
                  <LoadError
                    compact
                    title={t`The nodes could not be loaded.`}
                    error={nodes.error}
                    fallback={t`The nodes could not be loaded.`}
                    onRetry={() => nodes.refetch()}
                  />
                ) : nodeList.length === 0 && draft.nodeIds.size === 0 ? (
                  <p className="text-sm text-muted-foreground">
                    <Trans>There are no nodes yet. Choose all nodes, or add a node first.</Trans>
                  </p>
                ) : (
                  <ul aria-label={t`Nodes`} className="flex min-w-0 flex-col gap-1.5">
                    {nodeList.map((node) => (
                      <li key={node.id} className="min-w-0">
                        <label className="flex min-h-6 cursor-pointer items-start gap-2 text-sm break-words">
                          <input
                            type="checkbox"
                            className={`${checkboxClass} mt-0.5`}
                            checked={draft.nodeIds.has(node.id)}
                            onChange={(event) => toggleNode(node.id, event.currentTarget.checked)}
                          />
                          <span className="min-w-0">{node.name}</span>
                        </label>
                      </li>
                    ))}
                    {[...draft.nodeIds]
                      .filter((nodeId) => !nodeList.some((node) => node.id === nodeId))
                      .map((nodeId) => (
                        <li key={nodeId} className="min-w-0">
                          <label className="flex min-h-6 cursor-pointer items-start gap-2 text-sm break-all">
                            <input
                              type="checkbox"
                              className={`${checkboxClass} mt-0.5`}
                              checked
                              onChange={() => toggleNode(nodeId, false)}
                            />
                            <span className="min-w-0">{t`Node ${nodeId} (not found)`}</span>
                          </label>
                        </li>
                      ))}
                  </ul>
                )}
                <p className="text-sm text-muted-foreground" aria-live="polite">
                  {t`${n(draft.nodeIds.size)} of at most ${n(ROLE_LIMITS.nodes)} nodes chosen.`}
                </p>
              </div>
            )}
            {errorNode("nodes")}
            {!draft.allNodes && independentChosen.length > 0 && (
              <p className="text-sm break-words" data-warning="node-independent">
                <Trans>These chosen permissions exist only on all nodes: {independentText}</Trans>
              </p>
            )}
          </fieldset>
        </SectionCard>
      </div>

      <SectionCard
        title={t`Permissions`}
        description={
          <Trans>
            Managing something includes seeing it. A role never makes anyone a root admin.
          </Trans>
        }
      >
        <p
          className="text-sm text-muted-foreground"
          aria-live="polite"
          data-fact="permission-count"
        >
          {t`${n(stored.length)} of at most ${n(ROLE_LIMITS.permissions)} permissions chosen.`}
        </p>
        {needsDominanceHint(draft.selected) && (
          <p className="flex items-start gap-2 text-sm break-words" data-hint="dominance">
            <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
            <span className="min-w-0">
              <Trans>
                Holders can only change users who hold no right that the holder lacks. Server owners
                and subusers count too: changing them needs the admin server permissions on the
                nodes of their servers. In the same way, a role with holders can only be changed by
                an admin who holds at least the rights of every holder.
              </Trans>
            </span>
          </p>
        )}
        {draft.unknown.length > 0 && (
          <p className="text-sm break-words" data-warning="unknown-permissions">
            <Trans>
              Kept unchanged, not known to this version of the page:{" "}
              <code translate="no" className="font-mono text-xs break-all">
                {draft.unknown.join(", ")}
              </code>
            </Trans>
          </p>
        )}
        <div
          id={`${id}-permissions-focus`}
          tabIndex={-1}
          className="flex min-w-0 flex-col gap-3 outline-none"
          aria-describedby={
            errorOf("permissions") !== undefined ? `${id}-permissions-error` : undefined
          }
        >
          {errorNode("permissions")}
          {/* P-12 (TASK-0298): per area the rights to see and the rights to
              change side by side, so 60-odd boxes read as a matrix; the
              technical keys are a tooltip and the disclosure below.
              TASK-0312: each area is a native disclosure whose summary says
              how many of its permissions the role grants (implied ones count,
              they are granted too); areas whose keys block saving open on submit. */}
          <div className="grid min-w-0 gap-2 xl:grid-cols-2 xl:items-start">
            {rolePermissionGroups().map(({ group, keys }) => {
              const see = keys.filter((key) => permissions[key].action === "read");
              const change = keys.filter((key) => permissions[key].action !== "read");
              const granted = keys.filter(
                (key) => draft.selected.has(key) || implied.has(key),
              ).length;
              return (
                <details
                  key={group}
                  open={openGroups.has(group)}
                  onToggle={(event) => {
                    const open = event.currentTarget.open;
                    setOpenGroups((current) => {
                      if (current.has(group) === open) return current;
                      const next = new Set(current);
                      if (open) next.add(group);
                      else next.delete(group);
                      return next;
                    });
                  }}
                  className="group/area min-w-0 rounded-lg border"
                  data-group={group}
                >
                  <summary className="flex min-h-11 cursor-pointer list-none items-center gap-x-2 rounded-lg px-3 py-2 hover:bg-muted/60 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
                    <ChevronRightIcon
                      aria-hidden="true"
                      className="size-4 shrink-0 text-muted-foreground transition-transform group-open/area:rotate-90 motion-reduce:transition-none"
                    />
                    <span className="min-w-0 flex-1 text-sm font-medium break-words">
                      {groupLabel(group)}
                    </span>
                    {/* At the right edge, so the counts of all groups line up. */}
                    <span
                      className="shrink-0 text-sm text-muted-foreground tabular-nums"
                      data-group-count=""
                    >
                      {t`${n(granted)} of ${n(keys.length)}`}
                    </span>
                  </summary>
                  <fieldset className="grid min-w-0 gap-x-6 gap-y-3 border-t px-3 pt-3 pb-4 sm:grid-cols-2">
                    <legend className="sr-only">{groupLabel(group)}</legend>
                    {[
                      { column: "see" as const, title: t`See`, list: see },
                      { column: "change" as const, title: t`Change`, list: change },
                    ]
                      .filter((entry) => entry.list.length > 0)
                      .map((entry) => (
                        <div
                          key={entry.column}
                          className={cn(
                            "flex min-w-0 flex-col gap-2",
                            entry.column === "change" && see.length === 0 && "sm:col-start-2",
                          )}
                          data-column={entry.column}
                        >
                          <p
                            className="text-xs font-medium text-muted-foreground"
                            aria-hidden="true"
                          >
                            {entry.title}
                          </p>
                          {entry.list.map((key) => renderKey(key))}
                        </div>
                      ))}
                  </fieldset>
                </details>
              );
            })}
          </div>
          {draft.selected.size > 0 && (
            <Disclosure
              className="text-sm"
              data-technical-keys=""
              label={t`Technical keys of the role (${n(stored.length)})`}
            >
              <ul className="mt-2 flex flex-wrap gap-x-4 gap-y-1">
                {stored.map((key) => (
                  <li key={key}>
                    <code translate="no" className="font-mono text-xs break-all">
                      {key}
                    </code>
                  </li>
                ))}
              </ul>
            </Disclosure>
          )}
        </div>
      </SectionCard>

      {holders !== undefined && holders > 0 && (
        <p className="text-sm break-words" data-fact="holders">
          {holders === 1
            ? t`1 user holds this role. Saving a change of permissions or nodes signs them out everywhere. Only an admin who holds at least the rights of every holder can change it.`
            : t`${n(holders)} users hold this role. Saving a change of permissions or nodes signs them out everywhere. Only an admin who holds at least the rights of every holder can change it.`}
        </p>
      )}
      <SaveRow
        dirty={dirty}
        // The row sticks to the screen, the paragraph above it does not.
        {...(signsOut ? { dirtyText: t`Unsaved changes. Saving signs the role's users out.` } : {})}
        status={
          <p role="status" className="text-sm break-words empty:sr-only">
            {status}
          </p>
        }
      >
        {formError !== undefined && (
          <p role="alert" className="w-full text-sm break-words text-destructive">
            {formError}
          </p>
        )}
        <Button
          type="submit"
          // An existing role: saving leads only while there is something to save.
          variant={holders !== undefined && !dirty && !pending ? "outline" : "default"}
          aria-busy={pending}
          aria-disabled={pending || undefined}
        >
          {pending ? pendingLabel : submitLabel}
        </Button>
        <Button type="button" variant="outline" onClick={onCancel}>
          <Trans>Cancel</Trans>
        </Button>
      </SaveRow>
    </form>
  );
}
