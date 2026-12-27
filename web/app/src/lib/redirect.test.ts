import { describe, expect, it } from "vitest";
import { safeNext } from "@/lib/redirect";

describe("safeNext (no open redirect)", () => {
  it.each([
    ["/servers", "/servers"],
    ["/servers/srv_1?tab=console#end", "/servers/srv_1?tab=console#end"],
    ["/admin/nodes", "/admin/nodes"],
  ])("accepts the same-origin path %s", (input, expected) => {
    expect(safeNext(input)).toBe(expected);
  });

  it.each([
    undefined,
    "",
    42,
    "servers",
    "//evil.example/x",
    "/\\evil.example",
    "\\\\evil.example",
    "https://evil.example/",
    "http:evil.example",
    "javascript:alert(1)",
    "/\t/evil.example",
    "/login",
    "/login?next=/servers",
    // SPEC-0009: never back into a sign-in step.
    "/login/mfa",
    "/login/setup?next=/servers",
    "/login/anything",
    "/recover",
    // Task: TASK-0601. Dot segments resolve to a path that starts with two
    // slashes, which a browser reads as another host.
    "/.//evil.example/x",
    "/..//evil.example/x",
    "/servers/..//evil.example/x",
    "/%2e//evil.example/x",
  ])("rejects %s", (input) => {
    expect(safeNext(input)).toBeUndefined();
  });
});
