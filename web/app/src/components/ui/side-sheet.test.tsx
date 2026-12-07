import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Button } from "@/components/ui/button";
import {
  SideSheet,
  SideSheetClose,
  SideSheetContent,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { renderWithProviders } from "@/test/render";

function Sheet() {
  return (
    <SideSheet>
      <SideSheetTrigger render={<Button />}>Open</SideSheetTrigger>
      <SideSheetContent>
        <SideSheetTitle>Sheet</SideSheetTitle>
        <label>
          Name
          <input />
        </label>
        <SideSheetClose render={<Button variant="outline" />}>Cancel</SideSheetClose>
      </SideSheetContent>
    </SideSheet>
  );
}

afterEach(() => vi.restoreAllMocks());

describe("SideSheet unsaved changes", () => {
  // Task: TASK-0314 AC-03
  it("closes at once while nothing changed", async () => {
    const confirm = vi.spyOn(window, "confirm");
    const user = userEvent.setup();
    renderWithProviders(<Sheet />);
    await user.click(screen.getByRole("button", { name: "Open" }));
    await screen.findByRole("dialog", { name: "Sheet" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(confirm).not.toHaveBeenCalled();
  });

  // Task: TASK-0314 AC-03
  it("asks before discarding a changed field, on Escape and on Cancel", async () => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    const user = userEvent.setup();
    renderWithProviders(<Sheet />);
    await user.click(screen.getByRole("button", { name: "Open" }));
    await user.type(await screen.findByLabelText("Name"), "x");
    await user.keyboard("{Escape}");
    expect(confirm).toHaveBeenCalledWith("Discard your unsaved changes?");
    expect(screen.getByRole("dialog", { name: "Sheet" })).toBeInTheDocument();
    confirm.mockReturnValue(true);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // Opening again starts clean.
    confirm.mockClear();
    await user.click(screen.getByRole("button", { name: "Open" }));
    await screen.findByRole("dialog", { name: "Sheet" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(confirm).not.toHaveBeenCalled();
  });
});
