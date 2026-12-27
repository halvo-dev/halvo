// TASK-0591 (AC-02): what somebody with a key needs to know about one request:
// the permission, the parameters, the body, the response, the errors and one
// example with curl, with a placeholder instead of a key.
import { problems } from "@halvo/api-client";
import { type Permission, permissions } from "@halvo/permissions";
import { Trans, useLingui } from "@lingui/react/macro";
import { type ReactNode, useRef } from "react";
import { CopyButton } from "@/components/ui/copy-button";
import {
  Table,
  TableBody,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Disclosure, Mono, useNumber } from "@/features/admin/admin-ui";
import { Nested, ParameterList, SchemaFields } from "@/features/api-docs/schema-fields";
import { type ApiDocument, curlExample, type Operation } from "@/features/api-docs/spec";
import { permissionDescription } from "@/features/subusers/permission-matrix";

/** The words the key pages use for a permission; the key itself if it is unknown. */
export function permissionWords(key: string, locale: string): string {
  return Object.hasOwn(permissions, key) ? permissionDescription(key as Permission, locale) : key;
}

function Part({ title, children }: { title: string; children: ReactNode }) {
  // Several requests can be open: headings, not landmarks that repeat.
  return (
    <div className="flex min-w-0 flex-col gap-1" data-part="">
      <h4 className="text-sm font-semibold">{title}</h4>
      {children}
    </div>
  );
}

function PermissionLine({ permission }: { permission: string }) {
  const { i18n } = useLingui();
  const words = permissionWords(permission, i18n.locale);
  return (
    <>
      {words} {words !== permission && <Mono className="text-muted-foreground">{permission}</Mono>}
    </>
  );
}

function PermissionPart({ operation }: { operation: Operation }) {
  const { t } = useLingui();
  const { permission, byField } = operation;
  const field = byField?.field ?? "";
  return (
    <Part title={t`Permission of the key`}>
      {permission !== undefined && (
        <p className="text-sm break-words">
          <PermissionLine permission={permission} />
        </p>
      )}
      {byField?.values !== undefined && (
        <>
          <p className="text-sm break-words">
            <Trans>
              It depends on the field <Mono>{field}</Mono>:
            </Trans>
          </p>
          <ul className="flex min-w-0 flex-col gap-1 text-sm">
            {Object.entries(byField.values).map(([value, key]) => (
              <li key={value} className="break-words">
                <Mono className="font-semibold">{value}</Mono>: <PermissionLine permission={key} />
              </li>
            ))}
          </ul>
        </>
      )}
      {byField?.present !== undefined && (
        <p className="text-sm break-words">
          <Trans>
            With the field <Mono>{field}</Mono> also:{" "}
            <PermissionLine permission={byField.present} />
          </Trans>
        </p>
      )}
      {permission === undefined && byField === undefined && (
        <p className="text-sm break-words">
          <Trans>None. The response holds only what the key may see.</Trans>
        </p>
      )}
    </Part>
  );
}

function ErrorsPart({ operation }: { operation: Operation }) {
  const { t } = useLingui();
  const n = useNumber();
  const known = operation.errors
    .flatMap((code) => {
      const definition = Object.hasOwn(problems, code)
        ? problems[code as keyof typeof problems]
        : undefined;
      return definition === undefined ? [] : [{ code, ...definition }];
    })
    .sort((a, b) => a.status - b.status || a.code.localeCompare(b.code, "en"));
  return (
    <Part title={t`Errors`}>
      <Disclosure label={t`Show ${n(known.length)} possible errors`}>
        <TableFrame className="my-1">
          <Table aria-label={t`Errors`}>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="w-16">{t`Status`}</TableHead>
                <TableHead>{t`Code and meaning`}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {known.map(({ code, status, title }) => (
                <TableRow key={code}>
                  <TableCell className="align-top tabular-nums">{status}</TableCell>
                  <TableCell className="whitespace-normal">
                    <Mono>{code}</Mono>
                    <span lang="en" className="block text-sm break-words">
                      {title}
                    </span>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TableFrame>
      </Disclosure>
    </Part>
  );
}

function Example({ code }: { code: string }) {
  const { t } = useLingui();
  const block = useRef<HTMLPreElement>(null);
  return (
    <Part title={t`Example with curl`}>
      <pre
        ref={block}
        translate="no"
        className="my-1 rounded-lg border bg-subtle px-3 py-2.5 font-mono text-xs leading-relaxed break-all whitespace-pre-wrap"
      >
        <code>{code}</code>
      </pre>
      <CopyButton
        value={code}
        label={t`Copy the example`}
        className="self-start"
        onFailed={() => {
          if (block.current !== null) window.getSelection()?.selectAllChildren(block.current);
        }}
      />
      <p className="text-xs break-words text-muted-foreground">
        <Trans>
          Put your key and your values in place of the dots and of the words in capital letters.
        </Trans>
      </p>
    </Part>
  );
}

export function OperationDetails({
  document,
  operation,
}: {
  document: ApiDocument;
  operation: Operation;
}) {
  const { t } = useLingui();
  const { body } = operation;
  return (
    <div className="grid min-w-0 grid-cols-1 gap-x-8 gap-y-5 px-4 pt-1 pb-5 xl:grid-cols-[minmax(0,1fr)_minmax(0,28rem)] xl:px-[23px]">
      <div className="flex min-w-0 flex-col gap-5">
        {operation.description !== undefined && (
          <p lang="en" className="max-w-prose text-sm break-words whitespace-pre-line">
            {operation.description}
          </p>
        )}
        <PermissionPart operation={operation} />
        {operation.parameters.length > 0 && (
          <Part title={t`Parameters`}>
            <ParameterList document={document} parameters={operation.parameters} />
          </Part>
        )}
        {body !== undefined && (
          <Part title={t`Body`}>
            <p className="text-xs break-words text-muted-foreground">
              <Mono>{body.type}</Mono>, {body.required ? t`required` : t`optional`}
            </p>
            {body.description !== undefined && (
              <p lang="en" className="max-w-prose text-sm break-words">
                {body.description}
              </p>
            )}
            <SchemaFields document={document} schema={body.schema} direction="request" />
          </Part>
        )}
        <Part title={t`Response`}>
          {operation.answers.map(({ schema, ...answer }) => (
            <div key={answer.status} className="min-w-0">
              <p className="text-sm break-words">
                <span className="font-semibold tabular-nums">{answer.status}</span>{" "}
                <span lang="en">{answer.description}</span>
              </p>
              {schema !== undefined && answer.type === "application/json" && (
                <Nested label={t`Fields of the response`}>
                  {() => <SchemaFields document={document} schema={schema} direction="response" />}
                </Nested>
              )}
            </div>
          ))}
        </Part>
        <ErrorsPart operation={operation} />
      </div>
      <div className="min-w-0">
        <Example code={curlExample(document, operation, window.location.origin)} />
      </div>
    </div>
  );
}
