import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  parseAdminActivitySearch,
  parseServerActivitySearch,
} from "@/features/activity/activity-search";
import { validateAdminActivityFilters } from "@/features/activity/admin-activity-page";
import { validateServerActivitySearch } from "@/features/activity/server-activity-page";
import { parseTransferFilter } from "@/features/transfers/transfer-search";

const ID = `usr_0${"a".repeat(25)}`;

describe("route search parsers (audit WEB-10)", () => {
  // The routes' validateSearch is part of the entry chunk; a runtime import
  // here would pull page code or the activity catalog into every page load.
  it.each([
    "src/features/activity/activity-search.ts",
    "src/features/transfers/transfer-search.ts",
    "src/features/auth/step-search.ts",
    "src/features/files/paths.ts",
  ])("%s has no runtime imports", (path) => {
    const imports = readFileSync(path, "utf8")
      .split("\n")
      .filter((line) => /^import\s/.test(line));
    expect(imports.filter((line) => !/^import type\s/.test(line))).toEqual([]);
  });

  it("keeps well-formed admin filters and drops the rest", () => {
    expect(
      parseAdminActivitySearch({
        event: "server:power.start",
        scope: "server",
        subject_type: "backup",
        actor_id: ID,
        subject_id: "nope",
        server_id: "srv_x",
        since: "2026-11-24T10:00:00Z",
        until: "+010000-01-01T00:00:00Z",
      }),
    ).toEqual({
      event: "server:power.start",
      scope: "server",
      subject_type: "backup",
      actor_id: ID,
      since: "2026-11-24T10:00:00.000Z",
    });
    expect(parseAdminActivitySearch({ event: "<script>", scope: "root" })).toEqual({});
  });

  it("checks the event shape in the route and the catalog in the page", () => {
    expect(parseServerActivitySearch({ event: "server:evil" })).toEqual({ event: "server:evil" });
    expect(validateServerActivitySearch({ event: "server:evil" })).toEqual({});
    expect(validateServerActivitySearch({ event: "server:crashed" })).toEqual({
      event: "server:crashed",
    });
    expect(parseServerActivitySearch({ event: "account:delete" })).toEqual({});
    expect(parseAdminActivitySearch({ event: "halvo:webhook.test" })).toEqual({
      event: "halvo:webhook.test",
    });
    expect(validateAdminActivityFilters({ event: "halvo:webhook.test" })).toEqual({});
    expect(validateAdminActivityFilters({ event: "account:delete" })).toEqual({
      event: "account:delete",
    });
  });

  it("parses the transfer list filter", () => {
    expect(parseTransferFilter("failed")).toBe("failed");
    expect(parseTransferFilter("bogus")).toBe("active");
    expect(parseTransferFilter(undefined)).toBe("active");
  });
});
