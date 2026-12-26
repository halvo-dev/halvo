import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { SegmentedControl, SegmentedLinks } from "@/components/ui/segmented";

function View({ onChange }: { onChange?: (value: string) => void }) {
  const [view, setView] = useState<"table" | "cards">("table");
  return (
    <SegmentedControl
      label="View"
      value={view}
      onValueChange={(next) => {
        setView(next);
        onChange?.(next);
      }}
      items={[
        { value: "table", label: "Table view", icon: <svg />, iconOnly: true },
        { value: "cards", label: "Card view", icon: <svg />, iconOnly: true },
      ]}
    />
  );
}

describe("SegmentedControl", () => {
  it("is a named group whose choices switch by keyboard, icon-only ones with a name", async () => {
    const user = userEvent.setup();
    render(<View />);
    expect(screen.getByRole("group", { name: "View" })).toBeInTheDocument();
    const table = screen.getByRole("button", { name: "Table view" });
    const cards = screen.getByRole("button", { name: "Card view" });
    expect(table).toHaveAttribute("aria-pressed", "true");
    expect(cards).toHaveAttribute("aria-pressed", "false");
    cards.focus();
    await user.keyboard("{Enter}");
    expect(cards).toHaveAttribute("aria-pressed", "true");
    expect(table).toHaveAttribute("aria-pressed", "false");
    expect(cards).toHaveFocus();
  });

  it("keeps the choice when the selected segment is pressed again", async () => {
    const onChange = vi.fn();
    const user = userEvent.setup();
    render(<View onChange={onChange} />);
    await user.click(screen.getByRole("button", { name: "Table view" }));
    expect(onChange).not.toHaveBeenCalled();
  });
});

describe("SegmentedLinks", () => {
  it("renders links and marks the current one", () => {
    render(
      <SegmentedLinks
        label="Scope"
        items={[
          {
            key: "all",
            label: "All",
            current: true,
            render: (props) => <a href="/servers" {...props} />,
          },
          {
            key: "mine",
            label: "Mine",
            current: false,
            render: (props) => <a href="/servers?ownership=mine" {...props} />,
          },
        ]}
      />,
    );
    expect(screen.getByRole("group", { name: "Scope" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "All" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "Mine" })).not.toHaveAttribute("aria-current");
  });
});
