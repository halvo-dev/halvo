// SPEC-0014 D20, D22 (TASK-0137, P-INFRA-03): a node's tags, as a list on the
// node list and as the form in the node's settings.

import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { TagIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { Input } from "@/components/ui/input";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { nodeKeys } from "@/features/nodes/node-queries";
import { FieldRow, SaveFooter, settingsFormClass } from "@/features/nodes/node-settings-ui";
import { api, type Node, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** D20: a tag is lowercase `[a-z0-9-]{1,32}`, at most 16 per node. */
export const TAG_PATTERN = /^[a-z0-9-]{1,32}$/;
export const MAX_TAGS = 16;

export type TagProblem = "invalid" | "too_many";

/** Splits a tag list typed with commas or spaces; duplicates collapse. */
export function parseTags(value: string): { tags: string[]; problem?: TagProblem; bad?: string } {
  const tags: string[] = [];
  for (const part of value.split(/[\s,]+/u)) {
    if (part === "") continue;
    if (!TAG_PATTERN.test(part)) return { tags, problem: "invalid", bad: part };
    if (!tags.includes(part)) tags.push(part);
  }
  if (tags.length > MAX_TAGS) return { tags, problem: "too_many" };
  return { tags };
}

export function TagList({ tags }: { tags: readonly string[] }) {
  const { t } = useLingui();
  if (tags.length === 0) return <span className="text-sm text-muted-foreground">{t`No tags`}</span>;
  return (
    <ul className="flex flex-wrap gap-1.5" aria-label={t`Tags`}>
      {tags.map((tag) => (
        <li
          key={tag}
          className="inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-xs break-all"
        >
          <TagIcon aria-hidden="true" className="size-3 shrink-0" />
          {tag}
        </li>
      ))}
    </ul>
  );
}

export function NodeTagsForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const current = node.tags ?? [];
  const [value, setValue] = useState(current.join(", "));
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const editable = canPerform(user, "admin.nodes.manage", { nodeId: node.id });
  useNodeDraft(value !== current.join(", ") && !pending);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setFormError(undefined);
    const parsed = parseTags(value);
    if (parsed.problem !== undefined) {
      const bad = parsed.bad ?? "";
      setFieldError(
        parsed.problem === "too_many"
          ? t`A node can have at most 16 tags.`
          : t`"${bad}" is not a valid tag. Use 1 to 32 lowercase letters, digits or dashes.`,
      );
      inputRef.current?.focus();
      return;
    }
    setFieldError(undefined);
    const sorted = parsed.tags.toSorted();
    if (sorted.join(",") === current.toSorted().join(",")) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      const updated = await unwrap(
        api.PATCH("/api/application/nodes/{node_id}", {
          params: { path: { node_id: node.id } },
          body: {
            disk_overallocation_percent: null,
            memory_overallocation_percent: null,
            reserved_shared_cores: null,
            memory_reserve_mib: null,
            tags: sorted,
          },
        }),
      );
      queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
      void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
      setValue((updated.tags ?? sorted).join(", "));
      setStatus(t`Tags saved.`);
    } catch (error) {
      setFormError(failureText(i18n, error, t`The tags could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <form
      className={settingsFormClass}
      onSubmit={(event) => void submit(event)}
      noValidate
      data-node-tags=""
    >
      <FieldRow
        fieldId={`${id}-tags`}
        label={editable ? t`Tags (separated by commas)` : t`Tags`}
        hint={
          <Trans>
            Lowercase letters, digits and dashes, up to 32 characters each, at most 16 tags. Leave
            it empty to remove all tags.
          </Trans>
        }
        error={fieldError}
      >
        {editable && (
          <Input
            ref={inputRef}
            id={`${id}-tags`}
            value={value}
            onChange={(event) => setValue(event.currentTarget.value)}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            className="h-10 font-mono"
            aria-invalid={fieldError !== undefined}
            aria-describedby={
              fieldError !== undefined ? `${id}-tags-hint ${id}-tags-error` : `${id}-tags-hint`
            }
          />
        )}
        <TagList tags={current} />
      </FieldRow>
      {editable && (
        <SaveFooter
          label={<Trans>Save tags</Trans>}
          pending={pending}
          error={formError}
          note={
            <Trans>
              Tags group nodes, for example by location or hardware. New servers can be placed on a
              node that carries all the tags you choose.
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

/** The node samples refresh every 10 s, as often as the daemon reports (D57). */
export const NODE_STATS_POLL_MS = 10_000;
