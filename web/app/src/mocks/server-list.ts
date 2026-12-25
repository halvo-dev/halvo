// MOCK BUILDS AND TESTS ONLY. TASK-0278: the server list with one and with
// twelve servers (`servers-one`, `servers-many`), on top of the `servers` seed
// (three servers). The twelve cover every state, every egg family of the
// terrain glyphs (Minecraft, proxy, Steam, voice, other), long German names,
// unlimited disk and usage near the limits. Reports are sampled at the mock's
// FIXED_NOW, so the e2e specs pin the clock there to see them as fresh.
//
// TASK-0587: `listServers` with the contract's `ownership`, `search`, `limit`
// and `cursor` (createServerListHandlers, registered in panel.ts before the
// older handler, which it replaces).
import type { HttpHandler } from "msw";
import type { Allocation, EggRecord, Server } from "@/lib/api";
import { type CoreOpsContext, present } from "@/mocks/core-ops";
import {
  FIXED_NOW,
  makeAllocation,
  makeEggRecord,
  makePaperDefinition,
  makeResourceServer,
} from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";

const MIB = 1024 * 1024;
const GIB = 1024 * MIB;

export const VELOCITY_EGG_ID = "egg_01jd0000000000000000000004";
export const STEAM_EGG_ID = "egg_01jd0000000000000000000005";
export const VOICE_EGG_ID = "egg_01jd0000000000000000000006";

/** The extra eggs of `servers-many`, one per glyph family. */
export function serverListEggs(): EggRecord[] {
  const egg = (id: string, name: string, tags: string[], label: string) =>
    makeEggRecord({
      id,
      version: 1,
      server_count: 1,
      definition: makePaperDefinition({
        name,
        tags,
        images: [{ label, ref: "ghcr.io/example/image:latest" }],
      }),
    });
  return [
    egg(VELOCITY_EGG_ID, "Velocity", ["proxy"], "Java 21"),
    egg(STEAM_EGG_ID, "Valheim (SteamCMD)", ["steam"], "SteamCMD Debian"),
    egg(VOICE_EGG_ID, "TeamSpeak 3", ["voice"], "TeamSpeak"),
  ];
}

function serverId(n: number): string {
  return `srv_01jd${String(n).padStart(22, "0")}`;
}

function minutesAgo(minutes: number): string {
  return new Date(Date.parse(FIXED_NOW) - minutes * 60_000).toISOString();
}

interface Spec {
  name: string;
  state: Server["runtime_state"];
  eggId?: string;
  image?: string;
  memoryGiB: number;
  diskGiB: number;
  /** Used memory and disk (GiB) and CPU (%); undefined = no report. */
  used?: { memory: number; disk: number; cpu: number };
  upMinutes?: number;
  extra?: Partial<Server>;
}

const SPECS: Spec[] = [
  {
    name: "Velocity-Proxy",
    state: "running",
    eggId: VELOCITY_EGG_ID,
    memoryGiB: 1,
    diskGiB: 2,
    used: { memory: 0.6, disk: 0.3, cpu: 12 },
    upMinutes: 60 * 26 + 5,
  },
  {
    name: "Kreativwelt",
    state: "running",
    memoryGiB: 6,
    diskGiB: 20,
    used: { memory: 5.6, disk: 18.6, cpu: 341 },
    upMinutes: 42,
  },
  {
    name: "SkyBlock (Testumgebung)",
    state: "offline",
    memoryGiB: 4,
    diskGiB: 10,
    extra: { install_state: "running" },
  },
  {
    name: "Modpack: All The Mods 10",
    state: "offline",
    memoryGiB: 10,
    diskGiB: 40,
    extra: { install_state: "failed", install_error_type: "urn:halvo:problem:install_failed" },
  },
  {
    name: "Valheim-Wikinger-Gemeinschaftsserver-Nordlicht",
    state: "starting",
    eggId: STEAM_EGG_ID,
    memoryGiB: 8,
    diskGiB: 30,
    used: { memory: 2.1, disk: 7.5, cpu: 88 },
    upMinutes: 1,
  },
  {
    name: "TeamSpeak",
    state: "running",
    eggId: VOICE_EGG_ID,
    memoryGiB: 0.5,
    diskGiB: 1,
    used: { memory: 0.1, disk: 0.2, cpu: 2 },
    upMinutes: 60 * 24 * 12,
  },
  {
    name: "Minigames",
    state: "stopping",
    memoryGiB: 4,
    diskGiB: 15,
    used: { memory: 3.1, disk: 4.2, cpu: 40 },
    upMinutes: 300,
  },
  {
    name: "Archiv 2025",
    state: "offline",
    memoryGiB: 2,
    diskGiB: 50,
    extra: { suspended: true },
  },
  {
    name: "Bauserver",
    state: "running",
    image: "Custom image",
    memoryGiB: 3,
    diskGiB: 12,
    used: { memory: 1.2, disk: 3.3, cpu: 25 },
    upMinutes: 135,
    extra: { egg: "halvo-test-server", egg_id: "egg_01jd0000000000000000000099" },
  },
];

