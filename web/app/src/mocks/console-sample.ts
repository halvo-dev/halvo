// MOCK BUILDS ONLY. The `console-sample` scenario: Lobby with a believable
// Paper log, for design comparisons. The colours are those Paper's console
// appender sends (a whole WARN line bold yellow, a whole ERROR entry bold red,
// the reset only in front of the next entry, chat colours as true colour).
// Every player, plugin and address is made up.
import type { ServerMessage } from "@halvo/ws-types";
import type { Server } from "@/lib/api";

export const CONSOLE_SAMPLE_SCENARIO = "console-sample";

const ESC = String.fromCharCode(27);
const RESET = `${ESC}[m`;
const WARN = `${ESC}[33;1m`;
const ERROR = `${ESC}[31;1m`;
const CYAN = `${ESC}[36m`;
const YELLOW = `${ESC}[38;2;255;255;85m`;
const GREEN = `${ESC}[38;2;85;255;85m`;
const AQUA = `${ESC}[38;2;85;255;255m`;

export const CONSOLE_SAMPLE_LINES: readonly string[] = [
  "Starting org.bukkit.craftbukkit.Main",
  "[19:56:58 INFO]: [bootstrap] Running Java 21 (OpenJDK 64-Bit Server VM 21.0.5+11-LTS) on Linux 6.8.0 (amd64)",
  "[19:56:58 INFO]: [bootstrap] Loading Paper 1.21.4-138-main for Minecraft 1.21.4",
  "[19:56:59 INFO]: [PluginInitializerManager] Initializing plugins...",
  "[19:56:59 INFO]: [PluginInitializerManager] Initialized 4 plugins",
  "[19:56:59 INFO]: [PluginInitializerManager] Bukkit plugins (4):",
  " - ExampleChat (3.1.0), ExampleEconomy (2.4.1), ExampleHomes (1.9.2), ExampleMap (5.0.3)",
  "[19:57:02 INFO]: Environment: Environment[sessionHost=https://sessionserver.example, servicesHost=https://services.example, profilesHost=https://profiles.example, name=PROD]",
  "[19:57:02 INFO]: Loaded 1370 recipes",
  "[19:57:03 INFO]: Starting minecraft server version 1.21.4",
  "[19:57:03 INFO]: Loading properties",
  "[19:57:03 INFO]: Default game type: SURVIVAL",
  "[19:57:04 INFO]: Starting Minecraft server on 0.0.0.0:25565",
  "[19:57:04 INFO]: Paper: Using libdeflate (Linux x86_64) compression from Velocity.",
  "[19:57:04 INFO]: [ExampleEconomy] Loading server plugin ExampleEconomy v2.4.1",
  // A framed banner, as many plugins print it: it breaks visibly when the
  // console's line height is raised (xterm draws the frame from the font).
  `${CYAN}╔══════════════════════════════════╗${RESET}`,
  `${CYAN}║${RESET}  ExampleEconomy 2.4.1            ${CYAN}║${RESET}`,
  `${CYAN}║${RESET}  Storage: SQLite, 3 shops        ${CYAN}║${RESET}`,
  `${CYAN}╚══════════════════════════════════╝${RESET}`,
  '[19:57:04 INFO]: Preparing level "world"',
  "[19:57:05 INFO]: Preparing start region for dimension minecraft:overworld",
  "[19:57:06 INFO]: Preparing spawn area: 86%",
  "[19:57:06 INFO]: Time elapsed: 1164 ms",
  `[19:57:06 INFO]: [ExampleChat] ${GREEN}Hooked into ExampleEconomy${RESET}`,
  `${WARN}[19:57:07 WARN]: [ExampleHomes] The option "teleport-delay" is missing in config.yml, using the default (3)`,
  `${RESET}[19:57:07 INFO]: Done (4.380s)! For help, type "help"`,
  "[19:57:41 INFO]: UUID of player ExampleMiner_07 is 00000000-0000-4000-8000-000000000007",
  `[19:57:41 INFO]: ${YELLOW}ExampleMiner_07 joined the game${RESET}`,
  "[19:57:41 INFO]: ExampleMiner_07[/203.0.113.24:51820] logged in with entity id 214 at ([world]12.5, 71.0, -38.5)",
  `${WARN}[19:58:01 WARN]: Can't keep up! Is the server overloaded? Running 2130ms or 42 ticks behind`,
  `${RESET}[19:58:10 INFO]: ${YELLOW}Sample_Builder joined the game${RESET}`,
  `[19:58:16 INFO]: <${AQUA}Sample_Builder${RESET}> is the shop open again?`,
  `${ERROR}[19:58:22 ERROR]: Could not pass event PlayerInteractEvent to ExampleEconomy v2.4.1`,
  "java.lang.IllegalStateException: Shop 'spawn-3' has no owner",
  "\tat com.example.economy.shop.ShopService.open(ShopService.java:118) ~[ExampleEconomy-2.4.1.jar:?]",
  "\tat com.example.economy.listener.ShopListener.onInteract(ShopListener.java:47) ~[ExampleEconomy-2.4.1.jar:?]",
  "\tat org.bukkit.plugin.java.JavaPluginLoader$1.execute(JavaPluginLoader.java:306) ~[paper-api-1.21.4.jar:?]",
  "\t... 24 more",
  `${RESET}[19:59:02 INFO]: ExampleMiner_07 issued server command: /home base`,
  "[19:59:54 INFO]: Saving the game (this may take a moment!)",
  "[19:59:55 INFO]: Saved the game",
];

const GIB = 1024 ** 3;

/** Two readings, so the tiles show live values (memory near its limit, as in the design). */
export function consoleSampleFrames(): ServerMessage[] {
  const end = Date.now();
  return [10_000, 0].map((ago) => ({
    type: "stats",
    sampled_at: new Date(end - ago).toISOString(),
    cpu_usage_permille: 40,
    memory_current_bytes: Math.round(1.8 * GIB),
    memory_max_bytes: 2 * GIB,
    network_rx_bytes: 40_000_000 - ago * 3,
    network_tx_bytes: 12_000_000 - ago,
    disk_used_bytes: Math.round(6 * GIB),
    disk_state: "ok",
  }));
}

/** Lobby running for three minutes, restarted after an exit with code 143. */
export function applyConsoleSample(server: Server): Server {
  const minutesAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const applied = server.applied_resources;
  return {
    ...server,
    runtime_state: "running",
    crash_locked: false,
    last_crash: { at: minutesAgo(4), exit_code: 143, oom: false, decision: "restarted" },
    last_exit: { reason: "exited", exit_code: 143, occurred_at: minutesAgo(4) },
    limits: { ...server.limits, memory_mib: 2048, cpu_percent: 200 },
    ...(applied !== null && applied !== undefined
      ? {
          applied_resources: {
            ...applied,
            memory_mib: 2048,
            cpu_percent: 200,
            ...(applied.container !== null && applied.container !== undefined
              ? { container: { ...applied.container, started_at: minutesAgo(3) } }
              : {}),
          },
        }
      : {}),
  };
}
