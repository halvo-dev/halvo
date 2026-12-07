// SPEC-0010 AC-06 (D12, D13, D34; T-B07), TASK-0289: the panel log viewer
// renders parsed records as text in a virtualized table, filters the loaded
// lines, asks the panel for the errors of the whole day, and keeps the raw
// line and bidi controls safe behind a row's details.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const HOSTILE = '<img src=x onerror="alert(1)">';
const TODAY = new Date().toISOString().slice(0, 10);

describe("/admin/logs", () => {
  // AC: SPEC-0010 AC-06
  it("renders records as text in a virtualized table and filters the loaded lines", async () => {
    signIn();
    const levels: (string | null)[] = [];
    network.use(
      onGet("/api/application/logs", () =>
        json({
          data: [
            { date: TODAY, size_bytes: 2048, parts: 1 },
            { date: "2026-11-01", size_bytes: 10, parts: 1 },
          ],
        }),
      ),
      onGet("/api/application/logs/{date}", ({ request }) => {
        const level = new URL(request.url).searchParams.get("level");
        levels.push(level);
        const lines = Array.from({ length: 1000 }, (_, index) =>
          index === 0
            ? JSON.stringify({ level: "WARN", msg: HOSTILE })
            : JSON.stringify({
                level: index % 10 === 0 ? "ERROR" : "INFO",
                msg: `line ${index}`,
                method: "GET",
                path: "/api/x",
                status: index % 10 === 0 ? 502 : 200,
              }),
        );
        return json({ date: TODAY, lines, next_cursor: "1000" });
      }),
    );
    const { user, router } = renderApp("/admin/logs");
    const viewport = await screen.findByRole("region", { name: "Log lines" });
    // The message is shown as text; no element is created from it.
    expect(viewport.textContent).toContain(HOSTILE);
    expect(document.querySelector("main img")).toBeNull();
    // Only the window is in the DOM, not 1 000 rows; the table knows the total.
    expect(viewport.querySelectorAll("[data-line]").length).toBeLessThan(60);
    expect(within(viewport).getByRole("table")).toHaveAttribute("aria-rowcount", "1001");
    expect(screen.getByText("1,000 lines loaded, more available.")).toBeVisible();
    expect(screen.getByRole("link", { name: "Download the day" })).toHaveAttribute(
      "href",
      `/api/application/logs/${TODAY}/download`,
    );
    expect(screen.queryByRole("button", { name: "Delete the day" })).toBeNull();

    // The segments count the loaded lines and filter them on the client.
    expect(screen.getByRole("radio", { name: "Error 99" })).not.toBeChecked();
    await user.click(screen.getByRole("radio", { name: "Error 99" }));
    expect(screen.getByText("99 of 1,000 loaded lines match.")).toBeVisible();
    // Task: TASK-0314 AC-03 (the filters live in the URL)
    await waitFor(() => expect(router.state.location.search).toEqual({ level: "error" }));
    await user.type(
      screen.getByRole("searchbox", { name: "Search the loaded lines" }),
      "line 10{Enter}",
    );
    await waitFor(() => expect(screen.getByText("2 of 1,000 loaded lines match.")).toBeVisible());
    expect(levels).toEqual([null]);

    // "Only errors" asks the panel for the errors of the whole day.
    await user.click(screen.getByRole("checkbox", { name: "Only errors (whole day)" }));
    await waitFor(() => expect(levels.at(-1)).toBe("error"));

    await user.selectOptions(screen.getByLabelText("Day"), "2026-11-01");
    expect(await screen.findByRole("button", { name: "Delete the day" })).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  it("says when there are no log files", async () => {
    signIn();
    network.use(onGet("/api/application/logs", () => json({ data: [] })));
    renderApp("/admin/logs");
    expect(await screen.findByText("No log files yet")).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  it("opens a 64 KiB record in the row's details and shows bidi controls visibly", async () => {
    signIn();
    const day = "2026-11-01";
    const huge = JSON.stringify({ level: "INFO", msg: `huge ${"y".repeat(65_000)}` });
    const spoof = JSON.stringify({ level: "INFO", msg: "login", client_ip: "‮42.0.113.302‬" });
    network.use(
      onGet("/api/application/logs", () =>
        json({ data: [{ date: day, size_bytes: 70_000, parts: 1 }] }),
      ),
      onGet("/api/application/logs/{date}", () =>
        json({ date: day, lines: [huge, spoof], next_cursor: null }),
      ),
    );
    const { user } = renderApp("/admin/logs");
    const viewport = await screen.findByRole("region", { name: "Log lines" });
    // Raw JSON is not shown until a row opens.
    expect(viewport.textContent).not.toContain('"level"');
    const toggles = within(viewport).getAllByRole("button", { expanded: false });
    await user.click(toggles[1] as HTMLElement);
    const fields = viewport.querySelector("[data-fields]");
    expect(fields?.textContent).toContain("⟨U+202E⟩42.0.113.302⟨U+202C⟩");
    expect(viewport.textContent).not.toContain("‮");
    await user.click(
      within(viewport).getAllByRole("button", { expanded: false })[0] as HTMLElement,
    );
    expect(viewport.querySelector("[data-whole-message]")?.textContent).toBe(
      `huge ${"y".repeat(65_000)}`,
    );
    expect(viewport.querySelector("[data-whole-line]")?.textContent).toBe(huge);
  });
});
