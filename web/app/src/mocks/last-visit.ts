// MOCK BUILDS ONLY. TASK-0455 (SPEC-0015 D37): the visit marker
// (`markDashboardSeen`) and the activity summary (`getActivitySummary`) of the
// mock panel. The `visit*` scenarios seed a previous visit and the events
// since then; every other scenario is a first visit (no line), so the pages
// other tasks screenshot keep their header.
import type { Schemas } from "@/lib/api";
import { json, onGet, onPost, problem } from "@/mocks/http";

type SummaryEvent = Schemas["ActivitySummaryEvent"];

export const VISIT_SCENARIOS = [
  "visit",
  "visit-quiet",
  "visit-busy",
  "visit-subuser",
  "visit-error",
] as const;
export type VisitScenario = (typeof VISIT_SCENARIOS)[number];

export function isVisitScenario(scenario: string): scenario is VisitScenario {
  return (VISIT_SCENARIOS as readonly string[]).includes(scenario);
}

const LOBBY = "srv_01jd0000000000000000000001";
const SURVIVAL = "srv_01jd0000000000000000000002";
const CREATIVE = "srv_01jd0000000000000000000003";
const SURVIVAL_NAME = "Survival-Weltenbummler-Hauptserver-mit-sehr-langem-Namen";

function hoursAgo(hours: number): string {
  return new Date(Date.now() - hours * 3_600_000).toISOString();
}

function event(
  name: string,
  servers: readonly (readonly [string, string, number])[],
): SummaryEvent {
  return {
    event: name,
    count: servers.reduce((sum, [, , count]) => sum + count, 0),
    servers: servers.map(([server_id, serverName, count]) => ({
      server_id,
      name: serverName,
      count,
    })),
  };
}

/** The previous visit's end per scenario: 10 h ago, 3 days ago for `visit-busy`. */
export function previousVisit(scenario: VisitScenario): string {
  switch (scenario) {
    case "visit-busy":
      return hoursAgo(74);
    case "visit-subuser":
      return hoursAgo(40);
    default:
      return hoursAgo(10);
  }
}

/** Ordered like the panel: count descending, then event name. */
function sorted(events: SummaryEvent[]): SummaryEvent[] {
  return events.sort((a, b) => b.count - a.count || a.event.localeCompare(b.event));
}

function summaryEvents(scenario: VisitScenario): SummaryEvent[] {
  switch (scenario) {
    case "visit":
      return sorted([
        event("server:file.write", [[LOBBY, "Lobby", 7]]),
        event("server:backup.complete", [
          [LOBBY, "Lobby", 1],
          [CREATIVE, "Creative", 1],
        ]),
        event("server:crashed", [[LOBBY, "Lobby", 1]]),
        event("server:subuser.create", [[CREATIVE, "Creative", 1]]),
      ]);
    case "visit-busy":
      return sorted([
        event("server:backup.complete", [
          [LOBBY, "Lobby", 3],
          [CREATIVE, "Creative", 2],
          [SURVIVAL, SURVIVAL_NAME, 1],
        ]),
        event("server:crashed", [
          [LOBBY, "Lobby", 2],
          [SURVIVAL, SURVIVAL_NAME, 1],
        ]),
        event("server:power.restart", [
          [CREATIVE, "Creative", 3],
          [LOBBY, "Lobby", 1],
        ]),
        event("server:backup.fail", [[CREATIVE, "Creative", 1]]),
        event("server:subuser.create", [
          [CREATIVE, "Creative", 1],
          [LOBBY, "Lobby", 1],
        ]),
        event("server:subuser.delete", [[LOBBY, "Lobby", 1]]),
        event("server:console.command", [[LOBBY, "Lobby", 41]]),
      ]);
    case "visit-subuser":
      return sorted([
        event("server:power.restart", [[LOBBY, "Lobby", 2]]),
        event("server:backup.complete", [[LOBBY, "Lobby", 1]]),
      ]);
    case "visit-quiet":
      // Only events the line does not show.
      return [event("server:file.write", [[LOBBY, "Lobby", 3]])];
    case "visit-error":
      return [];
  }
}

export function createLastVisitHandlers(context: {
  scenario: () => string;
  signedIn: () => boolean;
}) {
  // The visit marker of this page load: the first mark stores "now".
  let seenAt: string | undefined;
  return [
    onPost("/api/client/account/dashboard-seen", () => {
      if (!context.signedIn()) return problem("unauthorized");
      const scenario = context.scenario();
      const last = isVisitScenario(scenario) ? previousVisit(scenario) : null;
      seenAt ??= new Date().toISOString();
      return json({ last_visit_at: last, dashboard_seen_at: seenAt });
    }),
    onGet("/api/client/activity/summary", ({ request }) => {
      if (!context.signedIn()) return problem("unauthorized");
      const scenario = context.scenario();
      const since = new URL(request.url).searchParams.get("since");
      if (since === null || Number.isNaN(Date.parse(since)) || Date.parse(since) > Date.now()) {
        return problem("validation_failed");
      }
      if (scenario === "visit-error") return problem("internal");
      return json({
        since,
        until: new Date().toISOString(),
        events: isVisitScenario(scenario) ? summaryEvents(scenario) : [],
        truncated: false,
      });
    }),
  ];
}
