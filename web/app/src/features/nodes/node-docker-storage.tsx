// TASK-0596 (F2-AO-08): what Docker uses on the node, and the removal of images
// no container uses. Both are runs the node carries out: the request returns at
// once, the page asks for the result and stays usable. The confirmation says
// what goes and what stays, can count it first (a dry run that removes nothing),
// and the space that was freed stands in the card afterwards. The sizes of the
// images are added up, although images share layers: every such sum is an "up to".
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Disclosure, Mono } from "@/features/admin/admin-ui";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { useMayManageNode } from "@/features/nodes/node-access";
import {
  type DiskUsageRun,
  diskUsageQuery,
  type ImagePruneRun,
  imagePruneQuery,
  type Unavailable,
  unavailableReason,
  useLastKnown,
} from "@/features/nodes/node-ops-queries";
import { requestFailure, runFailure, UnavailableNote } from "@/features/nodes/node-ops-ui";
import { formatNumber } from "@/features/resources/resource-model";
import { api, isApiError, type Node, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { formatBytes, formatDateTime } from "@/lib/format";

export function NodeDockerStorage({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const mayManage = useMayManageNode(node.id);
  const usage = useQuery(diskUsageQuery(node.id));
  const prune = useQuery(imagePruneQuery(node.id));
  const pruneButton = useRef<HTMLButtonElement>(null);
  const offlineId = useId();
  const [confirming, setConfirming] = useState(false);
  const [starting, setStarting] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  /** A node with an older daemon has no run to read; only a start tells. */
  const [refused, setRefused] = useState<Unavailable | undefined>(undefined);

  const missing = unavailableReason(usage.error);
  const measuring = usage.data?.state === "pending";
  // A dry run removes nothing, only its dialog shows it. For the panel it is the
  // latest run all the same, so the page keeps the result of the last removal.
  const latestRemoval = prune.data?.dry_run === false ? prune.data : null;
  const finishedRemoval = useLastKnown(latestRemoval?.state === "pending" ? null : latestRemoval);
  const removal = latestRemoval ?? finishedRemoval;
  const removing = removal?.state === "pending";
  const offline = node.status !== "online";
  const offered = mayManage && missing === undefined && usage.data !== undefined;

  async function measure() {
    if (starting || measuring || offline) return;
    setStarting(true);
    setFailure(undefined);
    setRefused(undefined);
    await attempt(
      async () => {
        const run = await unwrap(
          api.POST("/api/application/nodes/{node_id}/docker/disk-usage", {
            params: { path: { node_id: node.id } },
          }),
        );
        const { queryKey } = diskUsageQuery(node.id);
        await queryClient.cancelQueries({ queryKey });
        queryClient.setQueryData(queryKey, run);
      },
      {
        onError: (error) => {
          const reason = unavailableReason(error);
          setRefused(reason);
          if (reason === undefined) {
            setFailure(requestFailure(i18n, error, t`The measurement could not be started.`));
          }
        },
        onSettled: () => setStarting(false),
      },
    );
  }

  return (
    <PreviewSection title={t`Docker storage`}>
      <div className="flex min-w-0 flex-col gap-4" data-docker-storage="">
        {usage.isPending ? (
          <div aria-busy="true" className="flex flex-col gap-2">
            <p role="status" className="sr-only">
              {t`Loading the Docker storage…`}
            </p>
            <Skeleton className="h-5 w-full" />
            <Skeleton className="h-5 w-full" />
            <Skeleton className="h-5 w-2/3" />
          </div>
        ) : missing !== undefined ? (
          <UnavailableNote reason={missing} />
        ) : usage.data === undefined ? (
          <LoadError
            compact
            title={t`The Docker storage could not be loaded.`}
            error={usage.error}
            onRetry={() => usage.refetch()}
          />
        ) : (
          <Measurement run={usage.data} mayManage={mayManage} removal={removal} />
        )}
        {/* Mounted from the start, so a change is announced. */}
        <div role="status" className="flex min-w-0 flex-col gap-1 text-sm empty:sr-only">
          {measuring && <p>{t`The node is measuring. You can keep using this page.`}</p>}
          {removing && <p>{t`The node is removing images. You can keep using this page.`}</p>}
          {removal?.state === "succeeded" && removal.result !== null && (
            <Freed result={removal.result} at={removal.finished_at} />
          )}
          {refused !== undefined && <UnavailableNote reason={refused} />}
        </div>
        {removal?.state === "succeeded" && removal.result !== null && (
          <ImageNames result={removal.result} label={t`Removed images`} />
        )}
        {removal?.state === "failed" && (
          <p role="alert" className="text-sm break-words text-destructive">
            <Trans>Removing the images failed.</Trans> {runFailure(i18n, removal.error_type)}{" "}
            <Trans>Some images may be gone already; the log of the daemon names them.</Trans>
            {measuredBefore(usage.data, removal) && (
              <>
                {" "}
                <Trans>Measure again to see what Docker uses now.</Trans>
              </>
            )}
          </p>
        )}
        {failure !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}
          </p>
        )}
        {offered && (
          <div className="flex min-w-0 flex-col gap-2">
            <div className="flex flex-wrap gap-2">
              <Button
                type="button"
                variant="outline"
                aria-busy={starting || measuring}
                aria-disabled={starting || measuring || offline}
                aria-describedby={offline ? offlineId : undefined}
                onClick={() => void measure()}
              >
                {usage.data === null ? <Trans>Measure</Trans> : <Trans>Measure again</Trans>}
              </Button>
              <Button
                ref={pruneButton}
                type="button"
                variant="destructive"
                aria-busy={removing}
                aria-disabled={removing || offline}
                aria-describedby={offline ? offlineId : undefined}
                onClick={() => {
                  if (!removing && !offline) setConfirming(true);
                }}
              >
                <Trans>Remove unused images</Trans>
              </Button>
            </div>
            {offline && (
              <p id={offlineId} className="text-sm text-muted-foreground">
                <Trans>The node has to be online for this.</Trans>
              </p>
            )}
          </div>
        )}
      </div>
      <PruneDialog
        node={node}
        open={confirming}
        onOpenChange={setConfirming}
        finalFocus={pruneButton}
        latest={prune.data ?? null}
        onRefused={setRefused}
      />
    </PreviewSection>
  );
}

