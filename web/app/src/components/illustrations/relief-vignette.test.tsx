import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { EmptyState } from "@/components/ui/empty-state";
import { ReliefVignette, type VignetteKind } from "./relief-vignette";

// TASK-0272 AC-02: decorative islands with a map symbol per place; the text stays primary.
const kinds: VignetteKind[] = [
  "servers",
  "nodes",
  "backups",
  "schedules",
  "databases",
  "subusers",
  "users",
  "search",
  "summit",
];

describe("ReliefVignette", () => {
  it("draws a decorative island with a distinct symbol for every kind", () => {
    const drawings = kinds.map((kind) => {
      const { container } = render(<ReliefVignette kind={kind} />);
      const svg = container.querySelector("svg");
      expect(svg).toHaveAttribute("aria-hidden", "true");
      expect(svg?.querySelectorAll("polygon")).toHaveLength(3);
      return svg?.innerHTML;
    });
    expect(new Set(drawings).size).toBe(kinds.length);
  });

  it("replaces the icon in an empty state and keeps the heading, text and action", () => {
    render(
      <EmptyState
        vignette="schedules"
        icon={<span>icon</span>}
        title="No schedules yet"
        description="Create the first schedule."
        action={<button type="button">Create schedule</button>}
      />,
    );
    expect(screen.getByRole("heading", { name: "No schedules yet" })).toBeInTheDocument();
    expect(screen.getByText("Create the first schedule.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create schedule" })).toBeInTheDocument();
    expect(screen.queryByText("icon")).toBeNull();
    expect(document.querySelector("[data-vignette='schedules']")).toHaveAttribute(
      "aria-hidden",
      "true",
    );
  });
});
