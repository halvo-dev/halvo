import { describe, expect, it } from "vitest";
import {
  allowedPlaceholders,
  createBody,
  deliveryHealth,
  draftFromWebhook,
  emptyDraft,
  endpointHost,
  endpointProblem,
  GLOBAL_SCOPE,
  type HeaderRow,
  headerPatch,
  headerProblems,
  headersForOrigin,
  isProtectedHeader,
  isValidHeaderValue,
  originChanged,
  placeholdersIn,
  relativeAge,
  subscribableEvents,
  suggestType,
  templateProblem,
  updateBody,
  type WebhookCreated,
  type WebhookDelivery,
  type WebhookScope,
  withoutSecret,
} from "@/features/webhooks/webhook-model";
import { makeWebhook } from "@/mocks/activity-webhooks";

const SERVER: WebhookScope = { kind: "server", serverId: "srv_01jd0000000000000000000001" };

describe("suggestType (D46 (9), the rule of webhooks.SuggestType)", () => {
  // The same table as internal/panel/webhooks TestSuggestType (TASK-0071).
  const cases: [string, "regular" | "discord"][] = [
    ["https://discord.com/api/webhooks/1/abc", "discord"],
    ["https://DISCORDAPP.com/api/webhooks/1/abc", "discord"],
    ["https://discord.com:443/api/webhooks/1/abc", "discord"],
    ["https://discord.com/channels/1", "regular"],
    ["http://discord.com/api/webhooks/1/abc", "regular"],
    ["https://discord.com.evil.example/api/webhooks/", "regular"],
    ["https://example.com/api/webhooks/1", "regular"],
    ["https://discord.com:8443/api/webhooks/1/abc", "regular"],
    ["https://user:pass@discord.com/api/webhooks/1/abc", "regular"],
    ["not a url", "regular"],
    // Go's url.Parse keeps dot segments and refuses backslash URLs (WHATWG URL would not).
    ["https://discord.com/api/webhooks/../x", "discord"],
    ["https:\\\\discord.com\\api\\webhooks\\1", "regular"],
  ];
  for (const [endpoint, want] of cases) {
    it(`${endpoint} → ${want}`, () => {
      expect(suggestType(endpoint)).toBe(want);
    });
  }
});

describe("endpointProblem (D22 syntax)", () => {
  it("accepts https and refuses http for server webhooks", () => {
    expect(endpointProblem("https://example.com/hook", SERVER)).toBeUndefined();
    expect(endpointProblem("http://example.com/hook", SERVER)).toBe("scheme");
    expect(endpointProblem("http://10.0.0.5/hook", GLOBAL_SCOPE)).toBeUndefined();
  });
  it("refuses credentials, fragments, junk and empty input", () => {
    expect(endpointProblem("https://user:secret@example.com/", SERVER)).toBe("credentials");
    expect(endpointProblem("https://example.com/#frag", SERVER)).toBe("credentials");
    expect(endpointProblem("example.com", SERVER)).toBe("not_url");
    expect(endpointProblem("  ", SERVER)).toBe("empty");
    expect(endpointProblem(`https://example.com/${"a".repeat(2048)}`, SERVER)).toBe("too_long");
  });
});

describe("subscribable events (D21, D49)", () => {
  it("offers server webhooks only server:* events and never the test event", () => {
    const server = subscribableEvents(SERVER);
    expect(server.length).toBeGreaterThan(0);
    expect(server.every((name) => name.startsWith("server:"))).toBe(true);
    const global = subscribableEvents(GLOBAL_SCOPE);
    expect(global).not.toContain("halvo:webhook.test");
    expect(global.some((name) => name.startsWith("admin:"))).toBe(true);
    expect(global.some((name) => name.startsWith("auth:"))).toBe(true);
  });
});

