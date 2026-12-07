import { describe, expect, it } from "vitest";
import { ILLUSTRATIONS, illustrationSources } from "./illustration-model";

// TASK-0272 AC-04: the slots find Jonas's files by name, in every format and density.
describe("illustrationSources", () => {
  it("is undefined while the file is missing", () => {
    expect(illustrationSources("not-found", {})).toBeUndefined();
    // A 2x file alone or another name is not enough.
    expect(
      illustrationSources("not-found", {
        "./art/not-found@2x.png": "/a.png",
        "./art/error.png": "/e.png",
      }),
    ).toBeUndefined();
  });

  it("offers AVIF and WebP with 1x/2x and keeps the PNG as the image", () => {
    const sources = illustrationSources("empty-servers", {
      "./art/empty-servers.png": "/s.png",
      "./art/empty-servers@2x.png": "/s2.png",
      "./art/empty-servers.avif": "/s.avif",
      "./art/empty-servers@2x.avif": "/s2.avif",
      "./art/empty-servers.webp": "/s.webp",
      "./art/empty-backups.png": "/b.png",
    });
    expect(sources).toEqual({
      sources: [
        { type: "image/avif", srcSet: "/s.avif 1x, /s2.avif 2x" },
        { type: "image/webp", srcSet: "/s.webp" },
      ],
      src: "/s.png",
      srcSet: "/s.png 1x, /s2.png 2x",
      ...ILLUSTRATIONS["empty-servers"],
    });
  });

  it("uses WebP as the image when there is no PNG", () => {
    const sources = illustrationSources("hero-signin", { "./art/hero-signin.webp": "/h.webp" });
    expect(sources?.src).toBe("/h.webp");
    expect(sources?.sources).toEqual([]);
    expect(sources?.width).toBe(1200);
  });
});
