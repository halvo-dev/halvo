// `/admin/eggs/import` (AC-36, T-L04): a source (file, paste or URL) becomes a
// stored preview; the admin reviews everything it would save, optionally edits
// it, and only an explicit confirm saves the egg (SPEC-0002 § Behavior 3).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { CircleAlertIcon, TriangleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { BackLink } from "@/features/admin/admin-ui";
import { EggEditor, type SubmitOutcome, useEditorErrors } from "@/features/eggs/egg-editor";
import { diffVariables } from "@/features/eggs/egg-model";
import {
  type ImportSource,
  missingParts,
  ParentSection,
  parentRequired,
} from "@/features/eggs/egg-parent";
import {
  EggDefinitionView,
  Fact,
  Facts,
  IssueReport,
  PreviewSection,
  useRootfsLabel,
  VariableFacts,
} from "@/features/eggs/egg-preview";
import { eggKeys, eggQueryOptions, importPreviewQueryOptions } from "@/features/eggs/egg-queries";
import { checkboxClass, textareaClass } from "@/features/eggs/form-fields";
import { IMPORT_MAX_BYTES, useImportErrorText } from "@/features/eggs/import-errors";
import { isShellMode, ShellModeCallout, useStartupModeLabel } from "@/features/eggs/shell-mode";
import {
  ApiError,
  api,
  type EggDefinition,
  type EggImportPreview,
  type EggRecord,
  isApiError,
  unwrap,
} from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { formatBytes, formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

const FILE_EXTENSIONS = [".json", ".yaml", ".yml"];
const fileInputClass =
  "h-10 w-full min-w-0 rounded-lg border border-input bg-transparent px-2.5 py-1.5 text-sm outline-none file:me-3 file:h-6 file:rounded-md file:border-0 file:bg-muted file:px-2 file:text-sm file:font-medium file:text-foreground focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 dark:bg-input/30";

export function ImportPage({
  previewId,
  eggId,
}: {
  previewId: string | undefined;
  /** The egg that is updated from its source, also with a parent (TASK-0673). */
  eggId?: string | undefined;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const [draft, setDraft] = useState(EMPTY_DRAFT);
  // What each preview of this visit was made from: an egg that needs a parent
  // is imported from it once more.
  const [sources, setSources] = useState<Readonly<Record<string, ImportSource>>>({});
  const keep = (id: string, source: ImportSource) =>
    setSources((current) => ({ ...current, [id]: source }));
  return (
    <>
      <BackLink to="/admin/eggs">
        <Trans>All eggs</Trans>
      </BackLink>
      <PageHeader
        title={previewId === undefined ? t`Import egg` : t`Review import`}
        description={
          previewId === undefined ? (
            <Trans>
              Import an egg from Pterodactyl, Pelican or another Halvo panel. You see everything it
              contains before anything is saved.
            </Trans>
          ) : (
            <Trans>Nothing is saved until you confirm.</Trans>
          )
        }
      />
      {!canPerform(user, "admin.eggs.manage") ? (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You do not have permission to import eggs.</Trans>
          </AlertDescription>
        </Alert>
      ) : previewId === undefined ? (
        <ImportSourceForm draft={draft} onDraft={setDraft} onImported={keep} />
      ) : (
        <ImportPreviewView
          key={previewId}
          importId={previewId}
          eggId={eggId}
          source={sources[previewId]}
          onImported={keep}
        />
      )}
    </>
  );
}

type SourceKind = "file" | "paste" | "url";

/** What the user entered; it lives above the preview, so Back finds it again. */
interface ImportDraft {
  kind: SourceKind;
  content: string;
  url: string;
  file: File | undefined;
}

const EMPTY_DRAFT: ImportDraft = { kind: "file", content: "", url: "", file: undefined };

function ImportSourceForm({
  draft,
  onDraft,
  onImported,
}: {
  draft: ImportDraft;
  onDraft: (draft: ImportDraft) => void;
  onImported: (previewId: string, source: ImportSource) => void;
}) {
  const { kind, content, url, file } = draft;
  const { t, i18n } = useLingui();
  const max = formatBytes(IMPORT_MAX_BYTES, i18n.locale);
  const id = useId();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const errorText = useImportErrorText();
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  useUnsavedChangesGuard((content !== "" || url !== "" || file !== undefined) && !pending);
  // A new file input shows no name: after Back the hint names the file it keeps.
  const [kept] = useState(file);
  const inputRef = useRef<HTMLElement | null>(null);
  const alertRef = useRef<HTMLDivElement>(null);
  const [focusAlert, setFocusAlert] = useState(0);
  useEffect(() => {
    if (focusAlert > 0) alertRef.current?.focus();
  }, [focusAlert]);

  const kinds: { value: SourceKind; label: string }[] = [
    { value: "file", label: t`Upload a file` },
    { value: "paste", label: t`Paste the content` },
    { value: "url", label: t`Fetch from a URL` },
  ];

  async function sourceBody(): Promise<{ body: ImportSource; error?: never } | { error: string }> {
    if (kind === "url") {
      const trimmed = url.trim();
      if (!/^https:\/\/\S+$/.test(trimmed) || trimmed.length > 2048) {
        return { error: t`Enter an https URL of at most 2048 characters.` };
      }
      return { body: { source_kind: "url", content: null, url: trimmed } };
    }
    if (kind === "file") {
      if (file === undefined) return { error: t`Choose an egg file.` };
      const lower = file.name.toLowerCase();
      if (!FILE_EXTENSIONS.some((extension) => lower.endsWith(extension))) {
        return { error: t`Choose a .json, .yaml or .yml file.` };
      }
      if (file.size === 0 || file.size > IMPORT_MAX_BYTES) {
        return { error: t`The file must be between 1 byte and ${max}.` };
      }
      return { body: { source_kind: "content", content: await file.text(), url: null } };
    }
    const bytes = new TextEncoder().encode(content).length;
    if (content.trim() === "" || bytes > IMPORT_MAX_BYTES) {
      return { error: t`Paste the egg file, at most ${max}.` };
    }
    return { body: { source_kind: "content", content, url: null } };
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    setFieldError(undefined);
    setFormError(undefined);
    const source = await sourceBody();
    if (source.error !== undefined) {
      setFieldError(source.error);
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    try {
      const preview = await unwrap(api.POST("/api/application/egg-imports", { body: source.body }));
      queryClient.setQueryData(eggKeys.preview(preview.id), preview);
      onImported(preview.id, source.body);
      await navigate({
        to: "/admin/eggs/import",
        search: { preview: preview.id },
        ignoreBlocker: true,
      });
    } catch (error) {
      setFormError(errorText(error));
      // Move focus to the explanation (after it is committed) so a keyboard user hears it.
      setFocusAlert((count) => count + 1);
    } finally {
      setPending(false);
    }
  }

  const errorId = `${id}-source-error`;
  const hintId = `${id}-source-hint`;
  const describedBy = fieldError !== undefined ? `${hintId} ${errorId}` : hintId;

  return (
    <Card className="max-w-3xl">
      <CardContent>
        <form
          noValidate
          onSubmit={(event) => void handleSubmit(event)}
          className="flex flex-col gap-5"
        >
          {formError !== undefined && (
            <Alert variant="destructive" ref={alertRef} tabIndex={-1} className="outline-none">
              <CircleAlertIcon aria-hidden="true" />
              <AlertTitle>
                <Trans>The egg could not be imported</Trans>
              </AlertTitle>
              <AlertDescription className="break-words">{formError}</AlertDescription>
            </Alert>
          )}
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-2 text-sm leading-none font-medium">
              <Trans>Source</Trans>
            </legend>
            <div className="flex flex-wrap gap-x-6 gap-y-2">
              {kinds.map((option) => (
                <div key={option.value} className="flex items-center gap-2">
                  <input
                    id={`${id}-kind-${option.value}`}
                    type="radio"
                    name={`${id}-kind`}
                    value={option.value}
                    checked={kind === option.value}
                    onChange={() => {
                      onDraft({ ...draft, kind: option.value });
                      setFieldError(undefined);
                    }}
                    className={checkboxClass}
                  />
                  <label htmlFor={`${id}-kind-${option.value}`} className="text-sm">
                    {option.label}
                  </label>
                </div>
              ))}
            </div>
          </fieldset>

          {kind === "file" && (
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-file`}>
                <Trans>Egg file</Trans>
              </Label>
              {/* A native input: a file input cannot be a controlled Base UI Input. */}
              <input
                ref={(element) => {
                  inputRef.current = element;
                }}
                id={`${id}-file`}
                type="file"
                accept=".json,.yaml,.yml,application/json,application/yaml"
                onChange={(event) => onDraft({ ...draft, file: event.currentTarget.files?.[0] })}
                className={fileInputClass}
                aria-invalid={fieldError !== undefined}
                aria-describedby={describedBy}
              />
              <p id={hintId} className="text-sm text-muted-foreground">
                {file !== undefined && file === kept ? (
                  <Trans>
                    Still chosen: <span className="break-all">{file.name}</span>
                  </Trans>
                ) : (
                  <Trans>A .json, .yaml or .yml file of at most {max}.</Trans>
                )}
              </p>
            </div>
          )}
          {kind === "paste" && (
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-paste`}>
                <Trans>Egg content</Trans>
              </Label>
              <textarea
                ref={(element) => {
                  inputRef.current = element;
                }}
                id={`${id}-paste`}
                value={content}
                onChange={(event) => onDraft({ ...draft, content: event.currentTarget.value })}
                rows={14}
                spellCheck={false}
                className={cn(textareaClass, "font-mono")}
                aria-invalid={fieldError !== undefined}
                aria-describedby={describedBy}
              />
              <p id={hintId} className="text-sm text-muted-foreground">
                <Trans>The JSON or YAML text of the egg, at most {max}.</Trans>
              </p>
            </div>
          )}
          {kind === "url" && (
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-url`}>
                <Trans>Egg URL</Trans>
              </Label>
              <Input
                ref={(element: HTMLInputElement | null) => {
                  inputRef.current = element;
                }}
                id={`${id}-url`}
                type="url"
                inputMode="url"
                autoComplete="off"
                spellCheck={false}
                value={url}
                onChange={(event) => onDraft({ ...draft, url: event.currentTarget.value })}
                placeholder="https://raw.githubusercontent.com/…/egg-paper.json"
                className="h-10"
                aria-invalid={fieldError !== undefined}
                aria-describedby={describedBy}
              />
              <p id={hintId} className="text-sm text-muted-foreground">
                <Trans>The panel fetches it once; a public https address only.</Trans>
              </p>
            </div>
          )}
          {fieldError !== undefined && (
            <p id={errorId} className="-mt-3 text-sm text-destructive">
              {fieldError}
            </p>
          )}

          <div className="flex flex-wrap gap-2">
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Reading the egg…</Trans> : <Trans>Show preview</Trans>}
            </Button>
            <Link to="/admin/eggs" className={buttonVariants({ variant: "outline" })}>
              <Trans>Cancel</Trans>
            </Link>
          </div>
        </form>
      </CardContent>
    </Card>
  );
}

function RestartLink({ children }: { children: ReactNode }) {
  return (
    <Link to="/admin/eggs/import" className={cn(buttonVariants(), "no-underline!")}>
      {children}
    </Link>
  );
}

function ExpiredPreview() {
  return (
    <Alert>
      <TriangleAlertIcon aria-hidden="true" />
      <AlertTitle>
        <Trans>This preview has expired or no longer exists</Trans>
      </AlertTitle>
      <AlertDescription className="flex flex-col items-start gap-3">
        <p>
          <Trans>Previews are kept for one hour and only for the admin who made them.</Trans>
        </p>
        <RestartLink>
          <Trans>Start a new import</Trans>
        </RestartLink>
      </AlertDescription>
    </Alert>
  );
}

interface PreviewOrigin {
  eggId: string | undefined;
  source: ImportSource | undefined;
  onImported: (previewId: string, source: ImportSource) => void;
}

function ImportPreviewView({ importId, ...origin }: { importId: string } & PreviewOrigin) {
  const { t, i18n } = useLingui();
  const query = useQuery(importPreviewQueryOptions(importId));
  const [expired, setExpired] = useState(false);

  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-4">
        <p role="status" className="sr-only">
          {t`Loading the preview…`}
        </p>
        <Skeleton className="h-32 w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  }
  if (query.isError) {
    if (isApiError(query.error, "not_found")) return <ExpiredPreview />;
    return (
      <LoadError
        title={
          query.error instanceof ApiError && query.error.code !== undefined ? (
            problemMessage(i18n, query.error.code)
          ) : (
            <Trans>The preview could not be loaded</Trans>
          )
        }
        onRetry={() => query.refetch()}
      />
    );
  }
  if (expired || Date.parse(query.data.expires_at) <= Date.now()) return <ExpiredPreview />;
  return <PreviewReview preview={query.data} onExpired={() => setExpired(true)} {...origin} />;
}

/**
 * The egg that a confirmed preview changes. The panel finds it by the source's
 * UUID or for a refresh. The same source with a parent is a new import, and a
 * Pterodactyl egg has no UUID: then the page names the egg it came from.
 */
function useTarget(preview: EggImportPreview, eggId: string | undefined) {
  const query = useQuery({ ...eggQueryOptions(eggId ?? ""), enabled: eggId !== undefined });
  const match = preview.match;
  const deleted = isApiError(query.error, "not_found");
  const named = eggId !== undefined && match?.egg_id !== eggId && !deleted;
  return {
    /** `version` is unknown while the egg loads. */
    target: named ? { egg_id: eggId, version: query.data?.version } : match,
    named,
    updateUrl: query.data?.source?.update_url ?? undefined,
    loading: query.isLoading,
  };
}

function PreviewReview({
  preview,
  onExpired,
  eggId,
  source: imported,
  onImported,
}: {
  preview: EggImportPreview;
  onExpired: () => void;
} & PreviewOrigin) {
  const { t, i18n } = useLingui();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { fromError } = useEditorErrors();
  const reasonId = useId();
  const shellId = useId();
  const [mode, setMode] = useState<"review" | "edit">("review");
  // The version whose changes were reviewed; another one is reviewed again.
  const [reviewed, setReviewed] = useState<number | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [formError, setFormError] = useState<ReactNode>(undefined);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const editHeadingRef = useRef<HTMLHeadingElement>(null);
  const { target, named, updateUrl, loading } = useTarget(preview, eggId);
  const acknowledged = reviewed !== undefined && reviewed === target?.version;
  const source: ImportSource | undefined =
    imported ??
    (updateUrl !== undefined ? { source_kind: "url", content: null, url: updateUrl } : undefined);
  const missing = missingParts(preview, imported);
  const parent = useQuery({
    ...eggQueryOptions(imported?.parent_egg_id ?? ""),
    enabled: imported?.parent_egg_id != null,
  });

  useEffect(() => {
    // Same path, new search: the router does not move focus, so the review heading takes it.
    // Edit mode replaces the button that had focus, so the editor heading takes it.
    if (mode === "review") headingRef.current?.focus();
    else editHeadingRef.current?.focus();
  }, [mode]);

  const definition = preview.definition;
  const errorCount = preview.error_count;
  const expires = formatDateTime(preview.expires_at, i18n.locale);

  async function confirm(edited: EggDefinition | null): Promise<SubmitOutcome> {
    if (target !== null && !acknowledged) {
      return { ok: false, formError: t`Confirm that you reviewed the changes to the egg first.` };
    }
    try {
      const record = await unwrap(
        api.POST("/api/application/egg-imports/{import_id}/confirm", {
          params: { path: { import_id: preview.id } },
          body: {
            target_egg_id: named ? (target?.egg_id ?? null) : null,
            expected_version: target?.version ?? null,
            definition: edited,
          },
        }),
      );
      queryClient.removeQueries({ queryKey: eggKeys.preview(preview.id) });
      queryClient.setQueryData(eggKeys.detail(record.id), record);
      await queryClient.invalidateQueries({ queryKey: eggKeys.list() });
      await queryClient.invalidateQueries({ queryKey: eggKeys.options() });
      await navigate({ to: "/admin/eggs/$eggId", params: { eggId: record.id } });
      return { ok: true };
    } catch (error) {
      if (isApiError(error, "not_found")) {
        onExpired();
        return { ok: true };
      }
      if (isApiError(error, "conflict")) {
        return {
          ok: false,
          formError: t`The egg was changed after this preview was made. Start a new import to compare against its current version.`,
        };
      }
      if (isApiError(error, "egg_import_invalid")) {
        return {
          ok: false,
          formError: t`The import still has errors. Choose “Edit before saving”, fix them and confirm again.`,
        };
      }
      if (isApiError(error, "egg_update_incompatible")) {
        return {
          ok: false,
          formError: t`Updating the egg would make existing servers invalid, for example a new required variable without a default. Nothing was saved.`,
        };
      }
      return fromError(error);
    }
  }

  async function importedWithParent(next: EggImportPreview, body: ImportSource) {
    queryClient.setQueryData(eggKeys.preview(next.id), next);
    onImported(next.id, body);
    await navigate({
      to: "/admin/eggs/import",
      search: { preview: next.id, ...(eggId !== undefined ? { egg: eggId } : {}) },
    });
  }

  async function confirmPreviewed() {
    if (pending) return;
    setPending(true);
    setFormError(undefined);
    const outcome = await confirm(null);
    setPending(false);
    if (!outcome.ok) setFormError(outcome.formError);
  }

  const blocked =
    definition === null
      ? t`The import produced no complete definition, so there is nothing to save. Fix the source and import it again.`
      : parentRequired(missing)
        ? t`The egg needs its parent. Choose it above, or add what is missing under “Edit before saving”.`
        : errorCount > 0
          ? t`The import has errors. Choose “Edit before saving” to fix them in the editor.`
          : target !== null && !acknowledged
            ? t`Confirm that you reviewed the changes to the existing egg.`
            : undefined;

  const describedBy = [
    blocked !== undefined ? reasonId : "",
    definition !== null && isShellMode(definition) ? shellId : "",
  ]
    .filter(Boolean)
    .join(" ");

  const diff =
    target !== null && definition !== null ? (
      <MatchDiff
        eggId={target.egg_id}
        after={definition}
        acknowledged={acknowledged}
        onAcknowledge={(value) => setReviewed(value ? target.version : undefined)}
      />
    ) : null;

  if (mode === "edit" && definition !== null) {
    const initialErrors = new Map<string, string>();
    for (const issue of preview.issues) {
      if (issue.severity === "error" && issue.target_pointer !== null) {
        initialErrors.set(issue.target_pointer, issue.detail);
      }
    }
    return (
      <div className="flex flex-col gap-5">
        <h2 ref={editHeadingRef} tabIndex={-1} className={cn("text-section", headingFocusClass)}>
          <Trans>Edit before saving</Trans>
        </h2>
        <p className="text-sm text-muted-foreground">
          <Trans>
            The editor starts with the translated definition and the import's errors. Confirming
            saves your edited version, which the panel validates again.
          </Trans>
        </p>
        {diff}
        <EggEditor
          initial={definition}
          initialErrors={initialErrors}
          // The review showed the mode of the preview; another one is asked for again.
          confirmStartupChange={target !== null}
          submitLabel={target !== null ? t`Confirm and update egg` : t`Confirm and save egg`}
          pendingLabel={t`Saving…`}
          onSubmit={(edited) => confirm(edited)}
          secondaryAction={
            <Button type="button" variant="outline" onClick={() => setMode("review")}>
              <Trans>Back to the preview</Trans>
            </Button>
          }
        />
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-5">
      <PreviewSection title={t`Source`}>
        <h2 ref={headingRef} tabIndex={-1} className={cn("sr-only", headingFocusClass)}>
          <Trans>Import preview</Trans>
        </h2>
        <Facts>
          <Fact label={t`Format`}>
            {preview.format} ({preview.encoding.toUpperCase()})
          </Fact>
          <Fact label={t`SHA-256`}>
            <code className="font-mono text-xs break-all">{preview.sha256}</code>
          </Fact>
          {preview.source_uuid !== null && (
            <Fact label={t`Source UUID`}>
              <code className="font-mono text-xs break-all">{preview.source_uuid}</code>
            </Fact>
          )}
          <Fact label={t`Update URL`}>
            {preview.update_url !== null ? (
              <span className="break-all">{preview.update_url}</span>
            ) : (
              t`None`
            )}
          </Fact>
          <Fact label={t`Preview expires`}>{expires}</Fact>
          <Fact label={t`Result`}>
            {target === null
              ? t`Creates a new egg`
              : target.version === undefined
                ? t`Updates an existing egg`
                : t`Updates an existing egg (version ${target.version})`}
          </Fact>
          {parent.data !== undefined && (
            <Fact label={t`Parent egg`}>{parent.data.definition.name}</Fact>
          )}
        </Facts>
      </PreviewSection>

      {missing !== undefined && (
        <ParentSection
          preview={preview}
          missing={missing}
          source={source}
          loading={loading}
          exclude={target?.egg_id}
          onImported={importedWithParent}
        />
      )}

      {definition !== null && isShellMode(definition) && <ShellModeCallout context="preview" />}

      {diff}

      <PreviewSection title={t`Issues`}>
        <IssueReport issues={preview.issues} truncated={preview.issues_truncated} />
      </PreviewSection>

      {definition !== null ? (
        <EggDefinitionView definition={definition} />
      ) : (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>
              The import could not produce a complete definition. The issues above say what is
              missing.
            </Trans>
          </AlertDescription>
        </Alert>
      )}

      <Card role="region" aria-label={t`Confirm the import`}>
        <CardContent className="flex flex-col gap-3">
          {formError !== undefined && (
            <Alert variant="destructive">
              <CircleAlertIcon aria-hidden="true" />
              <AlertDescription>{formError}</AlertDescription>
            </Alert>
          )}
          <div className="flex flex-wrap gap-2">
            <Button
              aria-busy={pending}
              aria-disabled={pending}
              disabled={blocked !== undefined}
              aria-describedby={describedBy === "" ? undefined : describedBy}
              onClick={() => void confirmPreviewed()}
            >
              {pending ? (
                <Trans>Saving…</Trans>
              ) : target !== null ? (
                <Trans>Update egg</Trans>
              ) : (
                <Trans>Save egg</Trans>
              )}
            </Button>
            {definition !== null && (
              <Button variant="outline" onClick={() => setMode("edit")}>
                <Trans>Edit before saving</Trans>
              </Button>
            )}
            <Link to="/admin/eggs/import" className={buttonVariants({ variant: "ghost" })}>
              <Trans>Start over</Trans>
            </Link>
          </div>
          {blocked !== undefined && (
            <p id={reasonId} className="text-sm text-muted-foreground">
              {blocked}
            </p>
          )}
          {definition !== null && isShellMode(definition) && (
            <p id={shellId} className="text-sm text-muted-foreground">
              <Trans>
                Confirming saves the egg in shell mode. Choose “Edit before saving” to use an
                argument list instead.
              </Trans>
            </p>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

/** Loads the egg an update import would change, then shows the diff. */
function MatchDiff({
  eggId,
  after,
  acknowledged,
  onAcknowledge,
}: {
  eggId: string;
  after: EggDefinition;
  acknowledged: boolean;
  onAcknowledge: (value: boolean) => void;
}) {
  const { t } = useLingui();
  const query = useQuery(eggQueryOptions(eggId));
  if (query.data !== undefined) {
    return (
      <UpdateDiff
        before={query.data}
        after={after}
        acknowledged={acknowledged}
        onAcknowledge={onAcknowledge}
      />
    );
  }
  return (
    <PreviewSection title={t`Changes to the existing egg`}>
      {query.isError ? (
        <p role="alert" className="text-sm text-destructive">
          <Trans>The existing egg could not be loaded, so the changes cannot be shown.</Trans>
        </p>
      ) : (
        <p role="status" className="text-sm text-muted-foreground">
          <Trans>Loading the existing egg…</Trans>
        </p>
      )}
    </PreviewSection>
  );
}

/** Added, removed and changed variables of an update import; confirm needs an explicit check. */
function UpdateDiff({
  before,
  after,
  acknowledged,
  onAcknowledge,
}: {
  before: EggRecord;
  after: EggDefinition;
  acknowledged: boolean;
  onAcknowledge: (value: boolean) => void;
}) {
  const { t } = useLingui();
  const id = useId();
  const diff = diffVariables(before.definition.variables, after.variables);
  const name = before.definition.name;
  const version = before.version;
  const servers = before.server_count;
  const fieldLabel = {
    name: t`display name`,
    description: t`description`,
    default: t`default`,
    user_access: t`access`,
    rules: t`rules`,
  };
  const modeLabel = useStartupModeLabel();
  const rootfsLabel = useRootfsLabel();
  const oldMode = modeLabel(before.definition.startup_mode);
  const newMode = modeLabel(after.startup_mode);
  const oldRootfs = rootfsLabel(before.definition.install?.rootfs);
  const newRootfs = rootfsLabel(after.install?.rootfs);
  const nothing = diff.added.length + diff.removed.length + diff.changed.length === 0;
  return (
    <PreviewSection title={t`Changes to the existing egg`}>
      <p className="text-sm break-words">
        {servers === 1
          ? t`This import updates ${name} (version ${version}), which 1 server uses.`
          : t`This import updates ${name} (version ${version}), which ${servers} servers use.`}
      </p>
      {(oldMode !== newMode || (after.install !== null && oldRootfs !== newRootfs)) && (
        <Facts>
          {oldMode !== newMode && (
            <Fact label={t`Startup command`}>{t`${newMode} (before: ${oldMode})`}</Fact>
          )}
          {after.install !== null && oldRootfs !== newRootfs && (
            <Fact label={t`File system of the installer`}>
              {t`${newRootfs} (before: ${oldRootfs})`}
            </Fact>
          )}
        </Facts>
      )}
      {nothing ? (
        <p className="text-sm text-muted-foreground">
          <Trans>No variables are added, removed or changed.</Trans>
        </p>
      ) : (
        <div className="flex flex-col gap-4">
          {diff.added.length > 0 && (
            <section className="flex flex-col gap-2">
              <h3 className="font-semibold">{t`Added variables (${diff.added.length})`}</h3>
              <ul className="flex flex-col gap-3">
                {diff.added.map((variable) => (
                  <li key={variable.env_name} className="flex flex-col gap-1">
                    <span className="font-medium break-words">{variable.name}</span>
                    <VariableFacts variable={variable} />
                  </li>
                ))}
              </ul>
            </section>
          )}
          {diff.removed.length > 0 && (
            <section className="flex flex-col gap-2">
              <h3 className="font-semibold">{t`Removed variables (${diff.removed.length})`}</h3>
              <p className="text-sm text-destructive">
                <Trans>The values servers have stored for these variables are deleted.</Trans>
              </p>
              <ul className="flex flex-col gap-1">
                {diff.removed.map((variable) => (
                  <li key={variable.env_name} className="text-sm break-words">
                    {variable.name}{" "}
                    <code className="font-mono text-xs break-all">({variable.env_name})</code>
                  </li>
                ))}
              </ul>
            </section>
          )}
          {diff.changed.length > 0 && (
            <section className="flex flex-col gap-2">
              <h3 className="font-semibold">{t`Changed variables (${diff.changed.length})`}</h3>
              <ul className="flex flex-col gap-3">
                {diff.changed.map((change) => (
                  <li key={change.env_name} className="flex flex-col gap-1">
                    <span className="font-medium break-words">
                      {change.after.name}{" "}
                      <code className="font-mono text-xs break-all">({change.env_name})</code>
                    </span>
                    <span className="text-sm text-muted-foreground">
                      {t`Changed: ${change.fields.map((field) => fieldLabel[field]).join(", ")}`}
                    </span>
                    <VariableFacts variable={change.after} />
                  </li>
                ))}
              </ul>
            </section>
          )}
        </div>
      )}
      <div className="flex items-start gap-2">
        <input
          id={`${id}-ack`}
          type="checkbox"
          checked={acknowledged}
          onChange={(event) => onAcknowledge(event.currentTarget.checked)}
          className={cn(checkboxClass, "mt-0.5")}
        />
        <label htmlFor={`${id}-ack`} className="text-sm leading-snug font-medium break-words">
          {t`I reviewed these changes and want to update ${name}.`}
        </label>
      </div>
    </PreviewSection>
  );
}
