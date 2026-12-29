// The eggs shipped with Halvo in the setup wizard's eggs step (audit J-07,
// docs/architecture/09 step 8): Paper, Velocity and Vanilla are preselected
// and imported together, through the SPEC-0002 import preview of each and
// one confirmation (SPEC-0012 D24: nothing installs without the preview).
// They come from the SPA bundle, so the step works while the egg index is
// unreachable (placeholder URL until ADR-0016, offline hosts). An egg whose
// name is already installed is not offered again.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { eggKeys, eggOptionsQueryOptions } from "@/features/eggs/egg-queries";
import { checkboxClass } from "@/features/eggs/form-fields";
import { Pill } from "@/features/resources/resource-ui";
import { BUNDLED_EGGS, type BundledEgg } from "@/features/setup/bundled-eggs/eggs";
import { api, type EggImportPreview, isApiError, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

type Row =
  | { egg: BundledEgg; state: "previewing" }
  | { egg: BundledEgg; state: "preview"; preview: EggImportPreview }
  | { egg: BundledEgg; state: "preview_failed"; message: string }
  | { egg: BundledEgg; state: "importing"; preview: EggImportPreview }
  | { egg: BundledEgg; state: "imported" }
  | { egg: BundledEgg; state: "import_failed"; message: string };

type Phase = "select" | "previewing" | "review" | "importing" | "done";

function importable(row: Row): row is Row & { state: "preview"; preview: EggImportPreview } {
  return (
    row.state === "preview" && row.preview.definition !== null && row.preview.error_count === 0
  );
}

export function BundledEggs() {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const existing = useInfiniteQuery(eggOptionsQueryOptions);
  const [deselected, setDeselected] = useState<ReadonlySet<string>>(new Set());
  const [phase, setPhase] = useState<Phase>("select");
  const [rows, setRows] = useState<Row[]>([]);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const resultsRef = useRef<HTMLHeadingElement>(null);

  const installed = new Set(
    (existing.data?.pages.flatMap((page) => page.data) ?? []).map((egg) => egg.name),
  );
  const selected = BUNDLED_EGGS.filter(
    (egg) => !installed.has(egg.name) && !deselected.has(egg.file),
  );
  const ready = rows.filter(importable);
  const busy = phase === "previewing" || phase === "importing";

  function update(file: string, row: Row) {
    setRows((current) => current.map((entry) => (entry.egg.file === file ? row : entry)));
  }

  async function preview() {
    if (busy || existing.isPending) return;
    if (selected.length === 0) {
      setFailure(t`Select at least one egg.`);
      return;
    }
    setFailure(undefined);
    setStatus("");
    setPhase("previewing");
    setRows(selected.map((egg) => ({ egg, state: "previewing" })));
    for (const egg of selected) {
      try {
        const result = await unwrap(
          api.POST("/api/application/egg-imports", {
            body: { source_kind: "content", content: egg.content, url: null },
          }),
        );
        update(egg.file, { egg, state: "preview", preview: result });
      } catch (error) {
        update(egg.file, {
          egg,
          state: "preview_failed",
          message: failureText(i18n, error, t`Check your connection and try again.`),
        });
      }
    }
    setPhase("review");
    resultsRef.current?.focus();
  }

  async function confirmAll() {
    if (busy || ready.length === 0) return;
    setPhase("importing");
    let imported = 0;
    for (const row of ready) {
      update(row.egg.file, { egg: row.egg, state: "importing", preview: row.preview });
      try {
        await unwrap(
          api.POST("/api/application/egg-imports/{import_id}/confirm", {
            params: { path: { import_id: row.preview.id } },
            body: { target_egg_id: null, expected_version: null, definition: null },
          }),
        );
        imported += 1;
        update(row.egg.file, { egg: row.egg, state: "imported" });
      } catch (error) {
        const message = isApiError(error, "not_found")
          ? t`The preview is no longer open: it expired or was confirmed in another tab.`
          : failureText(i18n, error, t`Check your connection and try again.`);
        update(row.egg.file, { egg: row.egg, state: "import_failed", message });
      }
    }
    await queryClient.invalidateQueries({ queryKey: eggKeys.all });
    const count = imported;
    setStatus(count === 1 ? t`1 egg was imported.` : t`${count} eggs were imported.`);
    setPhase("done");
    resultsRef.current?.focus();
  }

  function restart() {
    setRows([]);
    setStatus("");
    setFailure(undefined);
    setDeselected(new Set());
    setPhase("select");
  }

  return (
    <div className="flex min-w-0 flex-col gap-4 rounded-lg border p-4">
      {phase === "select" ? (
        <>
          <fieldset className="flex min-w-0 flex-col gap-3" aria-describedby={`${id}-hint`}>
            <legend className="mb-1 text-base font-semibold">
              <Trans>Eggs included with Halvo</Trans>
            </legend>
            <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
              <Trans>
                These eggs come with Halvo and need no egg index, so they work without internet
                access to it. Each one gets a preview before anything is saved.
              </Trans>
            </p>
            {existing.isPending && (
              <p role="status" className="text-sm text-muted-foreground">
                {t`Checking which eggs are already imported…`}
              </p>
            )}
            {BUNDLED_EGGS.map((egg) => {
              const already = installed.has(egg.name);
              const boxId = `${id}-${egg.file}`;
              return (
                <div key={egg.file} className="flex min-w-0 items-start gap-2">
                  <input
                    id={boxId}
                    type="checkbox"
                    className={`${checkboxClass} mt-0.5`}
                    checked={!already && !deselected.has(egg.file)}
                    disabled={already || existing.isPending}
                    aria-describedby={`${boxId}-description`}
                    onChange={(event) => {
                      const on = event.currentTarget.checked;
                      setDeselected((current) => {
                        const next = new Set(current);
                        if (on) next.delete(egg.file);
                        else next.add(egg.file);
                        return next;
                      });
                      setFailure(undefined);
                    }}
                  />
                  <div className="flex min-w-0 flex-col gap-1">
                    <label
                      htmlFor={boxId}
                      className="flex flex-wrap items-center gap-2 text-sm font-medium"
                    >
                      <span translate="no">{egg.name}</span>
                      {already && <Pill tone="good">{t`Already imported`}</Pill>}
                    </label>
                    {/* The description is plain text from the shipped egg (English only). */}
                    <p
                      id={`${boxId}-description`}
                      lang="en"
                      className="text-sm break-words text-muted-foreground"
                    >
                      {egg.description}
                    </p>
                  </div>
                </div>
              );
            })}
          </fieldset>
          {existing.isError && (
            <p className="text-sm break-words text-muted-foreground">
              <Trans>
                Halvo could not check which eggs are already imported. Importing an egg twice
                creates a second copy.
              </Trans>
            </p>
          )}
          {failure !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {failure}
            </p>
          )}
          <Button
            size="wrap"
            className="self-start"
            aria-busy={existing.isPending}
            aria-disabled={existing.isPending}
            onClick={() => void preview()}
          >
            <Trans>Preview the selected eggs</Trans>
          </Button>
        </>
      ) : (
        <>
          <h3
            ref={resultsRef}
            tabIndex={-1}
            id={`${id}-results`}
            className="text-base font-semibold outline-none"
          >
            <Trans>Eggs included with Halvo</Trans>
          </h3>
          <ul
            aria-label={t`Preview of the selected eggs`}
            aria-busy={busy}
            className="flex min-w-0 flex-col divide-y"
          >
            {rows.map((row) => (
              <BundledEggRow key={row.egg.file} row={row} />
            ))}
          </ul>
          <p role="status" className="text-sm font-medium break-words empty:sr-only">
            {phase === "previewing" ? t`Preparing the previews…` : status}
          </p>
          <div className="flex flex-wrap gap-2">
            {(phase === "importing" || (phase === "review" && ready.length > 0)) && (
              <Button
                size="wrap"
                aria-busy={busy}
                aria-disabled={busy}
                onClick={() => void confirmAll()}
              >
                {phase === "importing" ? (
                  t`Importing…`
                ) : (
                  <Plural value={ready.length} one="Import # egg" other="Import # eggs" />
                )}
              </Button>
            )}
            {(phase === "review" || phase === "done") && (
              <Button size="wrap" variant="outline" onClick={restart}>
                {phase === "done"
                  ? t`Import more eggs included with Halvo`
                  : t`Change the selection`}
              </Button>
            )}
          </div>
        </>
      )}
    </div>
  );
}

