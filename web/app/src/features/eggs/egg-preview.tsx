// Read-only views of a definition and of an import's issue report (AC-36, T-L04,
// T-B07). Everything from an egg is rendered as text: React escapes it, nothing
// is interpreted as HTML or Markdown.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, InfoIcon, TriangleAlertIcon } from "lucide-react";
import { type ReactNode, type Ref, useId } from "react";
import { Fact, Facts } from "@/components/facts";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { isShellMode, useStartupModeLabel } from "@/features/eggs/shell-mode";
import type { EggDefinition, EggImportIssue, EggVariable, EggVariableRules } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { occurrenceKeys } from "@/lib/occurrence-keys";
import { cn } from "@/lib/utils";

// Moved to @/components/facts and @/lib/occurrence-keys; re-exported for existing importers.
export { Fact, Facts, occurrenceKeys };

export function PreviewSection({
  title,
  children,
  className,
  headingRef,
}: {
  title: string;
  children: ReactNode;
  className?: string;
  /** Makes the heading a programmatic focus target (tabIndex -1), e.g. after a panel closes. */
  headingRef?: Ref<HTMLHeadingElement>;
}) {
  const id = useId();
  return (
    <Card role="region" aria-labelledby={id} className={className}>
      <CardHeader>
        <CardTitle>
          <h2
            id={id}
            ref={headingRef}
            tabIndex={headingRef !== undefined ? -1 : undefined}
            className={cn(
              "text-section break-words",
              headingRef !== undefined && headingFocusClass,
            )}
          >
            {title}
          </h2>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">{children}</CardContent>
    </Card>
  );
}

/** Each argv element as its own chip, so element boundaries are visible (D34). */
export function Argv({ argv }: { argv: readonly string[] }) {
  const { t } = useLingui();
  const keys = occurrenceKeys(argv);
  return (
    <ol translate="no" className="flex flex-wrap gap-1.5" aria-label={t`Arguments`}>
      {argv.map((arg, index) => (
        <li key={keys[index]} className="max-w-full">
          <code className="inline-block max-w-full rounded-md border bg-muted px-1.5 py-0.5 font-mono text-xs break-all">
            {arg === "" ? <em className="font-sans not-italic opacity-70">{t`(empty)`}</em> : arg}
          </code>
        </li>
      ))}
    </ol>
  );
}

/** The one line of a shell-mode startup command, as written. */
function StartupLine({ line }: { line: string }) {
  return (
    <code
      translate="no"
      className="block max-w-full rounded-md border bg-muted px-2 py-1 font-mono text-xs break-all whitespace-pre-wrap"
    >
      {line}
    </code>
  );
}

/**
 * Read-only monospace text (install script, log tail). A read-only textarea is
 * focusable and scrollable with the keyboard and only ever holds text.
 */
export function CodeBlock({
  label,
  value,
  rows = 12,
}: {
  label: string;
  value: string;
  rows?: number;
}) {
  const id = useId();
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      <textarea
        id={id}
        readOnly
        value={value}
        rows={rows}
        spellCheck={false}
        wrap="off"
        className="w-full min-w-0 resize-y rounded-lg border bg-muted/50 p-3 font-mono text-xs leading-relaxed outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50"
      />
    </div>
  );
}

export function useAccessLabel() {
  const { t } = useLingui();
  return (access: EggVariable["user_access"]): string =>
    access === "write" ? t`Owner can change` : access === "read" ? t`Owner can see` : t`Hidden`;
}

/** A list rule holds up to 256 values; the hint of a field names this many of a longer one. */
const HINT_VALUES = 5;

/**
 * One line describing a variable's rules, e.g. "Whole number, 1 to 500, optional".
 * `hint` is for the text below a field, which a screen reader reads with the
 * field: the field offers every value itself, so a long list is cut there.
 */
