import { render, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ContourBackdrop } from "./contour-backdrop";

// TASK-0272 AC-01: decorative, out of flow, drawn after the first paint.
describe("ContourBackdrop", () => {
  it("is decorative and fixed behind the page", async () => {
    const { container } = render(<ContourBackdrop seed="error" />);
    const root = container.querySelector("[data-contour-backdrop='error']");
    expect(root).toHaveAttribute("aria-hidden", "true");
    expect(root?.className).toContain("fixed");
    expect(root?.className).toContain("pointer-events-none");
    await waitFor(() => expect(root).toHaveAttribute("data-ready"));
    expect(container.querySelectorAll("path").length).toBeGreaterThan(5);
    expect(container.querySelector("svg")?.getAttribute("class")).toContain("contour-drift");
  });

  it("follows a new seed", async () => {
    const { container, rerender } = render(<ContourBackdrop seed="error" />);
    await waitFor(() => expect(container.querySelector("[data-ready]")).not.toBeNull());
    const before = container.querySelector("path")?.getAttribute("d");
    rerender(<ContourBackdrop seed="maintenance" />);
    await waitFor(() =>
      expect(container.querySelector("path")?.getAttribute("d")).not.toBe(before),
    );
    expect(container.querySelector("[data-contour-backdrop='maintenance']")).not.toBeNull();
  });
});
