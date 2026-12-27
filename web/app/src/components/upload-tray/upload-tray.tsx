// TASK-0444 (wow mockup 08 "Upload-Leiste"): one tray for every upload of the
// tab. On wider screens it floats bottom right over every page, with a thin
// alpenglow line for the whole run and a list that folds into one line; on
// phones it sits in the page flow above the content, so it never covers the
// console's command field or a focused control. The queue itself lives in
// `features/files/upload-store.ts`.
import type { I18n } from "@lingui/core";
import { msg, plural } from "@lingui/core/macro";
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQueries } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  CheckIcon,
  ChevronDownIcon,
  ChevronUpIcon,
  CircleAlertIcon,
  FileIcon,
  FolderIcon,
  XIcon,
} from "lucide-react";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Button, buttonVariants } from "@/components/ui/button";
import { LeaveDialog, type LeaveDialogProps } from "@/components/upload-tray/leave-guard";
import { fileProblemMessage } from "@/features/files/file-messages";
import {
  cancelAllUploads,
  cancelUpload,
  clearFinishedUploads,
  estimateSecondsLeft,
  isUploadActive,
  NO_PERMISSION,
  resolveUploadConflict,
  retryUpload,
  type UploadItem,
} from "@/features/files/upload-store";
import { useUploadSnapshot } from "@/features/files/use-uploads";
import { serverQueryOptions } from "@/features/servers/server-queries";
import { formatBytes, formatWait } from "@/lib/format";
import { cn } from "@/lib/utils";

/** The tray floats (bottom right) from this width; below it sits in the flow. */
const FLOATING_QUERY = "(min-width: 48rem)";
/** The tray's distance from the viewport's bottom edge when it floats, in CSS px. */
const FLOAT_GAP = 24;

const iconButtonClass =
  "text-muted-foreground hover:text-foreground aria-expanded:not-hover:bg-transparent";
/** A text action inside a row ("Retry", "Replace"): the link look, a 24 px target. */
const rowLinkClass =
  "inline-flex min-h-6 items-center rounded-sm text-xs font-semibold text-primary underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring pointer-coarse:min-h-11";

/** Counted items: canceled and skipped files leave the run. */
function counted(items: readonly UploadItem[]): UploadItem[] {
  return items.filter((item) => item.status !== "canceled" && item.status !== "skipped");
}

function percentOf(items: readonly UploadItem[]): number {
  const list = counted(items);
  const size = list.reduce((sum, item) => sum + Math.max(item.size, 1), 0);
  if (size === 0) return 0;
  const loaded = list.reduce(
    (sum, item) => sum + (item.status === "done" ? Math.max(item.size, 1) : item.loaded),
    0,
  );
  return Math.min(100, Math.floor((loaded / size) * 100));
}

interface Target {
  key: string;
  serverId: string;
  dir: string;
  items: UploadItem[];
}

function targetsOf(items: readonly UploadItem[]): Target[] {
  const targets = new Map<string, Target>();
  for (const item of items) {
    const key = `${item.serverId}\u0000${item.dir}`;
    const target = targets.get(key) ?? { key, serverId: item.serverId, dir: item.dir, items: [] };
    target.items.push(item);
    targets.set(key, target);
  }
  return [...targets.values()];
}

/** A folder as the files page shows it: "/" for the root, else "/world". */
function folderLabel(dir: string): string {
  return dir === "." || dir === "" ? "/" : `/${dir}`;
}

function leftText(seconds: number | undefined, i18n: I18n): string | undefined {
  if (seconds === undefined) return undefined;
  const wait = formatWait(seconds, i18n.locale);
  return i18n._(msg`about ${wait} left`);
}

function failureText(item: UploadItem, i18n: I18n): string {
  if (item.error === "network") return i18n._(msg`Connection interrupted`);
  if (item.error === NO_PERMISSION) return i18n._(msg`No permission (any more)`);
  return fileProblemMessage(i18n, item.error ?? "internal");
}

