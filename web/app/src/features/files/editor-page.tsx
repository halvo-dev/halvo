import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useBlocker } from "@tanstack/react-router";
import { CircleAlertIcon, DownloadIcon, SaveIcon } from "lucide-react";
import { type ReactNode, useCallback, useEffect, useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { NodeTrustHint } from "@/components/node-trust-hint";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { selectClass } from "@/components/ui/control";
import { Skeleton } from "@/components/ui/skeleton";
import { BackLink } from "@/features/admin/admin-ui";
import { RestoreBanner } from "@/features/backups/backup-ui";
import {
  CodeEditor,
  type EditorHandle,
  supportsShadowEditor,
  TextareaEditor,
} from "@/features/files/code-editor";
import { type EntryList, isDaemonError } from "@/features/files/daemon";
import { DraftHint, EditorDraftNotice } from "@/features/files/draft-notice";
import { fileErrorMessage, fileProblemMessage } from "@/features/files/file-messages";
import type { FilesApi } from "@/features/files/files-api";
import { ConnectionLostAlert, FilesUnavailable } from "@/features/files/files-page";
import { filesKeys } from "@/features/files/files-queries";
import {
  chooseLanguage,
  chosenLanguage,
  detectLanguage,
  isLanguageId,
  LANGUAGE_IDS,
  LANGUAGE_NAMES,
  type LanguageId,
} from "@/features/files/languages";
import { baseName, parentPath } from "@/features/files/paths";
import { hasParityRemainder } from "@/features/files/remainder";
import { useFileDraft } from "@/features/files/use-file-draft";
import { useFilesApi } from "@/features/files/use-files-api";
import { NodeMaintenanceBanner } from "@/features/servers/node-maintenance-banner";
import { PowerFailure } from "@/features/servers/power-failure";
import { ServerHeader, useServerMissing } from "@/features/servers/server-frame";
import { isRestoring, serverQueryOptions } from "@/features/servers/server-queries";
import { ServerTabs } from "@/features/servers/server-tabs";
import { SuspendedBanner } from "@/features/servers/server-ui";
import { saveTextFile } from "@/lib/download";
import { regionFocusClass } from "@/lib/focus";
import { formatBytes } from "@/lib/format";
import { isNodeCertificateError } from "@/lib/node-trust";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** `refused`: the node returns less than the panel says, because it has not applied a change yet. */
export type NotEditableReason = "too_large" | "refused" | "not_utf8" | "binary";

export type Decoded =
  | { kind: "text"; text: string }
  | { kind: "not_editable"; reason: NotEditableReason };

/** Editable = at most `maxBytes`, valid UTF-8, no NUL (§ 7.6). A BOM is kept as it is. */
export function decodeEditable(bytes: ArrayBuffer, maxBytes: number): Decoded {
  if (bytes.byteLength > maxBytes) return { kind: "not_editable", reason: "too_large" };
  let text: string;
  try {
    text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
  } catch {
    return { kind: "not_editable", reason: "not_utf8" };
  }
  if (text.includes("\u0000")) return { kind: "not_editable", reason: "binary" };
  return { kind: "text", text };
}

type Loaded =
  | { kind: "loading" }
  | { kind: "text"; text: string; etag: string | null; version: number }
  | { kind: "not_editable"; reason: NotEditableReason; maxBytes: number }
  /** It stays while "Try again" reads the file once more (`retrying`). */
  | { kind: "error"; error: unknown; retrying?: boolean };

/**
 * The editor fills the screen below the header, the tabs and its toolbar, so
 * the page itself does not scroll; a small window keeps a usable height.
 */
const editorVarClass =
  "min-w-0 [--code-editor-height:max(20rem,calc(100svh-24rem))] max-sm:[--code-editor-height:max(18rem,72svh)]";
const editorHeightClass = "h-[max(20rem,calc(100svh-24rem))] max-sm:h-[max(18rem,72svh)]";

/** Saves a text as a local file ("Download my version"); no token or server involved. */
function saveLocally(text: string, name: string): void {
  saveTextFile(name, text, "text/plain;charset=utf-8");
}

/** `/servers/$serverId/files/edit?path=<file>` (§ 7.6). */
export function EditorPage({ serverId, path }: { serverId: string; path: string }) {
  const { t } = useLingui();
  const server = useQuery(serverQueryOptions(serverId));
  const missing = useServerMissing(server);
  const { state, retry, reconnect } = useFilesApi(serverId);
  const user = useCurrentUser();
  const name = baseName(path);

  if (missing) {
    return (
      <>
        <ServerHeader title={t`Server not found`} server={undefined} />
        <FilesUnavailable error={server.error} onRetry={retry} />
      </>
    );
  }
  let body: ReactNode;
  if (state.kind === "loading") {
    body = <EditorSkeleton />;
  } else if (state.kind === "error") {
    body = (
      <div className="min-w-0 basis-full">
        <FilesUnavailable error={state.error} onRetry={retry} retrying={state.retrying} />
      </div>
    );
  } else {
    // The editor stays mounted when the tokens are lost: its buffer and its
    // unsaved-changes guard do not depend on token state (review finding 3).
    body = (
      <FileEditor
        api={state.api}
        path={path}
        userId={user?.id}
        lost={state.lost}
        onReconnect={reconnect}
        restoring={server.data !== undefined && isRestoring(server.data)}
        resumable={hasParityRemainder(server.data)}
      />
    );
  }
  return (
    <>
      {/* TASK-0298 (P-02): the server header, with the file as the page. */}
      <ServerHeader
        title={name}
        server={server.data}
        serverName={server.data?.name ?? t`Server`}
        trail={[
          {
            label: t`Files`,
            link: (
              <Link
                to="/servers/$serverId/files"
                params={{ serverId }}
                search={{ path: parentPath(path) }}
                className="rounded-sm hover:text-foreground hover:underline hover:underline-offset-4"
              >
                <Trans>Files</Trans>
              </Link>
            ),
          },
          { label: name },
        ]}
      />
      <ServerTabs serverId={serverId} server={server.data} />
      {server.data !== undefined && <PowerFailure server={server.data} />}
      {server.data !== undefined && <SuspendedBanner server={server.data} />}
      {server.data !== undefined && <RestoreBanner server={server.data} />}
      {server.data !== undefined && <NodeMaintenanceBanner server={server.data} />}
      {/* One toolbar row: the way back, then what the open file brings (state,
          options, actions). The link stays mounted while the file loads. */}
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-3 max-sm:gap-y-1.5">
        <BackLink
          to="/servers/$serverId/files"
          params={{ serverId }}
          search={{ path: parentPath(path) }}
          className="mb-0 self-center max-[22.4375rem]:[&>span]:sr-only"
        >
          <Trans>Back to the folder</Trans>
        </BackLink>
        {body}
      </div>
    </>
  );
}

function EditorSkeleton() {
  const { t } = useLingui();
  return (
    <div aria-busy="true" className="flex min-w-0 basis-full flex-col">
      <p role="status" className="sr-only">
        {t`Opening the file…`}
      </p>
      <Skeleton className={cn("w-full", editorHeightClass)} />
    </div>
  );
}

/** The highlighting of the open file: by its name, or what the person picks (TASK-0588 AC-01). */
function LanguageField({
  fileName,
  value,
  onChange,
}: {
  fileName: string;
  value: LanguageId | undefined;
  onChange: (value: LanguageId | undefined) => void;
}) {
  const { t } = useLingui();
  const id = useId();
  const nameOf = (language: LanguageId) =>
    language === "plain" ? t`Plain text` : LANGUAGE_NAMES[language];
  const detected = nameOf(detectLanguage(fileName));
  return (
    <div className="flex min-w-0 items-center gap-2 text-sm max-sm:order-1">
      {/* Phones: the choice and the Tab option share one row; "Automatic (…)" speaks for itself. */}
      <label htmlFor={id} className="max-sm:sr-only">
        <Trans>Language</Trans>
      </label>
      <select
        id={id}
        // A long choice is cut on phones, so the Tab option stays in the same row.
        className={cn(selectClass, "w-auto truncate max-sm:max-w-44")}
        value={value ?? "auto"}
        onChange={(event) => {
          const next = event.target.value;
          onChange(isLanguageId(next) ? next : undefined);
        }}
      >
        <option value="auto">{t`Automatic (${detected})`}</option>
        {LANGUAGE_IDS.map((language) => (
          <option key={language} value={language}>
            {nameOf(language)}
          </option>
        ))}
      </select>
    </div>
  );
}

function FileEditor({
  api,
  path,
  userId,
  lost,
  onReconnect,
  restoring = false,
  resumable = false,
}: {
  api: FilesApi;
  path: string;
  /** Whose drafts of new files this browser keeps (TASK-0588 AC-02). */
  userId: string | undefined;
  lost: unknown;
  onReconnect: () => Promise<void>;
  /** SPEC-0006 D32: saving waits for the restore; the buffer stays as it is. */
  restoring?: boolean;
  /** SPEC-0014 D34, D56: downloads through a download session (not on an outdated node). */
  resumable?: boolean;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const id = useId();
  const name = baseName(path);
  const canSave = api.capabilities.update;
  const connected = lost === undefined;
  const connectedRef = useRef(connected);
  connectedRef.current = connected;
  const restoringRef = useRef(restoring);
  restoringRef.current = restoring;
  const [loaded, setLoaded] = useState<Loaded>({ kind: "loading" });
  const [generation, setGeneration] = useState(0);
  const [dirty, setDirty] = useState(false);
  const dirtyRef = useRef(false);
  // Counts document changes; a save marks only the revision it sent as saved.
  const revisionRef = useRef(0);
  const [saving, setSaving] = useState(false);
  const savingRef = useRef(false);
  const [status, setStatus] = useState<string | undefined>(undefined);
  const [saveError, setSaveError] = useState<string | undefined>(undefined);
  // The text outgrew the editor: only a local copy keeps it.
  const [saveTooLarge, setSaveTooLarge] = useState(false);
  const [conflict, setConflict] = useState(false);
  const [tabIndents, setTabIndents] = useState(false);
  const handle = useRef<EditorHandle | null>(null);
  const focusEditor = useRef(false);
  const problemRef = useRef<HTMLDivElement>(null);
  const etagRef = useRef<string | null>(null);
  const again = useRef(false);
  const [useShadow] = useState(supportsShadowEditor);
  const [choice, setChoice] = useState(() => ({
    path,
    language: chosenLanguage(api.serverId, path),
  }));
  const language = choice.path === path ? choice.language : chosenLanguage(api.serverId, path);
  const draft = useFileDraft(userId, api.serverId, path, handle);
  const {
    opened: draftOpened,
    changed: draftChanged,
    abandoned: draftAbandoned,
    saved: draftSaved,
  } = draft;

  const markDirty = useCallback((value: boolean) => {
    dirtyRef.current = value;
    setDirty(value);
  }, []);

  useEffect(() => {
    void generation;
    const controller = new AbortController();
    const retrying = again.current;
    again.current = false;
    markDirty(false);
    // The file list knows the size: a file above the limit is not requested. After
    // a reload of the page, or from another link, the node answers instead.
    const size = queryClient
      .getQueryData<EntryList>(filesKeys.entries(api.serverId, parentPath(path)))
      ?.entries.find((entry) => entry.name === baseName(path))?.size;
    if (size !== undefined && size > api.editorMaxBytes) {
      draftOpened(undefined);
      setLoaded({ kind: "not_editable", reason: "too_large", maxBytes: api.editorMaxBytes });
      return;
    }
    setLoaded((current) =>
      retrying && current.kind === "error" ? { ...current, retrying } : { kind: "loading" },
    );
    api
      .readContent(path, controller.signal)
      .then((content) => {
        const maxBytes = api.editorMaxBytes;
        const decoded = decodeEditable(content.bytes, maxBytes);
        etagRef.current = content.etag;
        // From "Try again" into the text, not to the buttons above it.
        if (retrying && problemRef.current?.contains(document.activeElement)) {
          focusEditor.current = true;
        }
        draftOpened(decoded.kind === "text" ? decoded.text : undefined);
        setLoaded(
          decoded.kind === "text"
            ? { kind: "text", text: decoded.text, etag: content.etag, version: Date.now() }
            : { ...decoded, maxBytes },
        );
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return;
        draftOpened(undefined);
        setLoaded(
          isDaemonError(error, "file_too_large")
            ? {
                kind: "not_editable",
                reason: size === undefined ? "too_large" : "refused",
                maxBytes: api.editorMaxBytes,
              }
            : { kind: "error", error },
        );
      });
    return () => controller.abort();
  }, [api, path, generation, markDirty, draftOpened, queryClient]);

  function readAgain() {
    again.current = true;
    setGeneration((value) => value + 1);
  }

  // Unsaved changes are guarded on navigation and on leaving the page (§ 7.6).
  useBlocker({
    shouldBlockFn: () => {
      if (!dirtyRef.current) return false;
      if (!window.confirm(t`Discard your unsaved changes?`)) return true;
      draftAbandoned();
      return false;
    },
    enableBeforeUnload: () => dirtyRef.current,
  });

  const save = useCallback(
    async (overwrite = false) => {
      if (
        !canSave ||
        !connectedRef.current ||
        restoringRef.current ||
        savingRef.current ||
        handle.current === null
      ) {
        return;
      }
      const text = handle.current.getValue();
      const revision = revisionRef.current;
      setSaveError(undefined);
      setSaveTooLarge(false);
      setStatus(undefined);
      // The node takes the same request for an upload, so only the editor keeps this limit.
      const maxBytes = api.editorMaxBytes;
      if (new Blob([text]).size > maxBytes) {
        const limit = formatBytes(maxBytes, i18n.locale);
        setConflict(false);
        setSaveError(t`The text is larger than ${limit}. The editor cannot save larger files.`);
        setSaveTooLarge(true);
        return;
      }
      savingRef.current = true;
      setSaving(true);
      try {
        const etag = etagRef.current;
        const result = await api.writeContent({
          path,
          mode: "replace",
          body: text,
          ...(!overwrite && etag !== null ? { ifMatch: etag } : {}),
        });
        etagRef.current = result.etag;
        setConflict(false);
        // Text typed while the request was in flight was not sent: it stays unsaved.
        if (revisionRef.current === revision) {
          markDirty(false);
          setStatus(t`Saved.`);
        }
        draftSaved(text, revisionRef.current === revision);
      } catch (error) {
        if (isDaemonError(error, "file_changed")) setConflict(true);
        // The buffer stays as it is on every error (§ 7.6).
        else setSaveError(fileErrorMessage(i18n, error));
      } finally {
        savingRef.current = false;
        setSaving(false);
      }
    },
    [api, canSave, draftSaved, i18n, markDirty, path, t],
  );

  const saveRef = useRef(save);
  saveRef.current = save;
  const onSave = useCallback(() => void saveRef.current(), []);
  const onChange = useCallback(() => {
    revisionRef.current += 1;
    if (!dirtyRef.current) markDirty(true);
    setStatus(undefined);
    draftChanged();
  }, [markDirty, draftChanged]);

  /** The kept text replaces what the editor shows; nothing is sent before a save. */
  function restoreDraft(text: string) {
    if (dirtyRef.current && !window.confirm(t`Discard your unsaved changes?`)) return;
    setLoaded({ kind: "text", text, etag: etagRef.current, version: Date.now() });
    revisionRef.current += 1;
    markDirty(true);
    setStatus(undefined);
    draft.restored();
    focusEditor.current = true;
  }

  // The notice with the button that had the focus is gone: go on in the text.
  useEffect(() => {
    if (!focusEditor.current) return;
    focusEditor.current = false;
    if (handle.current !== null) handle.current.focus();
    else problemRef.current?.focus();
  });

  // Ctrl/Cmd+S also saves while focus is outside the editor.
  useEffect(() => {
    const listener = (event: KeyboardEvent) => {
      // The editor handles its own shortcut and marks the event as handled.
      if (event.defaultPrevented) return;
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "s") {
        event.preventDefault();
        onSave();
      }
    };
    window.addEventListener("keydown", listener);
    return () => window.removeEventListener("keydown", listener);
  }, [onSave]);

  if (loaded.kind === "loading") return <EditorSkeleton />;
  const offer = draft.offer;
  const draftNotice = offer !== undefined && (
    <EditorDraftNotice
      draft={offer}
      missing={loaded.kind === "error" && isDaemonError(loaded.error, "not_found")}
      hasContent={draft.savedOther || (loaded.kind === "text" && loaded.text !== "")}
      onRestore={canSave && loaded.kind === "text" ? () => restoreDraft(offer.text) : undefined}
      onDownload={() => saveLocally(offer.text, name)}
      onDiscard={() => {
        draft.discard();
        focusEditor.current = true;
      }}
    />
  );
  if (loaded.kind === "error") {
    if (isNodeCertificateError(loaded.error)) {
      return (
        <div ref={problemRef} className="min-w-0 basis-full">
          <NodeTrustHint
            origin={loaded.error.origin}
            onRetry={readAgain}
            retrying={loaded.retrying ?? false}
          />
        </div>
      );
    }
    // SPEC-0014 D15: a file the egg's denylist covers; trying again cannot help.
    const denied = isDaemonError(loaded.error, "file_denied");
    return (
      <div
        ref={problemRef}
        tabIndex={-1}
        className={cn("flex min-w-0 basis-full flex-col gap-3", regionFocusClass)}
      >
        {draftNotice}
        <LoadError
          data-file-denied={denied ? "" : undefined}
          title={
            denied
              ? t`The egg of this server blocks access to this file`
              : t`The file could not be opened`
          }
          description={
            denied
              ? t`The server's egg lists this file as protected, so it cannot be opened, changed or downloaded here. An admin can change the egg's file denylist.`
              : fileErrorMessage(i18n, loaded.error)
          }
          {...(denied ? {} : { onRetry: readAgain, retrying: loaded.retrying })}
        />
      </div>
    );
  }
  if (loaded.kind === "not_editable") {
    const editableMax = formatBytes(loaded.maxBytes, i18n.locale);
    const reason =
      loaded.reason === "too_large"
        ? t`The file is larger than ${editableMax}.`
        : loaded.reason === "refused"
          ? fileProblemMessage(i18n, "file_too_large")
          : loaded.reason === "binary"
            ? t`The file contains binary data.`
            : t`The file is not valid UTF-8 text.`;
    return (
      <div
        ref={problemRef}
        tabIndex={-1}
        className={cn("flex min-w-0 basis-full flex-col gap-3", regionFocusClass)}
      >
        {draftNotice}
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>This file cannot be edited in the browser</Trans>
          </AlertTitle>
          <AlertDescription className="flex flex-col items-start gap-3">
            <p>{reason}</p>
            {api.capabilities.readContent && (
              <Button variant="outline" onClick={() => void api.download(path, { resumable })}>
                <DownloadIcon aria-hidden="true" />
                <Trans>Download</Trans>
              </Button>
            )}
          </AlertDescription>
        </Alert>
      </div>
    );
  }

  const Editor = useShadow ? CodeEditor : TextareaEditor;
  const toggleId = `${id}-tab`;
  return (
    <>
      <div className="flex min-w-0 flex-1 flex-wrap items-center justify-end gap-x-4 gap-y-2 max-sm:contents">
        <p
          role="status"
          className={cn(
            "flex items-center gap-2 text-sm empty:sr-only max-sm:order-1",
            dirty ? "font-medium" : "text-muted-foreground",
          )}
        >
          {dirty && (
            <span aria-hidden="true" className="size-2 shrink-0 rounded-full bg-warning-solid" />
          )}
          {dirty ? t`Unsaved changes` : (status ?? "")}
        </p>
        {/* Phones: one row with the way back; the state and the option below it. */}
        <div className="flex gap-2 max-sm:ms-auto">
          <Button
            variant="outline"
            className="max-sm:w-10 max-sm:px-0 max-sm:pointer-coarse:w-11"
            onClick={() => void api.download(path, { resumable })}
          >
            <DownloadIcon aria-hidden="true" />
            <span className="max-sm:sr-only">
              <Trans>Download</Trans>
            </span>
          </Button>
          {canSave && (
            <Button
              // The accent marks the save that has something to save (DESIGN.md).
              variant={dirty || saving ? "default" : "outline"}
              onClick={() => void save()}
              aria-busy={saving}
              // A running save keeps the focus; save() itself sends only one at a time.
              aria-disabled={saving}
              disabled={!connected || restoring}
              aria-describedby={restoring ? `${id}-restoring` : undefined}
            >
              <SaveIcon aria-hidden="true" />
              {saving ? <Trans>Saving…</Trans> : <Trans>Save</Trans>}
            </Button>
          )}
        </div>
        {useShadow && (
          <LanguageField
            fileName={name}
            value={language}
            onChange={(next) => {
              chooseLanguage(api.serverId, path, next);
              setChoice({ path, language: next });
            }}
          />
        )}
        {/* Last before the text: Tab goes from the option straight into the editor. */}
        <label
          htmlFor={toggleId}
          className="flex min-h-10 items-center gap-2 text-sm max-sm:order-1 max-sm:ms-auto"
        >
          <input
            id={toggleId}
            type="checkbox"
            className="size-4 accent-primary"
            checked={tabIndents}
            onChange={(event) => setTabIndents(event.target.checked)}
          />
          <Trans>Tab inserts indentation</Trans>
        </label>
      </div>
      <div className="flex min-w-0 basis-full flex-col gap-3 max-sm:order-2">
        {!connected && (
          <ConnectionLostAlert error={lost} onReconnect={onReconnect}>
            <Button
              variant="outline"
              onClick={() => saveLocally(handle.current?.getValue() ?? "", name)}
            >
              <DownloadIcon aria-hidden="true" />
              <Trans>Download my version</Trans>
            </Button>
          </ConnectionLostAlert>
        )}
        {draftNotice}
        {restoring && canSave && (
          <p id={`${id}-restoring`} className="text-sm text-muted-foreground">
            <Trans>
              Saving is possible again after the restore. Your changes stay in the editor; download
              your version to keep a copy.
            </Trans>
          </p>
        )}
        {saveError !== undefined && (
          <Alert variant="destructive">
            <CircleAlertIcon aria-hidden="true" />
            <AlertTitle>
              <Trans>The file was not saved</Trans>
            </AlertTitle>
            <AlertDescription>
              <p>{saveError}</p>
              <p>
                <Trans>Your changes are still in the editor.</Trans>
              </p>
              {saveTooLarge && (
                <Button
                  variant="outline"
                  className="mt-2"
                  onClick={() => saveLocally(handle.current?.getValue() ?? "", name)}
                >
                  <DownloadIcon aria-hidden="true" />
                  <Trans>Download my version</Trans>
                </Button>
              )}
            </AlertDescription>
          </Alert>
        )}
        <div className={editorVarClass}>
          <Editor
            key={loaded.version}
            initialValue={loaded.text}
            label={t`Content of ${name}`}
            fileName={name}
            language={language}
            readOnly={!canSave}
            tabIndents={tabIndents}
            onChange={onChange}
            onSave={onSave}
            handleRef={handle}
          />
        </div>
        <p className="text-xs text-muted-foreground">
          {tabIndents ? (
            <Trans>Press Esc, then Tab, to leave the editor with the keyboard.</Trans>
          ) : (
            <Trans>
              Tab moves the focus out of the editor. Turn on “Tab inserts indentation” to indent
              with Tab.
            </Trans>
          )}{" "}
          {canSave ? (
            <Trans>Save with Ctrl+S or ⌘S.</Trans>
          ) : (
            <Trans>You can only view this file.</Trans>
          )}
          {draft.outcome !== undefined && dirty && (
            <>
              {" "}
              <DraftHint outcome={draft.outcome} />
            </>
          )}
        </p>
      </div>
      {conflict && (
        <ConflictDialog
          name={name}
          saving={saving}
          connected={connected}
          onReload={() => {
            setConflict(false);
            markDirty(false);
            draftAbandoned();
            setGeneration((value) => value + 1);
          }}
          onOverwrite={() => void save(true)}
          onDownload={() => saveLocally(handle.current?.getValue() ?? "", name)}
          onClose={() => setConflict(false)}
        />
      )}
    </>
  );
}

/** 412 `file_changed`: "Reload", "Overwrite" or "Download my version" (D35, § 7.6). */
function ConflictDialog({
  name,
  saving,
  connected,
  onReload,
  onOverwrite,
  onDownload,
  onClose,
}: {
  name: string;
  saving: boolean;
  connected: boolean;
  onReload: () => void;
  onOverwrite: () => void;
  onDownload: () => void;
  onClose: () => void;
}) {
  const { t } = useLingui();
  return (
    <AlertDialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <AlertDialogContent size="md">
        <AlertDialogTitle>{t`${name} was changed elsewhere`}</AlertDialogTitle>
        <AlertDialogDescription>
          <Trans>
            Someone changed the file since you opened it, for example over SFTP. “Reload” discards
            your changes, “Overwrite the file” replaces the other version with yours.
          </Trans>
        </AlertDialogDescription>
        <AlertDialogFooter className="sm:flex-wrap">
          <Button variant="outline" onClick={onDownload}>
            <Trans>Download my version</Trans>
          </Button>
          <Button variant="outline" onClick={onReload}>
            <Trans>Reload</Trans>
          </Button>
          <Button
            variant="destructive-solid"
            aria-busy={saving}
            aria-disabled={saving}
            disabled={!connected}
            onClick={onOverwrite}
          >
            <Trans>Overwrite the file</Trans>
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
