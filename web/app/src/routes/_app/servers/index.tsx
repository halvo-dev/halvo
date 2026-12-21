import { createFileRoute } from "@tanstack/react-router";
import { parseServerListSearch } from "@/features/servers/server-list-search";
import { ServersPage } from "@/features/servers/servers-page";

export const Route = createFileRoute("/_app/servers/")({
  validateSearch: parseServerListSearch,
  component: ServersPage,
});
