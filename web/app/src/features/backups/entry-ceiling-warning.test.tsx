// SPEC-0006 D111 (T-K06): a backup with more files and folders than the node's
// restorable ceiling shows a warning at backup time; at the ceiling, for older
// results without counts and for unfinished backups nothing is shown.
import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { BackupNotice, EntryCeilingWarning } from "@/features/backups/backup-ui";
import { makeBackup } from "@/mocks/backup-fixtures";
import { renderWithProviders } from "@/test/render";

const CEILING = 2_097_152;
const WARNING = "[data-warning=entry-ceiling]";

describe("EntryCeilingWarning (D111)", () => {
  it.each([
    ["at the ceiling", makeBackup({ entries: CEILING, restorable_entry_ceiling: CEILING })],
    [
      "an older result without counts",
      makeBackup({ entries: null, restorable_entry_ceiling: null }),
    ],
    ["absent counts", makeBackup()],
    [
      "a running backup",
      makeBackup({ state: "running", entries: CEILING + 1, restorable_entry_ceiling: CEILING }),
    ],
  ] as const)("shows nothing for %s", (_name, backup) => {
    const { container } = renderWithProviders(<EntryCeilingWarning backup={backup} />);
    expect(container.querySelector(WARNING)).toBeNull();
    expect(container).toBeEmptyDOMElement();
  });

  it("warns one entry above the ceiling with both counts", () => {
    const { container } = renderWithProviders(
      <EntryCeilingWarning
        backup={makeBackup({ entries: CEILING + 1, restorable_entry_ceiling: CEILING })}
      />,
    );
    expect(container.querySelector(WARNING)).toHaveTextContent(
      "This backup contains 2,097,153 files and folders, more than a restore can process (at most 2,097,152). Restoring it will fail.",
    );
  });

  it("is shown next to the incomplete notice, not instead of it", () => {
    const { container } = renderWithProviders(
      <BackupNotice
        backup={makeBackup({
          incomplete: true,
          unreadable_files: 3,
          entries: CEILING + 10,
          restorable_entry_ceiling: CEILING,
        })}
      />,
    );
    expect(container.querySelector("[data-notice=incomplete]")).not.toBeNull();
    expect(container.querySelector(WARNING)).not.toBeNull();
    expect(screen.getByText(/Restoring it will fail/)).toBeInTheDocument();
  });
});