/** The server names the cache already holds; the tray never fetches for them. */
function useServerNames(ids: readonly string[]): Map<string, string> {
  const results = useQueries({
    queries: ids.map((id) => ({
      ...serverQueryOptions(id),
      enabled: false,
      refetchInterval: false as const,
    })),
  });
  const names = new Map<string, string>();
  ids.forEach((id, index) => {
    const name = results[index]?.data?.name;
    if (name !== undefined) names.set(id, name);
  });
  return names;
}

/**
 * While the tray floats: the page gets room below its content for the tray,
 * and a control that takes focus under the tray scrolls above it (WCAG 2.4.11).
 */
function useFloatingClearance(tray: RefObject<HTMLElement | null>, shown: boolean): void {
  useLayoutEffect(() => {
    const element = tray.current;
    const main = document.getElementById("main");
    if (!shown || element === null || main === null) return;
    const floating = () => getComputedStyle(element).position === "fixed";
    const update = () => {
      if (floating()) {
        main.style.paddingBottom = `${Math.ceil(element.getBoundingClientRect().height) + 2 * FLOAT_GAP}px`;
      } else main.style.removeProperty("padding-bottom");
    };
    update();
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(update) : undefined;
    observer?.observe(element);
    window.addEventListener("resize", update);
    const onFocus = (event: FocusEvent) => {
      const target = event.target;
      if (!(target instanceof Element) || element.contains(target) || !floating()) return;
      const own = target.getBoundingClientRect();
      const box = element.getBoundingClientRect();
      const overlaps =
        own.bottom > box.top &&
        own.top < box.bottom &&
        own.right > box.left &&
        own.left < box.right;
      if (overlaps) window.scrollBy({ top: own.bottom - box.top + 8, behavior: "instant" });
    };
    document.addEventListener("focusin", onFocus);
    return () => {
      observer?.disconnect();
      window.removeEventListener("resize", update);
      document.removeEventListener("focusin", onFocus);
      main.style.removeProperty("padding-bottom");
    };
  }, [tray, shown]);
}