export function useRulesSummary({ hint = false }: { hint?: boolean } = {}) {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (rules: EggVariableRules): string => {
    const parts: string[] = [];
    switch (rules.type) {
      case "string": {
        parts.push(t`Text`);
        if (rules.min_length !== null || rules.max_length !== null) {
          const min = n(rules.min_length ?? 0);
          parts.push(
            rules.max_length !== null
              ? t`${min} to ${n(rules.max_length)} characters`
              : t`at least ${min} characters`,
          );
        }
        if (rules.patterns.length > 0) parts.push(t`pattern ${rules.patterns.join(" · ")}`);
        break;
      }
      case "integer": {
        parts.push(t`Whole number`);
        if (rules.minimum !== null && rules.maximum !== null) {
          parts.push(t`${n(rules.minimum)} to ${n(rules.maximum)}`);
        } else if (rules.minimum !== null) {
          parts.push(t`at least ${n(rules.minimum)}`);
        } else if (rules.maximum !== null) {
          parts.push(t`at most ${n(rules.maximum)}`);
        }
        break;
      }
      case "boolean":
        parts.push(t`Switch: ${rules.true_value ?? ""} or ${rules.false_value ?? ""}`);
        break;
      case "enum": {
        const values = rules.values.map((v) => (v === "" ? '""' : v));
        if (hint && values.length > 2 * HINT_VALUES) {
          const first = values.slice(0, HINT_VALUES).join(", ");
          parts.push(t`One of ${n(values.length)} values: ${first}, …`);
        } else {
          parts.push(t`One of: ${values.join(", ")}`);
        }
        break;
      }
    }
    parts.push(rules.required ? t`required` : t`optional`);
    return parts.join(", ");
  };
}

export function VariableFacts({ variable }: { variable: EggVariable }) {
  const { t } = useLingui();
  const accessLabel = useAccessLabel();
  const rulesSummary = useRulesSummary();
  return (
    <Facts>
      <Fact label={t`Environment name`}>
        <code className="font-mono text-xs break-all">{variable.env_name}</code>
      </Fact>
      {variable.description !== "" && <Fact label={t`Description`}>{variable.description}</Fact>}
      <Fact label={t`Default`}>
        {variable.default === "" ? (
          <span className="text-muted-foreground">{t`(empty)`}</span>
        ) : (
          <code className="font-mono text-xs break-all">{variable.default}</code>
        )}
      </Fact>
      <Fact label={t`Access`}>{accessLabel(variable.user_access)}</Fact>
      <Fact label={t`Rules`}>{rulesSummary(variable.rules)}</Fact>
    </Facts>
  );
}

/** The installer's file system; absent means read-only (SPEC-0002 D68). */
export function useRootfsLabel() {
  const { t } = useLingui();
  return (rootfs: NonNullable<EggDefinition["install"]>["rootfs"]): string =>
    rootfs === "writable" ? t`Writable` : t`Read-only`;
}

