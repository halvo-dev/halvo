import { createServer } from "node:net";

/**
 * The harness hands a port to a process that binds it seconds or minutes
 * later. A port from the kernel (listen on 0) is in the ephemeral range, so
 * any outgoing connection can take it in between ("address already in use").
 * These ports are below the ranges of Linux (32768) and macOS (49152) and
 * below randomNodePort of scheddb.ts (20000).
 */
const FIRST = 10_000;
const COUNT = 10_000;

/** The one port of the range that fetch and every browser refuse ("bad port", WHATWG Fetch). */
const BLOCKED_BY_FETCH = 10_080;

const handedOut = new Set<number>();

function canListen(port: number): Promise<boolean> {
  return new Promise((resolve, reject) => {
    const server = createServer();
    server.unref();
    server.on("error", (error: NodeJS.ErrnoException) => {
      if (error.code === "EADDRINUSE" || error.code === "EACCES") {
        resolve(false);
      } else {
        reject(error);
      }
    });
    server.listen(port, "127.0.0.1", () => server.close(() => resolve(true)));
  });
}

/** A free TCP port on 127.0.0.1 outside the ephemeral range, never the same one twice per run. */
export async function freePort(
  candidate: () => number = () => FIRST + Math.floor(Math.random() * COUNT),
): Promise<number> {
  for (let attempt = 0; attempt < 100; attempt++) {
    const port = candidate();
    if (port === BLOCKED_BY_FETCH || handedOut.has(port)) {
      continue;
    }
    if (await canListen(port)) {
      handedOut.add(port);
      return port;
    }
  }
  throw new Error("no free port after 100 attempts");
}
