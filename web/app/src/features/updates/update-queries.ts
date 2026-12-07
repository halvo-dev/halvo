// Queries of the SPEC-0012 update operations (TASK-0118). The overview is the
// stored result of the last index check (reading never fetches, D9); it is
// polled while a run is open or maintenance is on, a single run while open.
import { queryOptions } from "@tanstack/react-query";
import { isRunOpen, overviewBusy, UPDATE_POLL_MS } from "@/features/updates/update-model";
import { api, unwrap } from "@/lib/api";
import { pollUnlessMaintenance } from "@/lib/maintenance";

export const updateKeys = {
  all: ["updates"] as const,
  overview: () => [...updateKeys.all, "overview"] as const,
  run: (runId: string) => [...updateKeys.all, "run", runId] as const,
};

/** `GET /api/application/updates`. */
export const updatesQueryOptions = queryOptions({
  queryKey: updateKeys.overview(),
  queryFn: () => unwrap(api.GET("/api/application/updates")),
  refetchInterval: (query) =>
    pollUnlessMaintenance(
      query.state.data !== undefined && overviewBusy(query.state.data) ? UPDATE_POLL_MS : false,
      query.state.error,
    ),
  retry: false,
});

/** `GET /api/application/updates/runs/{run_id}`, polled while the run is open. */
export function updateRunQueryOptions(runId: string) {
  return queryOptions({
    queryKey: updateKeys.run(runId),
    queryFn: () =>
      unwrap(
        api.GET("/api/application/updates/runs/{run_id}", {
          params: { path: { run_id: runId } },
        }),
      ),
    refetchInterval: (query) =>
      pollUnlessMaintenance(
        query.state.data !== undefined && isRunOpen(query.state.data) ? UPDATE_POLL_MS : false,
        query.state.error,
      ),
    retry: false,
  });
}
