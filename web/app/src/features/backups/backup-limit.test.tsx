// The page counts the backups by the panel's answer (TASK-0680): what takes a
// slot is what createBackup refuses the next one for.
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { countsTowardLimit } from "@/features/backups/backup-model";
import { ropeFor } from "@/features/backups/safety-rope-model";
import type { Backup } from "@/lib/api";
import {
  backupId,
  makeBackup,
  makeBackupTarget,
  makeRecoveryStatus,
} from "@/mocks/backup-fixtures";
import { makeServer } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const failedRotation = makeBackup({ deletion_state: "failed", counts_toward_limit: false });
const failedByUser = makeBackup({ deletion_state: "failed", counts_toward_limit: true });

describe("backups that count toward the limit", () => {
  // The panel side of the table is TestCountsTowardLimitIsTheRuleOfCreate.
  // Task: TASK-0680 AC-01
  it.each<[string, Backup, boolean]>([
    ["a finished backup", makeBackup({ counts_toward_limit: true }), true],
    [
      "a deletion that still runs",
      makeBackup({ deletion_state: "pending", counts_toward_limit: true }),
      true,
    ],
    ["a rotation whose deletion failed", failedRotation, false],
    ["a user's deletion that failed", failedByUser, true],
    ["a failed backup", makeBackup({ state: "failed", counts_toward_limit: false }), false],
    ["a finished backup without the field", makeBackup(), true],
    ["a failed backup without the field", makeBackup({ state: "failed" }), false],
  ])("%s", (_, backup, counts) => {
    expect(countsTowardLimit(backup)).toBe(counts);
    expect(ropeFor({ backup_limit: 1, restore_state: null }, [backup], true).kind).toBe(
      counts ? "full" : "available",
    );
  });

  // Task: TASK-0680 AC-01
  it.each<[string, Backup, string, boolean]>([
    ["leaves the slot of a failed rotation free", failedRotation, "1 of 2 backups used", true],
    ["keeps the slot of a user's failed deletion", failedByUser, "2 of 2 backups used", false],
  ])("the page %s", async (_, stuck, used, offered) => {
    signIn();
    const newest = makeBackup({
      id: backupId(2),
      name: "Newest",
      counts_toward_limit: true,
    });
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer({ backup_limit: 2 }))),
      onGet("/api/client/servers/{server_id}/backups", () => json({ data: [newest, stuck] })),
      onGet("/api/application/backup-targets", () => json({ data: [makeBackupTarget()] })),
      onGet("/api/application/recovery", () => json(makeRecoveryStatus())),
    );
    const { user } = renderApp("/servers/srv_01jd0000000000000000000001/backups");
    expect(await screen.findByText(used)).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Restore Newest" }));
    const dialog = await screen.findByRole("dialog", { name: "Restore this backup?" });
    // The backup before the restore needs a free slot, too.
    const rope = within(dialog).getByLabelText("Back up the current state first");
    if (offered) expect(rope).toBeEnabled();
    else expect(rope).toBeDisabled();
  });
});
