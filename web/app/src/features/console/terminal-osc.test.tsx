// SPEC-0013 D35, T-E02: with the real xterm.js, whose own link provider the
// stand-in of the other tests does not have.
import { waitFor } from "@testing-library/react";
import { type ILink, Terminal } from "@xterm/xterm";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { webLinkProvider } from "@/features/console/console-links";
import { type TerminalSink, TerminalView } from "@/features/console/terminal-view";
import { renderWithProviders } from "@/test/render";

vi.unmock("@xterm/xterm");
vi.unmock("@xterm/addon-fit");

const ESC = String.fromCharCode(27);
const BEL = String.fromCharCode(7);
const VERIFY = "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=ABCD-EFGH";
const osc8 = (target: string, text: string, end = `${ESC}\\`) =>
  `${ESC}]8;;${target}${end}${text}${ESC}]8;;${end}`;

interface LinkProvider {
  provideLinks(row: number, callback: (links: ILink[] | undefined) => void): void;
}

/** What every link provider of the terminal, xterm's own included, offers. */
function linkTargets(terminal: Terminal): string[] {
  const core = (
    terminal as unknown as { _core: { _linkProviderService: { linkProviders: LinkProvider[] } } }
  )._core;
  const targets: string[] = [];
  for (const provider of core._linkProviderService.linkProviders) {
    for (let row = 1; row <= terminal.buffer.active.length; row += 1) {
      provider.provideLinks(row, (links) => {
        for (const link of links ?? []) targets.push(link.text);
      });
    }
  }
  return targets;
}

function visibleText(terminal: Terminal): string {
  const { active } = terminal.buffer;
  return Array.from(
    { length: active.length },
    (_, row) => active.getLine(row)?.translateToString(true) ?? "",
  )
    .join("\n")
    .trim();
}

/**
 * The view that shows the console and the install output, with the links of the
 * console (the rest of the console view needs a layout, which jsdom has not).
 */
function openTerminal() {
  let opened: { terminal: Terminal; sink: TerminalSink } | undefined;
  const onReady = (sink: TerminalSink | undefined, terminal: Terminal | undefined) => {
    if (sink === undefined || terminal === undefined) return;
    terminal.registerLinkProvider(webLinkProvider(terminal));
    opened = { terminal, sink };
  };
  renderWithProviders(<TerminalView label="Output" onReady={onReady} />);
  if (opened === undefined) throw new Error("terminal was not opened");
  return opened;
}

beforeEach(() => {
  // xterm asks for the pixel ratio and measures with a canvas; jsdom has neither.
  vi.stubGlobal(
    "matchMedia",
    (media: string): Partial<MediaQueryList> => ({
      media,
      matches: false,
      addListener() {},
      removeListener() {},
      addEventListener() {},
      removeEventListener() {},
    }),
  );
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);
});

// Task: TASK-0572 AC-01
describe("terminal links with a hidden target (T-E02)", () => {
  it("are what xterm offers by itself", async () => {
    const terminal = new Terminal({ allowProposedApi: true });
    const element = document.createElement("div");
    document.body.append(element);
    terminal.open(element);
    await new Promise<void>((resolve) => terminal.write(osc8(VERIFY, "wiki"), resolve));
    expect(linkTargets(terminal)).toEqual([VERIFY]);
    terminal.dispose();
    element.remove();
  });

  it("do not exist in our terminal; their text stays", async () => {
    const { terminal, sink } = openTerminal();
    sink.writeLines([
      osc8(VERIFY, "server wiki"),
      osc8("https://docs.example.org/", "docs", BEL),
      `${ESC}]8;id=1;${VERIFY}${BEL}never closed`,
      "last line",
    ]);
    await waitFor(() => expect(visibleText(terminal)).toContain("last line"));
    expect(visibleText(terminal)).toBe("server wiki\ndocs\nnever closed\nlast line");
    expect(linkTargets(terminal)).toEqual([]);

    // A new connection clears the terminal, not the rule.
    sink.reset();
    sink.writeLines([osc8(VERIFY, "after a reconnect")]);
    await waitFor(() => expect(visibleText(terminal)).toBe("after a reconnect"));
    expect(linkTargets(terminal)).toEqual([]);
  });

  it("leave the visible addresses as links", async () => {
    const { terminal, sink } = openTerminal();
    sink.writeLines([`see https://docs.example.org/a or ${VERIFY}`]);
    await waitFor(() => expect(visibleText(terminal)).toContain("see"));
    expect(linkTargets(terminal)).toEqual(["https://docs.example.org/a"]);
  });
});