/** Whether a removal ended after the measurement, whose values are then out of date. */
function measuredBefore(
  run: DiskUsageRun | null | undefined,
  removal: ImagePruneRun | null,
): boolean {
  const measured = run?.result?.measured_at;
  const ended = removal?.finished_at;
  if (measured === undefined || ended === undefined || ended === null) return false;
  return Date.parse(ended) > Date.parse(measured);
}

/** The last measurement: its values, or why there are none. */
function Measurement({
  run,
  mayManage,
  removal,
}: {
  run: DiskUsageRun | null;
  mayManage: boolean;
  removal: ImagePruneRun | null;
}) {
  const { t, i18n } = useLingui();
  if (run === null) {
    return (
      <p className="text-sm text-muted-foreground" data-docker-usage="never">
        {mayManage
          ? t`Not measured yet. A measurement can take up to a minute on a node with many images.`
          : t`Not measured yet.`}
      </p>
    );
  }
  if (run.state === "failed") {
    return (
      <p role="alert" className="text-sm break-words text-destructive">
        <Trans>The last measurement failed.</Trans> {runFailure(i18n, run.error_type)}
      </p>
    );
  }
  const { result } = run;
  if (result === null) return null;
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  const count = (value: number) => formatNumber(value, i18n.locale);
  return (
    <div className="flex min-w-0 flex-col gap-2" data-docker-usage="measured">
      <Facts>
        <Fact label={t`Images`}>
          {bytes(result.images_bytes)}
          <span className="block font-normal text-muted-foreground">
            {t`${count(result.images_active)} of ${count(result.images_total)} in use`}
          </span>
        </Fact>
        <Fact label={t`Containers`}>
          {bytes(result.containers_bytes)}
          <span className="block font-normal text-muted-foreground">
            {t`Without the server files`}
          </span>
        </Fact>
        <Fact label={t`Build cache`}>{bytes(result.build_cache_bytes)}</Fact>
      </Facts>
      <p className="text-[13px] text-muted-foreground tabular-nums">
        {measuredBefore(run, removal)
          ? removal?.state === "failed"
            ? t`Measured ${formatDateTime(result.measured_at, i18n.locale)}, before the removal that failed.`
            : t`Measured ${formatDateTime(result.measured_at, i18n.locale)}, before images were removed.`
          : t`Measured ${formatDateTime(result.measured_at, i18n.locale)}`}
      </p>
    </div>
  );
}

