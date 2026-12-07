// SPEC-0011 D1, D9, D24, D30 (TASK-0109): which actions the transfer UI offers
// per state, the progress share and the auto allocation request.
import { describe, expect, it } from "vitest";
import {
  autoDraftErrors,
  autoRequest,
  cancelAvailability,
  canRevert,
  EMPTY_AUTO,
  isTerminal,
  progressPercent,
  type TransferState,
} from "@/features/transfers/transfer-model";

describe("transfer states", () => {
  it("offers cancel only before committing (D9) and explains it afterwards", () => {
    const expected: Record<TransferState, ReturnType<typeof cancelAvailability>> = {
      pending: "available",
      claimed: "available",
      source_stopped: "available",
      streaming: "available",
      verified: "available",
      canceling: "canceling",
      committing: "committing",
      committed: "committing",
      source_cleaned: "committing",
      commit_failed: "committing",
      reverting: "reverting",
      done: "ended",
      failed: "ended",
      canceled: "ended",
      reverted: "ended",
    };
    for (const [state, availability] of Object.entries(expected)) {
      expect(cancelAvailability(state as TransferState), state).toBe(availability);
    }
  });

  it("reverts only commit_failed (D24) and knows the terminal states", () => {
    expect(canRevert("commit_failed")).toBe(true);
    expect(canRevert("committing")).toBe(false);
    expect(canRevert("failed")).toBe(false);
    expect(
      ["done", "failed", "canceled", "reverted"].every((s) => isTerminal(s as TransferState)),
    ).toBe(true);
    expect(isTerminal("commit_failed")).toBe(false);
  });

  it("has no progress before the size is measured (D30)", () => {
    expect(progressPercent({ bytes_done: 0, bytes_total: 0 })).toBeUndefined();
    expect(progressPercent({ bytes_done: 1, bytes_total: 3 })).toBe(33);
    expect(progressPercent({ bytes_done: 5, bytes_total: 3 })).toBe(100);
  });
});

describe("auto allocation drafts", () => {
  it("sends null bounds for empty fields and the server's allocation count", () => {
    expect(autoRequest(EMPTY_AUTO, 3)).toEqual({
      ip: null,
      port_start: null,
      port_end: null,
      dedicated_ip: false,
      count: 3,
    });
    expect(
      autoRequest(
        { ip: " 198.51.100.7 ", portStart: "25565", portEnd: "25600", dedicatedIp: true },
        0,
      ),
    ).toEqual({
      ip: "198.51.100.7",
      port_start: 25565,
      port_end: 25600,
      dedicated_ip: true,
      count: 1,
    });
    expect(autoRequest(EMPTY_AUTO, 50).count).toBe(20);
  });

  it("refuses invalid ports and an inverted range", () => {
    expect(autoDraftErrors(EMPTY_AUTO).size).toBe(0);
    expect([...autoDraftErrors({ ...EMPTY_AUTO, portStart: "0", portEnd: "70000" })]).toEqual([
      "port_start",
      "port_end",
    ]);
    expect([...autoDraftErrors({ ...EMPTY_AUTO, portStart: "26000", portEnd: "25000" })]).toEqual([
      "port_end",
    ]);
  });
});
