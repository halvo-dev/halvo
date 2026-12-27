import { createFileRoute } from "@tanstack/react-router";
import { ApiDocsPage } from "@/features/api-docs/api-docs-page";
import { parseApiDocsSearch } from "@/features/api-docs/api-docs-search";

export const Route = createFileRoute("/_app/api-docs")({
  validateSearch: parseApiDocsSearch,
  component: ApiDocsPage,
});
