import { describe, expect, it } from "vitest";
import { parseTab } from "@/features/admin/admin-tabs";
import { validateLogSearch } from "@/features/admin-logs/logs-page";
import { ADMIN_SERVER_TABS } from "@/features/eggs/admin-server-page";
import { EGG_EDITOR_TABS } from "@/features/eggs/egg-editor";
import { NODE_TABS } from "@/features/nodes/node-page";
import { validateNodesSearch } from "@/features/nodes/nodes-page";
import { validateDeliverySearch } from "@/features/webhooks/delivery-log";
import {
  ENTRY_EGG_TABS,
  ENTRY_NODE_TABS,
  ENTRY_SERVER_TABS,
  parseDeliverySearch,
  parseEntryTab,
  parseLogSearch,
  parseNodesSearch,
} from "./-entry-search";

// Task: TASK-0437 AC-01
// Task: TASK-0437 AC-04
describe("UI-free critical route validators preserve feature search behaviour", () => {
  it("keeps every feature tab and drops unknown tab values", () => {
    for (const [entry, feature] of [
      [ENTRY_EGG_TABS, EGG_EDITOR_TABS],
      [ENTRY_NODE_TABS, NODE_TABS],
      [ENTRY_SERVER_TABS, ADMIN_SERVER_TABS],
    ] as const) {
      expect(entry).toEqual(feature);
      for (const value of [...feature, "", "unknown", null, undefined, 1, []]) {
        expect(parseEntryTab(entry, value)).toEqual(parseTab(feature, value));
      }
    }
  });
  it("keeps node tag trimming, deduplication and the 16-tag limit", () => {
    for (const tags of [
      undefined,
      null,
      5,
      [],
      "",
      "  , , ",
      " eu, eu,us ,",
      Array.from({ length: 20 }, (_, n) => `tag-${n}`).join(","),
    ]) {
      expect(parseNodesSearch({ tags })).toEqual(validateNodesSearch({ tags }));
    }
  });

  it("keeps log date, level, errors and text validation", () => {
    for (const day of [undefined, "", "2026-12-05", "2026-99-99", "05/12/2026", 5]) {
      for (const level of [undefined, "debug", "info", "warn", "error", "all", "fatal", 2]) {
        for (const errors of [undefined, true, false, "true", "false", 1]) {
          for (const q of [undefined, "", "text", 1]) {
            const search = { day, level, errors, q };
            expect(parseLogSearch(search)).toEqual(validateLogSearch(search));
          }
        }
      }
    }
  });

  it("keeps only the known delivery filters", () => {
    for (const deliveries of [
      undefined,
      null,
      "",
      "all",
      "failed",
      "open",
      "sent",
      "pending",
      3,
      [],
    ]) {
      expect(parseDeliverySearch({ deliveries })).toEqual(validateDeliverySearch({ deliveries }));
    }
  });
});
