import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { SettingsSwitch } from "@/components/layout/settings-layout";

describe("switches (MWG switch)", () => {
  // Task: TASK-0282 AC-01
  it("is a native checkbox with the switch attribute and the role=switch fallback", async () => {
    const onChange = vi.fn();
    render(
      <>
        <label htmlFor="eula">Accept EULA</label>
        <SettingsSwitch id="eula" checked={false} onChange={onChange} />
      </>,
    );
    const toggle = screen.getByRole("switch", { name: "Accept EULA" });
    expect(toggle).toHaveAttribute("type", "checkbox");
    expect(toggle).toHaveAttribute("switch", "");
    toggle.focus();
    await userEvent.keyboard(" ");
    expect(onChange).toHaveBeenCalledTimes(1);
  });
});
