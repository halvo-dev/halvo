import { createFileRoute } from "@tanstack/react-router";
import { ImportPage } from "@/features/eggs/import-page";

const IMPORT_ID = /^eim_[0-9a-z]{26}$/;
const EGG_ID = /^egg_[0-9a-z]{26}$/;

/**
 * `?preview=<EggImportID>`: the stored preview under review (not a secret, D6).
 * `&egg=<EggID>`: the egg that is updated from its source (TASK-0673).
 */
export const Route = createFileRoute("/_app/admin/eggs/import")({
  validateSearch: (search: Record<string, unknown>): { preview?: string; egg?: string } =>
    typeof search.preview === "string" && IMPORT_ID.test(search.preview)
      ? {
          preview: search.preview,
          ...(typeof search.egg === "string" && EGG_ID.test(search.egg) ? { egg: search.egg } : {}),
        }
      : {},
  component: function ImportRoute() {
    const { preview, egg } = Route.useSearch();
    return <ImportPage previewId={preview} eggId={egg} />;
  },
});
