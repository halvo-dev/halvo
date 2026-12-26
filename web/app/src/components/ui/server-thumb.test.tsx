import { fireEvent, render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ServerThumb, serverTileIndex } from "@/components/ui/server-thumb";

function image(container: HTMLElement): HTMLImageElement {
  const element = container.querySelector("img");
  if (element === null) throw new Error("no image");
  return element;
}

describe("ServerThumb", () => {
  it("is decorative and reserves its size", () => {
    const { container } = render(<ServerThumb serverId="7d2c9f10" size="lg" />);
    const thumb = image(container);
    expect(thumb).toHaveAttribute("alt", "");
    expect(thumb).toHaveAttribute("width", "48");
    expect(thumb).toHaveAttribute("height", "48");
  });

  it("keeps the tile of a server, whatever the size", () => {
    const small = render(<ServerThumb serverId="7d2c9f10" size="sm" />);
    const medium = render(<ServerThumb serverId="7d2c9f10" />);
    expect(image(small.container).src).toBe(image(medium.container).src);
  });

  it("spreads ids over all four tiles, also ids that differ in one character", () => {
    const counts = [0, 0, 0, 0];
    for (let id = 0; id < 400; id++) {
      const index = serverTileIndex(`0191f3a2-7c1e-7000-8000-${id.toString(16).padStart(12, "0")}`);
      counts[index] = (counts[index] ?? 0) + 1;
    }
    for (const count of counts) expect(count).toBeGreaterThan(60);
  });

  it("prefers a real image of the server", () => {
    const { container } = render(<ServerThumb serverId="7d2c9f10" src="/icons/lobby.png" />);
    expect(image(container)).toHaveAttribute("src", "/icons/lobby.png");
  });

  // Task: TASK-0571
  it("falls back to the tile when the image does not load, and tries a new one", () => {
    const { container, rerender } = render(<ServerThumb serverId="7d2c9f10" src="/icon?v=1" />);
    fireEvent.error(image(container));
    const { container: plain } = render(<ServerThumb serverId="7d2c9f10" />);
    expect(image(container).src).toBe(image(plain).src);
    rerender(<ServerThumb serverId="7d2c9f10" src="/icon?v=2" />);
    expect(image(container)).toHaveAttribute("src", "/icon?v=2");
  });

  it("tries the same image again once the browser is back online", () => {
    const { container } = render(<ServerThumb serverId="7d2c9f10" src="/icon?v=1" />);
    fireEvent.error(image(container));
    expect(image(container)).not.toHaveAttribute("src", "/icon?v=1");
    fireEvent(window, new Event("online"));
    expect(image(container)).toHaveAttribute("src", "/icon?v=1");
  });
});
