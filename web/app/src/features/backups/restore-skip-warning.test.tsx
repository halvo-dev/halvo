// SPEC-0006 D112, TASK-0058 follow-up: absolute symlinks are never restored;
// the latest restore result's skip count and sample show as a warning on the
// server backups page, also after a successful restore.
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { RestoreSkipWarning, SKIPPED_SAMPLE_MAX } from "@/features/backups/backup-ui";
import type { Restore } from "@/lib/api";
import { makeRestore, skippedSample } from "@/mocks/backup-fixtures";
import { makeServer } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

const WARNING = "[data-warning=restore-skipped-symlinks]";
const TITLE = "Absolute symbolic links were not restored";

function warning(container: HTMLElement): HTMLElement | null {
  return container.querySelector<HTMLElement>(WARNING);
}

describe("RestoreSkipWarning (D112)", () => {
  it.each([
    ["no restore result", undefined],
    ["a null result", null],
    ["an older result with null fields", makeRestore()],
    ["a count of 0", makeRestore({ skipped_absolute_symlinks: 0, skipped_sample: [] })],
  ] as const)("shows nothing for %s", (_name, result) => {
    const { container } = renderWithProviders(<RestoreSkipWarning result={result} />);
    expect(warning(container)).toBeNull();
    expect(container).toBeEmptyDOMElement();
  });

  it("states the count and lists the sample as text after a successful restore", () => {
    const result = makeRestore({
      state: "succeeded",
      phase_reached: "done",
      skipped_absolute_symlinks: 2,
      skipped_sample: ["world/datapacks/shared", "plugins/<a href=x>link</a>"],
    });
    const { container } = renderWithProviders(<RestoreSkipWarning result={result} />);
    const status = screen.getByRole("status", { name: TITLE });
    expect(status).toHaveAttribute("data-warning", "restore-skipped-symlinks");
    expect(status).toHaveTextContent(
      "The last restore skipped 2 absolute symbolic links because absolute links cannot be restored safely.",
    );
    const list = within(status).getByRole("list", { name: "Skipped links" });
    const items = within(list).getAllByRole("listitem");
    expect(items.map((item) => item.textContent)).toEqual([
      "world/datapacks/shared",
      "plugins/<a href=x>link</a>",
    ]);
    // Paths are text, never links (T-B07).
    expect(container.querySelector("a")).toBeNull();
    expect(container.querySelector("[data-fact=skipped-hidden]")).toBeNull();
  });

  it("uses the singular for one skipped link", () => {
    renderWithProviders(
      <RestoreSkipWarning
        result={makeRestore({ skipped_absolute_symlinks: 1, skipped_sample: ["eula-link"] })}
      />,
    );
    expect(screen.getByRole("status", { name: TITLE })).toHaveTextContent(
      "skipped 1 absolute symbolic link because",
    );
  });

  it("says how many skipped links are not shown when the count exceeds the sample", () => {
    const { container } = renderWithProviders(
      <RestoreSkipWarning
        result={makeRestore({ skipped_absolute_symlinks: 1205, skipped_sample: skippedSample(3) })}
      />,
    );
    const status = screen.getByRole("status", { name: TITLE });
    expect(status).toHaveTextContent("skipped 1,205 absolute symbolic links");
    expect(within(status).getAllByRole("listitem")).toHaveLength(3);
    expect(container.querySelector("[data-fact=skipped-hidden]")).toHaveTextContent(
      "1,202 more skipped links are not shown.",
    );
  });

  it("explains a positive count with an empty sample", () => {
    const { container } = renderWithProviders(
      <RestoreSkipWarning
        result={makeRestore({ skipped_absolute_symlinks: 4, skipped_sample: [] })}
      />,
    );
    const status = screen.getByRole("status", { name: TITLE });
    expect(status).toHaveTextContent("skipped 4 absolute symbolic links");
    expect(within(status).queryByRole("list")).toBeNull();
    expect(container.querySelector("[data-fact=skipped-no-sample]")).toHaveTextContent(
      "The node did not report the paths of the skipped links.",
    );
  });

  it("treats a null sample with a positive count like an empty sample", () => {
    const { container } = renderWithProviders(
      <RestoreSkipWarning
        result={makeRestore({ skipped_absolute_symlinks: 3, skipped_sample: null })}
      />,
    );
    expect(container.querySelector("[data-fact=skipped-no-sample]")).not.toBeNull();
  });

  it("wraps 16 long unbreakable paths and never shows more than 16", () => {
    const sample = skippedSample(SKIPPED_SAMPLE_MAX);
    expect(sample.every((path) => path.length === 256 && !/[\s-]/.test(path))).toBe(true);
    const { container } = renderWithProviders(
      <RestoreSkipWarning
        result={makeRestore({
          skipped_absolute_symlinks: 16,
          skipped_sample: [...sample, "an-unexpected-17th-path"],
        })}
      />,
    );
    const list = screen.getByRole("list", { name: "Skipped links" });
    const items = within(list).getAllByRole("listitem");
    expect(items).toHaveLength(SKIPPED_SAMPLE_MAX);
    expect(items.map((item) => item.textContent)).toEqual(sample);
    // break-all lets the unbreakable paths wrap at 320 CSS px (no horizontal scroll).
    expect(list).toHaveClass("break-all", "min-w-0");
    expect(list).toHaveAttribute("translate", "no");
    // The count equals the 16 shown paths: nothing is hidden.
    expect(container.querySelector("[data-fact=skipped-hidden]")).toBeNull();
  });

  it("renders the German catalog text", () => {
    const { container } = renderWithProviders(
      <RestoreSkipWarning
        result={makeRestore({ skipped_absolute_symlinks: 20, skipped_sample: skippedSample(16) })}
      />,
      { locale: "de" },
    );
    const status = screen.getByRole("status", {
      name: "Absolute symbolische Links wurden nicht wiederhergestellt",
    });
    expect(status).toHaveTextContent("20 absolute symbolische Links übersprungen");
    expect(container.querySelector("[data-fact=skipped-hidden]")).toHaveTextContent(
      "4 weitere übersprungene Links werden nicht angezeigt.",
    );
  });
});

describe("/servers/$serverId/backups restore skip warning (D112)", () => {
  function serve(restoreResult: Restore | null) {
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            backup_limit: 10,
            restore_state: null,
            restore_result: restoreResult,
            effective_permissions: ["server.details.read", "server.backups.read"],
          }),
        ),
      ),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [] })),
    );
  }

  it("shows the warning after a successful restore whose restore_state cleared", async () => {
    signIn();
    serve(
      makeRestore({
        state: "succeeded",
        phase_reached: "done",
        skipped_absolute_symlinks: 21,
        skipped_sample: skippedSample(16),
      }),
    );
    renderApp("/servers/srv_01jd0000000000000000000001/backups");
    const status = await screen.findByRole("status", { name: TITLE });
    expect(within(status).getAllByRole("listitem")).toHaveLength(16);
    expect(status).toHaveTextContent("5 more skipped links are not shown.");
    // The success state has no failed-restore banner next to it.
    expect(screen.queryByText("The last restore failed")).toBeNull();
  });

  it("shows no warning for an older result without the fields", async () => {
    signIn();
    serve(makeRestore());
    const { container } = renderApp("/servers/srv_01jd0000000000000000000001/backups");
    expect(await screen.findByText("No backups yet")).toBeInTheDocument();
    expect(container.querySelector(WARNING)).toBeNull();
  });
});
