import { createFileRoute, useMatch, useNavigate } from "@tanstack/react-router";
import { NO_FILTER } from "@/features/admin-servers/admin-queries";
import { NodePage } from "@/features/nodes/node-page";
import { validateAllocationFilter } from "@/routes/-entry-search";

// The node page and its ports page: two addresses, one header and one row of
// tabs. The page stays mounted between them, so unsaved settings survive. The
// child routes only read their search; what they show is the page's tab.
export const Route = createFileRoute("/_app/admin/nodes/$nodeId")({
  component: function NodeLayoutRoute() {
    const { nodeId } = Route.useParams();
    const navigate = useNavigate();
    const page = useMatch({ from: "/_app/admin/nodes/$nodeId/", shouldThrow: false });
    const ports = useMatch({ from: "/_app/admin/nodes/$nodeId/allocations", shouldThrow: false });
    return (
      <NodePage
        key={nodeId}
        nodeId={nodeId}
        tab={ports !== undefined ? "ports" : page?.search.tab}
        onTab={(next) =>
          void (next === "ports"
            ? navigate({
                to: "/admin/nodes/$nodeId/allocations",
                params: { nodeId },
                replace: true,
              })
            : navigate({
                to: "/admin/nodes/$nodeId",
                params: { nodeId },
                search: next === "overview" ? {} : { tab: next },
                replace: true,
              }))
        }
        filter={{ ...NO_FILTER, ...ports?.search }}
        onFilter={(next) =>
          void navigate({
            to: "/admin/nodes/$nodeId/allocations",
            params: { nodeId },
            search: validateAllocationFilter({ ...next }),
          })
        }
      />
    );
  },
});
