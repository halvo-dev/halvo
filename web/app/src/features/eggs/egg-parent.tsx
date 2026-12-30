// TASK-0673: an imported egg can take its configuration or its install script
// from another egg, its parent. The import preview says so and leads to the
// choice here: the same source is imported again together with that egg. The
// panel decides which eggs may be named; the list only offers them.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { eggKeys, eggOptionsQueryOptions } from "@/features/eggs/egg-queries";
import { selectClass } from "@/features/eggs/form-fields";
import { useImportErrorText } from "@/features/eggs/import-errors";
import { useAllPages } from "@/features/servers/server-queries";
import { ApiError, api, type EggImportPreview, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";

/** What was imported; the panel does not store it, so it is needed again. */
export type ImportSource = Schemas["EggImportRequest"];

const SCRIPT = "/copy_script_from";

/** The issues that name parts of a parent which the preview does not have. */
function parentIssues(preview: EggImportPreview, source: ImportSource | undefined) {
  const unresolved = preview.issues.filter((issue) => issue.code === "inheritance_unresolved");
  if (unresolved.length > 0 || source?.parent_egg_id != null) return unresolved;
  return preview.issues.filter(
    (issue) =>
      issue.code === "inheritance_dropped" &&
      issue.severity === "warning" &&
      issue.source_pointer !== SCRIPT,
  );
}

/**
 * What a preview still lacks from a parent: its configuration, its install
 * script or both (errors). The files that the parent denies ("denied"), and with
 * them the config files if the egg has none ("files"), are only a warning of the
 * panel, because the egg can be saved without them.
 */
export function missingParts(
  preview: EggImportPreview,
  source: ImportSource | undefined,
): "config" | "script" | "both" | "files" | "denied" | undefined {
  const issues = parentIssues(preview, source);
  if (issues.length === 0) return undefined;
  if (issues.some((issue) => issue.code === "inheritance_unresolved")) {
    const script = issues.some((issue) => issue.source_pointer === SCRIPT);
    const config = issues.some((issue) => issue.source_pointer !== SCRIPT);
    return script && config ? "both" : script ? "script" : "config";
  }
  return preview.definition?.config_files.length === 0 ? "files" : "denied";
}

/** The egg cannot be saved as it is without these parts. */
export function parentRequired(missing: ReturnType<typeof missingParts>): boolean {
  return missing === "both" || missing === "config" || missing === "script";
}

export function ParentSection({
  preview,
  missing,
  source,
  loading,
  exclude,
  onImported,
}: {
  preview: EggImportPreview;
  missing: NonNullable<ReturnType<typeof missingParts>>;
  /** Unknown after a reload of the page: the file is gone then. */
  source: ImportSource | undefined;
  /** The egg whose URL is the source still loads. */
  loading: boolean;
  /** The egg that this import updates cannot be its own parent. */
  exclude: string | undefined;
  onImported: (preview: EggImportPreview, source: ImportSource) => Promise<void>;
}) {
  const { t } = useLingui();
  const details = [...new Set(parentIssues(preview, source).map((issue) => issue.detail))];
  return (
    <PreviewSection title={t`Parent egg`}>
      <div className="flex max-w-prose flex-col gap-2 text-sm" data-egg-parent={missing}>
        <p className="font-medium">
          {missing === "both" ? (
            <Trans>
              This egg takes its configuration and its install script from another egg, its parent.
              If they come from two different eggs, choose the one with the configuration and add
              the script yourself before you save.
            </Trans>
          ) : missing === "script" ? (
            <Trans>This egg takes its install script from another egg, its parent.</Trans>
          ) : missing === "config" ? (
            <Trans>This egg takes its configuration from another egg, its parent.</Trans>
          ) : missing === "files" ? (
            <Trans>
              This egg takes its configuration from another egg, its parent. It can be saved without
              it, but then it has no config files, and the files that the parent denies are not
              protected.
            </Trans>
          ) : (
            <Trans>
              This egg takes its configuration from another egg, its parent. It can be saved without
              it, but then the files that the parent denies are not protected.
            </Trans>
          )}
        </p>
        <p className="text-muted-foreground">
          <Trans>
            The file does not contain the parent's name, only the number or ID that the parent has
            in the panel the egg comes from. There, the name is shown at the egg under “Copy
            Settings From” or “Copy Script From”. The import reports:
          </Trans>
        </p>
        {/* The panel writes these lines in English; they hold the number or ID. */}
        <ul lang="en" className="flex list-disc flex-col gap-1 ps-5 text-muted-foreground">
          {details.map((detail) => (
            <li key={detail} className="break-words">
              {detail}
            </li>
          ))}
        </ul>
      </div>
      {source !== undefined ? (
        <ParentForm source={source} exclude={exclude} missing={missing} onImported={onImported} />
      ) : loading ? (
        <p role="status" className="text-sm text-muted-foreground">
          <Trans>Loading the egg…</Trans>
        </p>
      ) : (
        <div className="flex flex-col items-start gap-3 text-sm">
          <p className="max-w-prose">
            <Trans>
              To choose the parent, start the import again with the same file or URL. Halvo does not
              keep the file after the page was reloaded.
            </Trans>
          </p>
          <Link to="/admin/eggs/import" className={buttonVariants({ variant: "outline" })}>
            <Trans>Start a new import</Trans>
          </Link>
        </div>
      )}
    </PreviewSection>
  );
}

function ParentForm({
  source,
  exclude,
  missing,
  onImported,
}: {
  source: ImportSource;
  exclude: string | undefined;
  missing: NonNullable<ReturnType<typeof missingParts>>;
  onImported: (preview: EggImportPreview, source: ImportSource) => Promise<void>;
}) {
  const { t } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const errorText = useImportErrorText();
  const eggs = useAllPages(useInfiniteQuery(eggOptionsQueryOptions));
  const listed = eggs.data?.pages.flatMap((page) => page.data) ?? [];
  const options = listed.filter((egg) => egg.id !== exclude);
  // This preview was already made with a parent, which lacks a part as well.
  const tried = source.parent_egg_id ?? undefined;
  const [chosen, setChosen] = useState(tried ?? "");
  const parent = options.some((egg) => egg.id === chosen) ? chosen : "";
  const [fieldError, setFieldError] = useState(
    tried === undefined || !parentRequired(missing)
      ? undefined
      : missing === "script"
        ? t`The install script is still missing. If it comes from another egg than the configuration, keep this one and add the script under “Edit before saving”. If not, choose another egg.`
        : t`A part is still missing; the issues below say which. Choose another egg, or add the part under “Edit before saving”.`,
  );
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const selectRef = useRef<HTMLSelectElement>(null);

  function refuse(text: string) {
    setFieldError(text);
    selectRef.current?.focus();
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setFieldError(undefined);
    setFormError(undefined);
    if (parent === "") {
      refuse(t`Choose the parent egg.`);
      return;
    }
    setPending(true);
    const body: ImportSource = { ...source, parent_egg_id: parent };
    await attempt(
      async () => {
        const preview = await unwrap(api.POST("/api/application/egg-imports", { body }));
        await onImported(preview, body);
      },
      {
        onError: (error) => {
          if (
            error instanceof ApiError &&
            error.fieldErrors.some((field) => field.pointer === "/parent_egg_id")
          ) {
            void queryClient.invalidateQueries({ queryKey: eggKeys.options() });
            refuse(
              t`This egg cannot be the parent. It no longer exists, or it is the egg that this import updates.`,
            );
          } else setFormError(errorText(error));
        },
        onSettled: () => setPending(false),
      },
    );
  }

  if (eggs.isPending || (eggs.isFetchingNextPage && options.length === 0)) {
    return (
      <p role="status" className="text-sm text-muted-foreground">
        <Trans>Loading eggs…</Trans>
      </p>
    );
  }
  if (eggs.isError && options.length === 0) {
    return (
      <LoadError
        compact
        title={t`Eggs could not be loaded.`}
        error={eggs.error}
        fallback={t`Eggs could not be loaded.`}
        onRetry={() => eggs.refetch()}
      />
    );
  }
  if (options.length === 0) {
    return (
      <div className="flex flex-col items-start gap-3 text-sm">
        <p className="max-w-prose">
          <Trans>There is no other egg yet. Import the parent first, then this egg.</Trans>
        </p>
        <Link to="/admin/eggs/import" className={buttonVariants({ variant: "outline" })}>
          <Trans>Import the parent</Trans>
        </Link>
      </div>
    );
  }
  const hintId = `${id}-hint`;
  const errorId = `${id}-error`;
  return (
    <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
      {formError !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>The egg could not be imported</Trans>
          </AlertTitle>
          <AlertDescription className="break-words">{formError}</AlertDescription>
        </Alert>
      )}
      <div className="flex max-w-xl min-w-0 flex-col gap-2">
        <Label htmlFor={`${id}-parent`}>
          <Trans>Parent egg</Trans>
        </Label>
        <select
          ref={selectRef}
          id={`${id}-parent`}
          className={selectClass}
          value={parent}
          onChange={(event) => {
            setChosen(event.currentTarget.value);
            setFieldError(undefined);
          }}
          aria-invalid={fieldError !== undefined}
          aria-describedby={fieldError !== undefined ? `${errorId} ${hintId}` : hintId}
        >
          <option value="">{t`Choose an egg`}</option>
          {options.map((egg) => (
            <option key={egg.id} value={egg.id}>
              {egg.name}
            </option>
          ))}
        </select>
        {fieldError !== undefined && (
          <p id={errorId} className="text-sm text-destructive">
            {fieldError}
          </p>
        )}
        <p id={hintId} className="text-sm text-muted-foreground">
          <Trans>
            If it is not in the list, import it first. Halvo copies the missing parts into this egg;
            later changes to the parent do not reach it.
          </Trans>
        </p>
      </div>
      <div>
        <Button type="submit" aria-busy={pending} aria-disabled={pending}>
          {pending ? <Trans>Reading the egg…</Trans> : <Trans>Import with this parent</Trans>}
        </Button>
      </div>
    </form>
  );
}
