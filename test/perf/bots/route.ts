export type Point = { x: number; y: number; z: number };
export type Route = {
  version: number;
  seed: number;
  spawn: Point & { spacing: number };
  waypoints: Point[];
};

export function parseRoute(value: unknown): Route {
  if (typeof value !== "object" || value === null)
    throw new Error("Invalid route");
  const route = value as Route;
  const point = (p: Point) => p && [p.x, p.y, p.z].every(Number.isFinite);
  if (
    route.version !== 1 ||
    !Number.isSafeInteger(route.seed) ||
    !point(route.spawn) ||
    !Number.isFinite(route.spawn.spacing) ||
    route.spawn.spacing < 1 ||
    !Array.isArray(route.waypoints) ||
    route.waypoints.length < 2 ||
    !route.waypoints.every(point)
  )
    throw new Error("Invalid route");
  return route;
}

export function spawnPoint(route: Route, index: number): Point {
  return {
    x: route.spawn.x + index * route.spawn.spacing,
    y: route.spawn.y,
    z: route.spawn.z,
  };
}

export function movement(
  position: Point,
  target: Point,
): { reached: boolean; yaw: number; jump: boolean } {
  const dx = target.x - position.x;
  const dz = target.z - position.z;
  return {
    reached: Math.hypot(dx, dz) < 1.2,
    yaw: Math.atan2(-dx, -dz),
    jump: target.y > position.y + 0.5,
  };
}
