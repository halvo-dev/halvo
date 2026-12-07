// Task: TASK-0328 AC-02
import { describe, expect, it } from "vitest";
import { comparableHost, sharesPanelHost } from "@/lib/same-host";

describe("comparableHost", () => {
  it.each([
    ["https://Panel.Example.com", "panel.example.com"],
    ["https://panel.example.com.:8443/path?x=1", "panel.example.com"],
    ["https://panel.example.com..", "panel.example.com"],
    ["https://bücher.example", "xn--bcher-kva.example"],
    ["https://BÜCHER.example:8443", "xn--bcher-kva.example"],
    ["https://xn--bcher-kva.example", "xn--bcher-kva.example"],
    ["https://[2001:DB8::1]:8443", "2001:db8::1"],
    ["https://[2001:db8:0:0:0:0:0:1]", "2001:db8::1"],
    ["https://203.0.113.7:8443", "203.0.113.7"],
    ["https://203.0.113.7.", "203.0.113.7"],
    ["panel.example.com", "panel.example.com"],
    ["panel.example.com:8443", "panel.example.com"],
  ])("normalises %s to %s", (value, host) => {
    expect(comparableHost(value)).toBe(host);
  });

  it.each([[""], ["   "], ["https://"], ["not a url with spaces"], ["https://[::1"]])(
    "gives null for %j",
    (value) => {
      expect(comparableHost(value)).toBeNull();
    },
  );
});

describe("sharesPanelHost", () => {
  const panel = "https://panel.example.com";

  it("ignores the port: panel and node on one name, the node on port 8443", () => {
    expect(sharesPanelHost("https://panel.example.com:8443", [panel])).toBe(true);
  });

  it("ignores case, a trailing dot and the scheme", () => {
    expect(sharesPanelHost("http://PANEL.example.com.:8080", [panel])).toBe(true);
  });

  it("compares IDNA names in their punycode form", () => {
    expect(sharesPanelHost("https://xn--bcher-kva.example:8443", ["https://Bücher.example"])).toBe(
      true,
    );
    expect(sharesPanelHost("https://bücher.example:8443", ["https://xn--bcher-kva.example"])).toBe(
      true,
    );
  });

  it("compares IPv6 literals without brackets and in canonical form", () => {
    expect(sharesPanelHost("https://[2001:db8::1]:8443", ["https://[2001:DB8:0::1]"])).toBe(true);
    expect(sharesPanelHost("https://[2001:db8::2]:8443", ["https://[2001:db8::1]"])).toBe(false);
  });

  it("does not treat an IP address and a name as the same host", () => {
    // Browsers scope cookies by the name they used; 203.0.113.7 and a name
    // that resolves to it are different cookie hosts.
    expect(sharesPanelHost("https://203.0.113.7:8443", [panel])).toBe(false);
    expect(sharesPanelHost("https://203.0.113.7:8443", ["https://203.0.113.7"])).toBe(true);
  });

  it("does not match a sibling or parent name", () => {
    expect(sharesPanelHost("https://node1.panel.example.com:8443", [panel])).toBe(false);
    expect(sharesPanelHost("https://example.com:8443", [panel])).toBe(false);
  });

  it("matches any of several panel addresses and skips empty ones", () => {
    expect(
      sharesPanelHost("https://localhost:8443", [
        null,
        undefined,
        "",
        panel,
        "http://localhost:4174",
      ]),
    ).toBe(true);
  });

  it("is false for a node address that does not parse", () => {
    expect(sharesPanelHost("", [panel])).toBe(false);
    expect(sharesPanelHost("https://", [panel])).toBe(false);
  });
});
