import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { movement, parseRoute, spawnPoint } from "./route.ts";

test("fixed route and spawn points reproduce exactly", () => {
  const route = parseRoute(
    JSON.parse(
      readFileSync(new URL("./route.json", import.meta.url), "utf8"),
    ) as unknown,
  );
  assert.deepEqual(spawnPoint(route, 3), { x: 6, y: 100, z: 0 });
  assert.deepEqual(movement({ x: 0, y: 100, z: 0 }, { x: 0, y: 100, z: -10 }), {
    reached: false,
    yaw: -0,
    jump: false,
  });
  assert.equal(
    movement(
      route.waypoints[0] as { x: number; y: number; z: number },
      route.waypoints[0] as { x: number; y: number; z: number },
    ).reached,
    true,
  );
});
test("malformed routes fail before connecting", () => {
  for (const route of [
    null,
    {},
    { version: 2 },
    {
      version: 1,
      seed: 0,
      spawn: { x: 0, y: 0, z: 0, spacing: 1 },
      waypoints: [],
    },
  ])
    assert.throws(() => parseRoute(route));
});