function FileRow({ item }: { item: UploadItem }) {
  const { t, i18n } = useLingui();
  const size = formatBytes(item.size, i18n.locale);
  let icon = <FileIcon aria-hidden="true" className="size-4 text-muted-foreground" />;
  let meta: ReactNode;
  let bar = false;
  switch (item.status) {
    case "uploading": {
      const loaded = formatBytes(item.loaded, i18n.locale);
      bar = true;
      meta = (
        <>
          <span>{t`${loaded} of ${size}`}</span>
          <span>{Math.floor((item.loaded / Math.max(item.size, 1)) * 100)} %</span>
        </>
      );
      break;
    }
    case "preparing":
      meta = (
        <>
          <span>{size}</span>
          <span>
            <Trans>Creating folders…</Trans>
          </span>
        </>
      );
      break;
    case "queued":
      meta = (
        <>
          <span>{size}</span>
          <span>
            <Trans>Waiting</Trans>
          </span>
        </>
      );
      break;
    case "done":
      icon = <CheckIcon aria-hidden="true" className="size-4 text-success-solid" />;
      meta = (
        <>
          <span>{size}</span>
          <span>
            <Trans>Uploaded</Trans>
          </span>
        </>
      );
      break;
    case "conflict":
      icon = <CircleAlertIcon aria-hidden="true" className="size-4 text-warning-solid" />;
      meta = (
        <>
          <span>
            <Trans>Already exists</Trans>
          </span>
          <span className="flex gap-3">
            {item.canReplace && (
              <button
                type="button"
                className={rowLinkClass}
                onClick={() => resolveUploadConflict(item.id, "replace")}
                aria-label={t`Replace ${item.label}`}
              >
                <Trans>Replace</Trans>
              </button>
            )}
            <button
              type="button"
              className={rowLinkClass}
              onClick={() => resolveUploadConflict(item.id, "skip")}
              aria-label={t`Skip ${item.label}`}
            >
              <Trans>Skip</Trans>
            </button>
          </span>
        </>
      );
      break;
    case "failed":
      icon = <CircleAlertIcon aria-hidden="true" className="size-4 text-danger-solid" />;
      meta = (
        <>
          <span className="min-w-0">
            <span className="sr-only">
              <Trans>Failed:</Trans>{" "}
            </span>
            {failureText(item, i18n)}
          </span>
          <button
            type="button"
            className={cn(rowLinkClass, "shrink-0")}
            onClick={() => retryUpload(item.id)}
            aria-label={t`Retry the upload of ${item.label}`}
          >
            <Trans>Retry</Trans>
          </button>
        </>
      );
      break;
    case "canceled":
    case "skipped":
      meta = (
        <>
          <span>{size}</span>
          <span>
            {item.status === "canceled" ? <Trans>Canceled</Trans> : <Trans>Skipped</Trans>}
          </span>
        </>
      );
      break;
  }
  return (
    <li className="grid grid-cols-[1rem_minmax(0,1fr)_auto] items-center gap-x-2.5 gap-y-1 px-3.5 py-2">
      {icon}
      <span
        className={cn(
          "truncate font-mono text-[12.5px]",
          item.status === "failed" && "text-destructive",
        )}
        title={item.label}
      >
        {item.label}
      </span>
      {isUploadActive(item.status) && item.status !== "conflict" ? (
        <Button
          variant="ghost"
          size="icon-sm"
          className={iconButtonClass}
          onClick={() => cancelUpload(item.id)}
          aria-label={t`Cancel the upload of ${item.label}`}
        >
          <XIcon aria-hidden="true" />
        </Button>
      ) : (
        <span />
      )}
      {bar && (
        <span
          aria-hidden="true"
          className="col-start-2 col-end-4 h-[3px] overflow-hidden rounded-xs bg-track"
        >
          <span
            className="block h-full origin-left rtl:origin-right bg-primary motion-safe:transition-transform motion-safe:duration-700 motion-safe:ease-linear"
            style={{ transform: `scaleX(${item.loaded / Math.max(item.size, 1)})` }}
          />
        </span>
      )}
      <span className="col-start-2 col-end-4 flex justify-between gap-2 text-xs text-muted-foreground">
        {meta}
      </span>
    </li>
  );
}

function TargetRow({ target, name }: { target: Target; name: string }) {
  const list = counted(target.items);
  const done = list.filter((item) => item.status === "done").length;
  const percent = percentOf(target.items);
  return (
    <li className="grid grid-cols-[1rem_minmax(0,1fr)_auto] items-center gap-x-2.5 gap-y-1 px-3.5 py-2">
      <FolderIcon aria-hidden="true" className="size-4 text-muted-foreground" />
      <span className="truncate font-mono text-[12.5px]">
        {name} · {folderLabel(target.dir)}
      </span>
      <span />
      <span className="col-start-2 col-end-4 flex justify-between gap-2 text-xs text-muted-foreground">
        <span>
          <Trans>
            {done} of {list.length}
          </Trans>
        </span>
        <span>{percent} %</span>
      </span>
    </li>
  );
}

