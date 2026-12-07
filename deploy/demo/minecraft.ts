import { createConnection } from "node:net";

function varint(value: number): Buffer {
  const bytes: number[] = [];
  do {
    const byte = value & 0x7f;
    value >>>= 7;
    bytes.push(value ? byte | 0x80 : byte);
  } while (value);
  return Buffer.from(bytes);
}
function readVarint(data: Buffer, offset: number): [number, number] | undefined {
  let value = 0;
  for (let i = 0; i < 5; i++) {
    const byte = data[offset + i];
    if (byte === undefined) return;
    value |= (byte & 0x7f) << (i * 7);
    if (!(byte & 0x80)) return [value, offset + i + 1];
  }
}

/** A TCP proxy can accept before Paper listens: require a real status reply. */
export function minecraftStatus(port: number, host = "127.0.0.1"): Promise<boolean> {
  return new Promise((accept) => {
    const socket = createConnection({ host, port });
    const timer = setTimeout(() => finish(false), 2000);
    let data = Buffer.alloc(0);
    let finished = false;
    function finish(ok: boolean) {
      if (finished) return;
      finished = true;
      clearTimeout(timer);
      socket.destroy();
      accept(ok);
    }
    socket.on("connect", () => {
      const address = Buffer.from(host);
      const serverPort = Buffer.alloc(2);
      serverPort.writeUInt16BE(port);
      const hello = Buffer.concat([
        Buffer.from([0]),
        varint(769),
        varint(address.length),
        address,
        serverPort,
        Buffer.from([1]),
      ]);
      socket.write(Buffer.concat([varint(hello.length), hello, Buffer.from([1, 0])]));
    });
    socket.on("data", (chunk: Buffer) => {
      data = Buffer.concat([data, chunk]);
      if (data.length > 1024 * 1024) {
        finish(false);
        return;
      }
      const size = readVarint(data, 0);
      if (!size || size[0] < 0 || size[0] > 1024 * 1024 || data.length < size[0] + size[1]) return;
      const id = readVarint(data, size[1]);
      const text = id && id[0] === 0 ? readVarint(data, id[1]) : undefined;
      if (!text || text[0] < 0 || text[0] + text[1] > data.length) {
        finish(false);
        return;
      }
      try {
        const status = JSON.parse(data.subarray(text[1], text[1] + text[0]).toString()) as {
          version?: { name?: unknown };
          players?: { max?: unknown };
        };
        finish(typeof status.version?.name === "string" && typeof status.players?.max === "number");
      } catch {
        finish(false);
      }
    });
    socket.on("error", () => finish(false));
    socket.on("close", () => finish(false));
  });
}
