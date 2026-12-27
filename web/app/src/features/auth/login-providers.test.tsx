// The external sign-in buttons of the login page (SPEC-0009 D13, D99).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { OAuthProvider } from "@/lib/api";
import { json, onGet } from "@/mocks/http";
import { renderApp } from "@/test/app";
import { server } from "@/test/msw";

const FACEBOOK: OAuthProvider = { id: "idp_facebook", kind: "facebook", name: "Facebook" };
const X: OAuthProvider = { id: "idp_x", kind: "x", name: "X" };
const BITBUCKET: OAuthProvider = { id: "idp_bitbucket", kind: "bitbucket", name: "Bitbucket" };

function serve(data: OAuthProvider[]) {
  const asked = { count: 0 };
  server.use(
    onGet("/api/client/auth/oauth/providers", () => {
      asked.count += 1;
      return json({ data });
    }),
  );
  return asked;
}

const providerLinks = () => screen.queryAllByRole("link", { name: /^Sign in with/ });

describe("sign-in with Facebook, X and Bitbucket", () => {
  // Task: TASK-0601 AC-02
  it("offers what the panel lists, in its order, and starts at the panel", async () => {
    serve([X, FACEBOOK, BITBUCKET]);
    renderApp("/login");
    const others = await screen.findByRole("region", { name: "Other ways to sign in" });
    expect(
      within(others)
        .getAllByRole("link")
        .map((link) => [link.textContent, link.getAttribute("href")]),
    ).toEqual([
      ["Sign in with X", "/api/client/auth/oauth/idp_x/start"],
      ["Sign in with Facebook", "/api/client/auth/oauth/idp_facebook/start"],
      ["Sign in with Bitbucket", "/api/client/auth/oauth/idp_bitbucket/start"],
    ]);
  });

  // Task: TASK-0601 AC-02
  it.each([
    { name: "one of them", data: [BITBUCKET], shown: ["Sign in with Bitbucket"] },
    { name: "none", data: [], shown: [] },
  ])("offers no other provider when the panel lists $name", async ({ data, shown }) => {
    const asked = serve(data);
    renderApp("/login");
    await screen.findByLabelText("Password");
    await waitFor(() => expect(asked.count).toBe(1));
    await waitFor(() => expect(providerLinks().map((link) => link.textContent)).toEqual(shown));
  });
});
