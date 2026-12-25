// TASK-0587 (F2-UI-05, F2-UI-03; patterns.md "Filters and search"): the
// toolbar of `/servers`. One `<search>` row with the text search (names of
// every listed server; the server ID and the address only match the viewer's
// own servers, as the panel searches) and the ownership tabs as filter chips
// (all, mine, shared with me), both in the URL. Beside it the layout toggle
// (table or cards), which is the account's `dashboard_layout`, not a filter:
// it follows the viewer to every browser and stays out of the URL.
import { Trans, useLingui } from "@lingui/react/macro";
import { FilterChip, FilterChipGroup } from "@/components/ui/filter-chips";
import { SearchField } from "@/components/ui/search-field";
import type { ServerListLayout } from "@/features/servers/server-list-preferences";
import {
  SERVER_SEARCH_MAX_LENGTH,
  type ServerListSearch,
  type ServerOwnershipFilter,
} from "@/features/servers/server-list-search";

export function ServerListToolbar({
  search,
  onSearch,
  layout,
  onLayout,
  layoutError,
}: {
  search: ServerListSearch;
  onSearch: (search: ServerListSearch) => void;
  layout: ServerListLayout;
  onLayout: (layout: ServerListLayout) => void;
  /** The layout change was not saved (the previous view is back). */
  layoutError: string | undefined;
}) {
  const { t } = useLingui();
  const tabs: { value: ServerOwnershipFilter | undefined; label: string }[] = [
    { value: undefined, label: t`All` },
    { value: "owner", label: t`Mine` },
    { value: "others", label: t`Shared with me` },
  ];
  return (
    <div className="flex min-w-0 flex-col gap-2" data-server-toolbar="">
      {/* Density (TASK-0432/0441: seven German rows at 1280x800): one 40 px
          line. The search's label and hint are for assistive technology;
          the placeholder, the icon and "Search" name the field on screen, and
          the empty result explains the owned-only ID and address match. */}
      <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-3">
        <search
          aria-label={t`Filter servers`}
          className="flex min-w-0 flex-1 basis-full flex-wrap items-center gap-x-4 gap-y-3 lg:basis-0"
        >
          <SearchField
            className="min-w-0 flex-1 basis-72 [&>label]:sr-only [&>p]:sr-only"
            label={t`Search servers`}
            placeholder={t`Name, server ID or address…`}
            value={search.q ?? ""}
            maxLength={SERVER_SEARCH_MAX_LENGTH}
            onSearch={(text) => {
              onSearch({ ...search, q: text === "" ? undefined : text });
              return true;
            }}
            hint={
              <Trans>
                Server names; for your own servers also the server ID or an address such as
                203.0.113.7:25570.
              </Trans>
            }
          />
          <FilterChipGroup label={t`Show`}>
            {tabs.map((tab) => (
              <FilterChip
                key={tab.value ?? "all"}
                pressed={search.ownership === tab.value}
                onClick={() => onSearch({ ...search, ownership: tab.value })}
              >
                {tab.label}
              </FilterChip>
            ))}
          </FilterChipGroup>
        </search>
        <FilterChipGroup label={t`Layout`}>
          <FilterChip pressed={layout === "table"} onClick={() => onLayout("table")}>
            <Trans>Table</Trans>
          </FilterChip>
          <FilterChip pressed={layout === "grid"} onClick={() => onLayout("grid")}>
            <Trans>Cards</Trans>
          </FilterChip>
        </FilterChipGroup>
      </div>
      {layoutError !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {layoutError}
        </p>
      )}
    </div>
  );
}
