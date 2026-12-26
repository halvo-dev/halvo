import { http } from "msw";
import { describe, expect, it } from "vitest";
import {
  ICON_MAX_BYTES,
  iconFileProblem,
  iconSrc,
  serverIconSrc,
  uploadIcon,
} from "@/features/icons/icon-api";
import { json } from "@/mocks/http";
import { server as network } from "@/test/msw";

const AT = "2026-12-26T10:00:00Z";

// Task: TASK-0571
describe("icon addresses", () => {
  it("has none without a stored picture", () => {
    expect(iconSrc({ kind: "egg", id: "egg_1" }, null)).toBeUndefined();
    expect(serverIconSrc({ id: "srv_1" })).toBeUndefined();
  });

  it("changes with every change of the picture, on the panel's own address", () => {
    expect(iconSrc({ kind: "egg", id: "egg_1" }, AT)).toBe(
      "/api/application/eggs/egg_1/icon?v=2026-12-26T10%3A00%3A00Z",
    );
    expect(serverIconSrc({ id: "srv_1", effective_icon_updated_at: AT })).toBe(
      "/api/client/servers/srv_1/icon?v=2026-12-26T10%3A00%3A00Z",
    );
  });

  it("has none for a suspended server, whose picture the panel refuses", () => {
    const server = { id: "srv_1", effective_icon_updated_at: AT };
    expect(serverIconSrc({ ...server, suspended: true })).toBeUndefined();
    expect(serverIconSrc({ ...server, suspended: false })).toBeDefined();
  });
});

describe("uploads", () => {
  it("refuses other types and files over the limit before sending", () => {
    expect(iconFileProblem({ type: "image/png", size: ICON_MAX_BYTES })).toBeUndefined();
    expect(iconFileProblem({ type: "image/svg+xml", size: 10 })).toBe("type");
    expect(iconFileProblem({ type: "image/png", size: ICON_MAX_BYTES + 1 })).toBe("size");
  });

  it("sends the file's own bytes", async () => {
    const sent: { type: string | null; bytes: number[] }[] = [];
    network.use(
      http.put("/api/client/servers/:id/icon", async ({ request }) => {
        sent.push({
          type: request.headers.get("content-type"),
          bytes: [...new Uint8Array(await request.arrayBuffer())],
        });
        return json({
          content_type: "image/png",
          width: 1,
          height: 1,
          size_bytes: 3,
          updated_at: AT,
        });
      }),
    );
    await uploadIcon({ kind: "server", id: "srv_1" }, new Blob([new Uint8Array([137, 80, 78])]));
    expect(sent).toEqual([{ type: "application/octet-stream", bytes: [137, 80, 78] }]);
  });
});
