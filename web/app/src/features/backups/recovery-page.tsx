// `/admin/backups/recovery` (SPEC-0006 AC-29, D9–D12, D88, D99, ADR-0023): the
// instance recovery words. Shows whether they are set up, the fingerprint,
// repositories without a recovery key, and a running rotation with both
// fingerprints and, per repository, which words open it right now. The words
// themselves are never sent over HTTP; setup and rotation run on the CLI.

import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { KeyRoundIcon, ShieldCheckIcon, TriangleAlertIcon } from "lucide-react";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { TableFrame } from "@/components/ui/table";
import { AdminBackupsFrame } from "@/features/backups/admin-backups-nav";
import { backupKeys, type RecoveryStatus } from "@/features/backups/backup-model";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { Pill } from "@/features/resources/resource-ui";
import type { Schemas } from "@/lib/api";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const RECOVERY_POLL_MS = 5_000;

export function RecoveryPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  return (
    <AdminBackupsFrame
      title={t`Recovery words`}
      description={
        <Trans>24 words that open every backup repository without the panel database.</Trans>
      }
      allowed={canPerform(user, "admin.backups.read")}
      noPermission={t`You do not have permission to see the recovery status.`}
    >
      <RecoveryStatusView />
    </AdminBackupsFrame>
  );
}

