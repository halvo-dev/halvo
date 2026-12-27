// Task: TASK-0588 AC-02
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  DRAFT_MAX_AGE_DAYS,
  isLikelySecret,
  loadDraft,
  loadDrafts,
  MAX_DRAFT_LENGTH,
  MAX_DRAFTS,
  removeDrafts,
  storeDraft,
} from "@/features/files/file-drafts";
import { clearFileDrafts, DRAFT_KEY_PREFIX } from "@/features/files/upload-session";

const NOW = Date.parse("2026-12-27T10:00:00Z");
const DAY = 24 * 60 * 60 * 1000;

describe("drafts of new files (TASK-0588 AC-02)", () => {
  beforeEach(() => window.localStorage.clear());

  // Task: TASK-0588 AC-02
  it("keeps one text per account, server and file, newest first", () => {
    expect(storeDraft("usr_a", "srv_1", "a.yml", "one", NOW)).toBe("stored");
    expect(storeDraft("usr_a", "srv_1", "b.yml", "two", NOW + 1)).toBe("stored");
    expect(storeDraft("usr_a", "srv_1", "a.yml", "three", NOW + 2)).toBe("stored");
    expect(loadDrafts("usr_a", "srv_1", NOW + 2).map((draft) => draft.text)).toEqual([
      "three",
      "two",
    ]);
    expect(loadDrafts("usr_a", "srv_2", NOW + 2)).toEqual([]);
    expect(loadDrafts("usr_b", "srv_1", NOW + 2)).toEqual([]);
  });

  // Task: TASK-0588 AC-02
  it("is bounded in number, size and age", () => {
    for (let index = 0; index <= MAX_DRAFTS; index += 1) {
      storeDraft("usr_a", "srv_1", `f${index}.yml`, "x", NOW + index);
    }
    expect(loadDrafts("usr_a", "srv_1", NOW + 10)).toHaveLength(MAX_DRAFTS);
    expect(loadDraft("usr_a", "srv_1", "f0.yml", NOW + 10)).toBeUndefined();
    // Too large: the older copy goes too instead of misleading.
    expect(storeDraft("usr_a", "srv_1", "f1.yml", "x".repeat(MAX_DRAFT_LENGTH + 1), NOW)).toBe(
      "too_large",
    );
    expect(loadDraft("usr_a", "srv_1", "f1.yml", NOW + 10)).toBeUndefined();
    // Reading after the last day also removes them from the browser.
    expect(loadDrafts("usr_a", "srv_1", NOW + (DRAFT_MAX_AGE_DAYS + 1) * DAY)).toEqual([]);
    expect(window.localStorage.getItem(`${DRAFT_KEY_PREFIX}usr_a`)).toBeNull();
  });

  // Task: TASK-0588 AC-02
  it("never keeps a file whose name suggests a secret", () => {
    for (const path of [
      ".env",
      "bot/.env.local",
      "forwarding.secret",
      "ssl/server.key",
      "cert.pem",
      ".ssh/id_ed25519",
      "db-password.txt",
      "secrets/discord.yml",
      "api_key.txt",
      "Credentials.json",
    ]) {
      expect(isLikelySecret(path), path).toBe(true);
      expect(storeDraft("usr_a", "srv_1", path, "hunter2", NOW)).toBe("secret");
    }
    expect(window.localStorage.length).toBe(0);
    for (const path of ["server.properties", "plugins/keys.yml", "monkey.txt", "environment.yml"]) {
      expect(isLikelySecret(path), path).toBe(false);
    }
  });

  // Task: TASK-0588 AC-02
  it("removes a file, a folder, an emptied text and everything on sign-out", () => {
    storeDraft("usr_a", "srv_1", "dir/a.yml", "a", NOW);
    storeDraft("usr_a", "srv_1", "dir2/b.yml", "b", NOW);
    storeDraft("usr_a", "srv_2", "dir/a.yml", "other server", NOW);
    removeDrafts("usr_a", "srv_1", "dir", NOW);
    expect(loadDrafts("usr_a", "srv_1", NOW).map((draft) => draft.path)).toEqual(["dir2/b.yml"]);
    expect(loadDrafts("usr_a", "srv_2", NOW)).toHaveLength(1);
    storeDraft("usr_a", "srv_1", "dir2/b.yml", "", NOW);
    expect(loadDrafts("usr_a", "srv_1", NOW)).toEqual([]);
    storeDraft("usr_b", "srv_1", "c.yml", "c", NOW);
    window.localStorage.setItem("halvo.theme", "dark");
    clearFileDrafts();
    expect(Object.keys(window.localStorage)).toEqual(["halvo.theme"]);
  });

  it("reads malformed storage as empty and says when nothing could be kept", () => {
    window.localStorage.setItem(`${DRAFT_KEY_PREFIX}usr_a`, "{not json");
    expect(loadDrafts("usr_a", "srv_1", NOW)).toEqual([]);
    window.localStorage.setItem(
      `${DRAFT_KEY_PREFIX}usr_a`,
      JSON.stringify([null, 1, { serverId: "srv_1", path: "a", text: 5, at: NOW }]),
    );
    expect(loadDrafts("usr_a", "srv_1", NOW)).toEqual([]);
    const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("full", "QuotaExceededError");
    });
    expect(storeDraft("usr_a", "srv_1", "a.yml", "a", NOW)).toBe("unavailable");
    full.mockRestore();
  });
});
