// TASK-0434: the incident callout (one answer when a node does not respond),
// its recovery line, and the quiet "retrying" line of a failed load.
import { I18nProvider } from "@lingui/react";
import { act, render, renderHook, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { beforeAll, describe, expect, it, vi } from "vitest";
import {
  formatOutage,
  INCIDENT_CALM_MS,
  IncidentCallout,
  type IncidentNode,
  outageMs,
  outageParts,
  RecoveryLine,
  silenceConfirmed,
  storedRecoveries,
  useConfirmedSilence,
  useRecoveries,
} from "@/components/incident-callout";
import { RetryingNote } from "@/components/load-error";
import { activateLocale, i18n } from "@/lib/i18n";

function wrap(children: ReactNode) {
  return <I18nProvider i18n={i18n}>{children}</I18nProvider>;
}

const MINUTE = 60_000;
const ago = (minutes: number) => new Date(Date.now() - minutes * MINUTE).toISOString();

beforeAll(async () => {
  await activateLocale("en");
});

describe("outage length", () => {
  it("picks minutes, hours or days and is at least one minute", () => {
    expect(outageParts(10_000)).toEqual({ value: 1, unit: "minute" });
    expect(outageParts(14 * MINUTE)).toEqual({ value: 14, unit: "minute" });
    expect(outageParts(119 * MINUTE)).toEqual({ value: 119, unit: "minute" });
    expect(outageParts(3 * 60 * MINUTE)).toEqual({ value: 3, unit: "hour" });
    expect(outageParts(3 * 24 * 60 * MINUTE)).toEqual({ value: 3, unit: "day" });
    expect(formatOutage(14 * MINUTE, "de-DE")).toBe("14 Min.");
    expect(outageMs("2026-12-05T10:00:00Z", "2026-12-05T10:14:00Z")).toBe(14 * MINUTE);
    expect(outageMs(null, "2026-12-05T10:14:00Z")).toBe(0);
    expect(outageMs("2026-12-05T10:14:00Z", "2026-12-05T10:00:00Z")).toBe(0);
  });
});

describe("IncidentCallout", () => {
  // Task: TASK-0434 AC-01
  it("names the node, since when (absolute in the time's title) and the action", () => {
    const since = ago(14);
    render(
      wrap(
        <IncidentCallout
          scope="server"
          nodes={[{ id: "node_1", name: "hel-01", since }]}
          openNode={<a href="/admin/nodes/node_1">Open node</a>}
          steps={<p>systemctl status halvod</p>}
        />,
      ),
    );
    const callout = document.querySelector("[data-incident=node]") as HTMLElement;
    expect(callout).toHaveTextContent("Node hel-01 has not responded for 14 minutes");
    const time = callout.querySelector("time");
    expect(time).toHaveAttribute("datetime", since);
    expect(time?.getAttribute("title")).not.toBe("");
    expect(
      within(callout).getByText(/this server cannot be started, stopped or reached\.$/),
    ).toBeVisible();
    expect(within(callout).getByRole("link", { name: "Open node" })).toBeVisible();
    // The steps sit behind a closed disclosure.
    const details = callout.querySelector("details");
    expect(details).not.toHaveAttribute("open");
    expect(within(callout).getByText("How to fix this")).toBeVisible();
    // A static notice: no live region.
    expect(callout).not.toHaveAttribute("role");
  });

  // Task: TASK-0434 AC-01
  it("asks a server owner to tell the operator and shows no node link or steps", () => {
    render(
      wrap(
        <IncidentCallout
          scope="server"
          nodes={[{ id: "node_1", name: undefined, since: ago(3) }]}
        />,
      ),
    );
    const callout = document.querySelector("[data-incident=node]") as HTMLElement;
    expect(callout).toHaveTextContent("The node of this server has not responded for 3 minutes");
    expect(callout).toHaveTextContent("Please let the operator of this panel know.");
    expect(within(callout).queryByRole("link")).toBeNull();
    expect(callout.querySelector("details")).toBeNull();
  });

  // Task: TASK-0434 AC-01
  it("lists the affected servers as state marks with a count of the rest", () => {
    const servers = ["Lobby", "Survival", "Creative", "Skyblock", "Hub"].map((name, index) => ({
      id: `srv_${index}`,
      name,
      state: "offline" as const,
      stateLabel: "State unknown",
    }));
    render(
      wrap(
        <IncidentCallout
          scope="dashboard"
          nodes={[{ id: "node_1", name: "hel-01", since: ago(14) }]}
          affected={{ servers, total: 6, atLeast: false, hidden: false }}
        />,
      ),
    );
    const list = screen.getByRole("list", { name: "Affected servers" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(4);
    expect(list.querySelectorAll("[data-slot=state-mark]")).toHaveLength(4);
    expect(screen.getByText("6 servers affected:")).toBeVisible();
    expect(screen.getByText("and 2 more")).toBeVisible();
  });

  // Task: TASK-0434 AC-03
  it("collapses several nodes into one callout with a count", () => {
    render(
      wrap(
        <IncidentCallout
          scope="dashboard"
          nodes={[
            { id: "node_1", name: "hel-01", since: ago(14) },
            { id: "node_2", name: "fsn-02", since: ago(180) },
          ]}
          affected={{ servers: [], total: 0, atLeast: false, hidden: false }}
        />,
      ),
    );
    expect(document.querySelectorAll("[data-slot=callout]")).toHaveLength(1);
    const callout = document.querySelector("[data-incident=several]") as HTMLElement;
    expect(within(callout).getByText("2 nodes are not responding")).toBeVisible();
    const nodes = within(callout).getByRole("list", { name: "Nodes that are not responding" });
    expect(nodes).toHaveTextContent("hel-01 for 14 minutes");
    expect(nodes).toHaveTextContent("fsn-02 for 3 hours");
    expect(within(callout).getByText("No server runs on these nodes.")).toBeVisible();
  });

  // Task: TASK-0434 AC-01
  it("never turns servers it cannot see into a zero, and marks a lower bound", () => {
    const one = [{ id: "node_1", name: "hel-01", since: ago(14) }];
    const { rerender } = render(
      wrap(
        <IncidentCallout
          scope="dashboard"
          nodes={one}
          affected={{ servers: [], total: 0, atLeast: true, hidden: true }}
        />,
      ),
    );
    expect(screen.getByText("The affected servers are not visible to you.")).toBeVisible();
    expect(screen.queryByText("No server runs on it.")).toBeNull();
    rerender(
      wrap(
        <IncidentCallout
          scope="dashboard"
          nodes={one}
          affected={{
            servers: [{ id: "s", name: "Lobby", state: "offline", stateLabel: "Offline" }],
            total: 300,
            atLeast: true,
            hidden: false,
          }}
        />,
      ),
    );
    expect(screen.getByText("At least 300 servers affected:")).toBeVisible();
  });

  it("renders nothing without a silent node", () => {
    const { container } = render(wrap(<IncidentCallout scope="dashboard" nodes={[]} />));
    expect(container).toBeEmptyDOMElement();
  });

  // Task: TASK-0434 AC-01
  it("says the German title with the dative after seit", async () => {
    await activateLocale("de");
    try {
      render(
        wrap(
          <IncidentCallout
            scope="server"
            nodes={[{ id: "node_1", name: "hel-01", since: ago(3 * 24 * 60) }]}
          />,
        ),
      );
      expect(document.querySelector("[data-incident=node]")).toHaveTextContent(
        "Knoten hel-01 antwortet seit 3 Tagen nicht",
      );
    } finally {
      await activateLocale("en");
    }
  });
});

describe("recovery (AC-02)", () => {
  // Task: TASK-0434 AC-02
  // Task: TASK-0455 AC-02b
  it("turns a finished stored outage into a recovery, never a return the panel did not record", () => {
    const down: IncidentNode[] = [{ id: "node_1", name: "hel-01", since: "2026-12-05T10:00:00Z" }];
    const window = {
      id: "node_1",
      name: "hel-01",
      startedAt: "2026-12-05T10:00:00Z",
      endedAt: "2026-12-05T10:14:00Z",
    };
    const at = Date.parse("2026-12-05T10:20:00Z");
    const { result, rerender } = renderHook(
      ({
        silent,
        stored,
      }: {
        silent: IncidentNode[];
        stored: ReturnType<typeof storedRecoveries>;
      }) => useRecoveries(silent, stored),
      { initialProps: { silent: down, stored: storedRecoveries([window], at) } },
    );
    // Silent again: the incident wins over the stored window.
    expect(result.current.recoveries).toHaveLength(0);
    // Review B1: back after a panel restart, no window stored: no line.
    rerender({
      silent: [],
      stored: storedRecoveries([{ ...window, startedAt: null, endedAt: null }], at),
    });
    expect(result.current.recoveries).toHaveLength(0);
    rerender({ silent: [], stored: storedRecoveries([window], at) });
    expect(result.current.recoveries).toEqual([
      { node: down[0], downMs: 14 * MINUTE, endedAt: "2026-12-05T10:14:00Z" },
    ]);
    act(() => result.current.dismiss());
    expect(result.current.recoveries).toHaveLength(0);
  });

  // Task: TASK-0434 AC-02
  it("is one announced line until dismissed, without motion under reduced motion", async () => {
    const user = userEvent.setup();
    let dismissed = false;
    render(
      wrap(
        <RecoveryLine
          recoveries={[
            { node: { id: "node_1", name: "hel-01", since: ago(14) }, downMs: 14 * MINUTE },
          ]}
          onDismiss={() => {
            dismissed = true;
          }}
        />,
      ),
    );
    const line = screen.getByRole("status");
    expect(line).toHaveTextContent("hel-01 is reachable again (14 min outage)");
    expect(line.className).toContain("motion-reduce:transition-none");
    await user.click(within(line).getByRole("button", { name: "Dismiss" }));
    expect(dismissed).toBe(true);
  });
});

describe("RetryingNote (AC-05)", () => {
  // Task: TASK-0434 AC-05
  it("says it retries from the first failure, quietly, as a status", () => {
    const { rerender } = render(wrap(<RetryingNote failureCount={0} />));
    expect(screen.queryByRole("status")).toBeNull();
    rerender(wrap(<RetryingNote failureCount={1} />));
    expect(screen.getByRole("status")).toHaveTextContent("Retrying the connection…");
    expect(screen.getByRole("status").className).toContain("text-muted-foreground");
  });
});

describe("Nachtwache (TASK-0455)", () => {
  // Task: TASK-0455 AC-01
  it("draws the silent node's terrain, the last contact and the open outage line", () => {
    const since = ago(14);
    render(
      wrap(
        <IncidentCallout
          scope="dashboard"
          nodes={[{ id: "node_1", name: "hel-01", since }]}
          affected={{ servers: [], total: 2, atLeast: false, hidden: false }}
        />,
      ),
    );
    const callout = document.querySelector("[data-incident=node]") as HTMLElement;
    const relief = callout.querySelector("[data-incident-relief]") as HTMLElement;
    expect(relief).toHaveAttribute("aria-hidden", "true");
    // The dashed coast plus seven dotted ghost rings, no summit.
    expect(relief.querySelectorAll("[data-ring=ghost]")).toHaveLength(7);
    expect(relief.querySelector("path")).toBeNull();
    // No live region: the minutes count on without being announced.
    expect(callout.closest("[role=status],[role=alert],[aria-live]")).toBeNull();
    expect(callout).toHaveTextContent(/Last contact at \d\d:\d\d( [AP]M)?\./);
    expect(callout).toHaveTextContent(
      "The servers on it are probably still running; the panel cannot reach them.",
    );
    const line = callout.querySelector("[data-outage-line]") as HTMLElement;
    expect(line).toHaveAttribute("data-outage-line", "open");
    expect(line).toHaveAttribute("aria-hidden", "true");
    expect(line).toHaveTextContent("now");
  });

  // Task: TASK-0455 AC-01
  it("counts a silence of more than a day in days, without the line", () => {
    render(
      wrap(
        <IncidentCallout
          scope="dashboard"
          nodes={[{ id: "node_1", name: "hel-01", since: ago(3 * 24 * 60) }]}
        />,
      ),
    );
    const callout = document.querySelector("[data-incident=node]") as HTMLElement;
    expect(callout).toHaveTextContent("Node hel-01 has not responded for 3 days");
    expect(callout).toHaveTextContent("Last contact on");
    expect(callout.querySelector("[data-outage-line]")).toBeNull();
  });

  // Task: TASK-0455 AC-01
  it("draws up to three reliefs for several nodes, then a count", () => {
    const nodes = ["a", "b", "c", "d", "e"].map((id) => ({ id, name: id, since: ago(20) }));
    render(wrap(<IncidentCallout scope="dashboard" nodes={nodes} />));
    const relief = document.querySelector("[data-incident-relief]") as HTMLElement;
    expect(relief.querySelectorAll("svg")).toHaveLength(3);
    expect(relief).toHaveTextContent("+2");
  });

  // Task: TASK-0455 AC-02b
  it("shows the calm note, not the alarm, for a silence the page has not confirmed", () => {
    const node = { id: "node_1", name: "hel-01", since: ago(5) };
    render(
      wrap(
        <IncidentCallout
          scope="dashboard"
          nodes={[node]}
          confirmed={new Set()}
          steps={<p>systemctl status halvod</p>}
        />,
      ),
    );
    expect(document.querySelector("[data-incident=node]")).toBeNull();
    const calm = document.querySelector("[data-incident=calm]") as HTMLElement;
    expect(calm).toHaveTextContent("Node hel-01 is not reporting right now");
    expect(calm).toHaveTextContent("The panel is waiting for its next report");
    expect(calm.className).not.toContain("danger");
    expect(within(calm).queryByText("How to fix this")).toBeNull();
    expect(calm.querySelectorAll("[data-ring=ghost]")).toHaveLength(0);
  });

  // Task: TASK-0455 AC-02b
  it("confirms a silence by this page's observation, not by the age of the last contact", () => {
    const t0 = Date.parse("2026-12-05T12:00:00Z");
    // Review B1: a panel restart after five minutes of downtime.
    const node = { id: "n", name: "n", since: "2026-12-05T11:55:00Z" };
    const first = { silent: { "n@2026-12-05T11:55:00Z": t0 } };
    expect(silenceConfirmed(node, first, t0)).toBe(false);
    expect(silenceConfirmed(node, first, t0 + INCIDENT_CALM_MS - 1)).toBe(false);
    expect(silenceConfirmed(node, first, t0 + INCIDENT_CALM_MS)).toBe(true);
    // Re-check B1a: a silence that began right after an online read is not
    // confirmed either (a panel restart can lie in between); only the open
    // stored window confirms at once.
    const fresh = { silent: { "n@2026-12-05T11:59:30Z": t0 } };
    const justSeen = { ...node, since: "2026-12-05T11:59:30Z" };
    expect(silenceConfirmed(justSeen, fresh, t0 + 1_000)).toBe(false);
    expect(silenceConfirmed({ ...justSeen, panelConfirmed: true }, fresh, t0)).toBe(true);
  });

  // Task: TASK-0455 AC-02b
  it("raises the alarm two minutes after the page first saw the silence", () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    vi.setSystemTime(Date.parse("2026-12-05T12:00:00Z"));
    const down = [{ id: "n", name: "n", since: "2026-12-05T11:55:00Z" }];
    const { result } = renderHook(() => useConfirmedSilence(down));
    expect(result.current.has("n")).toBe(false);
    act(() => {
      vi.advanceTimersByTime(INCIDENT_CALM_MS - 1_000);
    });
    expect(result.current.has("n")).toBe(false);
    act(() => {
      vi.advanceTimersByTime(1_000);
    });
    expect(result.current.has("n")).toBe(true);
  });

  // Task: TASK-0455 AC-01
  it("keeps every valid stored outage window for a day, short ones too", () => {
    const now = Date.parse("2026-12-05T12:00:00Z");
    const windows = [
      { id: "a", name: "a", startedAt: "2026-12-05T11:00:00Z", endedAt: "2026-12-05T11:14:00Z" },
      { id: "b", name: "b", startedAt: "2026-12-05T11:00:00Z", endedAt: "2026-12-05T11:01:00Z" },
      { id: "c", name: "c", startedAt: "2026-12-03T11:00:00Z", endedAt: "2026-12-03T11:30:00Z" },
      { id: "d", name: "d", startedAt: null, endedAt: null },
      { id: "e", name: "e", startedAt: "2026-12-05T11:00:00Z", endedAt: null },
      // Re-check B3: a 75-second outage the panel recorded is a confirmed one.
      { id: "f", name: "f", startedAt: "2026-12-05T11:50:00Z", endedAt: "2026-12-05T11:51:15Z" },
      // Ended before it started: not a window.
      { id: "g", name: "g", startedAt: "2026-12-05T11:10:00Z", endedAt: "2026-12-05T11:00:00Z" },
    ];
    const stored = storedRecoveries(windows, now);
    expect(stored.map((entry) => entry.node.id)).toEqual(["a", "b", "f"]);
    expect(stored[2]?.downMs).toBe(75_000);
    expect(stored[0]?.downMs).toBe(14 * MINUTE);
    expect(stored[0]?.endedAt).toBe("2026-12-05T11:14:00Z");
  });

  // Task: TASK-0455 AC-01
  it("turns a short confirmed outage into a recovery when it ends, and after a reload", () => {
    const started = ago(2);
    const node: IncidentNode = {
      id: "node_1",
      name: "hel-01",
      since: started,
      panelConfirmed: true,
    };
    const ended = new Date(Date.parse(started) + 75_000).toISOString();
    const { result, rerender } = renderHook(
      ({
        silent,
        stored,
      }: {
        silent: IncidentNode[];
        stored: ReturnType<typeof storedRecoveries>;
      }) => useRecoveries(silent, stored),
      { initialProps: { silent: [node], stored: [] as ReturnType<typeof storedRecoveries> } },
    );
    expect(result.current.recoveries).toHaveLength(0);
    const finished = storedRecoveries(
      [{ id: "node_1", name: "hel-01", startedAt: started, endedAt: ended }],
      Date.now(),
    );
    rerender({ silent: [], stored: finished });
    expect(result.current.recoveries.map((entry) => entry.downMs)).toEqual([75_000]);
    // A reload reads the same finished window.
    const reload = renderHook(() => useRecoveries([], finished));
    expect(reload.result.current.recoveries).toHaveLength(1);
  });

  // Task: TASK-0455 AC-01
  it("brings the stored outage back after a reload until it is dismissed in this browser", () => {
    const stored = storedRecoveries(
      [{ id: "node_1", name: "hel-01", startedAt: ago(34), endedAt: ago(20) }],
      Date.now(),
    );
    const first = renderHook(() => useRecoveries([], stored));
    expect(first.result.current.recoveries).toHaveLength(1);
    act(() => first.result.current.dismiss());
    expect(first.result.current.recoveries).toHaveLength(0);
    first.unmount();
    // A reload: the same stored window stays dismissed.
    const second = renderHook(() => useRecoveries([], stored));
    expect(second.result.current.recoveries).toHaveLength(0);
  });

  // Task: TASK-0455 AC-01
  it("draws the closed outage line with start, length and return in the recovery line", () => {
    render(
      wrap(
        <RecoveryLine
          recoveries={[
            {
              node: { id: "node_1", name: "hel-01", since: "2026-12-05T10:00:00Z" },
              downMs: 14 * MINUTE,
              endedAt: "2026-12-05T10:14:00Z",
            },
          ]}
          onDismiss={() => {}}
        />,
      ),
    );
    const line = screen.getByRole("status");
    expect(line).toHaveTextContent("hel-01 is reachable again (14 min outage)");
    const drawn = line.querySelector("[data-outage-line]") as HTMLElement;
    expect(drawn).toHaveAttribute("data-outage-line", "closed");
    expect(drawn).toHaveTextContent("14 min");
    expect(line.querySelector("svg[data-rings='2']")).not.toBeNull();
  });
});