function Freed({ result, at }: { result: Schemas["NodeImagePrune"]; at: string | null }) {
  const { t, i18n } = useLingui();
  const freed = formatBytes(result.reclaimed_bytes, i18n.locale);
  const time = at === null ? "" : formatDateTime(at, i18n.locale);
  return (
    <>
      <p className="font-medium" data-docker-freed="">
        {result.images_removed === 0 ? (
          <Trans>No image was removed: the node found none that it could remove.</Trans>
        ) : (
          <Plural
            value={result.images_removed}
            one={`Up to ${freed} freed, # image removed.`}
            other={`Up to ${freed} freed, # images removed.`}
          />
        )}
      </p>
      {time !== "" && (
        <p className="text-[13px] text-muted-foreground tabular-nums">{t`Finished ${time}`}</p>
      )}
    </>
  );
}

function ImageNames({ result, label }: { result: Schemas["NodeImagePrune"]; label: string }) {
  if (result.images.length === 0) return null;
  return (
    <Disclosure label={label}>
      <ul className="flex min-w-0 flex-col gap-1 py-1 ps-5.5">
        {result.images.map((image) => (
          <li key={image}>
            <Mono>{image}</Mono>
          </li>
        ))}
      </ul>
      {result.images_removed > result.images.length && (
        <p className="ps-5.5 text-[13px] text-muted-foreground">
          <Trans>Only the first {result.images.length} are named.</Trans>
        </p>
      )}
    </Disclosure>
  );
}

