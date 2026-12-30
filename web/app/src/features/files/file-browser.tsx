import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import {
  ArrowDownIcon,
  ArrowUpIcon,
  ChevronDownIcon,
  CircleAlertIcon,
  CloudDownloadIcon,
  FileIcon,
  FilePlusIcon,
  FolderIcon,
  FolderOpenIcon,
  FolderPlusIcon,
  FolderUpIcon,
  LinkIcon,
  PlusIcon,
  RotateCwIcon,
  UploadIcon,
  XIcon,
} from "lucide-react";
import {
  type CSSProperties,
  type DragEvent,
  memo,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { LoadError } from "@/components/load-error";
import { NodeTrustHint } from "@/components/node-trust-hint";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { RowMenu } from "@/components/ui/row-menu";
import { SearchField } from "@/components/ui/search-field";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableFrame, TableHeader } from "@/components/ui/table";
import { UsageMeter } from "@/components/ui/usage-meter";
import {
  type ArchiveFormat,
  type FileEntry,
  type FileOperation,
  isDaemonError,
  itemErrorCode,
  type Usage,
} from "@/features/files/daemon";
import { FolderDraftNotice } from "@/features/files/draft-notice";
import {
  ArchiveFormatField,
  DeleteDialog,
  ExtractDialog,
  InputDialog,
  ShownInField,
  UploadConflictDialog,
  useNameProblemText,
} from "@/features/files/file-dialogs";
import { type FileDraft, loadDrafts, moveDrafts, removeDrafts } from "@/features/files/file-drafts";
import {
  FileItemError,
  fileErrorMessage,
  fileProblemMessage,
  refusedField,
} from "@/features/files/file-messages";
import { FileNotice, type Notice, type NoticeNames } from "@/features/files/file-notice";
import { PullDialog, SearchPanel } from "@/features/files/file-remainder";
import {
  type FilesApi,
  type FilesCapabilities,
  MAX_BATCH_ITEMS,
  readOnlyCapabilities,
} from "@/features/files/files-api";
import { entriesQueryOptions, filesKeys } from "@/features/files/files-queries";
import { OperationsPanel } from "@/features/files/operations-panel";
import {
  baseName,
  breadcrumbs,
  childPath,
  folderPathProblem,
  isArchiveName,
  isWithin,
  nameProblem,
  newerArchiveSuffix,
  ROOT_PATH,
  visibleName,
} from "@/features/files/paths";
import { splitByUploadLimit } from "@/features/files/upload-limit";
import { useOperations } from "@/features/files/use-operations";
import { type UploadSource, useUploads } from "@/features/files/use-uploads";
import { type FocusTarget, useFocusTarget, useRemovalFocus } from "@/lib/action-focus";
import { headingFocusClass, useFocusReturn } from "@/lib/focus";
import {
  formatBytes,
  formatDateTime,
  formatListTime,
  getMinute,
  subscribeMinute,
} from "@/lib/format";
import { isNodeCertificateError } from "@/lib/node-trust";
import { cn } from "@/lib/utils";

type SortKey = "name" | "size" | "modified";
interface Sort {
  key: SortKey;
  direction: "ascending" | "descending";
}

type DialogState =
  | { kind: "mkdir" }
  | { kind: "newfile" }
  | { kind: "rename"; entry: FileEntry }
  | { kind: "move"; names: string[] }
  | { kind: "mode"; entry: FileEntry }
  | { kind: "compress"; names: string[] }
  | { kind: "extract"; entry: FileEntry }
  | { kind: "delete"; names: string[] }
  | { kind: "pull" };

/** New options this node has refused; no API reports support before (TASK-0588 AC-04). */
interface Refused {
  formats: ReadonlySet<ArchiveFormat>;
  merge: boolean;
}

const MODE_PATTERN = /^0?[0-7]{3}$/;

/** Directories first as returned (D7), then the chosen column with `Intl.Collator`. */
export function sortEntries(
  entries: readonly FileEntry[],
  sort: Sort,
  locale: string,
): FileEntry[] {
  const collator = new Intl.Collator(locale, { numeric: true, sensitivity: "base" });
  const factor = sort.direction === "ascending" ? 1 : -1;
  const rank = (entry: FileEntry) => (entry.type === "directory" ? 0 : 1);
  return entries.toSorted((a, b) => {
    const group = rank(a) - rank(b);
    if (group !== 0) return group;
    let order = 0;
    if (sort.key === "size") order = a.size - b.size;
    else if (sort.key === "modified") order = Date.parse(a.modified_at) - Date.parse(b.modified_at);
    if (order === 0) order = collator.compare(a.name, b.name);
    return order * factor;
  });
}

function entryIcon(entry: FileEntry) {
  if (entry.type === "directory")
    return <FolderIcon aria-hidden="true" className="size-4 shrink-0" />;
  if (entry.type === "symlink") return <LinkIcon aria-hidden="true" className="size-4 shrink-0" />;
  return <FileIcon aria-hidden="true" className="size-4 shrink-0" />;
}

/** Files from a drop; folders cannot be read from a drop reliably and are counted instead. */
function droppedFiles(event: DragEvent<HTMLElement>): { files: UploadSource[]; folders: number } {
  const files: UploadSource[] = [];
  let folders = 0;
  const items = [...event.dataTransfer.items];
  if (items.length > 0) {
    for (const item of items) {
      if (item.kind !== "file") continue;
      const entry = typeof item.webkitGetAsEntry === "function" ? item.webkitGetAsEntry() : null;
      if (entry?.isDirectory === true) {
        folders += 1;
        continue;
      }
      const file = item.getAsFile();
      if (file !== null) files.push({ file, relativePath: file.name });
    }
    return { files, folders };
  }
  for (const file of event.dataTransfer.files) files.push({ file, relativePath: file.name });
  return { files, folders };
}

