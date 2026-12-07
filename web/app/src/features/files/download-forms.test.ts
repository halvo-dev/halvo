// SPEC-0014 D14, D34, D47, D61 and rv0137 H1 (TASK-0137): every download is
// a top-level form POST to the node's origin: no frame (the panel CSP has no
// frame-src for node origins, and a session's Lax cookie is not sent to a
// cross-site frame) and no form target. The token is only in the body.
import { afterEach, describe, expect, it, vi } from "vitest";
import { FilesApi } from "@/features/files/files-api";
import { type FilesToken, FilesTokenSource } from "@/features/files/files-token";
import { makeFilesToken } from "@/mocks/fixtures";

const SERVER = "srv_01jd0000000000000000000001";
const NODE = `https://node-1.example.com:8443/api/servers/${SERVER}/fs`;

async function api() {
  let count = 0;
  const fetchToken = vi.fn(
    async (access: "read" | "write"): Promise<FilesToken> =>
      makeFilesToken({
        access,
        token: `EXAMPLE.mock-files-${access}.${++count}`,
        base_url: NODE,
        expires_at: new Date(Date.now() + 600_000).toISOString(),
      }),
  );
  const read = new FilesTokenSource({ access: "read", fetchToken });
  await read.renew();
  return { api: new FilesApi(SERVER, read, undefined, () => fetchToken("read")), read };
}

function captureSubmits() {
  const submitted: { action: string; target: string; fields: [string, string][] }[] = [];
  const spy = vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (
    this: HTMLFormElement,
  ) {
    submitted.push({
      action: this.action,
      target: this.target,
      fields: [...new FormData(this).entries()].map(([key, value]) => [key, String(value)]),
    });
  });
  return { submitted, spy };
}

afterEach(() => vi.restoreAllMocks());

describe("download forms (rv0137 H1)", () => {
  // AC: SPEC-0014 AC-10
  it("posts the archive download top-level to the node, with no frame or target", async () => {
    const { api: files, read } = await api();
    const { submitted } = captureSubmits();
    await files.downloadArchive("plugins", ["a.jar", "b.yml"]);
    expect(submitted).toHaveLength(1);
    expect(submitted[0]).toMatchObject({
      action: `${NODE}/download-archive`,
      target: "",
    });
    expect(submitted[0]?.fields.map(([key]) => key)).toEqual(["token", "root", "paths", "paths"]);
    expect(document.querySelectorAll("iframe, form")).toHaveLength(0);
    read.dispose();
  });

  // AC: SPEC-0014 AC-10
  it("posts a resumable download top-level to the session exchange", async () => {
    const { api: files, read } = await api();
    const { submitted } = captureSubmits();
    await files.download("server.properties", { resumable: true });
    expect(submitted[0]).toMatchObject({ action: `${NODE}/download-sessions`, target: "" });
    expect(document.querySelectorAll("iframe, form")).toHaveLength(0);
    read.dispose();
  });
});
