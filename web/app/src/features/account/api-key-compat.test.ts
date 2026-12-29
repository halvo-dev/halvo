// SPEC-0016 § Permissions (TASK-0614 AC-04): the matrix of the key page and the
// one the panel checks are the same.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { permissions } from "@halvo/permissions";
import { describe, expect, it } from "vitest";
import {
  COMPAT_RESOURCES,
  type CompatFormat,
  type CompatLevels,
  type CompatResource,
  compatResources,
  compatScopes,
  compatUnmetNeeds,
} from "@/features/account/api-key-compat";

const CONTRACT = join(
  import.meta.dirname,
  "../../../../../contracts/openapi/compat/permissions.yaml",
);

/** The entries of `resources:`; the file has only this shape, so no YAML parser is needed. */
function contractResources() {
  const text = readFileSync(CONTRACT, "utf8").replace(/^\s*#.*$/gm, "");
  const block = /^resources:\n([\s\S]*?)^\S/m.exec(text)?.[1] ?? "";
  const list = (entry: string, key: string): string[] => {
    const inline = new RegExp(`^ {4}${key}: \\[(.*)\\]$`, "m").exec(entry)?.[1];
    if (inline !== undefined) return inline.split(", ").filter((value) => value !== "");
    const lines = new RegExp(`^ {4}${key}:\\n((?: {6}- .*\\n)+)`, "m").exec(entry)?.[1] ?? "";
    return [...lines.matchAll(/- (\S+)/g)].map((match) => match[1] ?? "");
  };
  return block
    .split(/^ {2}- /m)
    .filter((entry) => entry.trim() !== "")
    .map((entry) => `    ${entry}`)
    .map((entry) => ({
      pterodactyl: list(entry, "pterodactyl"),
      pelican: /^ {4}pelican: (\S+)$/m.exec(entry)?.[1] ?? "",
      read: list(entry, "read"),
      write: list(entry, "write"),
      needs: list(entry, "needs"),
    }));
}

describe("the resource matrix of a compatible application key", () => {
  // Task: TASK-0614 AC-04
  it("names only native permissions that an application key can have", () => {
    const resources: readonly CompatResource[] = COMPAT_RESOURCES;
    for (const { id, read, write, needs } of resources) {
      for (const key of [...read, ...write, ...needs]) {
        expect(Object.hasOwn(permissions, key), `${id}: ${key}`).toBe(true);
        expect(permissions[key].scope).toBe("admin");
        expect(permissions[key].grantableTo).toContain("api_key");
      }
    }
  });

  // Task: TASK-0614 AC-04
  it("is the matrix of the contract, where one row may stand for several with the same keys", () => {
    const contract = contractResources();
    expect(contract).toHaveLength(10);
    const covered = new Set<string>();
    for (const { names, read, write, needs } of COMPAT_RESOURCES as readonly CompatResource[]) {
      const rows = contract.filter(
        (row) =>
          names.pelican.includes(row.pelican) ||
          row.pterodactyl.some((name) => names.pterodactyl.includes(name)),
      );
      expect(rows.flatMap((row) => row.pterodactyl)).toEqual(names.pterodactyl);
      expect(rows.map((row) => row.pelican)).toEqual(names.pelican);
      for (const row of rows) {
        expect({ read: row.read, write: row.write, needs: row.needs }).toEqual({
          read,
          write,
          needs,
        });
        covered.add(row.pelican);
      }
    }
    expect(covered.size).toBe(contract.length);
  });

  // Task: TASK-0614 AC-04
  it("gives read with write, and only what the panel of the format has", () => {
    const ids = (format: CompatFormat) => compatResources(format).map(({ id }) => id);
    expect(ids("pterodactyl")).toEqual([
      "users",
      "servers",
      "nodes",
      "eggs",
      "database_hosts",
      "server_databases",
    ]);
    expect(ids("pelican")).toEqual([...ids("pterodactyl"), "mounts", "roles", "webhooks"]);

    expect(compatScopes("pelican", {})).toEqual([]);
    expect(compatScopes("pelican", { users: "none", eggs: "read" })).toEqual(["admin.eggs.read"]);
    expect(compatScopes("pelican", { nodes: "write", mounts: "read" })).toEqual([
      "admin.nodes.read",
      "admin.nodes.manage",
      "admin.mounts.read",
    ]);
    // A choice made for Pelican does not follow into a key for Pterodactyl.
    expect(compatScopes("pterodactyl", { nodes: "read", mounts: "read" })).toEqual([
      "admin.nodes.read",
    ]);
    const everything = Object.fromEntries(
      COMPAT_RESOURCES.map(({ id }) => [id, "write"]),
    ) as CompatLevels;
    const scopes = compatScopes("pelican", everything);
    expect(new Set(scopes).size).toBe(scopes.length);
  });

  // Task: TASK-0614 AC-04
  it("says which choice needs another one", () => {
    expect(compatUnmetNeeds("pterodactyl", { server_databases: "write" })).toEqual([
      "server_databases",
    ]);
    expect(compatUnmetNeeds("pterodactyl", { server_databases: "write", servers: "read" })).toEqual(
      [],
    );
    expect(compatUnmetNeeds("pelican", { server_databases: "none" })).toEqual([]);
    expect(compatUnmetNeeds("pelican", {})).toEqual([]);
  });
});
