// Custom headers of a webhook (D25, D42, D46 (8), D48). Stored values are never
// sent to the browser: an existing header shows only its name and whether a
// value is stored, and can be kept, replaced or removed; an endpoint with a
// new origin keeps none (TASK-0687). New values live only
// in the form state until they are saved. Values are typed in plain inputs
// with autocomplete off, so no password manager offers to store them.
import { Trans, useLingui } from "@lingui/react/macro";
import { PlusIcon, Trash2Icon } from "lucide-react";
import { useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { checkboxClass, selectClass } from "@/features/eggs/form-fields";
import {
  type HeaderProblem,
  type HeaderRow,
  headersForOrigin,
  WEBHOOK_LIMITS,
  type WebhookScope,
} from "@/features/webhooks/webhook-model";
import { useHeaderProblemText } from "@/features/webhooks/webhook-ui";
import { cn } from "@/lib/utils";

const maskClass = "[-webkit-text-security:disc]";

export function HeaderEditor({
  scope,
  rows,
  newOrigin,
  onChange,
  problems,
  tooMany,
  serverError,
  errorId,
}: {
  scope: WebhookScope;
  rows: HeaderRow[];
  /** The draft's endpoint has another scheme, host or port than the stored one. */
  newOrigin: boolean;
  onChange: (rows: HeaderRow[]) => void;
  /** Shown per row after a save attempt. */
  problems: ReadonlyMap<string, HeaderProblem>;
  tooMany: boolean;
  serverError: string | undefined;
  errorId: string;
}) {
  const { t } = useLingui();
  const id = useId();
  const problemText = useHeaderProblemText();
  const addRef = useRef<HTMLButtonElement>(null);
  const counter = useRef(0);
  // Values are masked like a password (shoulder-surfing) without type=password,
  // which would invite password managers to store them.
  const [showValues, setShowValues] = useState(false);
  const shown = headersForOrigin(rows, newOrigin);
  const typing = shown.some(
    (row) => row.kind === "new" || (row.kind === "existing" && row.mode === "replace"),
  );
  const global = scope.kind === "global";
  const update = (key: string, patch: Partial<HeaderRow>) =>
    onChange(rows.map((row) => (row.key === key ? ({ ...row, ...patch } as HeaderRow) : row)));

  function add() {
    counter.current += 1;
    const key = `new:${counter.current}`;
    onChange([...rows, { key, kind: "new", name: "", value: "" }]);
    // Focus the new name field once it is rendered.
    requestAnimationFrame(() => document.getElementById(`${id}-${key}-name`)?.focus());
  }

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p className="text-sm text-muted-foreground">
        {global ? (
          <Trans>
            Up to 16 headers are sent with every delivery, for example an API key of the receiver.
            Values are stored encrypted and never shown again.
          </Trans>
        ) : (
          <Trans>
            Up to 16 headers are sent with every delivery, for example an API key of the receiver.
            Values are stored encrypted and never shown again. Authorization can only be set on
            global webhooks.
          </Trans>
        )}
      </p>
      <p role="status" className="text-sm break-words empty:sr-only" data-note="headers-new-origin">
        {newOrigin && rows.some((row) => row.kind === "existing") && (
          <Trans>
            The new endpoint has a different scheme, host or port. Stored header values are not sent
            there: enter each value again or remove the header.
          </Trans>
        )}
      </p>
      {typing && (
        <div className="flex items-center gap-2">
          <input
            id={`${id}-show`}
            type="checkbox"
            className={checkboxClass}
            checked={showValues}
            onChange={(event) => setShowValues(event.currentTarget.checked)}
          />
          <Label htmlFor={`${id}-show`}>{t`Show the values`}</Label>
        </div>
      )}
      {rows.length === 0 ? (
        <p className="text-sm" data-empty="headers">
          <Trans>No custom headers.</Trans>
        </p>
      ) : (
        <ul className="flex flex-col divide-y rounded-lg border" aria-label={t`Custom headers`}>
          {shown.map((row) => {
            const problem = problems.get(row.key);
            const rowErrorId = `${id}-${row.key}-error`;
            const message = problem !== undefined ? problemText(problem, global) : undefined;
            const nameProblem =
              problem === "name_invalid" ||
              problem === "name_protected" ||
              problem === "name_duplicate";
            return (
              <li key={row.key} className="flex min-w-0 flex-col gap-3 p-3" data-header={row.name}>
                {row.kind === "existing" ? (
                  <div className="grid min-w-0 gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,12rem)]">
                    <div className="flex min-w-0 flex-col gap-1">
                      <span className="text-sm text-muted-foreground">{t`Header`}</span>
                      <code translate="no" className="font-mono text-sm break-all">
                        {row.name}
                      </code>
                      {!newOrigin && (
                        <span className="text-sm text-muted-foreground">
                          {t`A value is stored (not shown).`}
                        </span>
                      )}
                    </div>
                    <div className="flex min-w-0 flex-col gap-1.5">
                      <Label htmlFor={`${id}-${row.key}-mode`}>{t`Value of ${row.name}`}</Label>
                      <select
                        id={`${id}-${row.key}-mode`}
                        className={selectClass}
                        value={row.mode}
                        onChange={(event) => {
                          const mode = event.currentTarget.value;
                          if (mode === "keep" || mode === "replace" || mode === "remove") {
                            update(row.key, { mode, value: "" });
                          }
                        }}
                      >
                        {!newOrigin && <option value="keep">{t`Keep`}</option>}
                        <option value="replace">{t`Replace`}</option>
                        <option value="remove">{t`Remove the header`}</option>
                      </select>
                    </div>
                    {row.mode === "replace" && (
                      <div className="flex min-w-0 flex-col gap-1.5 sm:col-span-2">
                        <Label
                          htmlFor={`${id}-${row.key}-value`}
                        >{t`New value of ${row.name}`}</Label>
                        <Input
                          id={`${id}-${row.key}-value`}
                          className={cn("h-10 font-mono", !showValues && maskClass)}
                          autoComplete="off"
                          spellCheck={false}
                          maxLength={WEBHOOK_LIMITS.headerValueBytes}
                          value={row.value}
                          onChange={(event) =>
                            update(row.key, { mode: "replace", value: event.currentTarget.value })
                          }
                          aria-invalid={problem !== undefined}
                          aria-describedby={problem !== undefined ? rowErrorId : undefined}
                        />
                      </div>
                    )}
                    {row.mode === "remove" && (
                      <p className="text-sm text-destructive sm:col-span-2">
                        <Trans>The header is removed when you save.</Trans>
                      </p>
                    )}
                  </div>
                ) : (
                  <div className="grid min-w-0 gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] sm:items-end">
                    <div className="flex min-w-0 flex-col gap-1.5">
                      <Label htmlFor={`${id}-${row.key}-name`}>{t`Header name`}</Label>
                      <Input
                        id={`${id}-${row.key}-name`}
                        className="h-10 font-mono"
                        autoComplete="off"
                        spellCheck={false}
                        placeholder="X-Api-Key"
                        maxLength={WEBHOOK_LIMITS.headerNameBytes}
                        value={row.name}
                        onChange={(event) => update(row.key, { name: event.currentTarget.value })}
                        aria-invalid={nameProblem}
                        aria-describedby={nameProblem ? rowErrorId : undefined}
                      />
                    </div>
                    <div className="flex min-w-0 flex-col gap-1.5">
                      <Label htmlFor={`${id}-${row.key}-value`}>{t`Value`}</Label>
                      <Input
                        id={`${id}-${row.key}-value`}
                        className={cn("h-10 font-mono", !showValues && maskClass)}
                        autoComplete="off"
                        spellCheck={false}
                        maxLength={WEBHOOK_LIMITS.headerValueBytes}
                        value={row.value}
                        onChange={(event) => update(row.key, { value: event.currentTarget.value })}
                        aria-invalid={problem !== undefined && !nameProblem}
                        aria-describedby={
                          problem !== undefined && !nameProblem ? rowErrorId : undefined
                        }
                      />
                    </div>
                    <Button
                      type="button"
                      variant="outline"
                      onClick={() => {
                        onChange(rows.filter((candidate) => candidate.key !== row.key));
                        addRef.current?.focus();
                      }}
                    >
                      <Trash2Icon aria-hidden="true" />
                      <span>{t`Remove`}</span>
                      <span className="sr-only">
                        {row.name !== "" ? `: ${row.name}` : `: ${t`new header`}`}
                      </span>
                    </Button>
                  </div>
                )}
                {message !== undefined && (
                  <p id={rowErrorId} className="text-sm break-words text-destructive">
                    {message}
                  </p>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {tooMany && (
        <p className="text-sm text-destructive" data-error="headers-too-many">
          <Trans>A webhook can have at most 16 headers. Remove some first.</Trans>
        </p>
      )}
      {serverError !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {serverError}
        </p>
      )}
      <Button ref={addRef} type="button" variant="outline" className="self-start" onClick={add}>
        <PlusIcon aria-hidden="true" />
        <Trans>Add header</Trans>
      </Button>
    </div>
  );
}
