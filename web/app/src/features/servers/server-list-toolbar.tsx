// TASK-0587 (F2-UI-05, F2-UI-03; patterns.md "Filters and search"): the
// toolbar of `/servers`. The scope (all, mine, shared with me) and the text
// search, both in the URL, and the layout (table or cards), which is the
// account's `dashboard_layout`: it follows the viewer to every browser and
// stays out of the URL. The panel searches the names of every listed server;
// the server ID and the address only match the viewer's own servers. The list
// has no filter for state, node, owner or egg: the API has none, and one over
// the loaded page alone would hide matches.
import { Trans, useLingui } from "@lingui/react/macro";
import { LayoutGridIcon, ListIcon } from "lucide-react";
import { SearchField } from "@/components/ui/search-field";
import { SegmentedControl } from "@/components/ui/segmented";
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
  return (
    <search
      aria-label={t`Filter servers`}
      className="flex min-w-0 flex-col gap-5 max-sm:gap-3"
      data-server-toolbar=""
    >
      {/* The layout stands inside the search landmark so that the reading and
          tab order follow the two rows on screen. At 320 px the
          two groups are centred, so an open theme menu covers "All" fully
          instead of leaving a 13 px sliver of it to tap (WCAG 2.5.8). */}
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-3 max-[22rem]:justify-center">
        <SegmentedControl<ServerOwnershipFilter | "all">
          label={t`Show`}
          value={search.ownership ?? "all"}
          onValueChange={(value) =>
            onSearch({ ...search, ownership: value === "all" ? undefined : value })
          }
          items={[
            { value: "all", label: t`All` },
            { value: "owner", label: t`Mine` },
            { value: "others", label: t`Shared with me` },
          ]}
        />
        <SegmentedControl<ServerListLayout>
          label={t`Layout`}
          value={layout}
          onValueChange={onLayout}
          items={[
            { value: "table", label: t`Table`, icon: <ListIcon />, iconOnly: true },
            { value: "grid", label: t`Cards`, icon: <LayoutGridIcon />, iconOnly: true },
          ]}
        />
      </div>
      {layoutError !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {layoutError}
        </p>
      )}
      {/* The label and the hint are for assistive technology; the placeholder,
          the icon and "Search" name the field on screen, and the empty result
          explains the owned-only ID and address match. */}
      <SearchField
        className="[&>label]:sr-only [&>p]:sr-only"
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
    </search>
  );
}
