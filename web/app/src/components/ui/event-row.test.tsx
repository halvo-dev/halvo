import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { CountBadge } from "@/components/ui/count-badge";
import { EventList, EventRow } from "@/components/ui/event-row";

describe("EventList", () => {
  it("is a named list whose rows read title, subject and time", () => {
    render(
      <EventList aria-label="Recent activity">
        <EventRow
          icon={<svg data-testid="icon" />}
          tone="success"
          title={<a href="/servers/1">Backup completed</a>}
          subject="Survival SMP"
          time={<time dateTime="2026-12-25T19:42:00Z">18 min ago</time>}
        />
        <EventRow icon={<svg />} title="Server stopped" />
      </EventList>,
    );
    const list = screen.getByRole("list", { name: "Recent activity" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("Backup completedSurvival SMP18 min ago");
    expect(screen.getByRole("link", { name: "Backup completed" })).toBeInTheDocument();
    expect(screen.getByTestId("icon").parentElement).toHaveAttribute("aria-hidden", "true");
  });
});

describe("CountBadge", () => {
  it("shows the number, or says it in words", () => {
    const { rerender } = render(<CountBadge>4</CountBadge>);
    expect(screen.getByText("4")).toBeVisible();
    rerender(<CountBadge label="4 servers">4</CountBadge>);
    expect(screen.getByText("4")).toHaveAttribute("aria-hidden", "true");
    expect(screen.getByText("4 servers")).toBeInTheDocument();
  });
});
