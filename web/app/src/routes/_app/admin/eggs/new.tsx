import { createFileRoute } from "@tanstack/react-router";
import type { EggEditorTab } from "@/features/eggs/egg-editor";
import { NewEggPage } from "@/features/eggs/new-egg-page";
import { ENTRY_EGG_TABS, parseEntryTab } from "@/routes/-entry-search";

export const Route = createFileRoute("/_app/admin/eggs/new")({
  // TASK-0313: the editor tab is part of the URL, like the admin server page.
  validateSearch: (search: Record<string, unknown>): { tab?: EggEditorTab } => {
    const tab = parseEntryTab(ENTRY_EGG_TABS, search.tab);
    return tab === undefined ? {} : { tab };
  },
  component: function NewEggRoute() {
    const { tab } = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <NewEggPage
        tab={tab}
        onTab={(next) =>
          void navigate({ search: next === "general" ? {} : { tab: next }, replace: true })
        }
      />
    );
  },
});
