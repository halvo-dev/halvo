// TASK-0704: a node that moved after the page was loaded fails like one with an
// untrusted certificate. The hint then asks for a reload, also when the browser
// reports the refused connection after the hint is on the page.
import { act, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { NodeTrustHint } from "@/components/node-trust-hint";
import { noteNewNodeOrigin, resetNodeTrustMemory } from "@/lib/node-trust";
import { renderWithProviders } from "@/test/render";

const reloadPage = vi.hoisted(() => vi.fn());
vi.mock("@/lib/reload-page", () => ({ reloadPage }));

const ORIGIN = "https://fsn-1.example.net:8443";

afterEach(resetNodeTrustMemory);

describe("the hint for a node that moved", () => {
  // Task: TASK-0704 AC-03
  it("asks for a reload instead of the certificate", async () => {
    renderWithProviders(<NodeTrustHint origin={ORIGIN} onRetry={() => {}} />);
    expect(screen.getByRole("alert")).toHaveTextContent("does not trust this node yet");
    act(() => noteNewNodeOrigin("https://another.example.net"));
    expect(screen.getByRole("alert")).toHaveTextContent("does not trust this node yet");
    act(() => noteNewNodeOrigin(ORIGIN));
    expect(screen.getByRole("alert")).toHaveTextContent("The node has a new address");
    expect(screen.queryByRole("link")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Reload the page" }));
    expect(reloadPage).toHaveBeenCalledTimes(1);
  });
});