function PruneDialog({
  node,
  open,
  onOpenChange,
  finalFocus,
  latest,
  onRefused,
}: {
  node: Node;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  finalFocus: RefObject<HTMLButtonElement | null>;
  latest: ImagePruneRun | null;
  /** The node cannot do it (or again can): the card says so, it is no error. */
  onRefused: (reason: Unavailable | undefined) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  /** The dry run this dialog started; an older one may be out of date. */
  const [previewId, setPreviewId] = useState<string | undefined>(undefined);
  const [asking, setAsking] = useState(false);
  const [previewFailure, setPreviewFailure] = useState<string | undefined>(undefined);
  const [previewRefused, setPreviewRefused] = useState<Unavailable | undefined>(undefined);
  const preview =
    previewId !== undefined && latest?.dry_run === true && latest.created_at === previewId
      ? latest
      : null;
  const counting = asking || preview?.state === "pending";

  function failureOf(error: unknown): string {
    if (isApiError(error, "conflict")) {
      return t`The node is still busy with another run. Wait until it has finished.`;
    }
    return requestFailure(i18n, error, t`The request did not reach the panel. Try again.`);
  }

  async function start(dryRun: boolean): Promise<ImagePruneRun> {
    const run = await unwrap(
      api.POST("/api/application/nodes/{node_id}/docker/image-prune", {
        params: { path: { node_id: node.id } },
        body: { dry_run: dryRun },
      }),
    );
    const { queryKey } = imagePruneQuery(node.id);
    await queryClient.cancelQueries({ queryKey });
    queryClient.setQueryData(queryKey, run);
    return run;
  }

  async function count() {
    if (counting) return;
    setAsking(true);
    setPreviewFailure(undefined);
    setPreviewRefused(undefined);
    await attempt(
      async () => {
        const run = await start(true);
        setPreviewId(run.created_at);
      },
      {
        onError: (error) => {
          const reason = unavailableReason(error);
          setPreviewRefused(reason);
          if (reason === undefined) setPreviewFailure(failureOf(error));
        },
        onSettled: () => setAsking(false),
      },
    );
  }

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(next) => {
        onOpenChange(next);
        if (!next) {
          setPreviewId(undefined);
          setPreviewFailure(undefined);
          setPreviewRefused(undefined);
        }
      }}
      finalFocus={finalFocus}
      size="md"
      title={t`Remove unused images from ${node.name}?`}
      description={
        <Trans>
          If a server needs one of them later, the node downloads it again; that start takes longer.
        </Trans>
      }
      confirmLabel={t`Remove images`}
      destructive
      pendingLabel={t`Starting…`}
      confirmDisabled={counting}
      onConfirm={() =>
        attempt(
          async () => {
            await start(false);
            onRefused(undefined);
            return undefined;
          },
          {
            onError: (error) => {
              const reason = unavailableReason(error);
              if (reason === undefined) return failureOf(error);
              onRefused(reason);
              return undefined;
            },
          },
        )
      }
    >
      <div className="flex min-w-0 flex-col gap-4 text-sm">
        <Consequences />
        <div className="flex min-w-0 flex-col items-start gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            aria-busy={counting}
            aria-disabled={counting}
            onClick={() => void count()}
          >
            <Trans>Show what would be removed</Trans>
          </Button>
          <div role="status" className="min-w-0 break-words empty:sr-only">
            {counting && t`The node is counting; nothing is removed.`}
            {previewRefused !== undefined && <UnavailableNote reason={previewRefused} />}
            {preview?.state === "succeeded" && preview.result !== null && (
              <WouldFree result={preview.result} />
            )}
          </div>
          {preview?.state === "succeeded" && preview.result !== null && (
            <ImageNames result={preview.result} label={t`Images that would be removed`} />
          )}
          {(previewFailure !== undefined || preview?.state === "failed") && (
            <p role="alert" className="break-words text-destructive">
              {previewFailure ?? runFailure(i18n, preview?.error_type ?? null)}
            </p>
          )}
        </div>
      </div>
    </ConfirmDialog>
  );
}

function Consequences() {
  const { t } = useLingui();
  return (
    <dl className="grid min-w-0 gap-x-6 gap-y-3 sm:grid-cols-2">
      <div className="min-w-0">
        <dt className="font-medium">{t`Is removed`}</dt>
        <dd className="mt-1 text-pretty break-words text-muted-foreground">
          <Trans>
            Images from the allowed prefixes that no server and no container on this node uses.
            Images pulled by hand are removed too when their name starts with an allowed prefix and
            no container uses them.
          </Trans>
        </dd>
      </div>
      <div className="min-w-0">
        <dt className="font-medium">{t`Stays`}</dt>
        <dd className="mt-1 text-pretty break-words text-muted-foreground">
          <Trans>
            All other images, for example those of other software, and every image in use. An unused
            image stays too when it has several names, when its use is unclear or when Docker
            refuses. Also all containers, volumes, the build cache and every server file.
          </Trans>
        </dd>
      </div>
    </dl>
  );
}

function WouldFree({ result }: { result: Schemas["NodeImagePrune"] }) {
  const { i18n } = useLingui();
  const size = formatBytes(result.reclaimed_bytes, i18n.locale);
  if (result.images_removed === 0) {
    return <Trans>The node found no image that it could remove.</Trans>;
  }
  return (
    <Plural
      value={result.images_removed}
      one={`# image would be removed, up to ${size}.`}
      other={`# images would be removed, up to ${size}.`}
    />
  );
}