/** The upload tray of the signed-in frame (TASK-0444). */
export function UploadTray() {
  const { t, i18n } = useLingui();
  const state = useUploadSnapshot();
  const { items } = state;
  const trayRef = useRef<HTMLElement>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const listId = useId();
  const [expanded, setExpanded] = useState(true);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [announcement, setAnnouncement] = useState("");
  const shown = items.length > 0;
  const active = items.filter((item) => isUploadActive(item.status));
  const running = active.length > 0;

  const targets = targetsOf(items);
  const serverIds = [...new Set(items.map((item) => item.serverId))];
  const names = useServerNames(serverIds);
  const nameOf = (id: string) => names.get(id) ?? t`Server`;

  useFloatingClearance(trayRef, shown);

  // A new tray opens expanded where it floats and folded on phones.
  useLayoutEffect(() => {
    if (!shown) return;
    setExpanded(
      typeof window.matchMedia !== "function" || window.matchMedia(FLOATING_QUERY).matches,
    );
  }, [shown]);

  const list = counted(items);
  const done = list.filter((item) => item.status === "done").length;
  const failed = list.filter((item) => item.status === "failed").length;
  const total = list.length;
  const percent = percentOf(items);
  const single = targets.length === 1 ? targets[0] : undefined;
  const left = running ? leftText(estimateSecondsLeft(state, Date.now()), i18n) : undefined;

  // Announce the end of a run once (politely); a new run clears the line.
  const wasRunning = useRef(false);
  useEffect(() => {
    if (running) {
      if (!wasRunning.current) setAnnouncement("");
    } else if (wasRunning.current && total > 0) {
      setAnnouncement(
        failed > 0
          ? t`Uploads finished: ${done} of ${total} files uploaded, ${failed} failed.`
          : t`Uploads finished: ${done} of ${total} files uploaded.`,
      );
    }
    wasRunning.current = running;
  }, [running, done, failed, total, t]);

  const liveRegion = (
    <p role="status" className="sr-only">
      {announcement}
    </p>
  );
  // Only while the tray shows: the run's end is announced before it closes.
  if (!shown) return null;

  const serverCount = serverIds.length;
  let title: string;
  if (running) {
    if (!expanded) title = t`Uploading · ${percent} %`;
    else if (serverCount > 1) title = t`Uploading to ${serverCount} servers`;
    else title = t`Uploading to ${nameOf(serverIds[0] ?? "")}`;
  } else if (failed > 0) {
    title = t`${failed} of ${total} uploads failed`;
  } else if (total === 0) {
    title = t`Uploads canceled`;
  } else {
    // Not "… uploaded": the rows say "Uploaded", the title must not read as one.
    title = i18n._(
      msg`${plural(done, { one: "Upload complete: # file", other: "Upload complete: # files" })}`,
    );
  }

  const subParts: string[] = [];
  if (running) {
    if (expanded) subParts.push(t`${done} of ${total} files`);
    if (left !== undefined) subParts.push(left);
  } else if (single !== undefined && serverCount === 1) {
    subParts.push(t`to ${nameOf(single.serverId)}`);
  }
  const showFolder = single !== undefined && (expanded || !running);

  const lineColor = running ? "bg-primary" : failed > 0 ? "bg-danger-solid" : "bg-success-solid";
  const linePercent = running ? percent : total === 0 ? 0 : 100;
  const multi = targets.length > 1;

  return (
    <>
      {liveRegion}
      <section
        ref={trayRef}
        aria-label={t`Uploads`}
        data-upload-tray={running ? "running" : "finished"}
        data-expanded={expanded ? "" : undefined}
        className={cn(
          "mb-5 overflow-hidden rounded-lg border border-border-strong bg-popover text-popover-foreground shadow-sm",
          "md:fixed md:end-6 md:bottom-6 md:z-30 md:mb-0 md:max-w-[calc(100vw-3rem)] md:shadow-lg",
          expanded ? "md:w-[380px]" : "md:w-auto md:min-w-[250px]",
          "motion-safe:animate-in motion-safe:fade-in-0 motion-safe:slide-in-from-bottom-2 motion-safe:duration-200",
        )}
      >
        <div className="grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-1 py-2.5 pe-2 ps-3.5">
          <div className="min-w-0">
            <h2 className="truncate text-[13.5px] leading-snug font-semibold">{title}</h2>
            {(subParts.length > 0 || showFolder) && (
              <p className="truncate text-[12.5px] text-muted-foreground">
                {subParts.join(" · ")}
                {showFolder && single !== undefined && (
                  <>
                    {subParts.length > 0 && " · "}
                    <span className="font-mono text-xs">{folderLabel(single.dir)}</span>
                  </>
                )}
              </p>
            )}
          </div>
          {!running && single !== undefined && done > 0 ? (
            <Link
              to="/servers/$serverId/files"
              params={{ serverId: single.serverId }}
              search={{ path: single.dir }}
              className={buttonVariants({ variant: "ghost", size: "sm" })}
            >
              <Trans>Show</Trans>
            </Link>
          ) : (
            <Button
              variant="ghost"
              size="icon-lg"
              className={iconButtonClass}
              aria-expanded={expanded}
              aria-controls={listId}
              aria-label={expanded ? t`Collapse the list` : t`Expand the list`}
              onClick={() => setExpanded((value) => !value)}
            >
              {expanded ? (
                <ChevronDownIcon aria-hidden="true" />
              ) : (
                <ChevronUpIcon aria-hidden="true" />
              )}
            </Button>
          )}
          {running ? (
            <Button
              ref={cancelRef}
              variant="ghost"
              size="icon-lg"
              className={iconButtonClass}
              aria-label={t`Cancel all uploads`}
              onClick={() => setConfirmCancel(true)}
            >
              <XIcon aria-hidden="true" />
            </Button>
          ) : (
            <Button
              variant="ghost"
              size="icon-lg"
              className={iconButtonClass}
              aria-label={t`Close`}
              onClick={clearFinishedUploads}
            >
              <XIcon aria-hidden="true" />
            </Button>
          )}
        </div>
        <div
          role="progressbar"
          aria-label={t`Overall progress`}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={linePercent}
          aria-valuetext={t`${linePercent} %, ${done} of ${total} files`}
          className="h-0.5 overflow-hidden bg-track"
        >
          <div
            className={cn(
              "h-full origin-left rtl:origin-right motion-safe:transition-transform motion-safe:duration-700 motion-safe:ease-linear",
              lineColor,
            )}
            style={{ transform: `scaleX(${linePercent / 100})` }}
          />
        </div>
        <div id={listId} hidden={!expanded}>
          <ul className="max-h-[260px] overflow-auto py-1">
            {multi
              ? targets.map((target) => (
                  <TargetGroup key={target.key} target={target} name={nameOf(target.serverId)} />
                ))
              : items.map((item) => <FileRow key={item.id} item={item} />)}
          </ul>
          {running && (
            <p className="border-t px-3.5 pt-2 pb-2.5 text-xs text-muted-foreground">
              <Trans>
                Keeps running while you move around the panel. Please keep this tab open.
              </Trans>
            </p>
          )}
        </div>
      </section>
      <ConfirmDialog
        open={confirmCancel}
        onOpenChange={setConfirmCancel}
        finalFocus={cancelRef}
        title={t`Cancel the running uploads?`}
        description={
          <Plural
            value={active.length}
            one="# file is not uploaded. Files that are already uploaded stay on the server."
            other="# files are not uploaded. Files that are already uploaded stay on the server."
          />
        }
        confirmLabel={t`Cancel uploads`}
        pendingLabel={t`Canceling…`}
        dismissLabel={t`Keep uploading`}
        destructive
        onConfirm={async () => {
          cancelAllUploads();
          return undefined;
        }}
      />
    </>
  );
}

/** Several targets: one row per server folder, then its files that need attention. */
function TargetGroup({ target, name }: { target: Target; name: string }) {
  return (
    <>
      <TargetRow target={target} name={name} />
      {target.items
        .filter((item) => item.status === "failed" || item.status === "conflict")
        .map((item) => (
          <FileRow key={item.id} item={item} />
        ))}
    </>
  );
}

/**
 * TASK-0458: the three-choice leave dialog with the server names, for the
 * shell's static `UploadGuard` once this chunk is loaded.
 */
export function NamedLeaveDialog(props: Omit<LeaveDialogProps, "nameOf">) {
  const { t } = useLingui();
  const names = useServerNames(props.serverIds);
  return <LeaveDialog {...props} nameOf={(id) => names.get(id) ?? t`Server`} />;
}