function BundledEggRow({ row }: { row: Row }) {
  const { t } = useLingui();
  const name = row.egg.name;
  let text: ReactNode;
  switch (row.state) {
    case "previewing":
      text = t`Preparing the preview…`;
      break;
    case "preview_failed":
      text = t`No preview: ${row.message}`;
      break;
    case "imported":
      text = t`Imported.`;
      break;
    case "import_failed":
      text = t`Not imported: ${row.message}`;
      break;
    case "importing":
      text = t`Importing…`;
      break;
    case "preview": {
      const { preview } = row;
      if (preview.definition === null) {
        text = t`The preview has no complete definition: this egg cannot be imported here.`;
      } else if (preview.error_count > 0) {
        text = (
          <Plural
            value={preview.error_count}
            one="# error: this egg cannot be imported here."
            other="# errors: this egg cannot be imported here."
          />
        );
      } else if (preview.warning_count > 0) {
        text = (
          <Plural
            value={preview.warning_count}
            one="Ready to import, with # warning. Check it in the full preview."
            other="Ready to import, with # warnings. Check them in the full preview."
          />
        );
      } else {
        text = t`Ready to import. The preview found no problems.`;
      }
      break;
    }
  }
  const previewId = row.state === "preview" || row.state === "importing" ? row.preview.id : null;
  return (
    <li className="flex min-w-0 flex-col gap-1 py-2" data-bundled-egg={row.egg.file}>
      <p className="text-sm break-words">
        <span className="font-medium" translate="no">
          {name}
        </span>
        {": "}
        {text}
      </p>
      {previewId !== null && (
        <a
          href={`/admin/eggs/import?preview=${encodeURIComponent(previewId)}`}
          target="_blank"
          rel="noopener"
          className="inline-flex min-h-6 items-center self-start text-sm font-medium text-primary underline-offset-3 hover:underline"
        >
          {t`Full preview of ${name}`}
          <span className="sr-only">{` ${t`(opens in a new tab)`}`}</span>
        </a>
      )}
    </li>
  );
}
