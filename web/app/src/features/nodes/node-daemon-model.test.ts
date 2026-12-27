// Task: TASK-0596 AC-01. The daemon settings as text of a form and back.
import { describe, expect, it } from "vitest";
import {
  DAEMON_GROUPS,
  type DaemonField,
  type DaemonRow,
  type DaemonValues,
  daemonState,
  draftOf,
  type FieldDraft,
  listenPort,
  notInForce,
  parseDraft,
  sameDraft,
  sharedPort,
} from "@/features/nodes/node-daemon-model";

const fields = Object.values(DAEMON_GROUPS).flat();
const NONE = Object.fromEntries(fields.map((field) => [field, null])) as unknown as DaemonValues;
const own = (text: string): FieldDraft => ({ mode: "own", text });
const parse = (field: DaemonField, text: string) => parseDraft(field, own(text));

describe("values not in force", () => {
  const row = (name: DaemonField, value: string, more: Partial<DaemonRow> = {}): DaemonRow => ({
    name,
    value,
    source: "remote",
    scope: "panel",
    locked: false,
    env_key: null,
    ...more,
  });

  it("names configured values the node does not use, never those set on the node", () => {
    const values: DaemonValues = {
      ...NONE,
      listen: ":9443",
      sftp_listen: "",
      search_skip: ["cache", "logs"],
      cpu_burst: false,
      log_max_file: 7,
    };
    const rows = [
      row("listen", ":8443"),
      row("sftp_listen", ""),
      row("search_skip", "cache,logs"),
      row("cpu_burst", "false"),
      row("log_max_file", "5", { source: "env", locked: true }),
      // Emptied in the panel, but the node still has the value from before.
      row("timezone", "Europe/Berlin"),
      row("edge", "none", { source: "default" }),
    ];
    expect(notInForce(values, rows)).toEqual(["listen", "timezone"]);
  });
});

describe("drafts", () => {
  it("covers every field of the contract once", () => {
    expect(new Set(fields).size).toBe(fields.length);
    expect(fields.length).toBe(15);
  });

  it("reads an empty input as the default, never as an empty value", () => {
    for (const field of fields) {
      expect(parseDraft(field, draftOf(field, NONE))).toEqual({ value: null });
      expect(parse(field, "  ")).toEqual({ value: null });
    }
  });

  it.each<[DaemonField, DaemonValues[DaemonField]]>([
    ["listen", "203.0.113.5:8443"],
    ["sftp_listen", ""],
    ["log_level", "debug"],
    ["log_max_size_mib", 20],
    ["timezone", "America/Argentina/Buenos_Aires"],
    ["cpu_burst", false],
    ["search_skip", []],
    ["search_skip", ["node_modules", "alte Welten"]],
    ["pull_max_bytes", 2 * 1024 ** 3],
    ["trusted_proxies", ["203.0.113.0/24", "2001:db8::/32"]],
    ["edge", "cloudflare"],
    ["extra_origins", ["https://games.example.com:8443"]],
  ])("keeps %s = %j", (field, value) => {
    expect(parseDraft(field, draftOf(field, { ...NONE, [field]: value }))).toEqual({ value });
  });

  it("treats the default written out as no edit", () => {
    expect(sameDraft(draftOf("cpu_burst", { ...NONE, cpu_burst: true }), own(""))).toBe(true);
    expect(sameDraft(own(" 20 "), own("20"))).toBe(true);
    expect(sameDraft({ mode: "none", text: "" }, own(""))).toBe(false);
  });
});

describe("bounds", () => {
  it.each<[DaemonField, string, string]>([
    ["listen", "8443", "listen"],
    ["listen", "node.example.com:8443", "listen"],
    ["listen", "2001:db8::5:8443", "listen"],
    ["listen", ":70000", "listen"],
    ["log_max_file", "11", "number"],
    ["log_max_file", "1.5", "number"],
    ["pull_max_bytes", "0", "number"],
    ["timezone", "../etc/passwd", "timezone"],
    ["search_skip", "world/region", "directory"],
    ["search_skip", "..", "directory"],
    ["trusted_proxies", "0.0.0.0/0", "proxy"],
    ["trusted_proxies", "203.0.113.5", "proxy"],
    ["trusted_proxies", "203.0.113.5/33", "proxy"],
    ["extra_origins", "http://games.example.com", "origin"],
    ["extra_origins", "https://*.example.com", "origin"],
    ["extra_origins", "https://games.example.com/panel", "origin"],
    ["extra_origins", "https://a.example https://a.example", "duplicate"],
    [
      "extra_origins",
      Array.from({ length: 17 }, (_, index) => `https://a${index}.example`).join("\n"),
      "too_many",
    ],
  ])("refuses %s = %s", (field, text, kind) => {
    expect(parse(field, text)).toMatchObject({ problem: { kind } });
  });

  it("reads the port of a listener", () => {
    expect(listenPort(":8443")).toBe(8443);
    expect(listenPort("[2001:db8::5]:443")).toBe(443);
    expect(listenPort("[203.0.113.5]:443")).toBeUndefined();
  });

  it("finds one port for both listeners, also through the defaults", () => {
    const none = own("");
    expect(sharedPort(none, none)).toBe(false);
    expect(sharedPort(own(":2022"), none)).toBe(true);
    expect(sharedPort(none, own("203.0.113.5:8443"))).toBe(true);
    expect(sharedPort(own(":2022"), { mode: "none", text: "" })).toBe(false);
  });
});

it("calls a pending change of a node without connection a state of its own", () => {
  expect(daemonState("pending", true)).toBe("pending");
  expect(daemonState("pending", false)).toBe("disconnected");
  expect(daemonState("rolled_back", false)).toBe("rolled_back");
});
