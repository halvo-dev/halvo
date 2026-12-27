import { fireEvent, render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Avatar, avatarInitials } from "@/components/avatar";

const PICTURE = "/api/client/avatars/avt_01jd0000000000000000000001?v=0a1b2c3d";

function avatar(container: HTMLElement) {
  const element = container.querySelector<HTMLElement>("[data-slot=avatar]");
  if (element === null) throw new Error("no avatar");
  return element;
}

describe("avatarInitials", () => {
  it.each([
    ["anna.berg", "AB"],
    ["admin", "AD"],
    ["x", "X"],
    ["anna.berg@example.com", "AB"],
    ["anna+minecraft@example.com", "AM"],
    ["_max_", "MA"],
    ["Öz Ünal", "ÖÜ"],
    ["𝒜nna", "𝒜N"],
    ["", "?"],
    ["@example.com", "?"],
  ])("%s → %s", (name, letters) => {
    expect(avatarInitials(name)).toBe(letters);
  });
});

describe("Avatar", () => {
  // Task: TASK-0601 AC-01
  it.each([undefined, null])("shows the initials and requests nothing for %s", (src) => {
    const { container } = render(<Avatar name="anna.berg" src={src} />);
    expect(avatar(container)).toHaveTextContent("AB");
    expect(avatar(container)).toHaveAttribute("aria-hidden", "true");
    expect(container.querySelector("img")).toBeNull();
  });

  // Task: TASK-0601 AC-01
  it("uses the address exactly as the panel delivered it, over the initials", () => {
    const { container } = render(<Avatar name="anna.berg" src={PICTURE} />);
    const image = container.querySelector("img");
    expect(image).toHaveAttribute("src", PICTURE);
    expect(image).toHaveAttribute("alt", "");
    // The initials show until the picture is there.
    expect(avatar(container)).not.toHaveAttribute("data-picture");
    if (image !== null) fireEvent.load(image);
    expect(avatar(container)).toHaveAttribute("data-picture");
  });

  // Task: TASK-0601 AC-01
  it("goes back to the initials in the same circle when the picture breaks", () => {
    const { container, rerender } = render(<Avatar name="anna.berg" src={PICTURE} />);
    const before = avatar(container).className;
    const image = container.querySelector("img");
    if (image !== null) fireEvent.error(image);
    expect(container.querySelector("img")).toBeNull();
    expect(avatar(container)).toHaveTextContent("AB");
    expect(avatar(container).className).toBe(before);
    // A new picture has a new address and is tried at once.
    rerender(<Avatar name="anna.berg" src={`${PICTURE}0`} />);
    expect(container.querySelector("img")).toHaveAttribute("src", `${PICTURE}0`);
  });
});
