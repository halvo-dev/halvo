import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { LoadError } from "@/components/load-error";
import { ApiError } from "@/lib/api";
import { renderWithProviders } from "@/test/render";

const problem = {
  type: "urn:halvo:problem:internal",
  title: "Error",
  status: 500,
  code: "internal",
} as const;

describe("LoadError: the cause when the caller names none", () => {
  it.each([
    ["no answer", new TypeError("Failed to fetch"), "Check your connection and try again."],
    [
      "an answer without a problem code",
      new ApiError(502, undefined),
      "The panel answered with an error. Try again in a moment.",
    ],
    [
      "a known problem code",
      new ApiError(500, problem),
      "An unexpected error occurred on the panel.",
    ],
  ])("%s", (_name, error, text) => {
    renderWithProviders(<LoadError title="Failed" error={error} onRetry={() => undefined} />);
    expect(screen.getByText(text)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});
