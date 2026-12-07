// TASK-0272 (Nachtrelief layer A, docs/design/illustrations.md): a generative
// topographic line field. A seeded height field (a few soft hills and a slow
// swell) is cut into contour lines by marching squares, and the segments are
// stitched into polylines, so one page gets a handful of short SVG paths. The
// same seed always gives the same terrain (a page keeps its map between
// visits), and the result is cached per seed: it is computed once per page
// load, never per frame. Pure functions, tested without a DOM.

/** The drawing box of a field (viewBox units); the SVG scales it with `slice`. */
export const FIELD_WIDTH = 1440;
export const FIELD_HEIGHT = 900;
/**
 * Grid cell in viewBox units. The lines are smoothed (quadratic curves through
 * the crossing points), so a coarse grid still reads as soft terrain; 24 keeps
 * the cold first run near 13 ms unthrottled (TASK-0272 AC-01 measurement).
 */
const CELL = 24;
/** Contour levels between the lowest and the highest point. */
export const LEVELS = 14;
/** Every `INDEX_EVERY`-th line is an index contour, drawn a little stronger (as on topo maps). */
export const INDEX_EVERY = 5;

export interface ContourLevel {
  /** 0 = lowest. */
  level: number;
  /** An index contour (every fifth line). */
  index: boolean;
  /** SVG path data, absolute, rounded to whole units. */
  d: string;
}

