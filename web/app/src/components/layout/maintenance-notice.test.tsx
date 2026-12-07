// TASK-0298 (TASK-0279 leftover 8): does the maintenance notice disappear on
// an unrelated re-render? It must not: the notice reads the maintenance store
// through useSyncExternalStore, so only a change of that store (the timed
// retry, "Try again now", or a gated request answered normally, D13) ends it.
import { act, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { MaintenanceNotice } from "@/components/layout/maintenance-notice";
import { clearMaintenance, reportMaintenance } from "@/lib/maintenance";
import { renderWithProviders } from "@/test/render";

function Page() {
  const [count, setCount] = useState(0);
  return (
    <>
      <MaintenanceNotice />
      <button type="button" onClick={() => setCount((value) => value + 1)}>
        {`Re-render ${count}`}
      </button>
    </>
  );
}

describe("MaintenanceNotice (TASK-0298)", () => {
  afterEach(() => clearMaintenance());

  it("stays through unrelated re-renders and goes only when the store ends maintenance", async () => {
    const user = userEvent.setup();
    const { container } = renderWithProviders(<Page />);
    expect(container.querySelector("[data-notice=maintenance]")).toBeNull();
    act(() => reportMaintenance(300));
    expect(screen.getByText(/tries again in 5 minutes/)).toBeVisible();
    // Task: TASK-0436 AC-05
    const notice = container.querySelector("[data-notice=maintenance]");
    expect(notice).toHaveAttribute("data-slot", "callout");
    expect(notice?.querySelector("svg")).toBeInTheDocument();
    expect(notice?.parentElement).toHaveAttribute("aria-live", "polite");
    expect(notice).not.toHaveAttribute("role", "alert");
    for (let step = 0; step < 3; step += 1) {
      await user.click(screen.getByRole("button", { name: /^Re-render/ }));
    }
    expect(screen.getByRole("button", { name: "Re-render 3" })).toBeInTheDocument();
    expect(container.querySelector("[data-notice=maintenance]")).not.toBeNull();
    act(() => clearMaintenance());
    expect(container.querySelector("[data-notice=maintenance]")).toBeNull();
  });
});
