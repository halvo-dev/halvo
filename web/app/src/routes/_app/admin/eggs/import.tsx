import { createFileRoute } from "@tanstack/react-router";
import { ImportPage } from "@/features/eggs/import-page";

const IMPORT_ID = /^eim_[0-9a-z]{26}$/;

/** `?preview=<EggImportID>`: the stored preview under review (not a secret, D6). */
export const Route = createFileRoute("/_app/admin/eggs/import")({
  validateSearch: (search: Record<string, unknown>): { preview?: string } =>
    typeof search.preview === "string" && IMPORT_ID.test(search.preview)
      ? { preview: search.preview }
      : {},
  component: function ImportRoute() {
    const { preview } = Route.useSearch();
    return <ImportPage previewId={preview} />;
  },
});