/** A small deterministic PRNG (mulberry32) from a string seed. */
export function seededRandom(seed: string): () => number {
  let state = 2166136261;
  for (const char of seed) {
    state ^= char.codePointAt(0) ?? 0;
    state = Math.imul(state, 16777619);
  }
  return () => {
    state = (state + 0x6d2b79f5) | 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

interface Hill {
  x: number;
  y: number;
  radius: number;
  height: number;
}

/** The terrain of a seed: hills (some negative: valleys) and two crossing swells. */
function terrain(seed: string) {
  const random = seededRandom(seed);
  const hills: Hill[] = Array.from({ length: 7 }, () => ({
    x: random() * FIELD_WIDTH,
    y: random() * FIELD_HEIGHT,
    radius: 180 + random() * 320,
    height: (random() < 0.25 ? -0.6 : 1) * (0.5 + random() * 0.8),
  }));
  const swell = [random() * Math.PI * 2, random() * Math.PI * 2, 0.6 + random() * 0.8];
  return (x: number, y: number): number => {
    let z = 0;
    for (const hill of hills) {
      const dx = x - hill.x;
      const dy = y - hill.y;
      z += hill.height * Math.exp(-(dx * dx + dy * dy) / (hill.radius * hill.radius));
    }
    const [a = 0, b = 0, k = 1] = swell;
    return (
      z +
      0.12 * Math.sin((x / FIELD_WIDTH) * Math.PI * 2 * k + a) +
      0.1 * Math.sin((y / FIELD_HEIGHT) * Math.PI * 3 + b + x / 700)
    );
  };
}

type Point = readonly [number, number];

/**
 * Marching squares for one threshold: segments between edge crossings, keyed
 * by edge id so neighbouring cells share their end points exactly.
 */
function levelSegments(
  grid: Float64Array,
  cols: number,
  rows: number,
  threshold: number,
): { segments: [string, string][]; points: Map<string, Point> } {
  const at = (i: number, j: number) => grid[j * (cols + 1) + i] ?? 0;
  const points = new Map<string, Point>();
  const cross = (
    id: string,
    x0: number,
    y0: number,
    v0: number,
    x1: number,
    y1: number,
    v1: number,
  ) => {
    if (!points.has(id)) {
      const t = v1 === v0 ? 0.5 : (threshold - v0) / (v1 - v0);
      points.set(id, [Math.round(x0 + (x1 - x0) * t), Math.round(y0 + (y1 - y0) * t)]);
    }
    return id;
  };
  const segments: [string, string][] = [];
  for (let j = 0; j < rows; j += 1) {
    for (let i = 0; i < cols; i += 1) {
      const a = at(i, j); // top left
      const b = at(i + 1, j); // top right
      const c = at(i + 1, j + 1); // bottom right
      const d = at(i, j + 1); // bottom left
      const code =
        (a > threshold ? 8 : 0) |
        (b > threshold ? 4 : 0) |
        (c > threshold ? 2 : 0) |
        (d > threshold ? 1 : 0);
      if (code === 0 || code === 15) continue;
      const x = i * CELL;
      const y = j * CELL;
      const top = () => cross(`h${i},${j}`, x, y, a, x + CELL, y, b);
      const right = () => cross(`v${i + 1},${j}`, x + CELL, y, b, x + CELL, y + CELL, c);
      const bottom = () => cross(`h${i},${j + 1}`, x, y + CELL, d, x + CELL, y + CELL, c);
      const left = () => cross(`v${i},${j}`, x, y, a, x, y + CELL, d);
      switch (code) {
        case 1:
        case 14:
          segments.push([left(), bottom()]);
          break;
        case 2:
        case 13:
          segments.push([bottom(), right()]);
          break;
        case 3:
        case 12:
          segments.push([left(), right()]);
          break;
        case 4:
        case 11:
          segments.push([top(), right()]);
          break;
        case 6:
        case 9:
          segments.push([top(), bottom()]);
          break;
        case 7:
        case 8:
          segments.push([left(), top()]);
          break;
        case 5:
          segments.push([left(), top()], [bottom(), right()]);
          break;
        case 10:
          segments.push([left(), bottom()], [top(), right()]);
          break;
      }
    }
  }
  return { segments, points };
}

/**
 * A polyline as a smooth path: quadratic curves with the crossing points as
 * control points and the midpoints between them as anchors.
 */
function smooth(coords: readonly Point[]): string {
  const first: Point = coords[0] ?? [0, 0];
  let d = `M${first[0]} ${first[1]}`;
  for (let index = 1; index < coords.length - 1; index += 1) {
    const [x, y] = coords[index] ?? first;
    const [nx, ny] = coords[index + 1] ?? first;
    d += `Q${x} ${y} ${Math.round((x + nx) / 2)} ${Math.round((y + ny) / 2)}`;
  }
  const [lx, ly] = coords[coords.length - 1] ?? first;
  return `${d}L${lx} ${ly}`;
}

/** Joins segments that share an end into polylines and writes them as one path. */
function stitch(segments: [string, string][], points: Map<string, Point>): string {
  const byEnd = new Map<string, number[]>();
  segments.forEach(([from, to], index) => {
    for (const end of [from, to]) {
      const list = byEnd.get(end);
      if (list === undefined) byEnd.set(end, [index]);
      else list.push(index);
    }
  });
  const used = new Uint8Array(segments.length);
  const next = (end: string): string | undefined => {
    for (const index of byEnd.get(end) ?? []) {
      if (used[index] === 1) continue;
      used[index] = 1;
      const [from, to] = segments[index] ?? ["", ""];
      return from === end ? to : from;
    }
    return undefined;
  };
  const parts: string[] = [];
  segments.forEach(([from, to], index) => {
    if (used[index] === 1) return;
    used[index] = 1;
    const line = [from, to];
    for (let end = next(to); end !== undefined; end = next(end)) line.push(end);
    for (let end = next(from); end !== undefined; end = next(end)) line.unshift(end);
    const coords = line.map((id): Point => points.get(id) ?? [0, 0]);
    if (coords.length < 3) return; // specks read as noise
    parts.push(smooth(coords));
  });
  return parts.join("");
}

const cache = new Map<string, readonly ContourLevel[]>();

/** The lines of a seed if they were computed already, else undefined (no work). */
export function cachedContourField(seed: string): readonly ContourLevel[] | undefined {
  return cache.get(seed);
}

/** The contour lines of a seed's terrain, cached per seed. */
export function contourField(seed: string): readonly ContourLevel[] {
  const cached = cache.get(seed);
  if (cached !== undefined) return cached;
  const height = terrain(seed);
  const cols = Math.ceil(FIELD_WIDTH / CELL);
  const rows = Math.ceil(FIELD_HEIGHT / CELL);
  const grid = new Float64Array((cols + 1) * (rows + 1));
  let min = Number.POSITIVE_INFINITY;
  let max = Number.NEGATIVE_INFINITY;
  for (let j = 0; j <= rows; j += 1) {
    for (let i = 0; i <= cols; i += 1) {
      const z = height(i * CELL, j * CELL);
      grid[j * (cols + 1) + i] = z;
      if (z < min) min = z;
      if (z > max) max = z;
    }
  }
  const levels: ContourLevel[] = [];
  for (let level = 0; level < LEVELS; level += 1) {
    const threshold = min + ((level + 0.5) / LEVELS) * (max - min);
    const { segments, points } = levelSegments(grid, cols, rows, threshold);
    const d = stitch(segments, points);
    if (d !== "") levels.push({ level, index: level % INDEX_EVERY === INDEX_EVERY - 1, d });
  }
  cache.set(seed, levels);
  return levels;
}
