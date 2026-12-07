import { afterEach, describe, expect, it, vi } from "vitest";
import { daemonFormAction, postTokenForm, saveTextFile } from "@/lib/download";

afterEach(() => vi.restoreAllMocks());

describe("daemonFormAction (audit WEB-13)", () => {
  it("accepts an http(s) URL without credentials, query or fragment", () => {
    expect(daemonFormAction("https://node.example:8443/api/backups/x/download")).toBe(
      "https://node.example:8443/api/backups/x/download",
    );
    expect(daemonFormAction("http://127.0.0.1:8080/a")).toBe("http://127.0.0.1:8080/a");
  });

  it.each([
    "javascript:alert(1)",
    "ftp://node.example/a",
    "https://user:pw@node.example/a",
    "https://node.example/a?token=x",
    "https://node.example/a#frag",
    "not a url",
  ])("rejects %s", (url) => {
    expect(daemonFormAction(url)).toBeUndefined();
  });

  it("enforces a path pattern when one is given", () => {
    const path = /^\/api\/servers\/srv_[0-9a-z]{26}\/fs$/;
    const base = `https://node.example/api/servers/srv_${"a".repeat(26)}/fs`;
    expect(daemonFormAction(base, path)).toBe(base);
    expect(daemonFormAction("https://node.example/api/other", path)).toBeUndefined();
  });
});

describe("postTokenForm", () => {
  it("posts the token and fields, then clears the token and removes the form", () => {
    let seen: Record<string, string> = {};
    let formEl: HTMLFormElement | undefined;
    vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (
      this: HTMLFormElement,
    ) {
      formEl = this;
      seen = Object.fromEntries(new FormData(this) as unknown as Iterable<[string, string]>);
      expect(this.method).toBe("post");
      expect(this.action).toBe("https://node.example/download");
    });
    postTokenForm("https://node.example/download", "secret", [["path", "/a.txt"]]);
    expect(seen).toEqual({ token: "secret", path: "/a.txt" });
    expect(formEl?.isConnected).toBe(false);
    expect(formEl?.querySelector<HTMLInputElement>("input[name=token]")?.value).toBe("");
  });

  it("clears the token even when submitting throws", () => {
    vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(() => {
      throw new Error("blocked");
    });
    expect(() => postTokenForm("https://node.example/download", "secret")).toThrow("blocked");
    expect(document.querySelector("form")).toBeNull();
  });
});

describe("saveTextFile", () => {
  it("clicks a hidden download link for a blob and revokes its URL", async () => {
    const created: Blob[] = [];
    const revoke = vi.fn();
    vi.stubGlobal(
      "URL",
      Object.assign(URL, {
        createObjectURL: (blob: Blob) => {
          created.push(blob);
          return "blob:test";
        },
        revokeObjectURL: revoke,
      }),
    );
    let clicked: HTMLAnchorElement | undefined;
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      clicked = this;
    });
    saveTextFile("install.log", "line\n", "text/plain;charset=utf-8");
    expect(clicked?.download).toBe("install.log");
    expect(clicked?.getAttribute("href")).toBe("blob:test");
    expect(clicked?.isConnected).toBe(false);
    expect(await created[0]?.text()).toBe("line\n");
    expect(created[0]?.type).toBe("text/plain;charset=utf-8");
    await vi.waitFor(() => expect(revoke).toHaveBeenCalledWith("blob:test"));
    vi.unstubAllGlobals();
  });
});