/** The whole definition, read-only: what an import would save (T-L04). */
export function EggDefinitionView({ definition }: { definition: EggDefinition }) {
  const { t } = useLingui();
  const stop = definition.stop;
  const modeLabel = useStartupModeLabel();
  const rootfsLabel = useRootfsLabel();
  return (
    // Short sections stand in pairs once there is room; long ones take the row.
    <div className="@container">
      <div className="grid min-w-0 gap-5 @4xl:grid-cols-2">
        <PreviewSection title={t`General`}>
          <Facts>
            <Fact label={t`Name`}>{definition.name}</Fact>
            <Fact label={t`Author`}>{definition.author === "" ? "–" : definition.author}</Fact>
            <Fact label={t`Description`}>
              <span className="whitespace-pre-line">
                {definition.description === "" ? "–" : definition.description}
              </span>
            </Fact>
            <Fact label={t`Tags`}>
              {definition.tags.length > 0 ? definition.tags.join(", ") : "–"}
            </Fact>
            <Fact label={t`Features`}>
              {definition.features.length > 0 ? definition.features.join(", ") : "–"}
            </Fact>
          </Facts>
        </PreviewSection>

        <PreviewSection title={t`Images`}>
          <ul className="flex flex-col gap-2">
            {definition.images.map((image, index) => (
              <li key={`${image.label}-${image.ref}`} className="flex flex-col gap-0.5 text-sm">
                <span className="font-medium break-words">
                  {image.label}
                  {index === 0 && (
                    <span className="ms-2 text-xs font-normal text-muted-foreground">
                      <Trans>(default)</Trans>
                    </span>
                  )}
                </span>
                <code className="font-mono text-xs break-all">{image.ref}</code>
                {image.java_major !== undefined && (
                  <span className="text-xs text-muted-foreground">{t`Java ${image.java_major}`}</span>
                )}
              </li>
            ))}
          </ul>
        </PreviewSection>

        <PreviewSection title={t`Startup`}>
          <Facts>
            <Fact label={t`Default port`}>{definition.default_port}</Fact>
            <Fact label={t`Startup timeout`}>{t`${definition.startup_timeout_seconds} s`}</Fact>
            <Fact label={t`Startup command`}>{modeLabel(definition.startup_mode)}</Fact>
            {definition.runtime !== undefined && (
              <Fact label={t`Runtime`}>{t`Java, with memory options set by Halvo`}</Fact>
            )}
          </Facts>
          <ul className="flex flex-col gap-3">
            {definition.startup.map((command) => (
              <li key={command.label} className="flex flex-col gap-1.5">
                <span className="text-sm font-medium break-words">{command.label}</span>
                {isShellMode(definition) ? (
                  <StartupLine line={command.argv.join(" ")} />
                ) : (
                  <Argv argv={command.argv} />
                )}
              </li>
            ))}
          </ul>
        </PreviewSection>

        <PreviewSection title={t`Stop and start detection`}>
          <Facts>
            <Fact label={t`Stop`}>
              {stop.kind === "signal" ? (
                t`Signal ${stop.signal ?? ""}`
              ) : stop.kind === "native" ? (
                t`The stop signal of the image`
              ) : (
                <>
                  {t`Console command`}{" "}
                  <code className="font-mono text-xs break-all">{stop.command}</code>
                </>
              )}
            </Fact>
            <Fact label={t`Stop timeout`}>{t`${definition.stop_timeout_seconds} s`}</Fact>
            <Fact label={t`Started texts`}>
              <TextList values={definition.started.substrings} />
            </Fact>
            <Fact label={t`Started expressions`}>
              <TextList values={definition.started.regexes} />
            </Fact>
            <Fact label={t`Colour codes`}>
              {definition.started.strip_ansi ? t`Removed before matching` : t`Kept`}
            </Fact>
          </Facts>
        </PreviewSection>

        <PreviewSection title={t`Install`} className="@4xl:col-span-full">
          {definition.install === null ? (
            <p className="text-sm text-muted-foreground">
              <Trans>This egg has no install script.</Trans>
            </p>
          ) : (
            <>
              <Facts>
                <Fact label={t`Installer image`}>
                  <code className="font-mono text-xs break-all">{definition.install.image}</code>
                </Fact>
                <Fact label={t`Shell`}>{definition.install.shell}</Fact>
                <Fact label={t`Timeout`}>{t`${definition.install.timeout_seconds} s`}</Fact>
                <Fact label={t`File system of the installer`}>
                  {rootfsLabel(definition.install.rootfs)}
                </Fact>
              </Facts>
              <CodeBlock
                label={t`Install script`}
                value={definition.install.script}
                rows={Math.min(12, Math.max(4, definition.install.script.split("\n").length + 1))}
              />
            </>
          )}
        </PreviewSection>

        <PreviewSection title={t`Variables`} className="@4xl:col-span-full">
          {definition.variables.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              <Trans>This egg has no variables.</Trans>
            </p>
          ) : (
            <ul className="grid grid-cols-1 gap-x-10 @4xl:grid-cols-2">
              {definition.variables.map((variable) => (
                <li
                  key={variable.env_name}
                  className="flex min-w-0 flex-col gap-2 border-t py-3 first:border-t-0 first:pt-0 last:pb-0 @4xl:nth-2:border-t-0 @4xl:nth-2:pt-0"
                >
                  <span className="font-medium break-words">{variable.name}</span>
                  <VariableFacts variable={variable} />
                </li>
              ))}
            </ul>
          )}
        </PreviewSection>

        <PreviewSection title={t`Config files`} className="@4xl:col-span-full">
          {definition.config_files.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              <Trans>No config files are patched.</Trans>
            </p>
          ) : (
            <ul className="flex flex-col gap-4">
              {definition.config_files.map((file) => (
                <li key={file.path} className="flex flex-col gap-2">
                  <span className="text-sm">
                    <code className="font-mono text-xs break-all">{file.path}</code>{" "}
                    <span className="text-muted-foreground">
                      ({file.parser}
                      {file.create ? `, ${t`created if missing`}` : ""}
                      {file.path_template === true ? `, ${t`placeholders in the path`}` : ""})
                    </span>
                  </span>
                  <ul className="flex flex-col gap-1 ps-4 text-sm">
                    {file.edits.map((edit, index) => (
                      <li
                        key={occurrenceKeys(file.edits.map((e) => JSON.stringify(e)))[index]}
                        className="break-words"
                      >
                        <code className="font-mono text-xs break-all">{edit.key}</code> ={" "}
                        <code className="font-mono text-xs break-all">{edit.value}</code>{" "}
                        <span className="text-muted-foreground">({edit.type})</span>
                        {edit.when_current_equals !== null && (
                          <span className="text-muted-foreground">
                            {" "}
                            {t`only when the current value is`}{" "}
                            <code className="font-mono text-xs break-all">
                              {edit.when_current_equals}
                            </code>
                          </span>
                        )}
                        {typeof edit.when_current_matches === "string" && (
                          <span className="text-muted-foreground">
                            {" "}
                            {t`only when the current value matches`}{" "}
                            <code className="font-mono text-xs break-all">
                              {edit.when_current_matches}
                            </code>
                          </span>
                        )}
                      </li>
                    ))}
                  </ul>
                </li>
              ))}
            </ul>
          )}
        </PreviewSection>

        {definition.file_denylist.length > 0 && (
          <PreviewSection title={t`Protected files`} className="@4xl:col-span-full">
            <TextList values={definition.file_denylist} />
          </PreviewSection>
        )}
      </div>
    </div>
  );
}

