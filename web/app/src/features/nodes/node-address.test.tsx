// TASK-0640 Q2: a long node address breaks after its separators first.
import { describe, expect, it } from "vitest";
import { NodeAddress } from "@/features/nodes/node-address";
import { renderWithProviders } from "@/test/render";

/** The address with "|" at each place where it may break. */
function breaks(address: string) {
  const { container } = renderWithProviders(<NodeAddress address={address} />);
  // The text itself stays whole: nothing extra is copied or read out.
  expect(container).toHaveTextContent(address);
  for (const element of container.querySelectorAll("wbr")) element.replaceWith("|");
  return container.textContent;
}

describe("NodeAddress", () => {
  it("may break after dots, slashes and hyphens, never before them", () => {
    expect(breaks("https://nord-07.example.com:8443")).toBe("https://|nord-|07.|example.|com:8443");
  });

  it("keeps an address without separators whole", () => {
    expect(breaks("localhost:8443")).toBe("localhost:8443");
  });
});
