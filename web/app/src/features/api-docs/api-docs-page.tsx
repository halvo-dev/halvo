// TASK-0591 (AC-02): the documentation of this panel's own API. It lists every
// request an API key can make, by area, with a search. Users who may see the
// application keys can switch to the admin API. The data is the contract of
// this very version, so it is right without a connection to the internet.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { ChevronRightIcon, DownloadIcon, SearchXIcon } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { SearchField } from "@/components/ui/search-field";
import { SegmentedControl } from "@/components/ui/segmented";
import {
  FilterBar,
  FilterField,
  FilterSelect,
  filterSearchClass,
} from "@/features/admin/admin-filters";
import {
  framedListClass,
  ListSkeleton,
  LoadingFrame,
  Mono,
  useNumber,
} from "@/features/admin/admin-ui";
import type { ApiDocsSearch, ApiSurface } from "@/features/api-docs/api-docs-search";
import { OperationDetails, permissionWords } from "@/features/api-docs/operation-details";
import {
  type ApiDocument,
  AREAS,
  type Area,
  listOperations,
  loadApiDocument,
  matches,
  type Operation,
  permissionsOf,
} from "@/features/api-docs/spec";
import { saveTextFile } from "@/lib/download";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

function useAreaLabel(surface: ApiSurface): (area: Area) => string {
  const { t } = useLingui();
  return (area) => {
    switch (area) {
      case "servers":
        return t`Servers`;
      case "power":
        return t`Console and power`;
      case "files":
        return t`Files`;
      case "databases":
        return t`Databases`;
      case "schedules":
        return t`Schedules`;
      case "backups":
        return t`Backups`;
      case "network":
        return t`Network`;
      case "startup":
        return t`Startup`;
      case "mounts":
        return t`Mounts`;
      case "subusers":
        return t`Subusers`;
      case "transfers":
        return t`Transfers`;
      case "nodes":
        return t`Nodes`;
      case "eggs":
        return t`Eggs`;
      case "users":
        return t`Users`;
      case "roles":
        return t`Roles`;
      case "signin":
        return t`Sign-in providers`;
      case "webhooks":
        return t`Webhooks`;
      case "activity":
        return surface === "client" ? t`Activity` : t`Audit log`;
      case "settings":
        return t`Settings`;
      case "system":
        return t`Health, logs and updates`;
      case "other":
        return t`Other`;
    }
  };
}

