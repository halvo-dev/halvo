import { readFileSync } from "node:fs";
import { join } from "node:path";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Button, buttonVariants } from "@/components/ui/button";

// Audit WEB-15: the product's buttons are 40 px high (target size) and German
// labels may wrap; the variants carry that instead of per-call-site overrides.
describe("Button sizes", () => {
  it("is 40 px high and does not wrap by default", () => {
    render(<Button>Speichern</Button>);
    const classes = screen.getByRole("button").className.split(" ");
    expect(classes).toContain("h-10");
    expect(classes).toContain("whitespace-nowrap");
  });

  it("wraps long labels with a 40 px minimum height in the wrap size", () => {
    const classes = buttonVariants({ size: "wrap" }).split(" ");
    expect(classes).toEqual(expect.arrayContaining(["h-auto", "min-h-10", "whitespace-normal"]));
    expect(classes).not.toContain("whitespace-nowrap");
    expect(classes).not.toContain("h-10");
  });

  // TASK-0298 (TASK-0285 follow-up): a wrap button in a flex row may shrink
  // below its one-line label width, so the label wraps instead of overflowing.
  it("may shrink in a flex row in the wrap size, while other sizes keep their width", () => {
    const wrap = buttonVariants({ size: "wrap" }).split(" ");
    expect(wrap).not.toContain("shrink-0");
    expect(wrap).toEqual(expect.arrayContaining(["max-w-full", "min-w-0"]));
    for (const size of ["default", "xs", "sm", "lg", "icon", "icon-xs", "icon-sm", "icon-lg"] as const) {
      expect(buttonVariants({ size }).split(" ")).toContain("shrink-0");
    }
  });
});

// Task: TASK-0436 AC-02
it.each(["default", "destructive"] as const)("keeps disabled %s actions neutral and aria-disabled focusable", async (variant) => {
  const { rerender } = render(<Button variant={variant} disabled>Unavailable</Button>);
  const button = screen.getByRole("button");
  expect(button).toBeDisabled();
  rerender(<Button variant={variant} aria-disabled="true">Unavailable</Button>);
  expect(button).not.toBeDisabled();
  expect(button).toHaveAttribute("aria-disabled", "true");
  button.focus();
  expect(button).toHaveFocus();
});

// Task: TASK-0600 AC-01
describe("markers of the button style (styles.css)", () => {
  const classes = (props: Parameters<typeof buttonVariants>[0]) => buttonVariants(props).split(" ");

  it("marks the sizes with a label, not the icon sizes", () => {
    for (const size of ["default", "wrap", "xs", "sm", "lg"] as const) {
      expect(classes({ size })).toContain("labelled-button");
    }
    for (const size of ["icon", "icon-xs", "icon-sm", "icon-lg"] as const) {
      expect(classes({ size })).not.toContain("labelled-button");
    }
  });

  it("keeps the label of dangerous actions only", () => {
    for (const variant of ["destructive", "destructive-solid"] as const) {
      expect(classes({ variant })).toContain("keeps-label");
    }
    for (const variant of ["default", "outline", "secondary", "ghost", "link"] as const) {
      expect(classes({ variant })).not.toContain("keeps-label");
    }
  });
});

// Task: TASK-0600 AC-01
describe("buttons that keep their label with the style Icon only", () => {
  // Page buttons that end, cancel, revoke, reset, rotate or stop something, and
  // one whose text is a count. The file and the content of the button.
  it.each([
    ["features/console/console-panel.tsx", 'other="# new lines"'],
    ["features/account/sessions-section.tsx", "Sign out all other sessions"],
    ["features/admin-health/health-page.tsx", "Create a new token"],
    ["features/admin-servers/install-output.tsx", "Stop following the output"],
    ["features/admin-settings/settings-form.tsx", "Remove the stored password"],
    ["features/admin-settings/settings-form.tsx", "Reset to default"],
    ["features/databases/orphaned-databases-page.tsx", "{cleanupText}"],
    ["features/nodes/node-card.tsx", "New enrollment token"],
    ["features/nodes/node-maintenance.tsx", "Turn off maintenance mode"],
    ["features/nodes/node-maintenance.tsx", "Turn on maintenance mode"],
    ["features/transfers/transfer-section.tsx", "Cancel transfer"],
    ["features/transfers/transfer-section.tsx", "Revert to the source node"],
  ])("%s: %s", (file, label) => {
    const source = readFileSync(join(process.cwd(), "src", file), "utf8");
    const buttons = source.match(/<Button\b[\s\S]*?<\/Button>/g) ?? [];
    const content = /^\w+( [\w ]+)?$/.test(label) ? `<Trans>${label}</Trans>` : label;
    const found = buttons.filter((button) => button.includes(content));
    expect(found).toHaveLength(1);
    expect(found[0]).toMatch(/className="(?:[^"]* )?keeps-label[ "]/);
  });
});
