// TASK-0591 (AC-02): the fields of a body or an answer, and one line per
// parameter. Nested objects open one level at a time: some have more than a
// hundred fields. The names and descriptions come from the contract and stay
// English; everything is a text node.
import { useLingui } from "@lingui/react/macro";
import { type ReactNode, useState } from "react";
import { DisclosureSummary, Mono, useNumber } from "@/features/admin/admin-ui";
import {
  type ApiDocument,
  fieldsOf,
  type Parameter,
  resolve,
  type Schema,
  shapesOf,
  typeText,
} from "@/features/api-docs/spec";

/** What a value is sent in or read from: read-only fields are no part of a body. */
export type Direction = "request" | "response";

const listClass = "flex min-w-0 flex-col divide-y";

/** The bounds of a value in words; undefined when the contract names none. */
function useLimits(): (schema: Schema) => string | undefined {
  const { t } = useLingui();
  const n = useNumber();
  return (schema) => {
    if (schema.enum !== undefined || schema.const !== undefined) return undefined;
    const { minLength, maxLength, minimum, maximum, minItems, maxItems } = schema;
    if (maxLength !== undefined) {
      const most = n(maxLength);
      if (minLength === maxLength) return t`Exactly ${most} characters`;
      return minLength !== undefined && minLength > 0
        ? t`${n(minLength)} to ${most} characters`
        : t`At most ${most} characters`;
    }
    if (maxItems !== undefined) {
      const most = n(maxItems);
      return minItems !== undefined && minItems > 0
        ? t`${n(minItems)} to ${most} entries`
        : t`At most ${most} entries`;
    }
    if (minimum !== undefined && maximum !== undefined) return t`${n(minimum)} to ${n(maximum)}`;
    if (minimum !== undefined) return t`At least ${n(minimum)}`;
    if (maximum !== undefined) return t`At most ${n(maximum)}`;
    return undefined;
  };
}

function Entry({
  name,
  type,
  note,
  description,
  schema,
  children,
}: {
  name: string;
  type: string;
  note: string;
  description: string | undefined;
  schema: Schema;
  children?: ReactNode;
}) {
  const { t } = useLingui();
  const limits = useLimits()(schema);
  const values = schema.const !== undefined ? [schema.const] : schema.enum;
  const facts = [
    limits,
    schema.default === undefined ? undefined : t`Default: ${JSON.stringify(schema.default)}`,
  ].filter((fact) => fact !== undefined);
  return (
    <li className="flex min-w-0 flex-col gap-1 py-2.5" data-field={name}>
      <p className="flex min-w-0 flex-wrap items-baseline gap-x-2.5 gap-y-0.5 text-xs text-muted-foreground">
        <Mono className="text-[13px] font-semibold text-foreground">{name}</Mono>
        <Mono>{type}</Mono>
        <span>{note}</span>
      </p>
      {description !== undefined && (
        <p lang="en" className="max-w-prose text-sm break-words whitespace-pre-line">
          {description}
        </p>
      )}
      {values !== undefined && (
        <p className="text-xs text-muted-foreground">
          {values.length === 1 ? t`Always` : t`One of`}{" "}
          <Mono className="break-words">{values.map((value) => String(value)).join(", ")}</Mono>
        </p>
      )}
      {facts.length > 0 && (
        <p className="text-xs break-words text-muted-foreground">{facts.join(" · ")}</p>
      )}
      {children}
    </li>
  );
}

/** A disclosure that renders its content only once it is open. */
export function Nested({ label, children }: { label: string; children: () => ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <details
      className="group/disclosure min-w-0"
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <DisclosureSummary>{label}</DisclosureSummary>
      {open && <div className="min-w-0 border-l pl-3 sm:pl-4">{children()}</div>}
    </details>
  );
}

export function SchemaFields({
  document,
  schema,
  direction,
}: {
  document: ApiDocument;
  schema: Schema;
  direction: Direction;
}) {
  const { t } = useLingui();
  const shapes = shapesOf(document, schema);
  if (shapes.length > 0) {
    return (
      <div className="flex min-w-0 flex-col">
        <p className="py-1.5 text-sm text-muted-foreground">{t`One of these forms:`}</p>
        {shapes.map((shape, index) => {
          const number = index + 1;
          return (
            <Nested key={shape.$ref ?? number} label={t`Form ${number}`}>
              {() => <SchemaFields document={document} schema={shape} direction={direction} />}
            </Nested>
          );
        })}
      </div>
    );
  }
  const fields = fieldsOf(document, schema);
  if (fields === undefined) {
    const { schema: value } = resolve(document, schema);
    return (
      <ul className={listClass}>
        <Entry
          name={t`Value`}
          type={typeText(document, schema)}
          note=""
          description={value.description}
          schema={value}
        />
      </ul>
    );
  }
  const shown = Object.entries(fields.properties ?? {}).filter(
    ([, field]) => (direction === "request" ? field.readOnly : field.writeOnly) !== true,
  );
  return (
    <ul className={listClass}>
      {shown.map(([name, field]) => {
        const { schema: value } = resolve(document, field);
        const inner =
          fieldsOf(document, field) !== undefined || shapesOf(document, field).length > 0;
        return (
          <Entry
            key={name}
            name={name}
            type={typeText(document, field)}
            note={fields.required?.includes(name) ? t`required` : t`optional`}
            description={value.description}
            schema={value}
          >
            {inner && (
              <Nested label={t`Fields of ${name}`}>
                {() => <SchemaFields document={document} schema={field} direction={direction} />}
              </Nested>
            )}
          </Entry>
        );
      })}
    </ul>
  );
}

export function ParameterList({
  document,
  parameters,
}: {
  document: ApiDocument;
  parameters: readonly Parameter[];
}) {
  const { t } = useLingui();
  const place = (parameter: Parameter) =>
    parameter.in === "path"
      ? t`in the address`
      : parameter.in === "query"
        ? t`after the address, as a query`
        : t`as a header`;
  return (
    <ul className={listClass}>
      {parameters.map((parameter) => {
        const { schema } = resolve(document, parameter.schema ?? {});
        const required = parameter.required === true ? t`required` : t`optional`;
        return (
          <Entry
            key={`${parameter.in}-${parameter.name}`}
            name={parameter.name}
            type={typeText(document, parameter.schema ?? {})}
            note={`${required}, ${place(parameter)}`}
            description={parameter.description ?? schema.description}
            schema={schema}
          />
        );
      })}
    </ul>
  );
}
