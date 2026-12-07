// SPEC-0013 D1, D32(2) (TASK-0125): the client-side checks of a macvlan pool.
import { describe, expect, it } from "vitest";
import {
  formatIpv4,
  parseIpv4,
  parseIpv4Cidr,
  rangeSize,
  validatePool,
} from "@/features/nodes/macvlan-model";

describe("IPv4 parsing", () => {
  it("accepts dotted decimal without leading zeros", () => {
    expect(parseIpv4("192.168.10.1")).toBe(0xc0a80a01);
    expect(formatIpv4(0xc0a80a01)).toBe("192.168.10.1");
    for (const bad of ["192.168.010.1", "256.1.1.1", "1.2.3", "1.2.3.4.5", "::1", "", "a.b.c.d"]) {
      expect(parseIpv4(bad), bad).toBeUndefined();
    }
  });

  it("parses canonical CIDRs within the prefix bounds", () => {
    expect(parseIpv4Cidr("192.168.10.0/24", 8, 30)).toEqual({ network: 0xc0a80a00, prefix: 24 });
    expect(parseIpv4Cidr("192.168.10.1/24")).toBe("not_canonical");
    expect(parseIpv4Cidr("10.0.0.0/31", 8, 30)).toBe("prefix");
    expect(parseIpv4Cidr("10.0.0.0/7", 8, 30)).toBe("prefix");
    expect(parseIpv4Cidr("fd00::/64")).toBe("format");
    expect(parseIpv4Cidr("10.0.0.0/33")).toBe("format");
    expect(rangeSize({ network: 0, prefix: 25 })).toBe(128);
    expect(rangeSize({ network: 0, prefix: 8 })).toBe(65_536);
  });
});

describe("validatePool", () => {
  it("accepts a pool with the gateway outside the range", () => {
    expect(
      validatePool({
        subnet: "192.168.10.0/24",
        gateway: "192.168.10.1",
        ip_range: "192.168.10.128/25",
      }),
    ).toEqual({});
  });

  it("names the problem of every field", () => {
    expect(validatePool({ subnet: "", gateway: "", ip_range: "" })).toEqual({
      subnet: "required",
      gateway: "required",
      ip_range: "required",
    });
    expect(
      validatePool({
        subnet: "192.168.10.1/24",
        gateway: "192.168.10.1",
        ip_range: "192.168.10.0/25",
      }),
    ).toEqual({ subnet: "subnet_not_canonical", gateway: "gateway_in_range" });
    expect(
      validatePool({ subnet: "192.168.10.0/24", gateway: "10.0.0.1", ip_range: "192.168.11.0/25" }),
    ).toEqual({ gateway: "gateway_outside_subnet", ip_range: "range_outside_subnet" });
    expect(
      validatePool({ subnet: "192.168.10.0/24", gateway: "x", ip_range: "192.168.0.0/16" }),
    ).toEqual({ gateway: "gateway_format", ip_range: "range_outside_subnet" });
    expect(
      validatePool({
        subnet: "192.168.10.0/31",
        gateway: "192.168.10.1",
        ip_range: "192.168.10.129/25",
      }),
    ).toEqual({ subnet: "subnet_prefix", ip_range: "range_not_canonical" });
  });
});
