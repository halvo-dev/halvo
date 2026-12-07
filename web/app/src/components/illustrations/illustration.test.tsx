import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { hasIllustration, Illustration } from "./illustration";

// TASK-0272 AC-04.
const files = { "./art/not-found.png": "/nf.png", "./art/not-found.avif": "/nf.avif" };

describe("Illustration", () => {
  it("shows the code-native fallback while the file is missing", () => {
    render(<Illustration name="error" fallback={<span>fallback</span>} files={{}} />);
    expect(screen.getByText("fallback")).toBeInTheDocument();
    expect(document.querySelector("img")).toBeNull();
    expect(hasIllustration("error", {})).toBe(false);
  });

  it("renders a lazy, decorative picture with its intrinsic size", () => {
    const { container } = render(
      <Illustration name="not-found" fallback={<span>fallback</span>} files={files} />,
    );
    const img = container.querySelector("img");
    expect(img).toHaveAttribute("alt", "");
    expect(img).toHaveAttribute("loading", "lazy");
    expect(img).toHaveAttribute("width", "600");
    expect(img).toHaveAttribute("height", "450");
    expect(container.querySelector("source")).toHaveAttribute("type", "image/avif");
    expect(screen.queryByText("fallback")).toBeNull();
  });

  it("loads the priority picture at once", () => {
    const { container } = render(
      <Illustration
        name="hero-signin"
        priority
        fallback={null}
        files={{ "./art/hero-signin.png": "/h.png" }}
      />,
    );
    expect(container.querySelector("img")).toHaveAttribute("loading", "eager");
    expect(container.querySelector("img")).toHaveAttribute("fetchpriority", "high");
  });

  it("falls back when the file fails to load", () => {
    const { container } = render(
      <Illustration name="not-found" fallback={<span>fallback</span>} files={files} />,
    );
    const img = container.querySelector("img");
    if (img === null) throw new Error("no img");
    fireEvent.error(img);
    expect(screen.getByText("fallback")).toBeInTheDocument();
  });

  it("ships every delivered illustration", () => {
    expect(hasIllustration("hero-signin")).toBe(true);
    expect(hasIllustration("maintenance")).toBe(true);
  });
});
