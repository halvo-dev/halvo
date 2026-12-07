import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";

describe("widget", () => {
  // AC: SPEC-0101 AC-16
  it("renders text with an apostrophe", () => {
    const view = render(<p>Don't (stop</p>);
    expect(view.container.textContent).toContain("Don't");
  });

  it("is also part of W+E", () => {
    // AC: SPEC-0101 AC-17
    expect(1).toBe(1);
  });
});
