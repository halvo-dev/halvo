// TASK-0435 (AC-02): a startup command as one wrapped monospace block, the
// way it reads in a shell, with its `{{…}}` placeholders highlighted inline
// (critique 2026-12-05: pill chips were hard to read). Text only: the node
// fills the placeholders at the start, the UI never renders templates (D51).
import { useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { argvToLine } from "@/features/resources/resource-model";
import { cn } from "@/lib/utils";

const PLACEHOLDER = /\{\{[^{}]*\}\}/g;

/** The line split into plain text and placeholders, in order. */
export function splitPlaceholders(line: string): { text: string; placeholder: boolean }[] {
  const parts: { text: string; placeholder: boolean }[] = [];
  let last = 0;
  for (const match of line.matchAll(PLACEHOLDER)) {
    if (match.index > last) parts.push({ text: line.slice(last, match.index), placeholder: false });
    parts.push({ text: match[0], placeholder: true });
    last = match.index + match[0].length;
  }
  if (last < line.length) parts.push({ text: line.slice(last), placeholder: false });
  return parts;
}

/**
 * `shell`: the one argument is a line for a shell (SPEC-0002 D63) and reads as
 * it is, without the quotes that keep the arguments of a list apart.
 */
export function CommandLine({
  argv,
  shell,
  className,
}: {
  argv: readonly string[];
  shell?: boolean;
  className?: string;
}) {
  const { t } = useLingui();
  const line = shell === true ? argv.join(" ") : argvToLine(argv);
  let content: ReactNode;
  if (line === "") {
    content = <span className="font-sans text-muted-foreground">{t`(empty)`}</span>;
  } else {
    let offset = 0;
    content = splitPlaceholders(line).map((part) => {
      const key = offset;
      offset += part.text.length;
      return part.placeholder ? (
        <mark
          key={key}
          className="rounded-sm bg-primary/15 px-0.5 text-foreground"
          data-placeholder=""
        >
          {part.text}
        </mark>
      ) : (
        <span key={key}>{part.text}</span>
      );
    });
  }
  return (
    <pre
      translate="no"
      className={cn(
        "min-w-0 rounded-lg border bg-muted/50 px-3 py-2.5 font-mono text-xs leading-relaxed [overflow-wrap:anywhere] whitespace-pre-wrap",
        className,
      )}
      data-command-line=""
    >
      {content}
    </pre>
  );
}
