import { readFileSync } from "node:fs";
import { performance } from "node:perf_hooks";
import mineflayer from "mineflayer";
import { movement, parseRoute } from "./route.ts";

const [host, portText, countText, durationText, routeFile, joinSpacingText] =
  process.argv.slice(2);
const port = Number(portText),
  count = Number(countText),
  seconds = Number(durationText),
  joinSpacingMS = Number(joinSpacingText ?? "0");
if (
  !host ||
  !routeFile ||
  !Number.isInteger(port) ||
  port < 1024 ||
  port > 65535 ||
  !Number.isInteger(count) ||
  count < 1 ||
  count > 40 ||
  !Number.isInteger(seconds) ||
  seconds < 1 ||
  !Number.isInteger(joinSpacingMS) ||
  joinSpacingMS < 0 ||
  joinSpacingMS > 30000
) {
  throw new Error(
    "Usage: node runner.ts HOST PORT BOTS SECONDS ROUTE [JOIN_SPACING_MS]",
  );
}
const route = parseRoute(
  JSON.parse(readFileSync(routeFile, "utf8")) as unknown,
);
const start = performance.now();
const emit = (record: object) =>
  process.stdout.write(
    `${JSON.stringify({ version: 1, elapsed_ms: Math.floor(performance.now() - start), monotonic_ns: process.hrtime.bigint().toString(), ...record })}\n`,
  );
let connected = 0;
let stopping = false;
const bots: ReturnType<typeof mineflayer.createBot>[] = [];
const active = new Set<ReturnType<typeof mineflayer.createBot>>();
const plannedJoins: ReturnType<typeof setTimeout>[] = [];

function connectBot(i: number) {
  const name = `hb${String(i).padStart(3, "0")}`;
  // Exactly one connection attempt per planned identity; disconnected bots stay disconnected.
  const bot = mineflayer.createBot({
    host,
    port,
    username: name,
    auth: "offline",
    version: "1.21.8",
    respawn: false,
    logErrors: false,
  });
  bots.push(bot);
  active.add(bot);
  let joined = false,
    ended = false,
    waypoint = i % route.waypoints.length;
  let sequence = 0;
  const pending = new Map<number, number>();
  bot.once("spawn", () => {
    joined = true;
    connected++;
    bot._client.write("custom_payload", {
      channel: "minecraft:register",
      data: Buffer.from("halvobench:keepalive"),
    });
    emit({ kind: "connected", bot: name });
  });
  bot.on("physicsTick", () => {
    const target = route.waypoints[waypoint];
    if (!joined || !target) return;
    const next = movement(bot.entity.position, target);
    if (next.reached) waypoint = (waypoint + 1) % route.waypoints.length;
    void bot.look(next.yaw, 0, true).catch(() => {});
    bot.setControlState("forward", true);
    bot.setControlState("jump", next.jump || bot.entity.onGround);
  });
  bot._client.on(
    "custom_payload",
    (packet: { channel: string; data: Buffer }) => {
      if (packet.channel !== "halvobench:keepalive" || packet.data.length !== 4)
        return;
      const id = packet.data.readUInt32BE();
      const sent = pending.get(id);
      if (sent === undefined) return;
      pending.delete(id);
      emit({ kind: "keepalive", bot: name, ms: performance.now() - sent });
    },
  );
  const timer = setInterval(() => {
    if (!joined || ended) return;
    if (pending.size > 60) {
      emit({ kind: "error", bot: name, reason: "keepalive timeout" });
      bot.quit();
      return;
    }
    const id = sequence++;
    const payload = Buffer.alloc(4);
    payload.writeUInt32BE(id);
    pending.set(id, performance.now());
    bot._client.write("custom_payload", {
      channel: "halvobench:keepalive",
      data: payload,
    });
  }, 1000);
  const end = (reason: string) => {
    if (ended) return;
    ended = true;
    active.delete(bot);
    clearInterval(timer);
    if (joined) connected--;
    if (!stopping) emit({ kind: "disconnected", bot: name, reason });
  };
  bot.once("end", end);
  bot.once("kicked", () => end("kicked"));
  bot.on("error", () => {
    emit({ kind: "error", bot: name, reason: "connection error" });
    end("connection error");
  });
}
for (let i = 0; i < count; i++) {
  if (i === 0 || joinSpacingMS === 0) connectBot(i);
  else
    plannedJoins.push(
      setTimeout(() => {
        if (!stopping) connectBot(i);
      }, i * joinSpacingMS),
    );
}
const heartbeat = setInterval(
  () => emit({ kind: "population", connected, planned: count }),
  1000,
);
const stop = () => {
  stopping = true;
  clearInterval(heartbeat);
  clearTimeout(deadline);
  for (const timer of plannedJoins) clearTimeout(timer);
  for (const bot of active) bot.end("benchmark complete");
};
const deadline = setTimeout(stop, seconds * 1000);
process.once("SIGTERM", stop);
process.once("SIGINT", stop);
