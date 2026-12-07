import { createFileRoute } from "@tanstack/react-router";
import type { EggEditorTab } from "@/features/eggs/egg-editor";
import { EggPage } from "@/features/eggs/egg-page";
import { ENTRY_EGG_TABS, parseEntryTab } from "@/routes/-entry-search";

export const Route = createFileRoute("/_app/admin/eggs/$eggId")({
  // TASK-0313: the editor tab is part of the URL, like the admin server page.
  validateSearch: (search: Record<string, unknown>): { tab?: EggEditorTab } => {
    const tab = parseEntryTab(ENTRY_EGG_TABS, search.tab);
    return tab === undefined ? {} : { tab };
  },
  component: function EggRoute() {
    const { eggId } = Route.useParams();
    const { tab } = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <EggPage
        key={eggId}
        eggId={eggId}
        tab={tab}
        onTab={(next) =>
          void navigate({ search: next === "general" ? {} : { tab: next }, replace: true })
        }
      />
    );
  },
});
