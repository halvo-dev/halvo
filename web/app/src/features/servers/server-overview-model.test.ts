import { describe, expect, it } from "vitest";
import {
  eggCategory,
  formatUptime,
  runningSince,
  serverTone,
  setsLimits,
  summarize,
} from "@/features/servers/server-overview-model";
import { FIXED_NOW, makeResourceServer, makeServer } from "@/mocks/fixtures";

const NOW = Date.parse(FIXED_NOW);
const GIB = 1024 ** 3;

describe("server overview model (TASK-0278)", () => {
  // Task: TASK-0278 AC-01
  it("counts states and sums memory and disk against the limits", () => {
    const summary = summarize(
      [
        makeResourceServer(),
        makeServer({ id: "srv_2", runtime_state: "starting" }),
        makeServer({ id: "srv_3", runtime_state: "unknown" }),
        makeServer({ id: "srv_4", provisioning: "failed" }),
        makeServer({
          id: "srv_5",
          install_state: "running",
          limits: {
            memory_mib: 1024,
            cpu_percent: 100,
            disk_mib: 2048,
            unlimited: { disk: true, cpu: false },
          },
        }),
      ],
      NOW,
    );
    expect(summary.counts).toEqual({
      running: 1,
      starting: 1,
      installing: 1,
      error: 1,
      offline: 1,
    });
    expect(summary.memory).toEqual({ usedBytes: 5 * GIB, reported: 1, allocatedBytes: 12 * GIB });
    expect(summary.disk).toEqual({
      usedBytes: 6 * GIB,
      measured: 1,
      allocatedBytes: 26 * GIB,
      unlimited: 1,
    });
  });

  // Task: TASK-0278 AC-01
  it("ignores stale reports for memory but keeps the disk measurement", () => {
    const summary = summarize([makeResourceServer()], NOW + 10 * 60_000);
    expect(summary.memory.reported).toBe(0);
    expect(summary.disk.measured).toBe(1);
  });

  // Task: TASK-0278 AC-03
  it("derives the egg family from tags first, then from names and labels", () => {
    const server = { image_label: "Java 21", startup_label: "Default" };
    expect(eggCategory(server, { name: "Paper", tags: ["minecraft"] })).toBe("minecraft");
    expect(eggCategory(server, { name: "Velocity", tags: ["minecraft", "proxy"] })).toBe("proxy");
    expect(eggCategory(server, { name: "Velocity" })).toBe("proxy");
    expect(eggCategory({ image_label: "SteamCMD Debian" })).toBe("steam");
    expect(eggCategory(server, { name: "TeamSpeak 3" })).toBe("voice");
    expect(eggCategory({ image_label: "Paper 1.21" })).toBe("minecraft");
    expect(eggCategory(server)).toBe("other");
    expect(serverTone(makeServer({ runtime_state: "stopping" }))).toBe("starting");
  });

  // Task: TASK-0278 AC-02
  it("knows how long a running server runs, from its container start", () => {
    const running = makeResourceServer();
    expect(runningSince(running)).toBe("2026-11-23T09:31:00Z");
    expect(runningSince(makeResourceServer({ runtime_state: "offline" }))).toBeUndefined();
    expect(formatUptime("2026-11-23T09:31:00Z", NOW, "en")).toBe("29 min");
    expect(formatUptime("2026-11-23T07:46:00Z", NOW, "en")).toBe("2 hr 14 min");
    expect(formatUptime("2026-11-20T10:00:00Z", NOW, "en")).toBe("3 days");
  });

  // Task: TASK-0432 AC-04
  it("shows allocation totals only to whoever sets the limits of every listed server", () => {
    expect(setsLimits([{ access: "owner" }, { access: "admin" }])).toBe(true);
    expect(setsLimits([{ access: "owner" }, { access: "subuser" }])).toBe(false);
    expect(setsLimits([])).toBe(false);
  });
});
