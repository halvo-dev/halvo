// SPEC-0014 D10–D14, D25 (TASK-0137, P-UI-05): the file manager remainder —
// name search with the `truncated` note and the pull-from-URL dialog. Copy
// and the archive download are row and selection actions of the browser.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, FileIcon, FolderIcon, LinkIcon, XIcon } from "lucide-react";
import { type FormEvent, type RefObject, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SearchField } from "@/components/ui/search-field";
import { type FileOperation, isDaemonError, type SearchResult } from "@/features/files/daemon";
import { useNameProblemText } from "@/features/files/file-dialogs";
import { fileErrorMessage } from "@/features/files/file-messages";
import type { FilesApi } from "@/features/files/files-api";
import { baseName, nameProblem, parentPath, ROOT_PATH } from "@/features/files/paths";
import { cn } from "@/lib/utils";

/** D11: 3 to 100 characters without control characters. */
export const SEARCH_MIN = 3;
export const SEARCH_MAX = 100;
/** D13 (PullRequest.url): at most 2048 bytes. */
export const PULL_URL_MAX_BYTES = 2048;

// biome-ignore lint/suspicious/noControlCharactersInRegex: control characters are what is refused.
const CONTROL = /[\u0000-\u001f\u007f]/u;
const encoder = new TextEncoder();

export type SearchProblem = "short" | "long" | "control";

export function searchProblem(query: string): SearchProblem | undefined {
  const length = [...query].length;
  if (CONTROL.test(query)) return "control";
  if (length < SEARCH_MIN) return "short";
  if (length > SEARCH_MAX) return "long";
  return undefined;
}

export type UrlProblem = "empty" | "invalid" | "scheme" | "credentials" | "long";

/**
 * The browser's check of a pull URL; the daemon checks the target (S-02,
 * safehttp). Plain http depends on a setting of the node (SPEC-0014 D78) that
 * this page cannot read, so it is let through with a warning and the node decides.
 */
export function pullUrlProblem(value: string): UrlProblem | undefined {
  const trimmed = value.trim();
  if (trimmed === "") return "empty";
  if (encoder.encode(trimmed).length > PULL_URL_MAX_BYTES) return "long";
  let url: URL;
  try {
    url = new URL(trimmed);
  } catch {
    return "invalid";
  }
  if (url.protocol !== "https:" && url.protocol !== "http:") return "scheme";
  if (url.username !== "" || url.password !== "") return "credentials";
  return undefined;
}

/** Whether the address is plain http, read the way the browser reads it. */
export function isPlainHttp(value: string): boolean {
  try {
    return new URL(value).protocol === "http:";
  } catch {
    return false;
  }
}

/** D11: the name search below the open folder. */
export function SearchPanel({ api, path }: { api: FilesApi; path: string }) {
  const { t, i18n } = useLingui();
  const [problem, setProblem] = useState<string | undefined>(undefined);
  const [state, setState] = useState<
    | { kind: "idle" }
    | { kind: "searching"; query: string }
    | { kind: "done"; query: string; result: SearchResult }
    | { kind: "error"; query: string; error: unknown }
  >({ kind: "idle" });
  const controller = useRef<AbortController | undefined>(undefined);
  const resultsRef = useRef<HTMLHeadingElement>(null);

  // A new folder starts without old results; a running search is dropped.
  useEffect(() => {
    void path;
    controller.current?.abort();
    setState({ kind: "idle" });
  }, [path]);
  useEffect(() => () => controller.current?.abort(), []);

  function problemText(value: SearchProblem): string {
    switch (value) {
      case "short":
        return t`Enter at least 3 characters.`;
      case "long":
        return t`Enter at most 100 characters.`;
      case "control":
        return t`The search cannot contain control characters.`;
    }
  }

  function submit(query: string): boolean {
    const found = searchProblem(query);
    setProblem(found === undefined ? undefined : problemText(found));
    if (found !== undefined) return false;
    void run(query);
    return true;
  }

  async function run(query: string) {
    controller.current?.abort();
    const current = new AbortController();
    controller.current = current;
    setState({ kind: "searching", query });
    try {
      const result = await api.search(path, query, current.signal);
      if (current.signal.aborted) return;
      setState({ kind: "done", query, result });
    } catch (error) {
      if (current.signal.aborted) return;
      setState({ kind: "error", query, error });
    }
  }

  function clear() {
    controller.current?.abort();
    setState({ kind: "idle" });
    setProblem(undefined);
  }

  // Focus moves to the results heading once they are shown (not on a timer).
  const shown = state.kind === "done" ? state.result : undefined;
  useEffect(() => {
    if (shown !== undefined) resultsRef.current?.focus();
  }, [shown]);

  const folder = path === ROOT_PATH ? "/" : path;
  // The field takes its cell of the browser's filter row; what it finds spans the row below.
  return (
    <div className="contents [&>:not(search)]:order-last [&>:not(search)]:col-span-full">
      <search aria-label={t`Search file names`} className="min-w-0">
        <SearchField
          label={t`Search names in ${folder} and below`}
          value={state.kind === "idle" ? "" : state.query}
          onSearch={submit}
          maxLength={SEARCH_MAX}
          pending={state.kind === "searching"}
          error={problem}
          actions={
            state.kind !== "idle" && (
              <Button type="button" variant="ghost" onClick={clear}>
                <XIcon aria-hidden="true" />
                <Trans>Clear search</Trans>
              </Button>
            )
          }
        />
      </search>
      {state.kind === "searching" && (
        <p role="status" className="text-sm text-muted-foreground">
          {t`Searching…`}
        </p>
      )}
      {state.kind === "error" && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>{t`The search failed`}</AlertTitle>
          <AlertDescription>{fileErrorMessage(i18n, state.error)}</AlertDescription>
        </Alert>
      )}
      {state.kind === "done" && (
        <SearchResults
          api={api}
          query={state.query}
          result={state.result}
          headingRef={resultsRef}
        />
      )}
    </div>
  );
}

