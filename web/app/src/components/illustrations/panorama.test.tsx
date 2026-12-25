import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { setHighContrast } from "@/lib/theme";
import { PanoramaBanner, PanoramaScene } from "./panorama";

afterEach(() => act(() => setHighContrast(false)));

/** The picture is decorative, has its size reserved and three widths to choose from. */
function expectPicture(container: HTMLElement) {
  const image = container.querySelector("img");
  expect(image).toHaveAttribute("alt", "");
  expect(image).toHaveAttribute("width", "2172");
  expect(image).toHaveAttribute("height", "724");
  expect(image).toHaveAttribute("decoding", "async");
  expect(image?.getAttribute("srcset")).toMatch(/ 960w, .* 1448w, .* 2172w$/);
  expect(image?.getAttribute("sizes")).toBeTruthy();
}

describe("PanoramaBanner", () => {
  it("shows its children on a dark surface in every theme, the picture stays silent", () => {
    const { container } = render(
      <PanoramaBanner className="mb-5">
        <h1>Network overview</h1>
      </PanoramaBanner>,
    );
    expectPicture(container);
    expect(screen.getByRole("heading", { name: "Network overview" })).toBeInTheDocument();
    expect(screen.queryByRole("img")).toBeNull();
    const banner = container.querySelector("[data-slot='panorama-banner']");
    expect(banner).toHaveClass("dark", "text-foreground", "mb-5");
    expect(banner).not.toHaveClass("klarsicht");
  });

  it("takes the dark high-contrast tokens when Klarsicht is on", () => {
    act(() => setHighContrast(true));
    const { container } = render(<PanoramaBanner />);
    expect(container.querySelector("[data-slot='panorama-banner']")).toHaveClass(
      "dark",
      "klarsicht",
    );
  });
});

describe("PanoramaScene", () => {
  it("is hidden from assistive technology and offers a calm crop", () => {
    const { container, rerender } = render(<PanoramaScene />);
    expectPicture(container);
    const scene = container.querySelector("[data-slot='panorama-scene']");
    expect(scene).toHaveAttribute("aria-hidden", "true");
    expect(scene).toHaveAttribute("data-crop", "fox");
    rerender(<PanoramaScene crop="calm" />);
    expect(scene).toHaveAttribute("data-crop", "calm");
  });
});