describe("a new origin keeps no stored header value (S-13)", () => {
  // Task: TASK-0687 AC-02
  it("compares scheme, host and port with the masked endpoint, not path or query", () => {
    const stored = "https://hooks.example.com/…";
    for (const same of [
      "",
      "https://",
      "hooks.example.com",
      "https://hooks.example.com",
      " https://hooks.example.com/other?key=1 ",
      "https://HOOKS.example.com:443/hook",
    ]) {
      expect(originChanged(stored, same), same).toBe(false);
    }
    for (const other of [
      "https://other.example.com/hook",
      "https://hooks.example.com.evil.example/hook",
      "https://hooks.example.com:8443/hook",
      "http://hooks.example.com/hook",
    ]) {
      expect(originChanged(stored, other), other).toBe(true);
    }
    expect(
      originChanged("https://hooks.example.com:8443/…", "https://hooks.example.com:8443/x"),
    ).toBe(false);
  });

  // Task: TASK-0687 AC-02
  it("asks for the value of every kept header and leaves the other rows alone", () => {
    const rows: HeaderRow[] = [
      { key: "1", kind: "existing", name: "X-Keep", mode: "keep", value: "" },
      { key: "2", kind: "existing", name: "X-Replace", mode: "replace", value: "new" },
      { key: "3", kind: "existing", name: "X-Remove", mode: "remove", value: "" },
      { key: "4", kind: "new", name: "X-New", value: "fresh" },
    ];
    expect(headersForOrigin(rows, false)).toEqual(rows);
    const moved = headersForOrigin(rows, true);
    expect(moved).toEqual([{ ...rows[0], mode: "replace" }, ...rows.slice(1)]);
    expect([...headerProblems(moved, SERVER).rows]).toEqual([["1", "value_missing"]]);
  });
});

describe("headers (D25, D46 (8), D48)", () => {
  it("protects names case-insensitively; Authorization only on global webhooks", () => {
    for (const name of [
      "Host",
      "content-TYPE",
      "Cookie",
      "Proxy-Authorization",
      "x-halvo-event",
      "TE",
    ]) {
      expect(isProtectedHeader(name, SERVER)).toBe(true);
      expect(isProtectedHeader(name, GLOBAL_SCOPE)).toBe(true);
    }
    expect(isProtectedHeader("Authorization", SERVER)).toBe(true);
    expect(isProtectedHeader("authorization", GLOBAL_SCOPE)).toBe(false);
    expect(isProtectedHeader("X-Api-Key", SERVER)).toBe(false);
  });

  it("refuses control characters and values over 1 024 bytes", () => {
    expect(isValidHeaderValue("a\tb")).toBe(true);
    expect(isValidHeaderValue("a\r\nX-Evil: 1")).toBe(false);
    expect(isValidHeaderValue("ä".repeat(513))).toBe(false);
  });

  it("reports invalid, protected and duplicate rows and more than 16 headers", () => {
    const rows: HeaderRow[] = [
      { key: "a", kind: "existing", name: "X-Api-Key", mode: "keep", value: "" },
      { key: "b", kind: "new", name: "x-api-key", value: "v" },
      { key: "c", kind: "new", name: "Bad Name", value: "v" },
      { key: "d", kind: "new", name: "Cookie", value: "v" },
      { key: "e", kind: "new", name: "X-Empty", value: "" },
    ];
    const result = headerProblems(rows, SERVER);
    expect(result.rows.get("a")).toBeUndefined();
    expect(result.rows.get("b")).toBe("name_duplicate");
    expect(result.rows.get("c")).toBe("name_invalid");
    expect(result.rows.get("d")).toBe("name_protected");
    expect(result.rows.get("e")).toBe("value_missing");
    const many: HeaderRow[] = Array.from({ length: 17 }, (_, index) => ({
      key: String(index),
      kind: "new",
      name: `X-H${index}`,
      value: "v",
    }));
    expect(headerProblems(many, SERVER).tooMany).toBe(true);
  });

  it("builds the keep/value/null patch: kept headers are not named", () => {
    const rows: HeaderRow[] = [
      { key: "1", kind: "existing", name: "X-Keep", mode: "keep", value: "" },
      { key: "2", kind: "existing", name: "X-Replace", mode: "replace", value: "new" },
      { key: "3", kind: "existing", name: "X-Remove", mode: "remove", value: "" },
      { key: "4", kind: "new", name: "X-New", value: "fresh" },
    ];
    expect(headerPatch(rows)).toEqual({
      "X-Replace": { value: "new" },
      "X-Remove": null,
      "X-New": { value: "fresh" },
    });
    expect(headerPatch(rows.slice(0, 1))).toBeUndefined();
  });
});

