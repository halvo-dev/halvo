// TASK-0438: who caused an event is always a name, never a raw ID; the
// server projection's subusers get their e-mail when the list is at hand.
import { setupI18n } from "@lingui/core";
import { beforeAll, describe, expect, it } from "vitest";
import {
  activityLabel,
  actorLabel,
  catalogEventNames,
  type ServerActivityEvent,
  withSubuserNames,
} from "@/features/activity/activity-model";
import { messages } from "@/locales/de/messages.po";

const i18n = setupI18n();

beforeAll(() => {
  i18n.loadAndActivate({ locale: "de", messages });
});

const SUB = "sub_01jd0000000000000000000002";

// Task: TASK-0740 AC-04
it("offers the read of a database password in the filters, in both languages", () => {
  const name = "server:database.view-password";
  expect(catalogEventNames(["server"])).toContain(name);
  expect(activityLabel(name, "en")).toBe("Database password viewed");
  expect(activityLabel(name, "de")).toBe("Datenbank: Passwort angesehen");
});

describe("actorLabel (TASK-0438)", () => {
  // Task: TASK-0438 AC-01
  it("uses the name and falls back to a German word, never the ID", () => {
    expect(actorLabel(i18n, { kind: "user", id: SUB, name: "Mia" })).toBe("Mia");
    expect(actorLabel(i18n, { kind: "user", id: SUB, name: null })).toBe(
      "Unbekannter Unterbenutzer",
    );
    expect(
      actorLabel(i18n, { kind: "user", id: "usr_01jd0000000000000000000009", name: null }),
    ).toBe("Gelöschter Benutzer");
    expect(actorLabel(i18n, { kind: "user", id: null, name: null }, "server:sftp.write")).toBe(
      "SFTP-Zugang",
    );
    expect(actorLabel(i18n, { kind: "user", id: null, name: null }, "server:power.start")).toBe(
      "Gelöschter Benutzer",
    );
    expect(actorLabel(i18n, { kind: "system", id: null, name: null })).toBe("System");
    expect(
      actorLabel(i18n, { kind: "api_key", id: "key_01jd0000000000000000000001", name: null }),
    ).toBe("API-Schlüssel");
    expect(
      actorLabel(i18n, { kind: "node", id: "node_01jd0000000000000000000001", name: null }),
    ).not.toContain("node_");
    expect(actorLabel(i18n, { kind: "user", id: "owner", name: null })).toBe("Serverbesitzer");
  });

  it("names subusers of the server projection from the subuser list", () => {
    const event = {
      id: 1,
      occurred_at: "2026-12-05T10:00:00Z",
      event: "server:sftp.write",
      actor: { kind: "user", id: SUB, name: null },
      subjects: [{ type: "user", id: SUB, name: null }],
      properties: {},
      ip: null,
      batch_id: null,
      reported_by_node: false,
    } as unknown as ServerActivityEvent;
    const [named] = withSubuserNames([event], new Map([[SUB, "mia@example.com"]]));
    expect(named?.actor).toEqual({ kind: "user", id: SUB, name: "mia@example.com" });
    expect(named?.subjects[0]?.name).toBe("mia@example.com");
    expect(withSubuserNames([event], undefined)[0]).toBe(event);
  });
});