function TextList({ values }: { values: readonly string[] }) {
  if (values.length === 0) return <>–</>;
  const keys = occurrenceKeys(values);
  return (
    <ul className="flex flex-col gap-0.5">
      {values.map((value, index) => (
        <li key={keys[index]}>
          <code className="font-mono text-xs break-all">{value}</code>
        </li>
      ))}
    </ul>
  );
}

const SEVERITIES = ["error", "warning", "info"] as const;

/** What an import issue means, in the reader's language. */
function useIssueTitle(): (issue: EggImportIssue) => string {
  const { t } = useLingui();
  return ({ code, severity }) => {
    switch (code) {
      case "limit_exceeded":
        return t`Too large or too many entries`;
      case "field_missing":
        return t`A field is missing`;
      case "field_invalid":
        return t`A field is not valid`;
      case "field_ignored":
        return t`A field was ignored`;
      case "duplicate":
        return t`An entry exists twice`;
      case "image_invalid":
        return t`An image name is not valid`;
      case "path_invalid":
        return t`A path is not valid`;
      case "placeholder_rewritten":
        return t`A placeholder was rewritten`;
      case "placeholder_unknown":
        return t`A placeholder is unknown`;
      case "startup_shell_construct":
        // A warning means the import went on in shell mode (SPEC-0002 D67).
        return severity === "error"
          ? t`The startup command uses shell syntax`
          : t`The startup command uses shell syntax, so the egg runs in shell mode`;
      case "startup_shell_interpreter":
        return severity === "error"
          ? t`The startup command starts a shell`
          : t`The startup command starts a shell, so the egg runs in shell mode`;
      case "stop_unsupported":
        return t`The stop command is not supported`;
      case "parser_unsupported":
        return t`A file format is not supported`;
      case "edit_unsupported":
        // A note means the change is applied, unlike in the panel the egg comes from.
        return severity === "info"
          ? t`A condition in a config file now takes effect`
          : t`A change to a config file is not supported`;
      case "rule_untranslatable":
        return t`A validation rule could not be translated`;
      case "rule_conflict":
        return t`Validation rules contradict each other`;
      case "default_invalid":
        return t`A default value breaks its own rules`;
      case "variable_renamed":
        return t`A variable was renamed`;
      case "variable_access_adjusted":
        return t`Who may see or change a variable was adjusted`;
      case "inheritance_dropped":
        return t`The link to another egg was dropped`;
      case "inheritance_unresolved":
        return t`The egg builds on another egg`;
      case "script_normalized":
        return t`The install script was tidied up`;
      case "script_references_renamed":
        return t`The scripts use a renamed variable`;
      case "feature_unknown":
        return t`A feature is unknown`;
      case "runtime_suggested":
        return t`A runtime is suggested`;
    }
  };
}

