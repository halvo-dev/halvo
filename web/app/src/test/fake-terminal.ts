// jsdom cannot run xterm.js (no canvas, no layout). Tests use this stand-in,
// which records what the app writes as terminal data.
export class FakeTerminal {
  /** What the real terminal announces; the console sets the translations. */
  static strings = { promptLabel: "", tooMuchOutput: "" };
  static instances: FakeTerminal[] = [];
  readonly written: string[] = [];
  readonly options: Record<string, unknown>;
  customKeyEventHandler?: (event: KeyboardEvent) => boolean;
  /** Scroll calls in order, e.g. "lines:-1", "pages:1", "top", "bottom". */
  readonly scrolls: string[] = [];
  disposed = false;

  constructor(options: Record<string, unknown> = {}) {
    this.options = options;
    FakeTerminal.instances.push(this);
  }

  /** The stand-in parses nothing (terminal-osc.test.tsx uses the real one). */
  readonly parser = { registerOscHandler: () => ({ dispose() {} }) };

  loadAddon(): void {}

  attachCustomKeyEventHandler(handler: (event: KeyboardEvent) => boolean): void {
    this.customKeyEventHandler = handler;
  }

  open(container: HTMLElement): void {
    container.dataset.fakeTerminal = "open";
  }

  write(data: string): void {
    this.written.push(data);
  }

  writeln(data: string): void {
    this.written.push(`${data}\r\n`);
  }

  /** Like xterm's full reset: the screen and the scrollback are empty again. */
  reset(): void {
    this.written.length = 0;
  }

  scrollLines(amount: number): void {
    this.scrolls.push(`lines:${amount}`);
  }

  scrollPages(amount: number): void {
    this.scrolls.push(`pages:${amount}`);
  }

  scrollToTop(): void {
    this.scrolls.push("top");
  }

  scrollToBottom(): void {
    this.scrolls.push("bottom");
  }

  dispose(): void {
    this.disposed = true;
  }

  /** Everything written so far, as one string. */
  get text(): string {
    return this.written.join("");
  }
}

export class FakeFitAddon {
  fit(): void {}
}
