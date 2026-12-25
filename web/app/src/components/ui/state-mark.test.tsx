import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Badge, StatusDot } from "@/components/ui/badge";
import { type MapState, StateLabel, StateMark } from "@/components/ui/state-mark";

// TASK-0262 AC-04: states are map symbols with a text label, never colour only.
const states: MapState[] = ["running", "starting", "installing", "error", "offline"];

/** The drawn geometry of a symbol, independent of its colour. */
function shape(svg: Element): string {
  return Array.from(svg.children, (child) =>
    [child.tagName, child.getAttribute("fill"), child.getAttribute("stroke-dasharray")].join(":"),
  ).join("|");
}

describe("StateMark", () => {
  it("draws a distinct, decorative shape for every state", () => {
    const shapes = states.map((state) => {
      const { container } = render(<StateMark state={state} />);
      const svg = container.querySelector("svg");
      if (svg === null) throw new Error("no svg");
      expect(svg).toHaveAttribute("aria-hidden", "true");
      return shape(svg);
    });
    expect(new Set(shapes).size).toBe(states.length);
  });

  it("pulses only when asked", () => {
    const { container, rerender } = render(<StateMark state="starting" />);
    expect(container.querySelector("svg")?.getAttribute("class")).not.toContain("animate-");
    rerender(<StateMark state="starting" pulse />);
    expect(container.querySelector("svg")?.getAttribute("class")).toContain(
      "animate-state-pulse",
    );
  });

  // TASK-0272 AC-03: a change of state settles in once (≤ 200 ms); first renders stay still.
  it("animates a change of state, never the first render", () => {
    const { container, rerender } = render(<StateMark state="offline" />);
    const cls = () => container.querySelector("svg")?.getAttribute("class") ?? "";
    expect(cls()).not.toContain("animate-");
    rerender(<StateMark state="running" />);
    expect(cls()).toContain("animate-state-in");
    expect(cls()).toContain("motion-reduce:animate-none");
    expect(container.querySelector("svg")).toHaveAttribute("data-state", "running");
    // starting → the entry, then the slow pulse after it.
    rerender(<StateMark state="starting" pulse />);
    expect(cls()).toMatch(/animate-\[state-in_180ms.*state-pulse_1\.8s.*infinite\]/);
  });
});

describe("StateLabel", () => {
  it("names the state in text next to the symbol", () => {
    render(<StateLabel state="error">Fehler</StateLabel>);
    expect(screen.getByText("Fehler")).toBeVisible();
  });

  // Alpenglow: the pill is a tint around the same cue, never a replacement for it.
  it.each(states)("keeps the map symbol and the label in the %s pill", (state) => {
    const { container } = render(
      <StateLabel state={state} variant="pill">
        Zustand
      </StateLabel>,
    );
    expect(container.querySelector('[data-variant="pill"]')).not.toBeNull();
    expect(container.querySelector('[data-slot="state-mark"]')).toHaveAttribute("data-state", state);
    expect(screen.getByText("Zustand")).toBeVisible();
  });
});

describe("Badge with dot", () => {
  it("leads with the tone's map symbol and keeps the label", () => {
    const { container } = render(
      <Badge tone="info" dot>
        Wird installiert
      </Badge>,
    );
    expect(container.querySelector('[data-slot="state-mark"]')).toHaveAttribute(
      "data-state",
      "installing",
    );
    expect(screen.getByText("Wird installiert")).toBeVisible();
  });

  it("maps every tone to its symbol", () => {
    const expected = {
      success: "running",
      warning: "starting",
      info: "installing",
      danger: "error",
      neutral: "offline",
    } as const;
    for (const [tone, state] of Object.entries(expected)) {
      const { container, unmount } = render(<StatusDot tone={tone as keyof typeof expected} />);
      expect(container.querySelector("svg")).toHaveAttribute("data-state", state);
      unmount();
    }
  });
});
