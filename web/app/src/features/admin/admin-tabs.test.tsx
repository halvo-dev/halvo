// Task: TASK-0676 AC-03
import { DirectionProvider } from "@base-ui/react/direction-provider";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it } from "vitest";
import { AdminTabs } from "@/features/admin/admin-tabs";

const TABS = [
  { id: "overview", label: "Overview" },
  { id: "network", label: "Network" },
  { id: "storage", label: "Storage" },
] as const;

it.each([
  ["ltr", "{ArrowRight}", "{ArrowLeft}"],
  ["rtl", "{ArrowLeft}", "{ArrowRight}"],
] as const)("the arrow keys follow a %s row", async (direction, forward, back) => {
  const user = userEvent.setup();
  render(
    <DirectionProvider direction={direction}>
      <AdminTabs label="Node" tabs={TABS} active="overview" onSelect={() => {}}>
        {(id) => id}
      </AdminTabs>
    </DirectionProvider>,
  );
  screen.getByRole("tab", { name: "Overview" }).focus();
  await user.keyboard(forward);
  expect(screen.getByRole("tab", { name: "Network" })).toHaveFocus();
  await user.keyboard(back);
  await user.keyboard(back);
  expect(screen.getByRole("tab", { name: "Storage" })).toHaveFocus();
});