function RecoveryStatusView() {
  const { t, i18n } = useLingui();
  const query = useInfiniteQuery({
    // Its own key: the server page reads the first page alone with useQuery.
    queryKey: [...backupKeys.recovery(), "pages"],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/recovery", {
          params: {
            query: pageParam !== undefined ? { cursor: pageParam, limit: 100 } : { limit: 100 },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.rotation?.next_cursor ?? undefined,
    retry: false,
    refetchInterval: (current) =>
      current.state.data?.pages[0]?.rotation?.state === "running" ? RECOVERY_POLL_MS : false,
  });

  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading the recovery status…`}
        </p>
        <Skeleton className="h-32 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The recovery status could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const first = query.data.pages[0];
  if (first === undefined) return null;
  // Every page repeats the global status (D99); only the repository rows differ.
  const status: RecoveryStatus = first;
  const repositories = query.data.pages.flatMap((page) => page.rotation?.repositories ?? []);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  return (
    <div className="flex flex-col gap-6">
      {!status.configured ? (
        <Alert data-notice="recovery-not-configured">
          <TriangleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>No recovery words are set up</Trans>
          </AlertTitle>
          <AlertDescription className="flex flex-col gap-2">
            <span>
              <Trans>
                Backups work, but if the panel database is lost they cannot be opened. Run this on
                the panel host and write the 24 words down on paper:
              </Trans>
            </span>
            <code translate="no" className="w-fit rounded bg-muted px-2 py-1 font-mono text-xs">
              halvo recovery init
            </code>
          </AlertDescription>
        </Alert>
      ) : (
        <PreviewSection title={t`Status`}>
          <p className="flex items-center gap-2 text-sm">
            <ShieldCheckIcon aria-hidden="true" className="size-5 shrink-0 text-success" />
            <Trans>Recovery words are set up.</Trans>
          </p>
          <Facts>
            <Fact label={t`Fingerprint`}>
              <code translate="no" className="font-mono text-xs break-all">
                {status.fingerprint ?? "–"}
              </code>
            </Fact>
            <Fact label={t`Without recovery key`}>
              <span className="tabular-nums">{n(status.repositories_without_recovery)}</span>
            </Fact>
          </Facts>
          <p className="text-sm text-muted-foreground">
            <Trans>
              Compare the fingerprint with the one printed when the words were created. To replace
              the words, run halvo recovery rotate on the panel host.
            </Trans>
          </p>
        </PreviewSection>
      )}
      {status.repositories_without_recovery > 0 && (
        <Alert data-notice="repositories-without-recovery">
          <KeyRoundIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>
              {n(status.repositories_without_recovery)} repositories have no recovery key yet
            </Trans>
          </AlertTitle>
          <AlertDescription>
            {status.configured ? (
              <Trans>
                They were created before the recovery words. The panel adds the key in the
                background; repositories on a node get it at their next backup.
              </Trans>
            ) : (
              <Trans>
                Set up the recovery words so that these repositories get a recovery key.
              </Trans>
            )}
          </AlertDescription>
        </Alert>
      )}
      {status.rotation !== null && (
        <RotationView
          rotation={status.rotation}
          repositories={repositories}
          hasMore={query.hasNextPage}
          loadingMore={query.isFetchingNextPage}
          onLoadMore={() => void query.fetchNextPage()}
        />
      )}
    </div>
  );
}

function RotationView({
  rotation,
  repositories,
  hasMore,
  loadingMore,
  onLoadMore,
}: {
  rotation: Schemas["RecoveryRotation"];
  repositories: Schemas["RecoveryRepositoryRotation"][];
  hasMore: boolean;
  loadingMore: boolean;
  onLoadMore: () => void;
}) {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const stateLabel = (state: Schemas["RecoveryRotation"]["state"]) => {
    switch (state) {
      case "running":
        return t`Running`;
      case "done":
        return t`Done`;
      case "partial":
        return t`Partly done`;
    }
  };
  // §3.2 (TASK-0298): the repository steps in words, with their place in the
  // order, instead of the raw values (`verified`, `done`, …).
  const STEPS = [
    "started",
    "key_added",
    "file_written",
    "verified",
    "old_key_removed",
    "old_file_removed",
    "done",
  ] as const;
  const stepLabel = (state: Schemas["RecoveryRepositoryRotation"]["state"]) => {
    switch (state) {
      case "started":
        return t`Started`;
      case "key_added":
        return t`New key added`;
      case "file_written":
        return t`Key file written`;
      case "verified":
        return t`New key checked`;
      case "old_key_removed":
        return t`Old key removed`;
      case "old_file_removed":
        return t`Old key file removed`;
      case "done":
        return t`Done`;
      case "failed":
        return t`Failed`;
    }
  };
  const opensWith = (words: readonly ("old" | "new")[]) => {
    const old = words.includes("old");
    const next = words.includes("new");
    if (old && next) return t`Old and new words`;
    if (next) return t`New words only`;
    if (old) return t`Old words only`;
    return t`None yet`;
  };
  return (
    <PreviewSection title={t`Rotation of the recovery words`}>
      <span className="flex flex-wrap gap-1.5">
        <Pill
          tone={rotation.state === "done" ? "good" : rotation.state === "partial" ? "bad" : "busy"}
          data-rotation={rotation.state}
        >
          {stateLabel(rotation.state)}
        </Pill>
      </span>
      {rotation.state !== "done" && (
        <Alert data-notice="keep-old-words">
          <TriangleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>
              Keep the old words until the rotation is done: until then some repositories open only
              with the old words and some only with the new ones.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      <Facts>
        <Fact label={t`Old fingerprint`}>
          <code translate="no" className="font-mono text-xs break-all">
            {rotation.old_fingerprint}
          </code>
        </Fact>
        <Fact label={t`New fingerprint`}>
          <code translate="no" className="font-mono text-xs break-all">
            {rotation.new_fingerprint}
          </code>
        </Fact>
        <Fact label={t`Done`}>
          <span className="tabular-nums">{n(rotation.done)}</span>
        </Fact>
        <Fact label={t`Failed`}>
          <span className="tabular-nums">{n(rotation.failed)}</span>
        </Fact>
      </Facts>
      {repositories.length > 0 && (
        <TableFrame
          aria-label={t`Repositories of the rotation`}
          className="rounded-none border-0 bg-transparent shadow-none"
        >
          <table className="w-full min-w-0 text-left text-sm">
            <caption className="sr-only">{t`Repositories of the rotation`}</caption>
            <thead>
              <tr className="border-b">
                <th scope="col" className="py-2 pr-3 font-medium">
                  {t`Repository`}
                </th>
                <th scope="col" className="py-2 pr-3 font-medium">
                  {t`Step`}
                </th>
                <th scope="col" className="py-2 font-medium">
                  {t`Opens with`}
                </th>
              </tr>
            </thead>
            <tbody>
              {repositories.map((repository, index) => (
                <tr key={repository.repository_id} className="border-b last:border-0">
                  <td className="py-2 pr-3 align-top">
                    {/* AC-02 (TASK-0298): the ID only as tooltip and in the disclosure below. */}
                    <span title={repository.repository_id} className="tabular-nums">
                      {t`Repository ${n(index + 1)}`}
                    </span>
                  </td>
                  <td className="py-2 pr-3 align-top">
                    {repository.state === "failed" ? (
                      <span className="text-destructive">{stepLabel(repository.state)}</span>
                    ) : (
                      <span className="flex flex-col" data-step={repository.state}>
                        <span>{stepLabel(repository.state)}</span>
                        <span className="text-xs text-muted-foreground tabular-nums">
                          {t`Step ${n(STEPS.indexOf(repository.state) + 1)} of ${n(STEPS.length)}`}
                        </span>
                      </span>
                    )}
                  </td>
                  <td className="py-2 align-top">{opensWith(repository.opens_with)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </TableFrame>
      )}
      {repositories.length > 0 && (
        <details className="text-sm" data-technical-ids="">
          <summary className="cursor-pointer rounded-sm font-medium focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring">
            {t`Repository IDs`}
          </summary>
          <ol className="mt-2 flex list-decimal flex-col gap-1 pl-5">
            {repositories.map((repository) => (
              <li key={repository.repository_id}>
                <code translate="no" className="font-mono text-xs break-all">
                  {repository.repository_id}
                </code>
              </li>
            ))}
          </ol>
        </details>
      )}
      {hasMore && (
        <div>
          <LoadMoreButton pending={loadingMore} onLoad={onLoadMore}>
            <Trans>Load more repositories</Trans>
          </LoadMoreButton>
        </div>
      )}
    </PreviewSection>
  );
}
