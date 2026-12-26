// TASK-0278: the pure parts of the richer server list (summary strip, cards,
// egg glyphs, uptime). Everything is derived from what the list API already
// returns (SPEC-0001 Server, SPEC-0004 resources); nothing here is new data.
import { type CategoryKind, categoryOf } from "@/components/category-model";

import { isStale, mibToBytes } from "@/features/resources/resource-model";
import type { Server } from "@/lib/api";

/**
 * TASK-0432 AC-01: with this many servers or fewer the one server table uses
 * roomier rows that also show the uptime and the disk; columns and order stay
 * the same (TASK-0278's cards are gone).
 */
export const ROOMY_LIMIT = 3;

/**
 * Whether the viewer sets the limits of every listed server (owner or admin,
 * no subuser access), so allocation totals mean something to them (AC-04).
 */
export function setsLimits(servers: readonly Pick<Server, "access">[]): boolean {
  return servers.length > 0 && servers.every((server) => server.access !== "subuser");
}

/** The map state of a server, as its state badge draws it (DESIGN.md "Status"). */
export type ServerTone = "running" | "starting" | "installing" | "error" | "offline";

export function serverTone(server: Server): ServerTone {
  if (server.provisioning === "failed") return "error";
  if (server.provisioning === "pending") return "starting";
  if (server.install_state === "pending" || server.install_state === "running") {
    return "installing";
  }
  if (server.install_state === "failed") return "error";
  switch (server.runtime_state) {
    case "running":
      return "running";
    case "starting":
    case "stopping":
      return "starting";
    case "offline":
    case "unknown":
      return "offline";
  }
}

export interface ServerSummary {
  total: number;
  counts: Record<ServerTone, number>;
  /** Servers whose row says "State unknown"; `counts` does not hold them. */
  unknown: number;
  /** Memory of the servers with a fresh report, and the limits of all listed servers. */
  memory: { usedBytes: number; reported: number; allocatedBytes: number };
  /** Disk of the servers with a measurement, and the limits of the limited ones. */
  disk: { usedBytes: number; measured: number; allocatedBytes: number; unlimited: number };
}

/** A fresh CPU/memory report of a running server (SPEC-0004 D15), else undefined. */
export function freshReport(server: Server, now: number): Server["resources"] | undefined {
  const report = server.resources;
  if (report === null || report === undefined) return undefined;
  if (server.runtime_state !== "running" || isStale(report.sampled_at, now)) return undefined;
  return report;
}

export function summarize(servers: readonly Server[], now: number): ServerSummary {
  const counts: Record<ServerTone, number> = {
    running: 0,
    starting: 0,
    installing: 0,
    error: 0,
    offline: 0,
  };
  let unknown = 0;
  const memory = { usedBytes: 0, reported: 0, allocatedBytes: 0 };
  const disk = { usedBytes: 0, measured: 0, allocatedBytes: 0, unlimited: 0 };
  for (const server of servers) {
    const tone = serverTone(server);
    if (tone === "offline" && server.runtime_state === "unknown") unknown += 1;
    else counts[tone] += 1;
    memory.allocatedBytes += mibToBytes(server.limits.memory_mib);
    const report = freshReport(server, now);
    if (report !== undefined && report !== null) {
      memory.usedBytes += report.memory_bytes;
      memory.reported += 1;
    }
    if (server.limits.unlimited?.disk === true) disk.unlimited += 1;
    else disk.allocatedBytes += mibToBytes(server.limits.disk_mib);
    // Disk use is measured on the node and stays valid while the server is stopped.
    const used = server.resources?.disk_used_bytes;
    if (used !== null && used !== undefined) {
      disk.usedBytes += used;
      disk.measured += 1;
    }
  }
  return { total: servers.length, counts, unknown, memory, disk };
}

/** What the list knows about a server's egg: the admin egg list's name and tags, if readable. */
export interface EggHint {
  name?: string | undefined;
  tags?: readonly string[] | undefined;
}

const PROXY = /\b(velocity|bungee ?cord|waterfall|gate|proxy)\b/;
const MINECRAFT =
  /\b(minecraft|paper|purpur|spigot|bukkit|folia|forge|neoforge|fabric|quilt|vanilla|bedrock|nukkit|pocketmine|sponge|mohist|modpack)\b/;
const STEAM = /\b(steam|steamcmd|srcds|source engine|valve|valheim|garrys? ?mod|counter-strike)\b/;
const VOICE = /\b(teamspeak|ts3|mumble|murmur|voice)\b/;

/**
 * The category of a server's egg (TASK-0279 `categoryOf`, shared with the
 * eggs page) from the egg's tags, which admins can read. Without a known tag
 * the words of the egg name and of the image and startup labels every caller
 * sees decide; a proxy is checked before Minecraft, because Velocity eggs
 * often mention Minecraft too.
 */
export function eggCategory(
  server: Pick<Server, "image_label" | "startup_label">,
  egg?: EggHint,
): CategoryKind {
  const byTag = categoryOf(egg?.tags ?? []).kind;
  if (byTag !== "other") return byTag;
  const text = [egg?.name, server.image_label, server.startup_label]
    .filter((part): part is string => part !== undefined && part !== "")
    .join(" ")
    .toLowerCase();
  if (PROXY.test(text)) return "proxy";
  if (MINECRAFT.test(text)) return "minecraft";
  if (STEAM.test(text)) return "steam";
  if (VOICE.test(text)) return "voice";
  return "other";
}

/** When the running container started, if the server runs and the panel knows it. */
export function runningSince(server: Server): string | undefined {
  if (server.runtime_state !== "running") return undefined;
  const started = server.applied_resources?.container?.started_at;
  return started === null || started === undefined || started === "" ? undefined : started;
}

/** A short "2 h 14 min" / "3 days" style duration, in the locale's own unit words. */
export function formatUptime(since: string, now: number, locale: string): string | undefined {
  const start = Date.parse(since);
  if (Number.isNaN(start)) return undefined;
  const minutes = Math.max(0, Math.floor((now - start) / 60_000));
  const unit = (value: number, name: "minute" | "hour" | "day") =>
    new Intl.NumberFormat(locale, { style: "unit", unit: name, unitDisplay: "short" }).format(
      value,
    );
  if (minutes < 60) return unit(minutes, "minute");
  const hours = Math.floor(minutes / 60);
  if (hours < 48) {
    const rest = minutes % 60;
    return rest === 0 ? unit(hours, "hour") : `${unit(hours, "hour")} ${unit(rest, "minute")}`;
  }
  return unit(Math.floor(hours / 24), "day");
}

/**
 * What is known after a crash whose policy decided to restart. The daemon
 * records the decision before it tries the start, so the decision alone is
 * only a plan ("scheduled"). "restarted" needs a process that runs and started
 * after the crash; when a person's start or restart came between the crash and
 * that start, it may be theirs, so the panel only says that it runs again. A
 * command given after the process had started cannot have started it.
 */
export type RestartOutcome =
  | { kind: "scheduled" }
  | { kind: "restarted" | "running-again"; startedAt: string };

export function restartOutcome(server: Server, crashAt: string): RestartOutcome {
  const crashed = Date.parse(crashAt);
  const startedAt = runningSince(server);
  if (startedAt === undefined || !(Date.parse(startedAt) > crashed)) return { kind: "scheduled" };
  const command = server.last_command;
  const commanded = command !== null ? Date.parse(command.created_at) : Number.NaN;
  const byHand =
    (command?.action === "start" || command?.action === "restart") &&
    commanded > crashed &&
    commanded <= Date.parse(startedAt);
  return { kind: byHand ? "running-again" : "restarted", startedAt };
}
