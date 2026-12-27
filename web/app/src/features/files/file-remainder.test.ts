// SPEC-0014 D11, D13 (TASK-0137): the browser checks of the search and the pull URL.
import { describe, expect, it } from "vitest";
import { pullUrlProblem, searchProblem } from "@/features/files/file-remainder";
import { capabilitiesOf, readOnlyCapabilities } from "@/features/files/files-api";
import { hasParityRemainder } from "@/features/files/remainder";

describe("search and pull checks", () => {
  it("accepts 3 to 100 characters without control characters", () => {
    expect(searchProblem("ab")).toBe("short");
    expect(searchProblem("abc")).toBeUndefined();
    expect(searchProblem("x".repeat(101))).toBe("long");
    expect(searchProblem("a\u0007bc")).toBe("control");
  });

  it("accepts public http(s) URLs only as far as the browser can tell", () => {
    expect(pullUrlProblem(" ")).toBe("empty");
    expect(pullUrlProblem("example.com/a.jar")).toBe("invalid");
    expect(pullUrlProblem("ftp://example.com/a.jar")).toBe("scheme");
    // SPEC-0014 D78 (replaces D76): plain http is up to the node's settings.
    expect(pullUrlProblem("http://example.com/a.jar")).toBeUndefined();
    expect(pullUrlProblem("https://user:pw@example.com/a.jar")).toBe("credentials");
    expect(pullUrlProblem(`https://example.com/${"a".repeat(2048)}`)).toBe("long");
    expect(pullUrlProblem("https://example.com/a.jar?x=1")).toBeUndefined();
  });

  it("copy and pull need files.create; a restore hides both", () => {
    const caps = capabilitiesOf(["files.read_content"], ["files.create"]);
    expect(caps.copy).toBe(true);
    expect(caps.pull).toBe(true);
    // Following and cancelling a pull need files.archive (D67(2)).
    expect(caps.operations).toBe(false);
    expect(readOnlyCapabilities(caps)).toMatchObject({ copy: false, pull: false });
    expect(capabilitiesOf([], ["files.update"])).toMatchObject({ copy: false, pull: false });
  });

  // AC: SPEC-0014 AC-10
  it("offers the remainder only on a node the panel reports as current (D56)", () => {
    expect(hasParityRemainder({ node_outdated: false })).toBe(true);
    expect(hasParityRemainder({ node_outdated: true })).toBe(false);
    expect(hasParityRemainder({})).toBe(false);
    expect(hasParityRemainder(undefined)).toBe(false);
  });
});