function build(spec: Spec, n: number): Server {
  const used = spec.used;
  const memoryMib = spec.memoryGiB * 1024;
  const diskMib = spec.diskGiB * 1024;
  const base = makeResourceServer();
  return makeResourceServer({
    id: serverId(n),
    name: spec.name,
    runtime_state: spec.state,
    limits: { memory_mib: memoryMib, cpu_percent: 400, disk_mib: diskMib },
    ...(spec.eggId !== undefined ? { egg_id: spec.eggId } : {}),
    image_label: spec.image ?? "Java 21",
    applied_resources: {
      ...(base.applied_resources as NonNullable<Server["applied_resources"]>),
      memory_mib: memoryMib,
      disk_mib: diskMib,
      container:
        spec.upMinutes !== undefined
          ? { id: `c0ffee${String(n).padStart(10, "0")}`, started_at: minutesAgo(spec.upMinutes) }
          : null,
    },
    resources:
      used === undefined
        ? null
        : {
            ...(base.resources as NonNullable<Server["resources"]>),
            sampled_at: minutesAgo(0.3),
            cpu_usage_percent: used.cpu,
            memory_bytes: Math.round(used.memory * GIB),
            memory_limit_bytes: memoryMib * MIB,
            disk_used_bytes: Math.round(used.disk * GIB),
            disk_quota_bytes: diskMib * MIB,
          },
    ...spec.extra,
  });
}

/** `servers-many`: the three `servers` seed servers and nine more. */
export function manyServers(seed: readonly Server[]): Server[] {
  return [...seed, ...SPECS.map((spec, index) => build(spec, 20 + index))];
}

/** The primary allocations of the nine extra servers. */
export function manyAllocations(): Allocation[] {
  return SPECS.map((spec, index) =>
    makeAllocation({
      id: `alloc_01jd${String(40 + index).padStart(22, "0")}`,
      ip: "203.0.113.7",
      port: 25570 + index,
      alias: index % 3 === 0 ? `mc${index + 1}.nordlicht-netz.de` : null,
      server_id: serverId(20 + index),
      server_name: spec.name,
      held_by_server_id: serverId(20 + index),
      primary: true,
    }),
  );
}

export type ServerOwnership = "owner" | "others" | "all";

/**
 * `listServers`' filters on the servers the caller sees (presented, so
 * `access` is set): `owner` keeps the caller's own servers, `others` the
 * shared ones, `all` every one. The search matches every visible name; the
 * server ID and the allocation address (ip:port, IPv6 in brackets, or the
 * alias) only match the caller's own servers (the contract's rule).
 */
export function filterServerList(
  servers: readonly Server[],
  ownership: ServerOwnership,
  search: string | undefined,
): Server[] {
  const needle = (search ?? "").trim().toLowerCase();
  return servers
    .filter(
      (server) =>
        ownership === "all" ||
        (ownership === "owner" ? server.access === "owner" : server.access !== "owner"),
    )
    .filter((server) => {
      if (needle === "") return true;
      if (server.name.toLowerCase().includes(needle)) return true;
      if (server.access !== "owner") return false;
      if (server.id.toLowerCase().includes(needle)) return true;
      const primary = server.primary_allocation;
      if (primary === null || primary === undefined) return false;
      const addresses = [
        `${primary.ip}:${primary.port}`,
        `[${primary.ip}]:${primary.port}`,
        primary.alias ?? "",
      ];
      return addresses.some((address) => address !== "" && address.toLowerCase().includes(needle));
    });
}

const OWNERSHIPS: readonly ServerOwnership[] = ["owner", "others", "all"];
const DEFAULT_LIMIT = 25;

/**
 * The client server list (D22: owned servers and memberships, never other
 * servers, also not for root admins) with ownership, search and offset paging;
 * the cursor is opaque to the UI.
 */
export function createServerListHandlers(
  core: CoreOpsContext,
  mock: () => { scenario: string },
): HttpHandler[] {
  return [
    onGet("/api/client/servers", ({ request }) => {
      if (!core.signedIn()) return problem("unauthorized");
      const scenario = mock().scenario;
      if (scenario === "loading") return new Promise<never>(() => {});
      if (scenario === "error") return problem("internal");
      const params = new URL(request.url).searchParams;
      const ownership = params.get("ownership") ?? "all";
      const search = params.get("search");
      const limit = Number(params.get("limit") ?? DEFAULT_LIMIT);
      const errors = [
        ...(OWNERSHIPS.some((value) => value === ownership) ? [] : ["/ownership"]),
        ...(search !== null && (search.length < 1 || search.length > 128) ? ["/search"] : []),
        ...(Number.isInteger(limit) && limit >= 1 && limit <= 100 ? [] : ["/limit"]),
      ];
      if (errors.length > 0) {
        return problem("validation_failed", {
          errors: errors.map((pointer) => ({ pointer, code: "validation_failed" })),
        });
      }
      const user = core.user();
      const visible = core
        .servers()
        .filter(
          (server) =>
            core.core().deletion[server.id] === undefined &&
            (server.owner_id === user.id ||
              (core.core().subusers[server.id] ?? []).some((sub) => sub.user_id === user.id)),
        )
        .map((server) => present(core, server));
      const all = filterServerList(visible, ownership as ServerOwnership, search ?? undefined);
      const offset = Number(params.get("cursor") ?? "0") || 0;
      return json({
        data: all.slice(offset, offset + limit),
        next_cursor: offset + limit < all.length ? String(offset + limit) : null,
      });
    }),
  ];
}
