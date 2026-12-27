// "Export" on the egg page (TASK-0595 AC-01): the format, what it cannot carry
// (getEggExportReport) and the download. The report is always read before the
// download; the panel leaves out exactly what it lists.
import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { DownloadIcon, TriangleAlertIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { eggExportReportQueryOptions } from "@/features/eggs/egg-queries";
import { CheckboxField, RadioField } from "@/features/eggs/form-fields";
import { EGG_GONE, eggFailureText } from "@/features/eggs/import-errors";
import {
  api,
  type EggDefinition,
  type EggRecord,
  isApiError,
  type Schemas,
  unwrap,
} from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { saveTextFile } from "@/lib/download";

type ExportFormat = Schemas["EggExportFormat"];
type ExportEncoding = Schemas["EggExportEncoding"];
type ExportReport = Schemas["EggExportReport"];
type LossyEntry = Schemas["EggExportLossyEntry"];
type ReportCode = Schemas["EggExportReportCode"];

/** The name the panel chose (EggExportContentDisposition), or a plain one. */
export function exportFileName(header: string | null, encoding: ExportEncoding): string {
  const name = /^attachment; filename="(egg-[a-z0-9-]{1,64}\.(?:json|yaml))"$/.exec(header ?? "");
  return name?.[1] ?? `egg-export.${encoding}`;
}

export function EggExportSheet({ record }: { record: EggRecord }) {
  const { t } = useLingui();
  const name = record.definition.name;
  return (
    // Nothing is entered here that could be lost.
    <SideSheet dirty={false}>
      <SideSheetTrigger className={buttonVariants({ variant: "outline" })}>
        <DownloadIcon aria-hidden="true" />
        <Trans>Export</Trans>
      </SideSheetTrigger>
      <SideSheetContent size="md">
        <SideSheetHeader>
          <SideSheetTitle>{t`Export ${name}`}</SideSheetTitle>
          <SideSheetDescription>
            <Trans>
              The file holds the egg only: no servers, no values of servers and no address of this
              panel. The saved version is exported, without unsaved changes on this page.
            </Trans>
          </SideSheetDescription>
        </SideSheetHeader>
        <ExportForm record={record} />
      </SideSheetContent>
    </SideSheet>
  );
}

type DownloadState =
  | { kind: "idle" }
  | { kind: "pending" }
  | { kind: "done"; file: string }
  | { kind: "error"; text: string };

function ExportForm({ record }: { record: EggRecord }) {
  const { t, i18n } = useLingui();
  const [format, setFormat] = useState<ExportFormat>("halvo");
  const [chosenEncoding, setEncoding] = useState<ExportEncoding>("json");
  const [includeHidden, setIncludeHidden] = useState(false);
  const [download, setDownload] = useState<DownloadState>({ kind: "idle" });
  // Pterodactyl reads JSON only; the panel refuses YAML for it.
  const encoding = format === "ptdl_v2" ? "json" : chosenEncoding;
  const options = { format, include_hidden_defaults: includeHidden };
  const report = useQuery(eggExportReportQueryOptions(record.id, options));
  const hasHidden = record.definition.variables.some(
    (variable) => variable.user_access === "hidden",
  );
  const pending = download.kind === "pending";

  async function save() {
    if (pending || report.data === undefined) return;
    setDownload({ kind: "pending" });
    await attempt(
      async () => {
        const result = await api.GET("/api/application/eggs/{egg_id}/export", {
          params: { path: { egg_id: record.id }, query: { ...options, encoding } },
          parseAs: "text",
        });
        // Text, not the parsed file: it is saved byte for byte as the panel wrote it.
        const text: string = await unwrap(Promise.resolve(result));
        const file = exportFileName(result.response.headers.get("Content-Disposition"), encoding);
        saveTextFile(file, text, encoding === "json" ? "application/json" : "application/yaml");
        setDownload({ kind: "done", file });
      },
      {
        onError: (error) =>
          setDownload({
            kind: "error",
            text: eggFailureText(i18n, error, t`The egg could not be exported. Try again.`),
          }),
      },
    );
  }

  function choose(change: () => void) {
    change();
    setDownload({ kind: "idle" });
  }

  return (
    <>
      <SideSheetBody className="gap-6">
        <RadioField<ExportFormat>
          legend={t`Format`}
          value={format}
          onChange={(next) => choose(() => setFormat(next))}
          options={[
            {
              value: "halvo",
              label: t`Halvo`,
              hint: t`For another Halvo panel or as a copy; it can hold every field.`,
            },
            { value: "plcn_v3", label: t`Pelican`, hint: t`PLCN_v3, as JSON or YAML.` },
            {
              value: "ptdl_v2",
              label: t`Pterodactyl`,
              hint: t`PTDL_v2; Pterodactyl reads JSON only.`,
            },
          ]}
        />
        {format !== "ptdl_v2" && (
          <RadioField<ExportEncoding>
            legend={t`File type`}
            value={encoding}
            onChange={(next) => choose(() => setEncoding(next))}
            options={[
              { value: "json", label: "JSON" },
              { value: "yaml", label: "YAML" },
            ]}
            inline
          />
        )}
        {hasHidden && (
          <CheckboxField
            pointer="/include_hidden_defaults"
            label={t`Include the default values of hidden variables`}
            hint={
              <Trans>
                They may hold passwords or tokens. Without them the file has empty values.
              </Trans>
            }
            checked={includeHidden}
            onChange={(next) => choose(() => setIncludeHidden(next))}
          />
        )}
        <section
          aria-label={t`What the file does not hold`}
          className="flex min-w-0 flex-col gap-4"
        >
          {report.data !== undefined ? (
            <ReportView report={report.data} definition={record.definition} />
          ) : isApiError(report.error, "not_found") ? (
            <LoadError compact title={i18n._(EGG_GONE)} />
          ) : report.isError ? (
            <LoadError
              compact
              title={t`Halvo could not check what this format leaves out. Try again.`}
              error={report.error}
              fallback={t`Halvo could not check what this format leaves out. Try again.`}
              onRetry={() => report.refetch()}
            />
          ) : (
            <div aria-busy="true" className="flex flex-col gap-2">
              <p role="status" className="sr-only">
                {t`Checking what this format leaves out…`}
              </p>
              <Skeleton className="h-5 w-2/3" />
              <Skeleton className="h-16 w-full" />
            </div>
          )}
        </section>
      </SideSheetBody>
      <SideSheetFooter>
        <p
          role={download.kind === "error" ? "alert" : "status"}
          className={
            download.kind === "error"
              ? "text-sm break-words text-destructive sm:me-auto"
              : "text-sm break-words text-muted-foreground sm:me-auto"
          }
        >
          {download.kind === "error"
            ? download.text
            : download.kind === "done"
              ? t`${download.file} was saved.`
              : ""}
        </p>
        <SideSheetClose render={<Button type="button" variant="outline" />}>
          <Trans>Close</Trans>
        </SideSheetClose>
        <Button
          type="button"
          disabled={report.data === undefined}
          aria-busy={pending}
          aria-disabled={pending}
          onClick={() => void save()}
        >
          {pending ? <Trans>Downloading…</Trans> : <Trans>Download file</Trans>}
        </Button>
      </SideSheetFooter>
    </>
  );
}

const CODES = [
  "startup_extra_dropped",
  "stop_unrepresentable",
  "started_regex_dropped",
  "parser_unsupported",
  "rule_unrepresentable",
  "field_unsupported",
] as const satisfies readonly ReportCode[];

function ReportView({ report, definition }: { report: ExportReport; definition: EggDefinition }) {
  const { t } = useLingui();
  const title: Record<(typeof CODES)[number], string> = {
    startup_extra_dropped: t`More startup commands than the format holds`,
    stop_unrepresentable: t`Stop methods the format does not know`,
    started_regex_dropped: t`Expressions that detect the start`,
    parser_unsupported: t`Kinds of config files the format does not know`,
    rule_unrepresentable: t`Variable rules the format does not know`,
    field_unsupported: t`Fields the format does not have`,
  };
  // A warning, not a loss: the file holds the update URL in full. The URL itself is
  // never shown, it may contain an access token.
  const urlWarning = report.lossy.some((entry) => entry.code === "update_url_has_query");
  // hidden_defaults names the same variables in a readable way.
  const left = report.lossy.filter(
    (entry) => entry.code !== "update_url_has_query" && entry.code !== "hidden_default_blanked",
  );
  const known = CODES.map((code) => ({
    key: code as string,
    title: title[code],
    entries: left.filter((entry) => entry.code === code),
  }));
  const other = left.filter((entry) => !CODES.some((code) => code === entry.code));
  const groups = [...known, { key: "other", title: t`Other fields`, entries: other }].filter(
    (group) => group.entries.length > 0,
  );
  return (
    <>
      {urlWarning && (
        <Callout
          variant="warning"
          data-export-url-warning=""
          icon={<TriangleAlertIcon aria-hidden="true" />}
          title={<Trans>The update URL of this egg has parameters</Trans>}
          description={
            <Trans>
              They may contain an access token, and the file holds the URL in full. Check it before
              you pass the file on.
            </Trans>
          }
        />
      )}
      {left.length === 0 ? (
        <p role="status" className="text-sm" data-export-complete="">
          {report.hidden_defaults.length === 0 ? (
            <Trans>The file holds every field of this egg.</Trans>
          ) : (
            <Trans>The file holds every field of this egg except the values below.</Trans>
          )}
        </p>
      ) : (
        <div className="flex min-w-0 flex-col gap-3" data-export-lossy="">
          <p role="status" className="text-sm font-medium">
            {t`${plural(left.length, {
              one: "# field is left out of the file",
              other: "# fields are left out of the file",
            })}`}
          </p>
          {groups.map((group) => (
            <ReportGroup key={group.key} title={group.title}>
              {group.entries.map((entry) => (
                <ReportEntry
                  key={`${entry.code}${entry.pointer}`}
                  entry={entry}
                  definition={definition}
                />
              ))}
            </ReportGroup>
          ))}
        </div>
      )}
      {report.hidden_defaults.length > 0 && (
        <ReportGroup title={t`Hidden variables without their default value`}>
          {report.hidden_defaults.map((name) => (
            <li key={name}>
              <code translate="no" className="font-mono text-xs break-all">
                {name}
              </code>
            </li>
          ))}
        </ReportGroup>
      )}
    </>
  );
}

function ReportGroup({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="flex min-w-0 flex-col gap-1.5">
      <h3 className="text-sm font-medium break-words text-muted-foreground">{title}</h3>
      <ul className="flex min-w-0 flex-col gap-1.5 text-sm">{children}</ul>
    </section>
  );
}

function ReportEntry({ entry, definition }: { entry: LossyEntry; definition: EggDefinition }) {
  const name = useFieldName()(entry.pointer, definition);
  return (
    <li className="flex min-w-0 flex-wrap items-baseline gap-x-2">
      {name !== undefined && <span className="min-w-0 break-words">{name}</span>}
      <code translate="no" className="font-mono text-xs break-all text-muted-foreground">
        {entry.pointer}
      </code>
    </li>
  );
}

/** What a report pointer is about, in words; undefined leaves the pointer alone. */
function useFieldName(): (pointer: string, definition: EggDefinition) => string | undefined {
  const { t } = useLingui();
  return (pointer, definition) => {
    const [, field = "", index = ""] = pointer.split("/");
    const at = /^\d+$/.test(index) ? Number(index) : -1;
    switch (field) {
      case "startup": {
        const label = definition.startup[at]?.label;
        return label === undefined ? t`Startup commands` : t`Startup command “${label}”`;
      }
      case "images": {
        const label = definition.images[at]?.label;
        return label === undefined ? t`Images` : t`Image “${label}”`;
      }
      case "variables": {
        const name = definition.variables[at]?.env_name;
        return name === undefined ? t`Variables` : t`Variable ${name}`;
      }
      case "config_files": {
        const path = definition.config_files[at]?.path;
        return path === undefined ? t`Config files` : t`Config file ${path}`;
      }
      case "startup_mode":
        return t`Shell mode`;
      case "runtime":
        return t`Runtime`;
      case "tags":
        return t`Tags`;
      case "features":
        return t`Features`;
      case "default_port":
        return t`Default port`;
      case "stop":
        return t`Stop method`;
      case "stop_timeout_seconds":
        return t`Stop timeout`;
      case "startup_timeout_seconds":
        return t`Startup timeout`;
      case "started":
        return t`Start detection`;
      case "install":
        return t`Install`;
      case "file_denylist":
        return t`Protected files`;
      case "source":
        return t`Update URL`;
      case "icon":
        return t`Picture`;
      default:
        return undefined;
    }
  };
}
