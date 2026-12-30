// The formats of an API key for tools made for another panel (SPEC-0016 D5 to
// D7, TASK-0614), and the resource matrix of such an application key: what each
// level of a resource is in native permissions. The panel stores and checks only
// these (gen/compat); a unit test compares the table with
// contracts/openapi/compat/permissions.yaml.
import type { Permission } from "@halvo/permissions";
import type { Schemas } from "@/lib/api";

export type KeyFormat = Schemas["ApiKeyFormat"];
export type CompatFormat = Exclude<KeyFormat, "halvo">;

/** The names of the panels; never translated. */
export const FORMAT_NAMES: Readonly<Record<KeyFormat, string>> = {
  halvo: "Halvo",
  pterodactyl: "Pterodactyl",
  pelican: "Pelican",
};

export type CompatLevel = "none" | "read" | "write";

export interface CompatResource {
  id: string;
  /** Its names in each panel; empty where the panel does not have it. */
  names: Readonly<Record<CompatFormat, readonly string[]>>;
  read: readonly Permission[];
  /** Without `read`, which this level always includes. */
  write: readonly Permission[];
  /** What the key must have from another resource. */
  needs: readonly Permission[];
}

export const COMPAT_RESOURCES = [
  {
    id: "users",
    names: { pterodactyl: ["users"], pelican: ["user"] },
    read: ["admin.users.read"],
    write: ["admin.users.manage", "admin.users.preferences"],
    needs: [],
  },
  {
    id: "servers",
    names: { pterodactyl: ["servers"], pelican: ["server"] },
    read: ["admin.servers.read"],
    write: [
      "admin.servers.create",
      "admin.servers.details",
      "admin.servers.resources",
      "admin.servers.allocations",
      "admin.servers.startup",
      "admin.servers.suspend",
      "admin.servers.reinstall",
      "admin.servers.delete",
      "admin.servers.transfer",
    ],
    needs: [],
  },
  {
    // One row: Halvo has one permission for nodes and what belongs to them.
    id: "nodes",
    names: { pterodactyl: ["nodes", "allocations", "locations"], pelican: ["node", "allocation"] },
    read: ["admin.nodes.read"],
    write: ["admin.nodes.manage"],
    needs: [],
  },
  {
    id: "eggs",
    names: { pterodactyl: ["nests", "eggs"], pelican: ["egg"] },
    read: ["admin.eggs.read"],
    write: ["admin.eggs.manage"],
    needs: [],
  },
  {
    id: "database_hosts",
    names: { pterodactyl: ["database_hosts"], pelican: ["database_host"] },
    read: ["admin.database_hosts.read"],
    write: ["admin.database_hosts.manage"],
    needs: [],
  },
  {
    id: "server_databases",
    names: { pterodactyl: ["server_databases"], pelican: ["server_database"] },
    read: [],
    write: ["admin.servers.databases"],
    needs: ["admin.servers.read"],
  },
  {
    id: "mounts",
    names: { pterodactyl: [], pelican: ["mount"] },
    read: ["admin.mounts.read"],
    write: ["admin.mounts.manage"],
    needs: [],
  },
  {
    id: "roles",
    names: { pterodactyl: [], pelican: ["role"] },
    read: ["admin.roles.read"],
    write: ["admin.roles.manage"],
    needs: [],
  },
  {
    id: "webhooks",
    names: { pterodactyl: [], pelican: ["webhook"] },
    read: ["admin.webhooks.read"],
    write: ["admin.webhooks.manage"],
    needs: [],
  },
] as const satisfies readonly CompatResource[];

export type CompatResourceId = (typeof COMPAT_RESOURCES)[number]["id"];
export type CompatLevels = Readonly<Partial<Record<CompatResourceId, CompatLevel>>>;

/** The resources that the panel of this format has, in the order of the page. */
export function compatResources(format: CompatFormat): (CompatResource & {
  id: CompatResourceId;
})[] {
  return COMPAT_RESOURCES.filter((resource) => resource.names[format].length > 0);
}

/** The native permissions of the chosen levels; write includes read (D7). */
export function compatScopes(format: CompatFormat, levels: CompatLevels): Permission[] {
  return compatResources(format).flatMap(({ id, read, write }) => {
    const level = levels[id] ?? "none";
    if (level === "none") return [];
    return level === "read" ? read : [...read, ...write];
  });
}

/** The chosen resources that need a permission which no other choice gives. */
export function compatUnmetNeeds(format: CompatFormat, levels: CompatLevels): CompatResourceId[] {
  const scopes = new Set(compatScopes(format, levels));
  return compatResources(format)
    .filter(({ id }) => (levels[id] ?? "none") !== "none")
    .filter(({ needs }) => needs.some((need) => !scopes.has(need)))
    .map(({ id }) => id);
}
