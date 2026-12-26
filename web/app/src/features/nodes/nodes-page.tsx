import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { CircleAlertIcon, PlusIcon } from "lucide-react";
import { type ReactNode, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { SearchField } from "@/components/ui/search-field";
import { Skeleton } from "@/components/ui/skeleton";
import { StateLabel } from "@/components/ui/state-mark";
import { FilterBar, filterSearchClass } from "@/features/admin/admin-filters";
import { LoadError, useNumber } from "@/features/admin/admin-ui";
import type { CreatedNode } from "@/features/nodes/create-node-form";
import { useMayEnrollNodes } from "@/features/nodes/node-access";
import { NodeCard, NodeCardSkeleton } from "@/features/nodes/node-card";
import { type EnrollDialogContent, NodeEnrollDialog } from "@/features/nodes/node-enroll-dialog";
import {
  nodeKeys,
  nodeListQueryOptions,
  nodeListQueryOptionsFor,
} from "@/features/nodes/node-queries";
import { parseTags } from "@/features/nodes/node-remainder";
import { NodesRail } from "@/features/nodes/nodes-rail";
import { ApiError, api, isApiError, type Node, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** SPEC-0014 D20: filter the node list by tags (a node must carry every one). */
function TagFilter({
  value,
  onChange,
  empty,
}: {
  value: string[];
  onChange: (tags: string[]) => void;
  /** No node matches: the empty state holds "Reset filters" then. */
  empty: boolean;
}) {
  const { t } = useLingui();
  const [error, setError] = useState<string | undefined>(undefined);

  function search(text: string): boolean {
    const parsed = parseTags(text);
    if (parsed.problem !== undefined) {
      const bad = parsed.bad ?? "";
      setError(
        parsed.problem === "too_many"
          ? t`Filter by at most 16 tags.`
          : t`"${bad}" is not a valid tag. Use 1 to 32 lowercase letters, digits or dashes.`,
      );
      return false;
    }
    setError(undefined);
    onChange(parsed.tags);
    return true;
  }

  return (
    <FilterBar
      label={t`Filter nodes by tags`}
      onReset={
        value.length > 0 && !empty
          ? () => {
              setError(undefined);
              onChange([]);
            }
          : undefined
      }
    >
      <SearchField
        label={t`Show only nodes with all of these tags`}
        value={value.join(", ")}
        error={error}
        hint={<Trans>For example eu-central, nvme</Trans>}
        onSearch={search}
        className={filterSearchClass}
      />
    </FilterBar>
  );
}

/** One framed list with hairlines, for one node as for fifty (density rule 4). */
const nodeListClass = "flex min-w-0 flex-col divide-y overflow-hidden rounded-xl border bg-card";

/** An outage is the first thing to see: offline nodes lead, the rest keeps the panel's order. */
export function offlineFirst(nodes: readonly Node[]): Node[] {
  return [
    ...nodes.filter((node) => node.status === "offline"),
    ...nodes.filter((node) => node.status !== "offline"),
  ];
}

/** At most 16 tags (SPEC-0014 D20), each a non-empty name. */
function parseTagSearch(value: unknown): string[] {
  if (typeof value !== "string") return [];
  return [...new Set(value.split(",").map((tag) => tag.trim()))]
    .filter((tag) => tag !== "")
    .slice(0, 16);
}

/** The nodes list search params; `tags` keeps the tag filter. */
export function validateNodesSearch(search: Record<string, unknown>): {
  tags?: string | undefined;
} {
  const tags = parseTagSearch(search.tags);
  return tags.length > 0 ? { tags: tags.join(",") } : {};
}

/**
 * `/admin/nodes` (TASK-0280): the nodes as one framed list with state, usage
 * and CPU line, a quiet summary above it and, below, the node activity and
 * notes. Adding a node and showing an enrollment command happen in a dialog
 * (AC-02); the command is shown once and dropped when the dialog closes.
 */
export function NodesPage() {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  // The only place an enrollment token is held; replaced or cleared, it is gone.
  const [content, setContent] = useState<EnrollDialogContent | undefined>(undefined);
  const opener = useRef<HTMLElement | null>(null);
  const addButton = useRef<HTMLButtonElement>(null);

  // The panel's 403 hides what needs the same permission (S-01: it decides).
  const mayRead = canPerform(useCurrentUser(), "admin.nodes.read");
  const list = useInfiniteQuery({ ...nodeListQueryOptions, enabled: mayRead });
  const forbidden = !mayRead || (list.isError && isApiError(list.error, "forbidden"));
  const mayEnroll = useMayEnrollNodes();

  function refresh() {
    void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
  }

  function openWith(next: EnrollDialogContent, trigger: HTMLElement) {
    opener.current = trigger;
    setContent(next);
    setOpen(true);
  }

  function created(value: CreatedNode) {
    setContent({ kind: "enroll", ...value });
    refresh();
  }

  function close() {
    setOpen(false);
    refresh();
  }

  return (
    <>
      <PageHeader
        title={t`Nodes`}
        description={<Trans>Machines that run game servers with the Halvo daemon.</Trans>}
        action={
          !forbidden &&
          mayEnroll && (
            <Button
              ref={addButton}
              onClick={(event) => openWith({ kind: "create" }, event.currentTarget)}
            >
              <PlusIcon aria-hidden="true" />
              <Trans>Add a node</Trans>
            </Button>
          )
        }
      />
      {/* The list takes the width; the rail is a row of two cards under it. */}
      <div className="flex min-w-0 flex-col gap-5">
        {mayRead ? (
          <NodeList
            mayEnroll={mayEnroll}
            onAdd={(trigger) => openWith({ kind: "create" }, trigger)}
            onEnrollment={(value, trigger) => openWith({ kind: "enroll", ...value }, trigger)}
          />
        ) : (
          <NoPermission />
        )}
        {!forbidden && <NodesRail />}
      </div>
      <NodeEnrollDialog
        open={open}
        content={content}
        // The empty state's button is gone once a node exists: fall back to the header's.
        returnFocus={() =>
          opener.current?.isConnected === true ? opener.current : addButton.current
        }
        onCreated={created}
        onClose={close}
        onClosed={() => setContent(undefined)}
      />
    </>
  );
}

function NoPermission() {
  return (
    <Alert>
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription>
        <Trans>You do not have permission to manage nodes.</Trans>
      </AlertDescription>
    </Alert>
  );
}

/** The state counts of the loaded nodes as one quiet line under the title. */
function NodeSummary({ nodes, more }: { nodes: readonly Node[]; more: boolean }) {
  const { t } = useLingui();
  const n = useNumber();
  const online = nodes.filter((node) => node.status === "online").length;
  const offline = nodes.filter((node) => node.status === "offline").length;
  const pending = nodes.filter((node) => node.status === "pending_enrollment").length;
  const total = more ? `≥ ${n(nodes.length)}` : n(nodes.length);
  return (
    <dl
      aria-label={t`Node summary`}
      className="flex min-w-0 flex-wrap items-center gap-x-5 gap-y-2 text-sm"
      data-node-summary=""
    >
      <div className="flex items-baseline gap-1.5">
        <dt className="sr-only">{t`Nodes`}</dt>
        <dd className="font-semibold tabular-nums" data-count="total">
          {nodes.length === 1 ? t`1 node` : t`${total} nodes`}
        </dd>
      </div>
      {(
        [
          { key: "online", state: "running", label: t`online`, value: online },
          { key: "offline", state: "error", label: t`offline`, value: offline },
          {
            key: "pending",
            state: "starting",
            label: t`waiting for enrollment`,
            value: pending,
          },
        ] as const
      )
        .filter((row) => row.key === "online" || row.value > 0)
        .map((row) => (
          <div key={row.key} className="flex min-w-0 items-center gap-1.5" data-count={row.key}>
            <dt className="min-w-0">
              <StateLabel
                state={row.state}
                pulse={false}
                className={cn(row.value === 0 && "text-muted-foreground")}
              >
                {row.label}
              </StateLabel>
            </dt>
            <dd className="font-semibold tabular-nums">{n(row.value)}</dd>
          </div>
        ))}
    </dl>
  );
}

function NodeList({
  mayEnroll,
  onAdd,
  onEnrollment,
}: {
  /** Adding a node and enrollment tokens; without it the list is for reading. */
  mayEnroll: boolean;
  onAdd: (trigger: HTMLElement) => void;
  onEnrollment: (value: CreatedNode, trigger: HTMLElement) => void;
}) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  // SPEC-0014 D20: the list can be narrowed to nodes carrying every tag (AND).
  // TASK-0314: the filter lives in the URL (`?tags=a,b`) like every list filter.
  const navigate = useNavigate();
  const search: { tags?: string | undefined } = useSearch({ strict: false });
  const tagFilter = parseTagSearch(search.tags);
  const setTagFilter = (tags: string[]) =>
    void navigate({
      to: ".",
      search: (previous: Record<string, unknown>) => ({
        ...previous,
        tags: tags.length > 0 ? tags.join(",") : undefined,
      }),
      replace: true,
      resetScroll: false,
    });
  const query = useInfiniteQuery(nodeListQueryOptionsFor(tagFilter));
  // The unfiltered list (the same cache entry without a filter) decides
  // whether a tag filter makes sense at all and feeds the summary.
  const everything = useInfiniteQuery(nodeListQueryOptions);
  const allNodes = everything.data?.pages.flatMap((page) => page.data) ?? [];
  const anyTags = allNodes.some((node) => (node.tags?.length ?? 0) > 0);
  const [issuing, setIssuing] = useState<string | undefined>(undefined);
  const [issueError, setIssueError] = useState<string | undefined>(undefined);

  async function issueToken(node: Node, trigger: HTMLElement) {
    setIssuing(node.id);
    setIssueError(undefined);
    try {
      const enrollment = await unwrap(
        api.POST("/api/application/nodes/{node_id}/enrollment-token", {
          params: { path: { node_id: node.id } },
        }),
      );
      onEnrollment({ node, enrollment }, trigger);
    } catch (error) {
      setIssueError(
        error instanceof ApiError && error.code !== undefined
          ? problemMessage(i18n, error.code)
          : t`No new enrollment token could be issued. Try again.`,
      );
    } finally {
      setIssuing(undefined);
    }
  }

  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div aria-busy="true" className={nodeListClass} data-nodes="loading">
        <p role="status" className="sr-only">
          {t`Loading nodes…`}
        </p>
        <NodeCardSkeleton />
        <NodeCardSkeleton />
      </div>
    );
  } else if (query.isError) {
    body = isApiError(query.error, "forbidden") ? (
      <NoPermission />
    ) : (
      <LoadError
        title={<Trans>Nodes could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  } else {
    const nodes = offlineFirst(query.data.pages.flatMap((page) => page.data));
    body =
      nodes.length === 0 && tagFilter.length > 0 ? (
        // SPEC-0014 D20: an empty filter result is not "no nodes yet".
        <EmptyState
          data-tag-filter-empty=""
          vignette="search"
          titleAs="h3"
          title={<Trans>No node carries all of these tags.</Trans>}
          description={<Trans>Check the tags or reset the filters.</Trans>}
          action={
            <Button variant="outline" onClick={() => setTagFilter([])}>
              <Trans>Reset filters</Trans>
            </Button>
          }
        />
      ) : nodes.length === 0 ? (
        <EmptyState
          titleAs="h3"
          vignette="nodes"
          title={<Trans>No nodes yet</Trans>}
          description={
            <Trans>
              Servers run on nodes. Add a node, then run the shown command on that machine.
            </Trans>
          }
          action={
            mayEnroll && (
              <Button onClick={(event) => onAdd(event.currentTarget)}>
                <PlusIcon aria-hidden="true" />
                <Trans>Add a node</Trans>
              </Button>
            )
          }
        />
      ) : (
        <ul aria-labelledby={headingId} data-node-cards="" className={nodeListClass}>
          {nodes.map((node) => (
            <li key={node.id} className="min-w-0">
              <NodeCard
                node={node}
                issuing={issuing !== undefined}
                onNewToken={
                  mayEnroll ? (target, trigger) => void issueToken(target, trigger) : undefined
                }
              />
            </li>
          ))}
        </ul>
      );
  }

  return (
    <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-5">
      <h2 id={headingId} className="sr-only">
        <Trans>All nodes</Trans>
      </h2>
      {everything.isSuccess && allNodes.length > 0 ? (
        <NodeSummary nodes={allNodes} more={everything.hasNextPage} />
      ) : everything.isPending ? (
        <Skeleton className="h-5 w-48" />
      ) : null}
      {issueError !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{issueError}</AlertDescription>
        </Alert>
      )}
      {(anyTags || tagFilter.length > 0) && (
        <TagFilter
          value={tagFilter}
          onChange={setTagFilter}
          empty={query.data?.pages.every((page) => page.data.length === 0) ?? false}
        />
      )}
      {body}
      {query.hasNextPage && (
        <div>
          <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
            <Trans>Load more nodes</Trans>
          </LoadMoreButton>
        </div>
      )}
    </section>
  );
}
