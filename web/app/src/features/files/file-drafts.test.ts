// Task: TASK-0588 AC-02
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearFileDrafts,
  DRAFT_KEY_PREFIX,
  DRAFT_MAX_AGE_DAYS,
  draftSession,
  tidyFileDrafts,
} from "@/features/files/draft-session";
import {
  isLikelySecret,
  loadDraft,
  loadDrafts,
  MAX_DRAFT_LENGTH,
  MAX_DRAFTS,
  moveDrafts,
  removeDrafts,
  storeDraft,
} from "@/features/files/file-drafts";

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
      "server.key.bak",
      "server.pem.old",
      "ssh_host_ed25519_key",
      "AuthKey.p8",
      "encryption_key",
      "encryptionKey.txt",
      "privkey.txt",
      "secring.gpg",
      "server.keytab",
      ".my.cnf",
      ".pypirc",
      ".aws/config",
      ".ssh/config",
      "auth.json",
      "auth.json.bak",
      ".vault_pass",
      "client.ovpn",
      "passphrase.txt",
      "pwd.txt",
      "rcon.pwd",
      "jwt.txt",
      "prod.env.local",
    ]) {
      expect(isLikelySecret(path), path).toBe(true);
      expect(storeDraft("usr_a", "srv_1", path, "hunter2", NOW)).toBe("secret");
    }
    expect(window.localStorage.length).toBe(0);
    for (const path of [
      "server.properties",
      "plugins/keys.yml",
      "plugins/key-bindings.yml",
      "monkey.txt",
      "environment.yml",
      "bypass.yml",
      "compass.json",
      "author.json",
      "config.yml.bak",
    ]) {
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
    const before = draftSession();
    clearFileDrafts();
    expect(
      Object.keys(window.localStorage).filter((key) => key.startsWith(DRAFT_KEY_PREFIX)),
    ).toEqual([]);
    expect(window.localStorage.getItem("halvo.theme")).toBe("dark");
    // Every open editor, in any tab, can tell that the drafts were closed.
    expect(draftSession()).not.toBe(before);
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

  // Task: TASK-0588 AC-02
  it("removes expired drafts and those of other accounts without a files page", () => {
    storeDraft("usr_a", "srv_1", "old.yml", "old", NOW - (DRAFT_MAX_AGE_DAYS + 1) * DAY);
    storeDraft("usr_b", "srv_1", "b.yml", "b", NOW);
    window.localStorage.setItem("halvo.theme", "dark");
    tidyFileDrafts("usr_a", NOW);
    expect(Object.keys(window.localStorage)).toEqual(["halvo.theme"]);
    storeDraft("usr_a", "srv_1", "old.yml", "old", NOW - 6 * DAY);
    storeDraft("usr_a", "srv_1", "new.yml", "new", NOW);
    tidyFileDrafts("usr_a", NOW + 2 * DAY);
    expect(window.localStorage.getItem(`${DRAFT_KEY_PREFIX}usr_a`)).not.toContain("old.yml");
    expect(loadDrafts("usr_a", "srv_1", NOW + 2 * DAY).map((draft) => draft.path)).toEqual([
      "new.yml",
    ]);
  });

  // Task: TASK-0588 AC-02
  it("gives up the oldest other drafts when the storage is full, never keeps an outdated copy", () => {
    storeDraft("usr_a", "srv_1", "oldest.yml", "o".repeat(100), NOW);
    storeDraft("usr_a", "srv_1", "other.yml", "o".repeat(100), NOW + 1);
    storeDraft("usr_a", "srv_1", "a.yml", "before", NOW + 2);
    const real = Storage.prototype.setItem;
    let room = 420;
    const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (
      this: Storage,
      key: string,
      value: string,
    ) {
      if (value.length > room) throw new DOMException("full", "QuotaExceededError");
      real.call(this, key, value);
    });
    const paths = () => loadDrafts("usr_a", "srv_1", NOW + 5).map((draft) => draft.path);
    expect(storeDraft("usr_a", "srv_1", "a.yml", "x".repeat(150), NOW + 3)).toBe("stored");
    expect(paths()).toEqual(["a.yml", "other.yml"]);
    // Not even alone: the outdated copy of this file goes, the other file's stays.
    room = 200;
    expect(storeDraft("usr_a", "srv_1", "a.yml", "x".repeat(400), NOW + 4)).toBe("unavailable");
    expect(paths()).toEqual(["other.yml"]);
    full.mockRestore();
  });

  // Task: TASK-0588 AC-02
  it("follows a renamed file or folder, but not to a name that suggests a secret", () => {
    const paths = () => loadDrafts("usr_a", "srv_1", NOW).map((draft) => draft.path);
    storeDraft("usr_a", "srv_1", "dir/a.yml", "a", NOW);
    storeDraft("usr_a", "srv_1", "dir2/b.yml", "b", NOW - 1);
    storeDraft("usr_a", "srv_2", "dir/a.yml", "other server", NOW);
    moveDrafts("usr_a", "srv_1", "dir", "moved/dir", NOW);
    expect(paths()).toEqual(["moved/dir/a.yml", "dir2/b.yml"]);
    expect(loadDraft("usr_a", "srv_1", "moved/dir/a.yml", NOW)?.text).toBe("a");
    expect(loadDraft("usr_a", "srv_2", "dir/a.yml", NOW)?.text).toBe("other server");
    // An older draft of a file that was there before gives way.
    moveDrafts("usr_a", "srv_1", "moved/dir/a.yml", "dir2/b.yml", NOW);
    expect(paths()).toEqual(["dir2/b.yml"]);
    expect(loadDraft("usr_a", "srv_1", "dir2/b.yml", NOW)?.text).toBe("a");
    moveDrafts("usr_a", "srv_1", "dir2/b.yml", "dir2/server.key", NOW);
    expect(paths()).toEqual([]);
  });
});