export function FileBrowser({
  api,
  path,
  userId,
  // No parameter defaults: React Compiler 1.0 skips a function with them
  // under Babel 8 (audit WEB-03, scripts/compiler-check.mjs).
  restoring: restoringProp,
  remainder: remainderProp,
  sftp: sftpProp,
}: {
  api: FilesApi;
  path: string;
  /** Whose kept drafts of new files are offered (TASK-0588 AC-02). */
  userId?: string | undefined;
  /** SPEC-0006 D32: a known restore hides every write action; the daemon decides anyway. */
  restoring?: boolean;
  /**
   * SPEC-0014 D56 (`hasParityRemainder`): copy, search, pull, the archive
   * download and resumable downloads exist on the server's node.
   */
  remainder?: boolean;
  /** The viewer may connect with SFTP: a link to the address below the table. */
  sftp?: boolean;
}) {
  const { t, i18n } = useLingui();
  const restoring = restoringProp ?? false;
  const remainder = remainderProp ?? false;
  const sftp = sftpProp ?? false;
  const serverId = api.serverId;
  const caps = restoring ? readOnlyCapabilities(api.capabilities) : api.capabilities;
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const nameText = useNameProblemText();
  const query = useQuery(entriesQueryOptions(api, serverId, path));
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [sort, setSort] = useState<Sort>({ key: "name", direction: "ascending" });
  const [dialog, setDialog] = useState<DialogState | undefined>(undefined);
  const [notice, setNotice] = useState<Notice | undefined>(undefined);
  const [dragging, setDragging] = useState(false);
  const [refused, setRefused] = useState<Refused>({ formats: new Set(), merge: false });
  const [drafts, setDrafts] = useState<readonly FileDraft[]>([]);
  const fileInput = useRef<HTMLInputElement>(null);
  const folderInput = useRef<HTMLInputElement>(null);
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  // Where the focus goes when the control that had it is gone (WCAG 2.4.3): a
  // removed entry hands it to its neighbour, a renamed one keeps it under its
  // new name, a bulk action and a new folder start at the heading and the path.
  const removal = useRemovalFocus(headingRef);
  const removalList = removal.control("")["data-removal-list"];
  const renamed = useRef<string | undefined>(undefined);
  const renamedRow = () => {
    const rows = listRef.current?.querySelectorAll<HTMLElement>("[data-entry]") ?? [];
    const row = [...rows].find((element) => element.dataset.entry === renamed.current);
    return row?.querySelector<HTMLElement>("[data-row-menu]") ?? null;
  };
  const afterDialog = useFocusTarget(() =>
    renamed.current === undefined
      ? removal.finalFocus.current
      : (renamedRow() ?? headingRef.current),
  );
  // The dialog picks its target before the list shows the new name. The heading
  // then only keeps the place: it passes the focus on when it gets it, or in
  // the render that brings the row.
  const passToRenamed = () => {
    if (renamed.current === undefined || document.activeElement !== headingRef.current) return;
    const row = renamedRow();
    if (row === null) return;
    renamed.current = undefined;
    row.focus();
  };
  useEffect(passToRenamed);
  const crumbRef = useRef<HTMLSpanElement>(null);
  const returnFocus = useFocusReturn();
  const compressLimitId = useId();
  const archiveLimitId = useId();
  const now = useSyncExternalStore(subscribeMinute, getMinute, getMinute);
  // TASK-0438: "Filter in this folder" lives in the URL (`?filter=`), like
  // every list filter (patterns.md "Filters and search").
  const search = useSearch({ strict: false });
  const filter = typeof search.filter === "string" ? search.filter : "";
  // WCAG 2.2 SC 2.4.11: while the sticky bulk bar shows, every focusable in
  // the table keeps a bottom scroll margin of the bar's height, so a row
  // reached with Tab scrolls clear of the bar (as in ports-table.tsx).
  const [barSpace, setBarSpace] = useState(0);
  const barObserver = useRef<ResizeObserver | null>(null);
  const barRef = useCallback((element: HTMLFieldSetElement | null) => {
    barObserver.current?.disconnect();
    barObserver.current = null;
    if (element === null) {
      setBarSpace(0);
      return;
    }
    const measure = () => setBarSpace(Math.ceil(element.getBoundingClientRect().height) + 24);
    measure();
    if (typeof ResizeObserver !== "undefined") {
      barObserver.current = new ResizeObserver(measure);
      barObserver.current.observe(element);
    }
  }, []);
  // WCAG 2.2 SC 2.4.11 (TASK-0438 review B1): the scroll margin only helps
  // the next focus move. When the bar appears, grows (wraps) or the viewport
  // shrinks, the control that already has focus (the checkbox just ticked
  // with Space) is scrolled clear of the bar, without moving the focus.
  const listRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (barSpace === 0) return;
    const reveal = () => {
      const active = document.activeElement;
      if (!(active instanceof HTMLElement) || listRef.current?.contains(active) !== true) return;
      // `nearest` honours the committed scroll-margin-bottom (the bar's height);
      // jsdom has no scrollIntoView.
      if (typeof active.scrollIntoView === "function") {
        active.scrollIntoView({ block: "nearest", inline: "nearest" });
      }
    };
    reveal();
    window.addEventListener("resize", reveal);
    return () => window.removeEventListener("resize", reveal);
  }, [barSpace]);

  const refresh = () => queryClient.invalidateQueries({ queryKey: filesKeys.all(serverId) });
  const uploads = useUploads(api, () => void refresh());
  const operations = useOperations(api, () => void refresh());

  useEffect(() => {
    setDrafts(userId === undefined ? [] : loadDrafts(userId, serverId, Date.now()));
  }, [userId, serverId]);

  /** Forgets the drafts of a file or of everything in a folder. */
  function forgetDrafts(paths: readonly string[]) {
    if (userId === undefined) return;
    const at = Date.now();
    for (const gone of paths) removeDrafts(userId, serverId, gone, at);
    setDrafts(loadDrafts(userId, serverId, at));
  }

  /** Renamed or moved: the drafts follow, so a new file under the old name starts empty. */
  function moveKeptDrafts(moves: readonly { from: string; to: string }[]) {
    if (userId === undefined) return;
    const at = Date.now();
    for (const { from, to } of moves) moveDrafts(userId, serverId, from, to, at);
    setDrafts(loadDrafts(userId, serverId, at));
  }

  // A new folder starts without a selection or an old notice.
  useEffect(() => {
    void path;
    setSelected(new Set());
    setNotice(undefined);
  }, [path]);
  // Opening a folder removes the link that had the focus: the path says where one is now.
  const shownPath = useRef(path);
  useEffect(() => {
    if (shownPath.current === path) return;
    shownPath.current = path;
    returnFocus(crumbRef);
  }, [path, returnFocus]);
  // A new filter starts without a selection: hidden rows are never acted on.
  useEffect(() => {
    void filter;
    setSelected(new Set());
  }, [filter]);

  const entries =
    query.data !== undefined ? sortEntries(query.data.entries, sort, i18n.locale) : [];
  const needle = filter.toLocaleLowerCase(i18n.locale);
  const shown =
    needle === ""
      ? entries
      : entries.filter((entry) => entry.name.toLocaleLowerCase(i18n.locale).includes(needle));
  const addressable = shown.filter((entry) => entry.addressable);
  const shownCount = shown.length;
  const totalCount = entries.length;
  const selectedNames = addressable.filter((entry) => selected.has(entry.name)).map((e) => e.name);
  const conflict = uploads.items.find((item) => item.status === "conflict");

  function applyFilter(text: string) {
    void navigate({
      to: "/servers/$serverId/files",
      params: { serverId },
      search: text === "" ? { path } : { path, filter: text },
      replace: true,
      resetScroll: false,
    });
  }

  function clearSelection() {
    setSelected(new Set());
    headingRef.current?.focus();
  }

  function toggle(name: string, on: boolean) {
    setSelected((current) => {
      const next = new Set(current);
      if (on) next.add(name);
      else next.delete(name);
      return next;
    });
  }

  function toggleSort(key: SortKey) {
    setSort((current) =>
      current.key === key
        ? { key, direction: current.direction === "ascending" ? "descending" : "ascending" }
        : { key, direction: "ascending" },
    );
  }

  async function startUploads(sources: UploadSource[], folders = 0) {
    setNotice(undefined);
    // AC-03: too large files are named at once; the others still upload.
    const limit = api.uploadLimitBytes;
    const { accepted, refused: tooLarge } = splitByUploadLimit(sources, limit);
    const details: (string | NoticeNames)[] = [];
    if (limit !== undefined && tooLarge.length > 0) {
      const limitText = formatBytes(limit, i18n.locale);
      details.push({
        text: t`Larger than the limit of ${limitText} per file:`,
        names: tooLarge.map((source) => {
          const label = visibleName(source.relativePath);
          const size = formatBytes(source.file.size, i18n.locale);
          // Just above the limit both round to the same text: show the bytes then.
          const exact =
            size === limitText
              ? `${new Intl.NumberFormat(i18n.locale).format(source.file.size)} B`
              : size;
          return `${label} (${exact})`;
        }),
      });
      // Shown before the upload of the others, which may take a while.
      setNotice({ kind: "error", text: t`Some items were not uploaded`, details: [...details] });
    }
    const failed = await uploads.add(accepted, path);
    for (const name of failed) {
      const folder = visibleName(name);
      details.push(t`The folder ${folder} could not be created.`);
    }
    if (folders > 0) {
      details.push(t`Folders cannot be dropped. Select “Upload”, then “Folder” instead.`);
    }
    if (details.length > 0) {
      setNotice({ kind: "error", text: t`Some items were not uploaded`, details });
    }
  }

  function filesFromInput(input: HTMLInputElement, folder: boolean): UploadSource[] {
    const list = [...(input.files ?? [])].map((file) => ({
      file,
      relativePath: folder && file.webkitRelativePath !== "" ? file.webkitRelativePath : file.name,
    }));
    input.value = "";
    return list;
  }

  function onDrop(event: DragEvent<HTMLElement>) {
    event.preventDefault();
    setDragging(false);
    if (!caps.create) return;
    const { files, folders } = droppedFiles(event);
    void startUploads(files, folders);
  }

  function itemErrors(results: { name: string; error: string | null }[]): string[] {
    return results
      .filter((result) => result.error !== null)
      .map((result) => `${result.name}: ${fileProblemMessage(i18n, result.error ?? "")}`);
  }

  /** Renames one entry; a refusal is thrown, so the dialog keeps the name and shows it there. */
  async function runRename(from: string, to: string) {
    const [result] = await api.move([{ from: childPath(path, from), to: childPath(path, to) }]);
    if (result !== undefined && result.error !== null) {
      throw new FileItemError(fileProblemMessage(i18n, result.error));
    }
    renamed.current = to;
    moveKeptDrafts([{ from: childPath(path, from), to: childPath(path, to) }]);
    await refresh();
    setSelected(new Set());
    setNotice({ kind: "success", text: t`Renamed.` });
  }

  async function runMove(names: string[], target: (name: string) => string) {
    const results = await api.move(
      names.map((name) => ({ from: childPath(path, name), to: target(name) })),
    );
    const moved = results.filter((result) => result.error === null);
    if (names.length > 1) removal.removed();
    else if (moved.length === 1) removal.removed(names[0]);
    moveKeptDrafts(moved);
    await refresh();
    setSelected(new Set());
    const errors = itemErrors(results.map((r) => ({ name: baseName(r.from), error: r.error })));
    const done = results.length - errors.length;
    if (errors.length > 0) {
      setNotice({
        kind: "error",
        text: t`${plural(errors.length, {
          one: "# entry was not moved",
          other: "# entries were not moved",
        })}`,
        details: errors,
      });
    } else {
      setNotice({
        kind: "success",
        text: t`${plural(done, { one: "Moved # entry.", other: "Moved # entries." })}`,
      });
    }
  }

  async function runDelete(names: string[]) {
    const results = await api.remove(names.map((name) => childPath(path, name)));
    if (names.length > 1) removal.removed();
    else if (results[0]?.error === null && !results[0].partial) removal.removed(names[0]);
    forgetDrafts(results.filter((result) => result.error === null).map((result) => result.path));
    await refresh();
    setSelected(new Set());
    const details: (string | NoticeNames)[] = [];
    // The folders whose rest is looked up below, with their place in `details`.
    const lookups: { path: string; index: number; expected: number }[] = [];
    for (const result of results) {
      const name = visibleName(baseName(result.path));
      const deleted = result.deleted_entries;
      if (result.partial && itemErrorCode(result.error ?? "") === "file_denied") {
        // SPEC-0014 D77: a node that keeps only what the egg protects counts it.
        // Without the count it stopped at the first protected entry, and
        // ordinary files are still there too.
        const kept = result.kept_entries;
        lookups.push({ path: result.path, index: details.length, expected: kept ?? 0 });
        details.push(
          kept !== undefined
            ? {
                text: t`${name}: ${plural(deleted, {
                  one: "# entry was deleted",
                  other: "# entries were deleted",
                })}, ${plural(kept, {
                  one: "# was kept because the egg of this server protects it.",
                  other: "# were kept because the egg of this server protects them.",
                })}`,
                title: t`Kept files`,
                names: [],
              }
            : {
                text: t`${name}: ${plural(deleted, {
                  one: "# entry was deleted.",
                  other: "# entries were deleted.",
                })} Then the deletion stopped at an entry that the egg of this server protects; the rest is still there.`,
                title: t`Still there`,
                names: [],
              },
        );
      } else if (result.partial) {
        details.push(
          t`${name}: ${plural(deleted, {
            one: "# entry was deleted",
            other: "# entries were deleted",
          })}, but the folder could not be removed completely in time. Delete it again to continue.`,
        );
      } else if (result.error !== null) {
        details.push(`${name}: ${fileProblemMessage(i18n, result.error)}`);
      }
    }
    if (details.length === 0) {
      setNotice({
        kind: "success",
        text: t`${plural(results.length, {
          one: "Deleted # entry.",
          other: "Deleted # entries.",
        })}`,
      });
      return;
    }
    const shown: Notice = { kind: "error", text: t`Not everything was deleted`, details };
    setNotice(shown);
    if (lookups.length > 0) void nameRemaining(shown, lookups);
  }

  /** Adds the names to a result that is already shown, unless another one replaced it. */
  async function nameRemaining(
    shown: Extract<Notice, { kind: "error" }>,
    lookups: readonly { path: string; index: number; expected: number }[],
  ) {
    const found = await api.remaining(lookups.map((lookup) => lookup.path));
    const details = [...shown.details];
    lookups.forEach(({ index, expected }, position) => {
      const detail = details[index];
      const left = found[position];
      if (left === undefined || typeof detail !== "object") return;
      details[index] = {
        ...detail,
        names: left.paths.map(visibleName),
        more: !left.complete || left.paths.length < expected,
      };
    });
    setNotice((current) => (current === shown ? { ...shown, details } : current));
  }

  /** SPEC-0014 D10: a copy next to the source, "<name> copy<.ext>". */
  // Row callbacks take the entry name, so they stay the same across renders
  // and a memoized row re-renders only when its own props change (WEB-12).
  function openDialog(next: DialogState) {
    setNotice(undefined);
    renamed.current = undefined;
    setDialog(next);
  }

  function downloadEntry(name: string) {
    void api.download(childPath(path, name), { resumable: remainder }).catch((error: unknown) => {
      setNotice({
        kind: "error",
        text: t`The download could not start`,
        details: [fileErrorMessage(i18n, error)],
      });
    });
  }

  function copyEntry(name: string) {
    void runCopy(name);
  }

  async function runCopy(name: string) {
    setNotice(undefined);
    try {
      const result = await api.copy(childPath(path, name));
      await refresh();
      const copy = baseName(result.path);
      setNotice({ kind: "success", text: t`Copied ${name} to ${copy}.` });
    } catch (error) {
      setNotice({
        kind: "error",
        text: t`${name} was not copied`,
        details: [fileErrorMessage(i18n, error)],
      });
    }
  }

  /** SPEC-0014 D14, D47: the selected entries as one tar.gz download. */
  function runArchiveDownload(names: string[]) {
    setNotice(undefined);
    api.downloadArchive(path, names).catch((error: unknown) => {
      setNotice({
        kind: "error",
        text: t`The download could not start`,
        details: [fileErrorMessage(i18n, error)],
      });
    });
  }

  /** SPEC-0014 D13: the pull as the daemon answered (after at most 30 s in the foreground). */
  function pullStarted(operation: FileOperation) {
    const target = operation.target ?? undefined;
    if (caps.operations) {
      operations.track(operation);
      setNotice({ kind: "success", text: t`The download from the URL started.` });
      return;
    }
    if (operation.state === "succeeded") {
      void refresh();
      setNotice({
        kind: "success",
        text:
          target !== undefined
            ? t`The file was downloaded to ${target}.`
            : t`The file was downloaded.`,
      });
    } else if (operation.state === "failed" || operation.state === "canceled") {
      setNotice({
        kind: "error",
        text: t`The file was not downloaded`,
        details: [fileProblemMessage(i18n, operation.error_type ?? "internal")],
      });
    } else {
      setNotice({
        kind: "success",
        text: t`The download continues on the node. Refresh the folder later to see the file. Following or cancelling it needs the permission to manage archives.`,
      });
    }
  }

  let body: ReactNode;
  if (query.isPending) {
    body = <FolderSkeleton label={t`Loading the folder…`} />;
  } else if (query.isError && isNodeCertificateError(query.error)) {
    body = (
      <NodeTrustHint
        origin={query.error.origin}
        onRetry={() => void query.refetch()}
        retrying={query.isFetching}
      />
    );
  } else if (query.isError) {
    const notFolder = isDaemonError(query.error, "file_type_unsupported");
    const missing = isDaemonError(query.error, "not_found");
    // SPEC-0014 D15: a folder the egg's file denylist covers.
    const denied = isDaemonError(query.error, "file_denied");
    const final = notFolder || missing || denied;
    body = (
      <LoadError
        data-file-denied={denied ? "" : undefined}
        title={
          notFolder
            ? t`This is not a folder.`
            : missing
              ? t`This folder does not exist (any more).`
              : denied
                ? t`The egg of this server blocks access to this folder`
                : t`The folder could not be loaded`
        }
        {...(denied
          ? {
              description: (
                <Trans>
                  The server's egg lists this folder as protected, so its files cannot be shown or
                  changed here. An admin can change the egg's file denylist.
                </Trans>
              ),
            }
          : final
            ? {}
            : { description: fileErrorMessage(i18n, query.error), onRetry: () => query.refetch() })}
        actions={
          <Link
            to="/servers/$serverId/files"
            params={{ serverId }}
            search={{ path: ROOT_PATH }}
            className={buttonVariants({ variant: "outline" })}
          >
            <Trans>Go to the top folder</Trans>
          </Link>
        }
      />
    );
  } else if (entries.length === 0) {
    body = (
      <EmptyState
        titleAs="h3"
        icon={<FolderOpenIcon />}
        title={<Trans>This folder is empty.</Trans>}
        description={
          caps.create ? <Trans>Upload files or create a folder to get started.</Trans> : undefined
        }
      />
    );
  } else if (shown.length === 0) {
    body = (
      <EmptyState
        titleAs="h3"
        vignette="search"
        data-empty="files-filter"
        title={t`No entry in this folder matches “${filter}”`}
        description={<Trans>Check the spelling or reset the filter.</Trans>}
        action={
          <Button variant="outline" onClick={() => applyFilter("")}>
            <Trans>Reset filters</Trans>
          </Button>
        }
      />
    );
  } else {
    const allSelected = addressable.length > 0 && selectedNames.length === addressable.length;
    body = (
      <TableFrame>
        <Table className="table-fixed">
          <caption className="sr-only">{t`Contents of the folder ${path === ROOT_PATH ? "/" : path}`}</caption>
          <TableHeader sticky>
            <tr className="text-start text-[13px] text-muted-foreground">
              <th
                scope="col"
                className="table-inset w-13 py-1 pe-2 pointer-coarse:ps-2 pointer-coarse:pe-0 xl:w-15"
              >
                <CheckboxHit
                  label={filter === "" ? t`Select all entries` : t`Select all entries shown`}
                  checked={allSelected}
                  disabled={addressable.length === 0}
                  onChange={(on) => setSelected(new Set(on ? addressable.map((e) => e.name) : []))}
                />
              </th>
              <SortHeader label={t`Name`} sortKey="name" sort={sort} onSort={toggleSort} />
              <SortHeader
                label={t`Size`}
                sortKey="size"
                sort={sort}
                onSort={toggleSort}
                className="hidden w-28 pe-6 text-end sm:table-cell"
              />
              <SortHeader
                label={t`Modified`}
                sortKey="modified"
                sort={sort}
                onSort={toggleSort}
                className="hidden w-36 md:table-cell"
              />
              <th scope="col" className="hidden w-32 py-1 pe-2 font-medium lg:table-cell">
                <Trans>Permissions</Trans>
              </th>
              <th scope="col" className="table-inset w-14 py-1 ps-0 xl:w-16">
                <span className="sr-only">
                  <Trans>Actions</Trans>
                </span>
              </th>
            </tr>
          </TableHeader>
          <tbody>
            {shown.map((entry) => (
              <EntryRow
                key={entry.name}
                entry={entry}
                api={api}
                caps={caps}
                dir={path}
                now={now}
                selected={selected.has(entry.name)}
                onToggle={toggle}
                onAction={openDialog}
                onCopy={remainder && caps.copy ? copyEntry : undefined}
                newer={remainder}
                onDownload={downloadEntry}
                removalList={removalList}
              />
            ))}
          </tbody>
        </Table>
      </TableFrame>
    );
  }

  const crumbs = breadcrumbs(path);
  const canUpload = caps.create;
  const draft = drafts[0];
  const uploadLimit = api.uploadLimitBytes;
  const uploadLimitText =
    uploadLimit === undefined ? undefined : formatBytes(uploadLimit, i18n.locale);
  const canPull = remainder && caps.pull;
  return (
    <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-4">
      <h2 id={headingId} ref={headingRef} tabIndex={-1} className="sr-only" onFocus={passToRenamed}>
        <Trans>Files</Trans>
      </h2>
      {/* TASK-0303 (density rules 2 and 8), TASK-0438: the folder path and the
          toolbar share one row; "Upload" is the one primary action, "New"
          groups what is created here, refreshing is a quiet icon button. */}
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
        <nav aria-label={t`Folder path`} className="min-w-0">
          <ol className="flex flex-wrap items-center gap-x-1.5 gap-y-1 text-section">
            <li className="flex min-w-0 items-center">
              {crumbs.length === 0 ? (
                <span
                  ref={crumbRef}
                  tabIndex={-1}
                  aria-current="page"
                  className={headingFocusClass}
                >
                  <Trans>Server files</Trans>
                </span>
              ) : (
                <Link
                  to="/servers/$serverId/files"
                  params={{ serverId }}
                  search={{ path: ROOT_PATH }}
                  className="rounded-sm font-normal text-muted-foreground hover:text-foreground underline-offset-4 hover:underline"
                >
                  <Trans>Server files</Trans>
                </Link>
              )}
            </li>
            {crumbs.map((crumb, index) => (
              <li key={crumb.path} className="flex min-w-0 items-center gap-1.5">
                <span aria-hidden="true" className="font-normal text-faint-foreground">
                  /
                </span>
                {index === crumbs.length - 1 ? (
                  <span
                    ref={crumbRef}
                    tabIndex={-1}
                    aria-current="page"
                    className={cn("break-all", headingFocusClass)}
                  >
                    {crumb.name}
                  </span>
                ) : (
                  <Link
                    to="/servers/$serverId/files"
                    params={{ serverId }}
                    search={{ path: crumb.path }}
                    className="rounded-sm font-normal break-all text-muted-foreground hover:text-foreground underline-offset-4 hover:underline"
                  >
                    {crumb.name}
                  </Link>
                )}
              </li>
            ))}
          </ol>
        </nav>

        <fieldset className="flex min-w-0 flex-wrap gap-2">
          <legend className="sr-only">{t`Folder actions`}</legend>
          <Button
            variant="outline"
            size="icon"
            className="size-10"
            aria-label={t`Refresh the folder`}
            title={t`Refresh the folder`}
            // Pending: stays focusable (patterns.md "Keyboard and focus").
            aria-busy={query.isFetching}
            aria-disabled={query.isFetching || undefined}
            onClick={() => {
              if (!query.isFetching) void query.refetch();
            }}
          >
            <RotateCwIcon
              aria-hidden="true"
              className={cn(query.isFetching && "motion-safe:animate-spin")}
            />
          </Button>
          {caps.create && (
            <DropdownMenu>
              <DropdownMenuTrigger
                render={<Button variant="outline" className={narrowMenuButton} />}
              >
                <PlusIcon aria-hidden="true" />
                <Trans>New</Trans>
                <ChevronDownIcon aria-hidden="true" data-icon="inline-end" />
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-auto min-w-44">
                <DropdownMenuItem onClick={() => setDialog({ kind: "mkdir" })}>
                  <FolderPlusIcon aria-hidden="true" />
                  <Trans>Folder</Trans>
                </DropdownMenuItem>
                <DropdownMenuItem onClick={() => setDialog({ kind: "newfile" })}>
                  <FilePlusIcon aria-hidden="true" />
                  <Trans>File</Trans>
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          )}
          {(canUpload || canPull) && (
            <DropdownMenu>
              <DropdownMenuTrigger render={<Button className={narrowMenuButton} />}>
                <UploadIcon aria-hidden="true" />
                <Trans>Upload</Trans>
                <ChevronDownIcon aria-hidden="true" data-icon="inline-end" />
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-auto min-w-44">
                {canUpload && (
                  <>
                    <DropdownMenuItem onClick={() => fileInput.current?.click()}>
                      <FileIcon aria-hidden="true" />
                      <Trans>Files</Trans>
                    </DropdownMenuItem>
                    <DropdownMenuItem onClick={() => folderInput.current?.click()}>
                      <FolderUpIcon aria-hidden="true" />
                      <Trans>Folder</Trans>
                    </DropdownMenuItem>
                  </>
                )}
                {canUpload && canPull && <DropdownMenuSeparator />}
                {canPull && (
                  <DropdownMenuItem onClick={() => setDialog({ kind: "pull" })}>
                    <CloudDownloadIcon aria-hidden="true" />
                    <Trans>From a URL</Trans>
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </fieldset>
      </div>
      <input
        ref={fileInput}
        type="file"
        multiple
        hidden
        tabIndex={-1}
        aria-hidden="true"
        onChange={(event) => void startUploads(filesFromInput(event.currentTarget, false))}
      />
      <input
        ref={(element) => {
          folderInput.current = element;
          element?.setAttribute("webkitdirectory", "");
        }}
        type="file"
        multiple
        hidden
        tabIndex={-1}
        aria-hidden="true"
        onChange={(event) => void startUploads(filesFromInput(event.currentTarget, true))}
      />

      {/* Filter the loaded folder in place; the name search beside it looks
          through subfolders on the node (C-research 1.6). */}
      {(entries.length > 0 || filter !== "" || remainder || query.data !== undefined) && (
        <div
          className={cn(
            "grid min-w-0 items-start gap-x-5 gap-y-4",
            remainder
              ? "md:grid-cols-2 xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,17rem)]"
              : "md:grid-cols-[minmax(0,1fr)_minmax(0,17rem)]",
          )}
        >
          {(entries.length > 0 || filter !== "") && (
            <div className="flex min-w-0 flex-col gap-1.5">
              <search aria-label={t`Filter this folder`}>
                <SearchField
                  label={t`Filter in this folder`}
                  value={filter}
                  onSearch={(text) => {
                    applyFilter(text);
                    return true;
                  }}
                  maxLength={255}
                  actions={
                    filter !== "" && (
                      <Button type="button" variant="ghost" onClick={() => applyFilter("")}>
                        <XIcon aria-hidden="true" />
                        <Trans>Reset filters</Trans>
                      </Button>
                    )
                  }
                />
              </search>
              {filter !== "" && query.isSuccess && (
                <p role="status" className="text-sm text-muted-foreground" data-files-filtered="">
                  {t`Showing ${shownCount} of ${totalCount} entries`}
                </p>
              )}
            </div>
          )}
          {remainder && <SearchPanel api={api} path={path} />}
          {query.data !== undefined && (
            <UsageLine
              usage={query.data.usage}
              now={now}
              className={remainder ? "md:max-xl:col-span-2" : "md:col-start-2"}
            />
          )}
        </div>
      )}

      {notice !== undefined && <FileNotice notice={notice} />}

      {draft !== undefined && caps.readContent && (
        <FolderDraftNotice
          draft={draft}
          more={drafts.length - 1}
          onDiscard={() => {
            forgetDrafts([draft.path]);
            if (drafts.length === 1) headingRef.current?.focus();
          }}
        />
      )}

      {query.data?.truncated === true && (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>Only the first 5,000 entries are shown</Trans>
          </AlertTitle>
          <AlertDescription>
            <Trans>This folder has more entries. Use SFTP to see all of them.</Trans>
          </AlertDescription>
        </Alert>
      )}

      {/* biome-ignore lint/a11y/noStaticElementInteractions: dropping is an extra; the upload buttons do the same. */}
      <div
        ref={listRef}
        className={cn(
          "min-w-0 rounded-lg [&_:is(a,button,input,select,[tabindex])]:scroll-mb-(--bulk-bar-space)",
          dragging && caps.create && "outline-2 outline-ring outline-dashed outline-offset-4",
        )}
        style={{ "--bulk-bar-space": `${barSpace}px` } as CSSProperties}
        onDragOver={(event) => {
          if (!caps.create) return;
          event.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={onDrop}
      >
        {body}
        {query.isSuccess && (caps.create || sftp) && (
          <p className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
            {caps.create && (
              <span>
                <Trans>You can also drop files here to upload them to this folder.</Trans>
              </span>
            )}
            {caps.create && uploadLimitText !== undefined && (
              <span>
                <Trans>At most {uploadLimitText} per file.</Trans>
              </span>
            )}
            {sftp && (
              <Link
                to="/servers/$serverId/settings"
                params={{ serverId }}
                hash="sftp"
                className="rounded-sm font-medium text-foreground underline underline-offset-4"
              >
                <Trans>Connect with SFTP</Trans>
              </Link>
            )}
          </p>
        )}
      </div>

      {/* patterns.md "Bulk actions": the sticky bar over the table's end. */}
      {selectedNames.length > 0 && (
        <fieldset
          ref={barRef}
          data-bulk-bar=""
          className="sticky bottom-4 z-20 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 rounded-xl border border-border-strong bg-popover px-4 py-3 shadow-lg"
        >
          <legend className="sr-only">{t`Actions for the selected entries`}</legend>
          <p className="text-sm font-medium tabular-nums">{t`${selectedNames.length} selected`}</p>
          <Button variant="ghost" className="max-sm:-me-2 max-sm:ms-auto" onClick={clearSelection}>
            <XIcon aria-hidden="true" />
            <Trans>Clear selection</Trans>
          </Button>
          <div className="flex flex-wrap gap-2 max-sm:basis-full max-sm:[&>button]:grow max-sm:[&>button]:px-2.5 sm:ms-auto">
            {caps.update && (
              <Button
                variant="outline"
                onClick={() => setDialog({ kind: "move", names: selectedNames })}
              >
                <Trans>Move</Trans>
              </Button>
            )}
            {remainder && caps.readContent && (
              <Button
                variant="outline"
                disabled={selectedNames.length > MAX_BATCH_ITEMS}
                aria-describedby={
                  selectedNames.length > MAX_BATCH_ITEMS ? archiveLimitId : undefined
                }
                onClick={() => runArchiveDownload(selectedNames)}
              >
                <Trans>Download as archive</Trans>
              </Button>
            )}
            {caps.compress && (
              <Button
                variant="outline"
                disabled={selectedNames.length > MAX_BATCH_ITEMS}
                aria-describedby={
                  selectedNames.length > MAX_BATCH_ITEMS ? compressLimitId : undefined
                }
                onClick={() => setDialog({ kind: "compress", names: selectedNames })}
              >
                <Trans>Compress</Trans>
              </Button>
            )}
            {caps.delete && (
              <Button
                variant="destructive"
                onClick={() => setDialog({ kind: "delete", names: selectedNames })}
              >
                <Trans>Delete</Trans>
              </Button>
            )}
          </div>
          {caps.compress && selectedNames.length > MAX_BATCH_ITEMS && (
            <p id={compressLimitId} className="basis-full text-sm text-muted-foreground">
              <Trans>At most 100 entries can be compressed into one archive.</Trans>
            </p>
          )}
          {remainder && caps.readContent && selectedNames.length > MAX_BATCH_ITEMS && (
            <p id={archiveLimitId} className="basis-full text-sm text-muted-foreground">
              <Trans>At most 100 entries can be downloaded as one archive.</Trans>
            </p>
          )}
        </fieldset>
      )}

      {remainder && caps.readContent && (
        <p className="text-xs text-muted-foreground" data-download-hint="">
          <Trans>
            An interrupted download can be resumed in your browser for 10 minutes. After that, start
            it again here.
          </Trans>
        </p>
      )}

      <OperationsPanel api={api} operations={operations} />

      {conflict !== undefined && (
        <UploadConflictDialog
          name={conflict.label}
          canReplace={caps.update}
          onChoose={(choice) => uploads.resolveConflict(conflict.id, choice)}
        />
      )}
      {dialog !== undefined && (
        <BrowserDialog
          dialog={dialog}
          path={path}
          api={api}
          nameText={nameText}
          onClose={() => setDialog(undefined)}
          onSuccess={(text) => {
            setNotice({ kind: "success", text });
            void refresh();
          }}
          finalFocus={afterDialog}
          onRename={runRename}
          onMove={runMove}
          onDelete={runDelete}
          newer={remainder}
          refused={refused}
          onRefusedFormat={(format) =>
            setRefused((current) => ({
              ...current,
              formats: new Set([...current.formats, format]),
            }))
          }
          onRefusedMerge={() => setRefused((current) => ({ ...current, merge: true }))}
          onOperation={operations.track}
          onPullStarted={pullStarted}
          onCreatedFile={(filePath) =>
            void navigate({
              to: "/servers/$serverId/files/edit",
              params: { serverId },
              search: { path: filePath },
            })
          }
        />
      )}
    </section>
  );
}

/** The list while it loads: the table's frame and columns, still empty. */
export function FolderSkeleton({ label }: { label: string }) {
  return (
    <div aria-busy="true" className="overflow-hidden rounded-xl border bg-card shadow-xs">
      <p role="status" className="sr-only">
        {label}
      </p>
      {/* TASK-0268: the skeleton follows the table (name, size, changed, mode). */}
      <div className="h-11 border-b bg-subtle" />
      {[0, 1, 2, 3, 4, 5].map((row) => (
        <div
          key={row}
          className="flex items-center gap-4 border-b px-4 py-3 sm:px-[1.4375rem] last:border-b-0"
        >
          <Skeleton className="size-4" />
          <Skeleton className="h-4 w-48 max-w-[40%]" />
          <Skeleton className="ms-auto h-4 w-14" />
          <Skeleton className="hidden h-4 w-32 sm:block" />
          <Skeleton className="hidden h-4 w-12 md:block" />
        </div>
      ))}
    </div>
  );
}

/**
 * A list checkbox with a 24 px hit area (WCAG 2.2 SC 2.5.8) around the 16 px
 * box, 40 px on a coarse pointer; the label wraps the box, so a click
 * anywhere inside toggles it.
 */
function CheckboxHit({
  label,
  checked,
  disabled,
  onChange,
}: {
  label: string;
  checked: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
}) {
  return (
    <label className="flex size-6 cursor-pointer items-center justify-center rounded-sm pointer-coarse:-my-2 pointer-coarse:size-10">
      <input
        type="checkbox"
        className="size-4 accent-primary"
        aria-label={label}
        checked={checked}
        disabled={disabled}
        onChange={(event) => onChange(event.target.checked)}
      />
    </label>
  );
}

function SortHeader({
  label,
  sortKey,
  sort,
  onSort,
  className,
}: {
  label: string;
  sortKey: SortKey;
  sort: Sort;
  onSort: (key: SortKey) => void;
  className?: string;
}) {
  const active = sort.key === sortKey;
  return (
    <th
      scope="col"
      aria-sort={active ? sort.direction : undefined}
      className={cn("py-1 pe-2 font-medium", className)}
    >
      <button
        type="button"
        onClick={() => onSort(sortKey)}
        className={cn(
          "inline-flex min-h-8 items-center gap-1 rounded-sm transition-colors hover:text-foreground",
          active && "text-foreground",
        )}
      >
        {label}
        {active &&
          (sort.direction === "ascending" ? (
            <ArrowUpIcon aria-hidden="true" className="size-3.5" />
          ) : (
            <ArrowDownIcon aria-hidden="true" className="size-3.5" />
          ))}
      </button>
    </th>
  );
}

/** The three folder actions keep one row on the narrowest phones without the menu chevrons. */
const narrowMenuButton = "max-[22.4375rem]:[&_[data-icon=inline-end]]:hidden";

/** A finger may hit anywhere in the height of the row, not only the word. */
const nameLinkClass =
  "break-all underline-offset-4 hover:underline pointer-coarse:relative pointer-coarse:after:absolute pointer-coarse:after:-inset-x-1 pointer-coarse:after:-inset-y-3";

/** One row; memoized, so selecting another entry does not re-render it (WEB-12). */
const EntryRow = memo(function EntryRow({
  entry,
  api,
  caps,
  dir,
  now,
  selected,
  onToggle,
  onAction,
  onDownload,
  onCopy,
  newer,
  removalList,
}: {
  entry: FileEntry;
  api: FilesApi;
  caps: FilesCapabilities;
  dir: string;
  /** The minute clock for the relative "Modified" time. */
  now: number;
  selected: boolean;
  onToggle: (name: string, on: boolean) => void;
  onAction: (dialog: DialogState) => void;
  onDownload: (name: string) => void;
  /** SPEC-0014 D10; undefined when copying is not available. */
  onCopy: ((name: string) => void) | undefined;
  /** Offer "Extract" for the archives only newer nodes read too. */
  newer: boolean;
  /** The list of `useRemovalFocus`; a string, so the memoized row stays as it is. */
  removalList: string;
}) {
  const { t, i18n } = useLingui();
  const navigate = useNavigate();
  const serverId = api.serverId;
  const path = childPath(dir, entry.name);
  const isDir = entry.type === "directory";
  const isFile = entry.type === "file";
  const isLink = entry.type === "symlink";
  // TASK-0438: a link has no size of its own; its note sits by the name, so
  // the narrow size column never wraps.
  const sizeLabel = isDir
    ? t`Folder`
    : isLink
      ? undefined
      : entry.type === "other"
        ? t`Special file`
        : formatBytes(entry.size, i18n.locale);
  const modified = (
    <time dateTime={entry.modified_at} title={formatDateTime(entry.modified_at, i18n.locale)}>
      {formatListTime(entry.modified_at, i18n.locale, now)}
    </time>
  );

  let name: ReactNode;
  if (entry.addressable && isDir) {
    name = (
      <Link
        to="/servers/$serverId/files"
        params={{ serverId }}
        search={{ path }}
        className={cn(nameLinkClass, "font-medium")}
      >
        {entry.name}
      </Link>
    );
  } else if (entry.addressable && isFile && caps.readContent) {
    name = (
      <Link
        to="/servers/$serverId/files/edit"
        params={{ serverId }}
        search={{ path }}
        className={nameLinkClass}
      >
        {entry.name}
      </Link>
    );
  } else {
    name = <span className="break-all">{entry.name}</span>;
  }

  const actions: ReactNode[] = [];
  if (entry.addressable) {
    if (isDir) {
      actions.push(
        <DropdownMenuItem
          key="open"
          onClick={() =>
            void navigate({
              to: "/servers/$serverId/files",
              params: { serverId },
              search: { path },
            })
          }
        >
          <Trans>Open</Trans>
        </DropdownMenuItem>,
      );
    }
    if (isFile && caps.readContent) {
      actions.push(
        <DropdownMenuItem
          key="edit"
          onClick={() =>
            void navigate({
              to: "/servers/$serverId/files/edit",
              params: { serverId },
              search: { path },
            })
          }
        >
          <Trans>Edit</Trans>
        </DropdownMenuItem>,
        <DropdownMenuItem key="download" onClick={() => onDownload(entry.name)}>
          <Trans>Download</Trans>
        </DropdownMenuItem>,
      );
    }
    if (isFile && onCopy !== undefined) {
      actions.push(
        <DropdownMenuItem key="copy" onClick={() => onCopy(entry.name)}>
          <Trans>Make a copy</Trans>
        </DropdownMenuItem>,
      );
    }
    if (caps.update) {
      actions.push(
        <DropdownMenuItem key="rename" onClick={() => onAction({ kind: "rename", entry })}>
          <Trans>Rename</Trans>
        </DropdownMenuItem>,
        <DropdownMenuItem
          key="move"
          onClick={() => onAction({ kind: "move", names: [entry.name] })}
        >
          <Trans>Move</Trans>
        </DropdownMenuItem>,
      );
      if (isDir || isFile) {
        actions.push(
          <DropdownMenuItem key="mode" onClick={() => onAction({ kind: "mode", entry })}>
            <Trans>Change permissions</Trans>
          </DropdownMenuItem>,
        );
      }
    }
    if (caps.compress && (isDir || isFile)) {
      actions.push(
        <DropdownMenuItem
          key="compress"
          onClick={() => onAction({ kind: "compress", names: [entry.name] })}
        >
          <Trans>Compress</Trans>
        </DropdownMenuItem>,
      );
    }
    if (
      caps.extract &&
      isFile &&
      (isArchiveName(entry.name) || (newer && newerArchiveSuffix(entry.name) !== undefined))
    ) {
      actions.push(
        <DropdownMenuItem key="extract" onClick={() => onAction({ kind: "extract", entry })}>
          <Trans>Extract</Trans>
        </DropdownMenuItem>,
      );
    }
    if (caps.delete) {
      if (actions.length > 0) actions.push(<DropdownMenuSeparator key="separator" />);
      actions.push(
        <DropdownMenuItem
          key="delete"
          onClick={() => onAction({ kind: "delete", names: [entry.name] })}
        >
          <Trans>Delete</Trans>
        </DropdownMenuItem>,
      );
    }
  }

  return (
    <tr
      data-entry={entry.name}
      className={cn(
        "border-b align-top transition-colors last:border-b-0 hover:bg-subtle",
        selected && "bg-info-soft hover:bg-info-soft",
      )}
    >
      <td className="table-inset py-1.5 pe-2 pointer-coarse:ps-2 pointer-coarse:pe-0 pointer-coarse:py-2 sm:pointer-coarse:py-4">
        {entry.addressable && (
          <CheckboxHit
            label={t`Select ${entry.name}`}
            checked={selected}
            onChange={(on) => onToggle(entry.name, on)}
          />
        )}
      </td>
      <td className="min-w-0 py-2 pe-2 pointer-coarse:py-2.5 sm:pointer-coarse:py-4.5">
        <div className="flex min-w-0 items-start gap-2">
          <span className="mt-0.5 text-muted-foreground">{entryIcon(entry)}</span>
          <div className="flex min-w-0 flex-col gap-0.5">
            {isLink ? (
              <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">
                {name}
                <span className="text-xs text-muted-foreground">{t`Link (not followed)`}</span>
              </span>
            ) : (
              name
            )}
            {!entry.addressable && (
              <span className="text-xs text-muted-foreground">
                <Trans>
                  This name is not supported. Delete the folder that contains it to remove it.
                </Trans>
              </span>
            )}
            <span className="flex flex-wrap gap-x-1 text-xs text-muted-foreground sm:hidden">
              {sizeLabel !== undefined && (
                <>
                  <span>{sizeLabel}</span>
                  <span aria-hidden="true">·</span>
                </>
              )}
              {modified}
            </span>
          </div>
        </div>
      </td>
      <td className="hidden py-2 pe-6 text-end tabular-nums pointer-coarse:py-2.5 sm:pointer-coarse:py-4.5 sm:table-cell">
        {sizeLabel ?? (
          <span className="text-muted-foreground">
            <span aria-hidden="true">–</span>
            <span className="sr-only">{t`No size`}</span>
          </span>
        )}
      </td>
      <td className="hidden py-2 pe-2 whitespace-nowrap text-muted-foreground tabular-nums pointer-coarse:py-2.5 sm:pointer-coarse:py-4.5 md:table-cell">
        {modified}
      </td>
      <td className="hidden py-2 pe-2 rtl:ps-2 rtl:pe-0 font-mono text-sm text-muted-foreground pointer-coarse:py-2.5 sm:pointer-coarse:py-4.5 lg:table-cell">
        {entry.mode}
      </td>
      <td className="table-inset py-1 ps-0 text-end pointer-coarse:py-1.5">
        {actions.length > 0 && (
          <span className="contents" data-removal-list={removalList} data-removal-row={entry.name}>
            <RowMenu dense label={t`Actions for ${entry.name}`} contentClassName="min-w-44">
              {actions}
            </RowMenu>
          </span>
        )}
      </td>
    </tr>
  );
});

/** The server's disk usage against its quota, beside the filter (readable without scrolling). */
function UsageLine({ usage, now, className }: { usage: Usage; now: number; className?: string }) {
  const { t, i18n } = useLingui();
  const quota = formatBytes(usage.quota_bytes, i18n.locale);
  const at = usage.reconciled_at;
  const when = at !== null ? formatListTime(at, i18n.locale, now) : undefined;
  return (
    <div className={cn("flex min-w-0 flex-col gap-1", className)} data-files-usage="">
      <dl>
        <UsageMeter
          term={t`Disk usage`}
          metric="disk"
          usage={{
            value: formatBytes(usage.used_bytes, i18n.locale),
            limit: `/ ${quota}`,
            share: Math.min(100, (usage.used_bytes / Math.max(usage.quota_bytes, 1)) * 100),
          }}
        />
      </dl>
      <p className="text-xs text-muted-foreground">
        {at !== null && when !== undefined ? (
          <Trans>
            As of{" "}
            <time dateTime={at} title={formatDateTime(at, i18n.locale)}>
              {when}
            </time>
          </Trans>
        ) : (
          <Trans>Not checked yet</Trans>
        )}
      </p>
    </div>
  );
}

function BrowserDialog({
  dialog,
  path,
  api,
  nameText,
  onClose,
  onSuccess,
  finalFocus,
  onRename,
  onMove,
  onDelete,
  newer,
  refused,
  onRefusedFormat,
  onRefusedMerge,
  onOperation,
  onPullStarted,
  onCreatedFile,
}: {
  dialog: DialogState;
  path: string;
  api: FilesApi;
  nameText: ReturnType<typeof useNameProblemText>;
  onClose: () => void;
  onSuccess: (text: string) => void;
  finalFocus: FocusTarget;
  onRename: (from: string, to: string) => Promise<void>;
  onMove: (names: string[], target: (name: string) => string) => Promise<void>;
  onDelete: (names: string[]) => Promise<void>;
  /** The node is current, so what came with newer nodes is offered. */
  newer: boolean;
  refused: Refused;
  onRefusedFormat: (format: ArchiveFormat) => void;
  onRefusedMerge: () => void;
  /** `source`: the archive an extraction reads. */
  onOperation: (operation: FileOperation, source?: string) => void;
  onPullStarted: (operation: FileOperation) => void;
  onCreatedFile: (path: string) => void;
}) {
  const { t } = useLingui();
  const [format, setFormat] = useState<ArchiveFormat>("tar.gz");
  const [formatError, setFormatError] = useState<string | undefined>(undefined);
  const formatRef = useRef<HTMLSelectElement>(null);
  const validateName = (value: string) => nameText(nameProblem(value));

  switch (dialog.kind) {
    case "mkdir":
      return (
        <InputDialog
          title={t`New folder`}
          label={t`Folder name`}
          initialValue=""
          submitLabel={t`Create folder`}
          pendingLabel={t`Creating…`}
          validate={validateName}
          onClose={onClose}
          onSubmit={async (name) => {
            await api.createDirectory(childPath(path, name));
            onSuccess(t`Created the folder ${name}.`);
          }}
        />
      );
    case "newfile":
      return (
        <InputDialog
          title={t`New file`}
          label={t`File name`}
          initialValue=""
          submitLabel={t`Create and edit`}
          pendingLabel={t`Creating…`}
          validate={validateName}
          onClose={onClose}
          onSubmit={async (name) => {
            const filePath = childPath(path, name);
            await api.writeContent({ path: filePath, mode: "create", body: "" });
            onCreatedFile(filePath);
          }}
        />
      );
    case "rename": {
      const from = dialog.entry.name;
      return (
        <InputDialog
          title={t`Rename ${from}`}
          label={t`New name`}
          initialValue={from}
          submitLabel={t`Rename`}
          pendingLabel={t`Renaming…`}
          validate={(value) =>
            validateName(value) ?? (value === from ? t`Enter a different name.` : undefined)
          }
          onClose={onClose}
          finalFocus={finalFocus}
          onSubmit={(name) => onRename(from, name)}
        />
      );
    }
    case "move": {
      const names = dialog.names;
      return (
        <InputDialog
          title={names.length === 1 ? t`Move ${names[0] ?? ""}` : t`Move ${names.length} entries`}
          description={t`Enter the target folder relative to the server files, for example “plugins/old”. Use “.” for the top folder. The folder must exist.`}
          label={t`Target folder`}
          initialValue={path}
          submitLabel={t`Move`}
          pendingLabel={t`Moving…`}
          monospace
          validate={(value) => {
            const problem = nameText(folderPathProblem(value));
            if (problem !== undefined) return problem;
            if (value === path) return t`The entries are already in this folder.`;
            if (names.some((name) => isWithin(value, childPath(path, name)))) {
              return t`A folder cannot be moved into itself.`;
            }
            return undefined;
          }}
          onClose={onClose}
          finalFocus={finalFocus}
          onSubmit={(target) => onMove(names, (name) => childPath(target, name))}
        />
      );
    }
    case "mode": {
      const entry = dialog.entry;
      return (
        <InputDialog
          title={t`Permissions of ${entry.name}`}
          description={t`Three octal digits for owner, group and others, for example 644 for files or 755 for folders and scripts.`}
          label={t`Permissions (octal)`}
          initialValue={entry.mode.replace(/^0(?=[0-7]{3}$)/, "")}
          submitLabel={t`Change permissions`}
          pendingLabel={t`Changing…`}
          inputMode="numeric"
          monospace
          validate={(value) =>
            MODE_PATTERN.test(value)
              ? undefined
              : t`Enter three octal digits (0–7), for example 644.`
          }
          onClose={onClose}
          onSubmit={async (mode) => {
            const updated = await api.changeMode(childPath(path, entry.name), mode);
            onSuccess(t`The permissions of ${entry.name} are now ${updated.mode}.`);
          }}
        />
      );
    }
    case "compress": {
      const names = dialog.names;
      const suggested = names.length === 1 ? (names[0] ?? "archive") : "archive";
      return (
        <InputDialog
          title={
            names.length === 1 ? t`Compress ${names[0] ?? ""}` : t`Compress ${names.length} entries`
          }
          description={t`The archive is created in this folder. The file extension is added for you.`}
          label={t`Archive name`}
          initialValue={suggested}
          submitLabel={t`Compress`}
          pendingLabel={t`Starting…`}
          validate={(value) => validateName(`${value}.${format}`)}
          onClose={onClose}
          onSubmit={async (name) => {
            const refuse = () => {
              setFormatError(
                t`This node cannot create ${format} archives yet. Choose tar.gz or zip.`,
              );
              formatRef.current?.focus();
              return new ShownInField();
            };
            setFormatError(undefined);
            if (refused.formats.has(format)) throw refuse();
            let operation: FileOperation;
            try {
              operation = await api.compress(
                names.map((entryName) => childPath(path, entryName)),
                childPath(path, `${name}.${format}`),
                format,
              );
            } catch (error) {
              if (!refusedField(error, "/format")) throw error;
              onRefusedFormat(format);
              throw refuse();
            }
            onOperation(operation);
            onSuccess(t`Compressing started. The archive appears when it is done.`);
          }}
        >
          <ArchiveFormatField
            value={format}
            onChange={(next) => {
              setFormat(next);
              setFormatError(undefined);
            }}
            newer={newer}
            refused={refused.formats}
            error={formatError}
            selectRef={formatRef}
          />
        </InputDialog>
      );
    }
    case "extract": {
      const archive = childPath(path, dialog.entry.name);
      return (
        <ExtractDialog
          name={dialog.entry.name}
          folder={path}
          newer={newer}
          mergeRefused={refused.merge}
          onMergeRefused={onRefusedMerge}
          onClose={onClose}
          onSubmit={async (target, mode) => {
            const merge = mode === "merge";
            const operation = await api.extract(
              archive,
              merge ? target : childPath(path, target),
              mode,
            );
            onOperation(operation, archive);
            const folder = target === ROOT_PATH ? "/" : visibleName(target);
            onSuccess(
              merge
                ? t`Extracting into ${folder} started. The files appear there when it is done.`
                : t`Extracting started. The folder appears when it is done.`,
            );
          }}
        />
      );
    }
    case "pull":
      return <PullDialog api={api} path={path} onClose={onClose} onStarted={onPullStarted} />;
    case "delete":
      return (
        <DeleteDialog
          names={dialog.names}
          finalFocus={finalFocus}
          onClose={onClose}
          onConfirm={() => onDelete(dialog.names)}
        />
      );
  }
}
