// Task: TASK-0602 AC-01
// The language choice of the preferences once there are more than a few
// languages: one list instead of a row of radio buttons.
import { screen, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { makeAccount } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

it("lists every language in its own name and says which are machine translations", async () => {
  server.use(onGet("/api/client/account", () => json(makeAccount())));
  signIn();
  renderApp("/account/preferences");
  const select = await screen.findByRole("combobox", { name: "Language" });
  expect(select).toHaveValue("en");
  const options = within(select).getAllByRole("option");
  expect(options).toHaveLength(32);
  expect(options.slice(0, 2).map((option) => option.textContent)).toEqual(["English", "Deutsch"]);
  for (const option of options.slice(2)) {
    expect(option).toHaveTextContent(/ \(machine-translated\)$/);
  }
  const polish = within(select).getByRole("option", { name: "Polski (machine-translated)" });
  expect(polish).toHaveAttribute("lang", "pl");
});