describe("payload template (D24, D46 (5))", () => {
  it("scans placeholders like the panel and leaves other braces literal", () => {
    expect(placeholdersIn("{{event}} on {{server.name}}")).toEqual(["event", "server.name"]);
    expect(placeholdersIn("{{ not a path }} {{Upper}} {{a}}")).toEqual(["a"]);
    expect(placeholdersIn("{{unterminated")).toEqual([]);
  });

  it("accepts placeholders the chosen events offer and refuses others", () => {
    const events = ["server:backup.complete"];
    expect(allowedPlaceholders(events)).toContain("properties.bytes");
    expect(templateProblem('{"b": "{{properties.bytes}}"}', events)).toBeUndefined();
    expect(templateProblem('{"b": "{{properties.exit_code}}"}', events)).toEqual({
      kind: "unknown_placeholders",
      paths: ["properties.exit_code"],
    });
  });

  it("refuses invalid JSON, oversize, NUL, depth and the no-events case", () => {
    expect(templateProblem("{", ["server:power.start"])?.kind).toBe("syntax");
    expect(templateProblem(`"${"a".repeat(16_400)}"`, [])?.kind).toBe("too_large");
    expect(templateProblem('"a\u0000"', [])?.kind).toBe("nul");
    expect(templateProblem(`${"[".repeat(33)}${"]".repeat(33)}`, [])?.kind).toBe("too_deep");
    expect(templateProblem('{"a": "{{event}}"}', [])?.kind).toBe("no_events");
    // Keys are not scanned, only values (D24 substitutes string values).
    expect(templateProblem('{"{{event}}": 1}', [])).toBeUndefined();
  });
});

describe("request bodies", () => {
  it("never caches the secret: withoutSecret drops it", () => {
    const created: WebhookCreated = { ...makeWebhook(), secret: "s3cr3t-value" };
    expect(JSON.stringify(withoutSecret(created))).not.toContain("s3cr3t-value");
  });

  it("creates with every field and updates only what changed", () => {
    const draft = {
      ...emptyDraft(),
      name: " Status ",
      endpoint: " https://discord.com/api/webhooks/1/x ",
      type: "discord" as const,
      events: ["server:crashed"],
      headers: [{ key: "n", kind: "new" as const, name: "X-Api-Key", value: "k" }],
    };
    expect(createBody(draft)).toEqual({
      name: "Status",
      description: "",
      type: "discord",
      endpoint: "https://discord.com/api/webhooks/1/x",
      events: ["server:crashed"],
      payload_template: null,
      headers: [{ name: "X-Api-Key", value: "k" }],
      active: true,
    });

    const webhook = makeWebhook({ headers: [{ name: "X-Api-Key", has_value: true }] });
    const unchanged = draftFromWebhook(webhook);
    expect(updateBody(webhook, unchanged)).toBeUndefined();
    // The endpoint is write-only: empty means "keep".
    expect(unchanged.endpoint).toBe("");
    const edited = {
      ...unchanged,
      name: "Renamed",
      events: [...webhook.events].reverse(),
      useTemplate: true,
    };
    const body = updateBody(webhook, edited);
    expect(body).toEqual({ name: "Renamed", payload_template: edited.template });
  });
});

describe("delivery health (TASK-0295, P-05)", () => {
  const delivery = (state: WebhookDelivery["state"], index: number): WebhookDelivery => ({
    id: `whd_${index}`,
    event: "server:power.start",
    state,
    status_code: state === "sent" ? 204 : null,
    attempts: 1,
    secret_version: 1,
    created_at: "2026-11-30T10:00:00Z",
    last_attempt_at: state === "pending" ? null : "2026-11-30T10:00:01Z",
    payload: "{}",
  });

  it("reads the host of a masked endpoint", () => {
    expect(endpointHost("https://discord.com/…")).toBe("discord.com");
    expect(endpointHost("http://10.0.0.5:8080/…")).toBe("10.0.0.5:8080");
    expect(endpointHost("odd value")).toBe("odd value");
  });

  it("counts delivered and failed ones of the newest ten; the newest is the last", () => {
    const list = [
      delivery("pending", 0),
      delivery("failed", 1),
      delivery("canceled", 2),
      ...Array.from({ length: 10 }, (_, index) => delivery("sent", index + 3)),
    ];
    const health = deliveryHealth(list);
    expect(health.last?.state).toBe("pending");
    // Ten in the sample: pending and canceled have no outcome.
    expect(health).toMatchObject({ finished: 8, succeeded: 7 });
    expect(deliveryHealth([])).toEqual({ last: undefined, finished: 0, succeeded: 0 });
  });

  it("says the age relative up to 30 days, then leaves it to the date", () => {
    const now = Date.parse("2026-12-01T12:00:00Z");
    expect(relativeAge("de-DE", "2026-12-01T11:55:00Z", now)).toBe("vor 5 Minuten");
    expect(relativeAge("de-DE", "2026-11-30T11:00:00Z", now)).toBe("gestern");
    expect(relativeAge("de-DE", "2026-11-24T09:58:00Z", now)).toBe("vor 7 Tagen");
    expect(relativeAge("de-DE", "2026-10-01T00:00:00Z", now)).toBeUndefined();
    expect(relativeAge("de-DE", "garbage", now)).toBeUndefined();
  });
});
