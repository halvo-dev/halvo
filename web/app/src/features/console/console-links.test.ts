// TASK-0586 (AC-03): web addresses in the console output become links, and
// only http(s) ones; they open without an opener or a referrer.
import type { ILink, Terminal } from "@xterm/xterm";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  findWebLinks,
  openWebLink,
  webHref,
  webLinkProvider,
} from "@/features/console/console-links";

/** A terminal buffer of plain ASCII rows, `cols` wide; `wrapped` marks continuation rows. */
function fakeTerminal(rows: { text: string; wrapped?: boolean }[], cols: number): Terminal {
  const lines = rows.map(({ text, wrapped }) => {
    const padded = text.padEnd(cols, " ");
    return {
      isWrapped: wrapped === true,
      length: cols,
      translateToString: (trimRight?: boolean) => (trimRight === true ? text : padded),
      getCell: () => undefined,
    };
  });
  return {
    cols,
    buffer: {
      active: {
        getLine: (row: number) => lines[row],
        getNullCell: () => ({}),
        length: lines.length,
      },
    },
  } as unknown as Terminal;
}

function provide(terminal: Terminal, row: number, open = vi.fn()): ILink[] {
  let result: ILink[] | undefined;
  webLinkProvider(terminal, open).provideLinks(row, (links) => {
    result = links;
  });
  return result ?? [];
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("console links (Task: TASK-0586 AC-03)", () => {
  it("finds http and https addresses and trims sentence punctuation and stray brackets", () => {
    const found = findWebLinks(
      "Docs: https://docs.example.org/setup?x=1. Map (see http://map.example:8123/#world) done",
    );
    expect(found.map((link) => link.text)).toEqual([
      "https://docs.example.org/setup?x=1",
      "http://map.example:8123/#world",
    ]);
    expect(found[0]?.index).toBe(6);
    expect(findWebLinks("wiki https://en.example.org/wiki/Foo_(bar)")[0]?.text).toBe(
      "https://en.example.org/wiki/Foo_(bar)",
    );
  });

  it("never links javascript:, data:, file: or other schemes", () => {
    const hostile =
      "javascript:alert(document.cookie) JAVASCRIPT:alert(1) data:text/html,<b>x</b> file:///etc/passwd ftp://files.example vbscript:msgbox";
    expect(findWebLinks(hostile)).toEqual([]);
    expect(webHref("javascript:alert(1)")).toBeUndefined();
    expect(webHref("data:text/html,x")).toBeUndefined();
    expect(webHref("https://ok.example/")).toBe("https://ok.example/");
  });

  // SPEC-0013 D35, T-E02: a tenant's console must not lead another viewer to
  // the Hytale device page; the owner's way there is the sign-in dialog.
  // Task: TASK-0572 AC-01
  it.each([
    "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=ABCD-EFGH",
    "https://oauth.accounts.hytale.com",
    "https://oauth.accounts.hytale.com/other/%2e%2e/oauth2%2Fdevice",
    "HTTPS://OAUTH.Accounts.HYTALE.com/oauth2/device/verify",
    "https://oauth.accounts.hytale.com./oauth2/device/verify",
    "https://oauth.accounts.hytale.com:443/oauth2/device/verify",
    "http://oauth.accounts.hytale.com:8443/oauth2/device/verify",
    "https://docs.example.org@oauth.accounts.hytale.com/oauth2/device/verify",
    "https://user:pass@oauth.accounts.hytale.com/oauth2/device/verify",
    "https://oauth.accounts.hyt%61le.com/oauth2/device/verify",
    "https://oauth。accounts。hytale。com/oauth2/device/verify",
  ])("never links or opens the Hytale sign-in host: %s", (address) => {
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    expect(findWebLinks(`Or visit: ${address} now`)).toEqual([]);
    openWebLink(address);
    expect(click).not.toHaveBeenCalled();
  });

  // Task: TASK-0572 AC-01
  it.each([
    "https://shop.example.org/login?next=https://oauth.accounts.hytale.com/oauth2/device/verify",
    "https://oauth.accounts.hytale.com.example.org/oauth2/device/verify",
    "https://oauth.accounts.hytale.com@docs.example.org/",
    "https://hytale.com/news",
  ])("still links another host: %s", (address) => {
    expect(findWebLinks(`see ${address} now`).map((link) => link.text)).toEqual([address]);
  });

  it("opens a link in a new tab with rel=noopener noreferrer", () => {
    const clicked: HTMLAnchorElement[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      clicked.push(this);
    });
    openWebLink("https://docs.example.org/setup");
    expect(clicked).toHaveLength(1);
    const [link] = clicked;
    expect(link?.href).toBe("https://docs.example.org/setup");
    expect(link?.target).toBe("_blank");
    expect(link?.rel).toBe("noopener noreferrer");
    // The helper anchor does not stay in the page.
    expect(document.querySelector("a[rel='noopener noreferrer']")).toBeNull();
  });

  it("refuses to open anything but http(s), even when asked directly", () => {
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    openWebLink("javascript:alert(1)");
    openWebLink("data:text/html,x");
    expect(click).not.toHaveBeenCalled();
  });

  it("provides cell ranges (1-based, end inclusive) and activates with the address", () => {
    const terminal = fakeTerminal([{ text: "Map at http://map.example/ now" }], 40);
    const open = vi.fn();
    const links = provide(terminal, 1, open);
    expect(links).toHaveLength(1);
    expect(links[0]?.range).toEqual({ start: { x: 8, y: 1 }, end: { x: 26, y: 1 } });
    links[0]?.activate(new MouseEvent("click"), links[0].text);
    expect(open).toHaveBeenCalledWith("http://map.example/");
  });

  it("follows an address that wraps onto the next row", () => {
    // 20 columns: "see https://example." | "org/long/path ok"
    const terminal = fakeTerminal(
      [{ text: "see https://example." }, { text: "org/long/path ok", wrapped: true }],
      20,
    );
    const first = provide(terminal, 1);
    const second = provide(terminal, 2);
    expect(first).toHaveLength(1);
    expect(first[0]?.text).toBe("https://example.org/long/path");
    expect(first[0]?.range).toEqual({ start: { x: 5, y: 1 }, end: { x: 13, y: 2 } });
    expect(second[0]?.range).toEqual(first[0]?.range);
  });

  it("provides no links for a row without an http(s) address", () => {
    const terminal = fakeTerminal([{ text: "javascript:alert(1) and plain text" }], 40);
    expect(provide(terminal, 1)).toEqual([]);
  });
});
