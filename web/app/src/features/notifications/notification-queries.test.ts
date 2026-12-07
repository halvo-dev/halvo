// SPEC-0013 D30(3), SPEC-0009 D80: only relative SPA paths are followed.
import { describe, expect, it } from "vitest";
import { safeSpaLink } from "@/features/notifications/notification-queries";

describe("safeSpaLink", () => {
  it("keeps a relative SPA path", () => {
    expect(safeSpaLink("/servers/srv_01/backups")).toBe("/servers/srv_01/backups");
    expect(safeSpaLink("/admin/settings/mail")).toBe("/admin/settings/mail");
  });

  it.each([
    null,
    undefined,
    "",
    "servers",
    "https://evil.example/",
    "//evil.example/path",
    "/\\evil.example",
    "/servers?token=x",
    "/servers#token",
    "/servers/../admin",
    "/servers/%2e%2e/admin",
    "/servers/%2Fadmin",
    "/servers/%zz",
    "/ space",
    "javascript:alert(1)",
  ])("drops %s", (link) => {
    expect(safeSpaLink(link)).toBeUndefined();
  });
});