function useApiDocument() {
  return useQuery({
    queryKey: ["api-docs"] as const,
    queryFn: async () => {
      const { text, document } = await loadApiDocument();
      return { text, document, operations: listOperations(document) };
    },
    // Part of this version of the app: it cannot change while the page is open.
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
}

export function ApiDocsPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const search = useSearch({ from: "/_app/api-docs" });
  const docs = useApiDocument();
  // Only their holders can create a key for the admin API.
  const mayUseAdminApi = canPerform(user, "admin.api_keys.read");
  // A link to one request may leave out which API it belongs to.
  const linked = docs.data?.operations.find((operation) => operation.id === search.op);
  const surface: ApiSurface = mayUseAdminApi
    ? (search.api ?? linked?.surface ?? "client")
    : "client";
  const text = docs.data?.text;
  return (
    <>
      <PageHeader
        title={t`API documentation`}
        description={<Trans>Every request a script can make with an API key.</Trans>}
        info={
          <div className="flex flex-col gap-2">
            <p>
              <Trans>
                Send the key in the Authorization header. The names and descriptions of the requests
                are in English.
              </Trans>
            </p>
            <p>
              <Trans>
                An error is a JSON object; its field <Mono>code</Mono> says what went wrong. A long
                list comes in pages: send <Mono>next_cursor</Mono> as <Mono>cursor</Mono> to get the
                next one.
              </Trans>
            </p>
            <p>
              <Trans>
                The OpenAPI file holds the requests of the client API and of the admin API.
              </Trans>
            </p>
          </div>
        }
        action={
          <Button
            variant="outline"
            aria-disabled={text === undefined}
            onClick={() => {
              if (text !== undefined) {
                saveTextFile("halvo-openapi.json", text, "application/json");
              }
            }}
          >
            <DownloadIcon aria-hidden="true" />
            <Trans>OpenAPI file</Trans>
          </Button>
        }
      />
      {docs.isPending ? (
        <LoadingFrame label={t`Loading the API documentation…`}>
          <ListSkeleton rows={6} />
        </LoadingFrame>
      ) : docs.isError ? (
        <LoadError
          title={t`The API documentation could not be loaded`}
          description={t`Reload the page. After an update of the panel the open page can be out of date.`}
          onRetry={() => docs.refetch()}
        />
      ) : (
        <Operations
          key={surface}
          surface={surface}
          mayUseAdminApi={mayUseAdminApi}
          search={search}
          document={docs.data.document}
          all={docs.data.operations}
        />
      )}
    </>
  );
}

function Operations({
  surface,
  mayUseAdminApi,
  search,
  document,
  all,
}: {
  surface: ApiSurface;
  mayUseAdminApi: boolean;
  search: ApiDocsSearch;
  document: ApiDocument;
  all: readonly Operation[];
}) {
  const { t, i18n } = useLingui();
  const n = useNumber();
  const areaLabel = useAreaLabel(surface);
  const navigate = useNavigate();
  const linked = search.op;
  const [open, setOpen] = useState<ReadonlySet<string>>(
    () => new Set(linked === undefined ? [] : [linked]),
  );
  const [target] = useState(linked);

  // A link to one request shows it, however long the list above it is.
  useEffect(() => {
    if (target === undefined) return;
    window.document.getElementById(rowId(target))?.scrollIntoView({ block: "start" });
  }, [target]);

  function set(next: Partial<ApiDocsSearch>) {
    void navigate({
      to: "/api-docs",
      // The list stays the one that is shown, also after a link without its API.
      search: (before) => ({
        ...before,
        api: surface === "application" ? surface : undefined,
        ...next,
      }),
      replace: true,
      resetScroll: false,
    });
  }

  function toggle(id: string) {
    const next = new Set(open);
    if (next.delete(id)) {
      if (linked === id) set({ op: undefined });
    } else {
      next.add(id);
      // The address of the page now leads to this request.
      set({ op: id });
    }
    setOpen(next);
  }

  const here = all.filter((operation) => operation.surface === surface);
  const areas = AREAS.filter((area) => here.some((operation) => operation.area === area));
  const area = areas.find((candidate) => candidate === search.area);
  const query = search.q ?? "";
  const shown = here.filter(
    (operation) =>
      (area === undefined || operation.area === area) &&
      (query === "" ||
        matches(operation, query, [
          areaLabel(operation.area),
          ...permissionsOf(operation).map((key) => permissionWords(key, i18n.locale)),
        ])),
  );
  const filtered = area !== undefined || query !== "";
  const reset = () => set({ area: undefined, q: undefined });
  return (
    <div className="flex min-w-0 flex-col gap-5">
      <FilterBar
        label={t`Search the API documentation`}
        status={shown.length === 1 ? t`1 request shown.` : t`${n(shown.length)} requests shown.`}
        onReset={filtered ? reset : undefined}
      >
        <SearchField
          className={filterSearchClass}
          label={t`Address, name, permission or error`}
          value={query}
          maxLength={100}
          onSearch={(text) => {
            set({ q: text === "" ? undefined : text });
            return true;
          }}
        />
        <FilterSelect
          label={t`Area`}
          value={area ?? ""}
          onChange={(event) => {
            const value = event.currentTarget.value;
            set({ area: value === "" ? undefined : value });
          }}
        >
          <option value="">{t`All areas`}</option>
          {areas.map((candidate) => (
            <option key={candidate} value={candidate}>
              {areaLabel(candidate)}
            </option>
          ))}
        </FilterSelect>
        {mayUseAdminApi && (
          <FilterField label={t`API`} className="basis-full sm:w-auto sm:basis-auto">
            <SegmentedControl<ApiSurface>
              label={t`API`}
              items={[
                { value: "client", label: t`Client API` },
                { value: "application", label: t`Admin API` },
              ]}
              value={surface}
              onValueChange={(value) =>
                set({
                  api: value === "application" ? value : undefined,
                  area: undefined,
                  op: undefined,
                })
              }
            />
          </FilterField>
        )}
      </FilterBar>
      <p className="max-w-prose text-sm break-words text-muted-foreground">
        {surface === "client" ? (
          <Trans>
            These requests need a key from <KeysLink surface={surface} />. It acts as you, with your
            permissions on a server or fewer.
          </Trans>
        ) : (
          <Trans>
            These requests need a key from <KeysLink surface={surface} />. It holds the admin
            permissions chosen at its creation.
          </Trans>
        )}
      </p>
      {shown.length === 0 ? (
        <EmptyState
          icon={<SearchXIcon />}
          title={t`No request matches`}
          description={
            <Trans>
              The search looks at addresses, names, permissions and error codes. Try fewer words.
            </Trans>
          }
          action={
            <Button variant="outline" onClick={reset}>
              <Trans>Reset filters</Trans>
            </Button>
          }
        />
      ) : (
        areas.map((candidate) => {
          const entries = shown.filter((operation) => operation.area === candidate);
          return entries.length === 0 ? null : (
            <section
              key={candidate}
              aria-labelledby={`area-${candidate}`}
              data-area={candidate}
              className="flex min-w-0 flex-col gap-3"
            >
              <h2 id={`area-${candidate}`} className="text-section break-words">
                {areaLabel(candidate)}
              </h2>
              <ul className={framedListClass}>
                {entries.map((operation) => (
                  <OperationRow
                    key={operation.id}
                    document={document}
                    operation={operation}
                    open={open.has(operation.id)}
                    onToggle={() => toggle(operation.id)}
                  />
                ))}
              </ul>
            </section>
          );
        })
      )}
    </div>
  );
}

const rowId = (id: string) => `operation-${id}`;

function KeysLink({ surface }: { surface: ApiSurface }) {
  const className =
    "rounded-sm font-medium text-primary underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";
  return surface === "client" ? (
    <Link to="/account/api-keys" className={className}>
      <Trans>your API keys</Trans>
    </Link>
  ) : (
    <Link to="/admin/api-keys" className={className}>
      <Trans>the application API keys</Trans>
    </Link>
  );
}

function OperationRow({
  document,
  operation,
  open,
  onToggle,
}: {
  document: ApiDocument;
  operation: Operation;
  open: boolean;
  onToggle: () => void;
}) {
  const detailsId = useId();
  return (
    <li
      id={rowId(operation.id)}
      data-operation={operation.id}
      className="min-w-0 scroll-mt-20 bg-card"
    >
      <h3 className="min-w-0">
        <button
          type="button"
          aria-expanded={open}
          aria-controls={open ? detailsId : undefined}
          onClick={onToggle}
          className="flex w-full min-w-0 cursor-pointer items-start gap-2.5 px-4 py-2.5 text-start transition-colors hover:bg-secondary focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-solid focus-visible:outline-ring motion-reduce:transition-none xl:px-[23px]"
        >
          <ChevronRightIcon
            aria-hidden="true"
            className={cn(
              "mt-0.5 size-4 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none",
              open && "rotate-90",
            )}
          />
          <span className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span lang="en" className="text-sm font-semibold break-words">
              {operation.summary}
            </span>{" "}
            <Mono className="font-normal text-muted-foreground">
              <span className="font-semibold text-foreground">{operation.method}</span>{" "}
              {operation.path}
            </Mono>
          </span>
        </button>
      </h3>
      {open && (
        <div id={detailsId}>
          <OperationDetails document={document} operation={operation} />
        </div>
      )}
    </li>
  );
}
