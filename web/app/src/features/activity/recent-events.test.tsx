import { activityCatalog } from "@halvo/api-client/activity";
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { activitySentence } from "@/features/activity/activity-sentences";
import { mainSubject } from "@/features/activity/activity-timeline-model";
import { RecentEvents } from "@/features/activity/recent-events";
import { makeActivityEvent } from "@/mocks/auth-flows";
import { renderWithProviders } from "@/test/render";

const NOW = Date.parse("2026-11-24T12:00:00Z");
const admin = { kind: "user" as const, id: "usr_1", name: "admin" };
const lobby = { type: "server" as const, id: "srv_1", name: "Lobby" };

function rows(events: Parameters<typeof RecentEvents>[0]["events"]) {
  renderWithProviders(<RecentEvents label="Recent activity" events={events} now={NOW} />);
  return within(screen.getByRole("list", { name: "Recent activity" })).getAllByRole("listitem");
}

describe("RecentEvents", () => {
  it("words events like the audit log and adds only what the sentence leaves out", () => {
    const [created, saved, backup] = rows([
      {
        event: makeActivityEvent({
          id: 3,
          event: "admin:server.create",
          actor: admin,
          subjects: [
            lobby,
            { type: "node", id: "node_1", name: "Frankfurt-1" },
            { type: "egg", id: "egg_1", name: "Paper" },
          ],
        }),
      },
      {
        event: makeActivityEvent({
          id: 2,
          event: "server:file.write",
          actor: admin,
          subjects: [lobby],
          properties: { file_count: 1, paths: ["server.properties"] },
        }),
      },
      {
        event: makeActivityEvent({
          id: 1,
          event: "server:backup.fail",
          actor: { kind: "system", id: null, name: null },
          subjects: [lobby, { type: "backup", id: "bkp_1", name: "Night" }],
        }),
      },
    ]);
    // The server, not the egg it was created from.
    expect(created).toHaveTextContent(/^admin created Lobby.*Node Frankfurt-1/);
    expect(saved).toHaveTextContent(/^admin saved server\.properties.*Lobby/);
    expect(backup).toHaveTextContent(/^Backup Night failed.*Lobby/);
  });

  it("names an outside service, telemetry and a trial prune (TASK-0512)", () => {
    const node = { type: "node" as const, id: "node_1", name: "Frankfurt-1" };
    const [service, telemetry, send, trial] = rows([
      {
        event: makeActivityEvent({
          id: 4,
          event: "admin:integration.enable",
          actor: admin,
          properties: { integration: "recaptcha" },
        }),
      },
      {
        event: makeActivityEvent({
          id: 3,
          event: "admin:integration.disable",
          actor: admin,
          properties: { integration: "telemetry" },
        }),
      },
      {
        event: makeActivityEvent({
          id: 2,
          event: "admin:telemetry.send",
          actor: { kind: "system", id: null, name: null },
          properties: { bytes: 0, status: "failed" },
        }),
      },
      {
        event: makeActivityEvent({
          id: 1,
          event: "admin:node.image_prune",
          actor: admin,
          subjects: [node],
          properties: { dry_run: true },
        }),
      },
    ]);
    expect(service).toHaveTextContent(/^admin turned on the external service Google reCAPTCHA/);
    expect(telemetry).toHaveTextContent(/^admin turned off telemetry/);
    expect(send).toHaveTextContent(/^Sending telemetry failed/);
    expect(trial).toHaveTextContent(/^admin checked .*Frankfurt-1 for unused images/);
  });

  // Task: TASK-0514 AC-02
  it("says whose profile picture was changed", () => {
    const user = { type: "user" as const, id: "usr_2", name: "anna" };
    const event = (
      id: number,
      name: string,
      actor: { kind: "user"; id: string; name: string },
    ) => ({
      event: makeActivityEvent({ id, event: name, actor, subjects: [user], properties: {} }),
    });
    const anna = { kind: "user" as const, id: "usr_2", name: "anna" };
    const [upload, own, moderation] = rows([
      event(3, "account:avatar.update", anna),
      event(2, "account:avatar.delete", anna),
      event(1, "admin:user.avatar-delete", admin),
    ]);
    expect(upload).toHaveTextContent(/^anna uploaded a profile picture/);
    expect(own).toHaveTextContent(/^anna removed the profile picture/);
    expect(moderation).toHaveTextContent(/^admin removed the profile picture of .*anna/);
  });

  // Task: TASK-0740 AC-04
  it("says who viewed the password of one database or of several", () => {
    const key = { kind: "api_key" as const, id: "key_1", name: "WHMCS" };
    const database = (name: string) => ({ type: "database" as const, id: `db_${name}`, name });
    const event = (id: number, schemas: string[], count: number) => ({
      event: makeActivityEvent({
        id,
        event: "server:database.view-password",
        actor: key,
        subjects: [lobby, ...schemas.map(database)],
        properties: { schemas, count },
      }),
    });
    const [one, many] = rows([event(2, ["s1_shop"], 1), event(1, ["s1_shop", "s1_world"], 25)]);
    expect(one).toHaveTextContent(/^API key WHMCS viewed the password of Database s1_shop.*Lobby/);
    expect(many).toHaveTextContent(/^API key WHMCS viewed the passwords of 25 databases.*Lobby/);
  });

  it("never shows the IP address, which only the audit log's own rows show", () => {
    const [row] = rows([
      {
        event: makeActivityEvent({
          event: "auth:login",
          actor: admin,
          subjects: [{ type: "user", id: "usr_1", name: "admin" }],
          ip: "203.0.113.24",
        }),
      },
    ]);
    expect(row).toHaveTextContent(/^admin signed in/);
    expect(row).not.toHaveTextContent("203.0.113.24");
  });
});

it("has a sentence for every catalog event", () => {
  const missing = activityCatalog
    .map((entry) => entry.name)
    .filter((name) => activitySentence(name, {}) === undefined);
  expect(missing).toEqual([]);
});

it("names the subject the sentence is about, not always the last one", () => {
  const subject = (event: string, types: readonly ("server" | "node" | "user" | "role")[]) =>
    mainSubject(
      makeActivityEvent({ event, subjects: types.map((type) => ({ type, id: type, name: type })) }),
    )?.type;
  expect(subject("admin:server.create", ["server", "node"])).toBe("server");
  expect(subject("admin:user.role-assign", ["user", "role"])).toBe("user");
});