function SearchResults({
  api,
  query,
  result,
  headingRef,
}: {
  api: FilesApi;
  query: string;
  result: SearchResult;
  headingRef: RefObject<HTMLHeadingElement | null>;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const count = result.entries.length;
  return (
    <section
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col gap-3 rounded-xl border bg-card px-4 py-3.5"
      data-search-results=""
    >
      <h3 id={headingId} ref={headingRef} tabIndex={-1} className="font-semibold">
        {count === 0 ? (
          t`No names match "${query}"`
        ) : (
          <Plural value={count} one={`# match for "${query}"`} other={`# matches for "${query}"`} />
        )}
      </h3>
      {result.truncated && (
        <Alert data-search-truncated="">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>{t`The search stopped early`}</AlertTitle>
          <AlertDescription>
            <Trans>
              It stops after 500 results, 16 folder levels, 200,000 entries or 5 seconds, so more
              names may match. Search in a smaller folder or with a longer name.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      {count > 0 && (
        <ul className="flex min-w-0 flex-col gap-1 text-sm">
          {result.entries.map((entry) => (
            <li key={entry.path} className="flex min-w-0 items-start gap-2">
              <span className="mt-0.5 text-muted-foreground">
                {entry.type === "directory" ? (
                  <FolderIcon aria-hidden="true" className="size-4" />
                ) : entry.type === "symlink" ? (
                  <LinkIcon aria-hidden="true" className="size-4" />
                ) : (
                  <FileIcon aria-hidden="true" className="size-4" />
                )}
              </span>
              <span className="flex min-w-0 flex-col">
                {entry.type === "directory" ? (
                  <Link
                    to="/servers/$serverId/files"
                    params={{ serverId: api.serverId }}
                    search={{ path: entry.path }}
                    className="font-medium break-all underline-offset-4 hover:underline"
                  >
                    {baseName(entry.path)}
                  </Link>
                ) : entry.type === "file" && api.capabilities.readContent ? (
                  <Link
                    to="/servers/$serverId/files/edit"
                    params={{ serverId: api.serverId }}
                    search={{ path: entry.path }}
                    className="break-all underline-offset-4 hover:underline"
                  >
                    {baseName(entry.path)}
                  </Link>
                ) : (
                  <span className="break-all">{baseName(entry.path)}</span>
                )}
                <span className="font-mono text-xs break-all text-muted-foreground">
                  {parentPath(entry.path) === ROOT_PATH ? "/" : parentPath(entry.path)}
                </span>
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

/** D13: pull a file from a URL into the open folder. */
export function PullDialog({
  api,
  path,
  onClose,
  onStarted,
}: {
  api: FilesApi;
  path: string;
  onClose: () => void;
  /** The operation as the daemon returned it (after at most 30 s with `foreground`). */
  onStarted: (operation: FileOperation) => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const nameText = useNameProblemText();
  const [url, setUrl] = useState("");
  const [filename, setFilename] = useState("");
  const [useHeaderName, setUseHeaderName] = useState(false);
  const [errors, setErrors] = useState<{ url?: string | undefined; filename?: string | undefined }>(
    {},
  );
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const urlRef = useRef<HTMLInputElement>(null);
  const nameRef = useRef<HTMLInputElement>(null);
  const canFollow = api.capabilities.operations;

  function urlText(problem: UrlProblem): string {
    switch (problem) {
      case "empty":
        return t`Enter the address of the file.`;
      case "invalid":
        return t`Enter a full address, for example https://example.com/plugin.jar.`;
      case "scheme":
        return t`Only https addresses can be used. Plain http works only where the node allows it.`;
      case "credentials":
        return t`The address cannot contain a user name or password.`;
      case "long":
        return t`The address is too long.`;
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const urlProblem = pullUrlProblem(url);
    const trimmedName = filename.trim();
    const next = {
      ...(urlProblem !== undefined ? { url: urlText(urlProblem) } : {}),
      ...(trimmedName !== "" && nameProblem(trimmedName) !== undefined
        ? { filename: nameText(nameProblem(trimmedName)) }
        : {}),
    };
    setErrors(next);
    setFailure(undefined);
    if (next.url !== undefined) {
      urlRef.current?.focus();
      return;
    }
    if (next.filename !== undefined) {
      nameRef.current?.focus();
      return;
    }
    setPending(true);
    try {
      const operation = await api.pull({
        url: url.trim(),
        directory: path,
        ...(trimmedName !== "" ? { filename: trimmedName } : {}),
        use_header_name: trimmedName === "" && useHeaderName,
        // Without files.archive the progress cannot be followed: wait up to 30 s.
        foreground: !canFollow,
      });
      onStarted(operation);
      onClose();
    } catch (error) {
      setFailure(
        isPlainHttp(url) && isDaemonError(error, "pull_target_forbidden")
          ? t`The node refuses this address. It has to allow plain http and, for a private address, its network. Use the https address or ask an admin.`
          : fileErrorMessage(i18n, error),
      );
    } finally {
      setPending(false);
    }
  }

  const folder = path === ROOT_PATH ? "/" : path;
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !pending) onClose();
      }}
    >
      <DialogContent size="md">
        <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
          <DialogTitle>{t`Download a file from a URL`}</DialogTitle>
          <DialogDescription>
            {canFollow ? (
              <Trans>
                The node downloads the file into {folder}. Its progress appears below the folder,
                where you can also cancel it.
              </Trans>
            ) : (
              <Trans>
                The node downloads the file into {folder}. You can start downloads, but following
                and cancelling them needs the permission to manage archives, so this dialog waits up
                to 30 seconds for the result.
              </Trans>
            )}
          </DialogDescription>
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-url`}>{t`File address (URL)`}</Label>
            <Input
              ref={urlRef}
              id={`${id}-url`}
              type="url"
              inputMode="url"
              value={url}
              onChange={(event) => setUrl(event.currentTarget.value)}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              className="h-10 font-mono"
              aria-invalid={errors.url !== undefined}
              aria-describedby={cn(
                errors.url !== undefined ? `${id}-url-error` : `${id}-url-hint`,
                isPlainHttp(url) && `${id}-url-http`,
              )}
            />
            {errors.url !== undefined ? (
              <p id={`${id}-url-error`} className="text-sm text-destructive">
                {errors.url}
              </p>
            ) : (
              <p id={`${id}-url-hint`} className="text-xs text-muted-foreground">
                <Trans>
                  Public addresses work. The node refuses private networks unless an admin allowed
                  them.
                </Trans>
              </p>
            )}
            {isPlainHttp(url) && (
              <p id={`${id}-url-http`} className="text-xs font-medium" data-plain-http="">
                <Trans>
                  This address is not encrypted: anyone on the way can read or change the file. It
                  works only if an admin allowed plain http on the node.
                </Trans>
              </p>
            )}
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-name`}>{t`File name (optional)`}</Label>
            <Input
              ref={nameRef}
              id={`${id}-name`}
              value={filename}
              onChange={(event) => setFilename(event.currentTarget.value)}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              className="h-10"
              aria-invalid={errors.filename !== undefined}
              aria-describedby={
                errors.filename !== undefined ? `${id}-name-error` : `${id}-name-hint`
              }
            />
            {errors.filename !== undefined ? (
              <p id={`${id}-name-error`} className="text-sm text-destructive">
                {errors.filename}
              </p>
            ) : (
              <p id={`${id}-name-hint`} className="text-xs text-muted-foreground">
                <Trans>Leave it empty to use the last part of the address.</Trans>
              </p>
            )}
          </div>
          <label className="flex min-h-10 items-start gap-2 text-sm">
            <input
              type="checkbox"
              className="mt-0.5 size-4 accent-primary"
              // N6: with a typed file name the header name is not used, so it shows unchecked.
              checked={useHeaderName && filename.trim() === ""}
              disabled={filename.trim() !== ""}
              onChange={(event) => setUseHeaderName(event.currentTarget.checked)}
            />
            <span>
              <Trans>Use the file name the web server sends, if it sends one</Trans>
            </span>
          </label>
          {failure !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {failure}
            </p>
          )}
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Starting…</Trans> : <Trans>Download to the server</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
