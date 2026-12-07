import type { EggRecord, EggSummary } from "@/lib/api";
import { makeEggRecord, makeEggSummary } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { server } from "@/test/msw";

/** Serves the egg list (one page) and each egg's record by ID. */
export function serveEggs(records: EggRecord[], summaries?: EggSummary[]) {
  server.use(
    onGet("/api/application/eggs", () =>
      json({
        data:
          summaries ??
          records.map((record) =>
            makeEggSummary({
              id: record.id,
              version: record.version,
              name: record.definition.name,
              tags: record.definition.tags,
              image_count: record.definition.images.length,
              server_count: record.server_count,
              source_format: record.source?.format ?? null,
            }),
          ),
        next_cursor: null,
      }),
    ),
    onGet("/api/application/eggs/{egg_id}", ({ params }) => {
      const record = records.find((candidate) => candidate.id === params.egg_id);
      return record === undefined ? problem("not_found") : json(record);
    }),
  );
}

export { makeEggRecord };
