// SPEC-0013 D16 (TASK-0125 AC 2): signed in, the user menu's language switch
// is saved to the account, whose language applies at every load.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { activateLocale, i18n } from "@/lib/i18n";
import { makeAccount } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem, type RequestBody } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

afterEach(() => activateLocale("en"));

function serve(fail = false) {
  const bodies: RequestBody<"/api/client/account", "patch">[] = [];
  server.use(
    onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    onGet("/api/client/account", () => json(makeAccount({ language: "en" }))),
    onPatch("/api/client/account", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      return fail ? problem("internal") : json(makeAccount({ language: body.language ?? "en" }));
    }),
  );
  return bodies;
}

describe("user menu language (D16)", () => {
  it("switches at once and saves the language to the account", async () => {
    signIn();
    const bodies = serve();
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitemradio", { name: "Deutsch" }));
    await waitFor(() => expect(bodies).toEqual([{ language: "de" }]));
    expect(i18n.locale).toBe("de");
    expect(await screen.findByRole("button", { name: /^Benutzermenü/ })).toBeInTheDocument();
    expect(window.localStorage.getItem("halvo.locale")).toBe("de");
  });

  it("goes back to the account's language when the save fails", async () => {
    signIn();
    const bodies = serve(true);
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitemradio", { name: "Deutsch" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    await waitFor(() => expect(i18n.locale).toBe("en"));
    expect(
      await screen.findByText(/The language could not be saved to your account/),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText(/The language could not be saved/)).toBeNull();
  });

  it("closes the drawer on a switch, so a failed save is not reported behind it", async () => {
    signIn();
    serve(true);
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Open navigation" }));
    const drawer = await screen.findByRole("dialog", { name: "Navigation" });
    await user.click(within(drawer).getByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitemradio", { name: "Deutsch" }));
    // Found by role, so nothing modal hides it.
    expect(await screen.findByRole("alert")).toHaveTextContent(/language could not be saved/);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});
