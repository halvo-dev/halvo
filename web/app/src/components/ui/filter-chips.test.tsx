import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { FilterChip, FilterChipGroup } from "@/components/ui/filter-chips";
import { renderWithProviders } from "@/test/render";

// The shared filter-chip row (TASK-0312, rule 11): toggle buttons in a group
// named for assistive technology only.

function States() {
  const [state, setState] = useState<"all" | "failed">("all");
  return (
    <FilterChipGroup label="Filter by state">
      <FilterChip pressed={state === "all"} count="12" onClick={() => setState("all")}>
        All
      </FilterChip>
      <FilterChip pressed={state === "failed"} count="3" onClick={() => setState("failed")}>
        Failed
      </FilterChip>
    </FilterChipGroup>
  );
}

describe("FilterChip", () => {
  // Task: TASK-0312 AC-03
  it("is a named group of toggle buttons that switch by keyboard", async () => {
    renderWithProviders(<States />);
    const user = userEvent.setup();
    expect(screen.getByRole("group", { name: "Filter by state" })).toBeInTheDocument();
    const all = screen.getByRole("button", { name: "All 12" });
    const failed = screen.getByRole("button", { name: "Failed 3" });
    expect(all).toHaveAttribute("aria-pressed", "true");
    expect(failed).toHaveAttribute("aria-pressed", "false");
    failed.focus();
    await user.keyboard("{Enter}");
    expect(failed).toHaveAttribute("aria-pressed", "true");
    expect(all).toHaveAttribute("aria-pressed", "false");
    expect(failed).toHaveFocus();
  });
});
