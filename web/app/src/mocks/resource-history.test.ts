import { afterEach, describe, expect, it } from "vitest";
import { api, unwrap } from "@/lib/api";
import { makeResourceServer } from "@/mocks/fixtures";
import { createMockPanel } from "@/mocks/panel";
import { resourceHistory } from "@/mocks/resource-history";
import { server } from "@/test/msw";

afterEach(() => {
  window.sessionStorage.clear();
  window.history.replaceState(null, "", "/");
});

describe("resource history mock", () => {
  // Task: TASK-0343 AC-03
  it.each(["1h", "6h", "24h"] as const)("keeps a spike and a gap in %s", (range) => {
    const history = resourceHistory(makeResourceServer(), range, Date.UTC(2026, 11, 3, 12, 0, 23));
    expect(history.points.length).toBe((range === "1h" ? 60 : range === "6h" ? 360 : 1440) - 5);
    expect(history.interval_seconds).toBe(60);
    expect(Math.max(...history.points.map((point) => point.cpu_percent))).toBe(185);
    expect(Math.max(...history.points.map((point) => point.rx_bytes_per_s))).toBe(6_000_000);
    const gaps = history.points.filter((point, index, points) => {
      const previous = points[index - 1];
      return previous !== undefined && Date.parse(point.t) - Date.parse(previous.t) > 60_000;
    });
    expect(gaps).toHaveLength(1);
    expect(history.points.every((point) => Date.parse(point.t) % 60_000 === 0)).toBe(true);
  });

  // Task: TASK-0343 AC-03
  it("serves both generated client routes", async () => {
    window.history.replaceState(null, "", "/servers?mock=servers");
    server.use(...createMockPanel().handlers);
    const list = await unwrap(api.GET("/api/client/servers"));
    const first = list.data[0];
    expect(first).toBeDefined();
    if (first === undefined) throw new Error("Missing mock server");
    const params = { path: { server_id: first.id }, query: { range: "1h" as const } };
    const client = await unwrap(
      api.GET("/api/client/servers/{server_id}/resources/history", { params }),
    );
    const application = await unwrap(
      api.GET("/api/application/servers/{server_id}/resources/history", { params }),
    );
    expect(client.points).toHaveLength(55);
    expect(application.points).toHaveLength(55);
    expect(application.limits).toEqual(client.limits);
  });
});