/** Every issue of an import, grouped by severity, with its pointers (AC-36). */
export function IssueReport({
  issues,
  truncated,
}: {
  issues: readonly EggImportIssue[];
  truncated: boolean;
}) {
  const { t } = useLingui();
  const title = useIssueTitle();
  const heading = {
    error: (count: number) => t`Errors (${count})`,
    warning: (count: number) => t`Warnings (${count})`,
    info: (count: number) => t`Notes (${count})`,
  };
  const icon = {
    error: <CircleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-destructive" />,
    warning: <TriangleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-warning" />,
    info: <InfoIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />,
  };
  if (issues.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        <Trans>The import found no issues.</Trans>
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-5">
      {SEVERITIES.map((severity) => {
        const group = issues.filter((issue) => issue.severity === severity);
        if (group.length === 0) return null;
        const keys = occurrenceKeys(group.map((issue) => JSON.stringify(issue)));
        return (
          <section key={severity} className="flex flex-col gap-2" data-severity={severity}>
            <h3 className="flex items-center gap-2 text-sm font-semibold">
              {icon[severity]}
              {heading[severity](group.length)}
            </h3>
            <ul className="flex flex-col divide-y border-t [&>li:last-child]:pb-0">
              {group.map((issue, index) => (
                <li key={keys[index]} className="flex flex-col gap-1 py-3 text-sm">
                  <p className="font-medium break-words">{title(issue)}</p>
                  {/* The panel writes this line in English; the title says the same in short. */}
                  <p lang="en" className="break-words text-muted-foreground">
                    {issue.detail}
                  </p>
                  <dl className="flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-muted-foreground">
                    <div className="flex min-w-0 gap-1">
                      <dt>{t`Code`}</dt>
                      <dd className="min-w-0 font-mono break-all">{issue.code}</dd>
                    </div>
                    {issue.source_pointer !== null && (
                      <div className="flex min-w-0 gap-1">
                        <dt>{t`Source`}</dt>
                        <dd className="min-w-0 font-mono break-all">{issue.source_pointer}</dd>
                      </div>
                    )}
                    {issue.target_pointer !== null && (
                      <div className="flex min-w-0 gap-1">
                        <dt>{t`Target`}</dt>
                        <dd className="min-w-0 font-mono break-all">{issue.target_pointer}</dd>
                      </div>
                    )}
                  </dl>
                </li>
              ))}
            </ul>
          </section>
        );
      })}
      {truncated && (
        <p className="text-sm text-muted-foreground">
          <Trans>The report was cut off after 500 issues.</Trans>
        </p>
      )}
    </div>
  );
}
