import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ShieldAlertIcon } from "lucide-react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { NodeTrustHint } from "@/components/node-trust-hint";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { resetNodeTrustMemory } from "@/lib/node-trust";
import { renderWithProviders } from "@/test/render";

// The compact callout of density rule 10 (TASK-0308) and its first consumer,
// the node trust hint.

afterEach(() => resetNodeTrustMemory());

function details(): HTMLDetailsElement {
  const element = document.querySelector("details");
  if (!(element instanceof HTMLDetailsElement)) throw new Error("no details element");
  return element;
}

describe("Callout", () => {
  // Task: TASK-0311 AC-05
  it("places its actions by its own width, so they wrap below the text in a narrow column", () => {
    renderWithProviders(
      <Callout
        variant="info"
        icon={<ShieldAlertIcon aria-hidden="true" />}
        title="The node cannot be reached"
        actions={<Button>Open the node in a new tab</Button>}
      />,
    );
    const callout = document.querySelector<HTMLElement>("[data-slot=callout]");
    const grid = callout?.querySelector<HTMLElement>("[data-slot=callout-grid]");
    const actions = callout?.querySelector<HTMLElement>("[data-slot=callout-actions]");
    // The callout is the size container; the actions move beside the text only
    // from 36rem of the callout's width (a container query, not the viewport).
    expect(callout?.className).toContain("@container/callout");
    expect(grid?.className).toContain("@xl/callout:grid-cols-[auto_minmax(0,1fr)_fit-content(50%)]");
    expect(actions?.className).toContain("@xl/callout:col-start-3");
    expect(actions?.className).not.toMatch(/(^|\s)sm:/);
  });

  // Task: TASK-0308 AC-02
  it("shows title, sentence and actions, with the long help collapsed", () => {
    renderWithProviders(
      <Callout
        variant="warning"
        icon={<ShieldAlertIcon aria-hidden="true" />}
        title="Backups are full"
        description="Delete an old backup to create a new one."
        actions={<Button>Manage backups</Button>}
        detailsLabel="Why"
        details={<p>Each server keeps at most three backups.</p>}
      />,
    );
    expect(screen.getByText("Backups are full")).toBeVisible();
    expect(screen.getByText("Delete an old backup to create a new one.")).toBeVisible();
    expect(screen.getByRole("button", { name: "Manage backups" })).toBeVisible();
    expect(details().open).toBe(false);
    expect(screen.getByText("Why").closest("summary")).not.toBeNull();
    // A static hint is no live region.
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  // Task: TASK-0308 AC-04
  it("is an alert only when the caller says so", () => {
    renderWithProviders(
      <Callout
        role="alert"
        variant="destructive"
        icon={<ShieldAlertIcon aria-hidden="true" />}
        title="The upload failed"
      />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent("The upload failed");
    expect(document.querySelector("details")).toBeNull();
  });

  // Task: TASK-0308 AC-04
  it("puts the disclosure in the tab order and reports only user toggles", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    renderWithProviders(
      <Callout
        icon={<ShieldAlertIcon aria-hidden="true" />}
        title="Title"
        detailsLabel="How to fix this"
        details={<p>Steps</p>}
        defaultDetailsOpen
        onDetailsOpenChange={onChange}
      />,
    );
    expect(details().open).toBe(true);
    expect(onChange).not.toHaveBeenCalled();
    await user.tab();
    expect(screen.getByText("How to fix this").closest("summary")).toHaveFocus();
    // jsdom has no keyboard activation for summary; the mock e2e uses Enter.
    await user.click(screen.getByText("How to fix this"));
    expect(details().open).toBe(false);
    expect(onChange).toHaveBeenLastCalledWith(false);
  });
});

describe("NodeTrustHint (TASK-0308)", () => {
  const origin = "https://node-1.example.com:8443";

  // Task: TASK-0308 AC-01
  it.each([
    ["other", "Accept its certificate once in a new tab, then try again."],
    ["safari-macos", "In Safari, trust its certificate in your Mac's keychain once."],
    ["apple-mobile", "On iPhone and iPad, install and trust its certificate once."],
  ] as const)("is one compact banner for %s with the steps collapsed", (browser, sentence) => {
    renderWithProviders(
      <NodeTrustHint origin={origin} onRetry={() => {}} browser={browser} split={false} />,
    );
    const hint = screen.getByRole("alert");
    expect(hint).toHaveTextContent("Your browser does not trust this node yet");
    expect(screen.getByText(sentence)).toBeVisible();
    expect(
      screen.getByRole("link", { name: "Open node-1.example.com:8443 in a new tab" }),
    ).toHaveAttribute("href", origin);
    expect(screen.getByRole("button", { name: "Try again" })).toBeEnabled();
    expect(details().open).toBe(false);
    // The fingerprint check stays in the steps (security-relevant, not dropped);
    // on iPhone and iPad the administrator hands over the certificate file.
    if (browser !== "apple-mobile") expect(details()).toHaveTextContent(/fingerprint/);
  });

  // Task: TASK-0308 AC-01
  it("opens the steps by itself in the split case and names the cause", () => {
    renderWithProviders(
      <NodeTrustHint origin={origin} onRetry={() => {}} browser="safari-macos" split />,
    );
    expect(
      screen.getByText("The console reaches this node, but file requests to it fail."),
    ).toBeVisible();
    expect(details().open).toBe(true);
    expect(details()).toHaveTextContent("security add-trusted-cert");
  });

  // Task: TASK-0308 AC-01
  it("keeps the steps open for later hints after the user opened them", async () => {
    const user = userEvent.setup();
    const first = renderWithProviders(
      <NodeTrustHint origin={origin} onRetry={() => {}} browser="other" split={false} />,
    );
    await user.click(screen.getByText("How to fix this"));
    expect(details().open).toBe(true);
    first.unmount();
    renderWithProviders(
      <NodeTrustHint origin={origin} onRetry={() => {}} browser="other" split={false} />,
    );
    expect(details().open).toBe(true);
  });
});
