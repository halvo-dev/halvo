// SPEC-0013 D13, D14, D18 (TASK-0125): every notification and system banner
// kind renders its catalog text with its params in both languages.
import { afterEach, describe, expect, it } from "vitest";
import { activateLocale, i18n } from "@/lib/i18n";
import {
  notificationMessages,
  notificationText,
  systemBannerMessages,
  systemBannerText,
} from "@/lib/notification-messages";

afterEach(() => activateLocale("en"));

describe("notification texts", () => {
  it("fill the params and never show a placeholder", () => {
    for (const locale of ["en", "de"] as const) {
      activateLocale(locale);
      for (const kind of Object.keys(notificationMessages)) {
        const text = notificationText(i18n, kind, {
          server_name: "Lobby",
          node_name: "node-1",
          version: "1.4.0",
          outcome: "succeeded",
        });
        expect(text, `${locale} ${kind}`).not.toMatch(/[{}]/);
        expect(text.length).toBeGreaterThan(0);
      }
    }
  });

  it("select the restore outcome", () => {
    expect(
      notificationText(i18n, "restore_finished", { server_name: "Lobby", outcome: "failed" }),
    ).toBe("Restoring a backup of Lobby failed.");
    expect(
      notificationText(i18n, "restore_finished", { server_name: "Lobby", outcome: "succeeded" }),
    ).toBe("A backup of Lobby was restored.");
    activateLocale("de");
    expect(notificationText(i18n, "backup_failed", { server_name: "Lobby" })).toBe(
      "Ein Backup von Lobby ist fehlgeschlagen.",
    );
  });

  it("name the node and its runtime advisories (SPEC-0012 D54)", () => {
    const params = { node_name: "node-1", advisories: "CVE-2025-31133, CVE-2025-52565" };
    expect(notificationText(i18n, "node_runtime_vulnerable", params)).toBe(
      "The container runtime on node-1 has a known vulnerability (CVE-2025-31133, CVE-2025-52565). Update Docker, runc or the kernel on the node.",
    );
    activateLocale("de");
    expect(notificationText(i18n, "node_runtime_vulnerable", params)).toBe(
      "Die Container-Laufzeit auf node-1 hat eine bekannte Sicherheitslücke (CVE-2025-31133, CVE-2025-52565). Aktualisieren Sie Docker, runc oder den Kernel auf dem Knoten.",
    );
  });

  it("show the raw kind of a newer panel", () => {
    expect(notificationText(i18n, "server_exploded", {})).toBe("server_exploded");
  });
});

describe("system banner texts", () => {
  it("name one node, or count the aggregated ones", () => {
    expect(systemBannerText(i18n, "node_guard_failed", { node_name: "node-1" })).toBe(
      "The network guard failed on node-1. Its macvlan servers were stopped.",
    );
    expect(systemBannerText(i18n, "node_guard_failed", { node_count: "17" })).toBe(
      "The network guard failed on 17 nodes. Their macvlan servers were stopped.",
    );
  });

  it("name one vulnerable node, or count several (SPEC-0012 D54)", () => {
    expect(systemBannerText(i18n, "node_runtime_vulnerable", { node_name: "node-1" })).toBe(
      "The container runtime on node-1 has a known vulnerability. Update the node's host packages.",
    );
    activateLocale("de");
    expect(systemBannerText(i18n, "node_runtime_vulnerable", { node_count: "3" })).toBe(
      "Die Container-Laufzeit auf 3 Knoten hat eine bekannte Sicherheitslücke. Aktualisieren Sie die Pakete der Knoten.",
    );
  });

  it("cover every kind in both languages", () => {
    for (const locale of ["en", "de"] as const) {
      activateLocale(locale);
      for (const kind of Object.keys(systemBannerMessages)) {
        expect(systemBannerText(i18n, kind, { node_name: "node-1" })).not.toMatch(/[{}]/);
      }
    }
    activateLocale("de");
    expect(systemBannerText(i18n, "mail_delivery_paused", {})).toBe(
      "Der Mailversand ist nach wiederholten Fehlern pausiert. Prüfen Sie die Mail-Einstellungen.",
    );
  });
});
