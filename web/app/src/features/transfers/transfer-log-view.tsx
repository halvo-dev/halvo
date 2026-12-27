// The live log of a transfer, in the terminal view of the install log and with
// the follow rules of the console: it stays at the end until the reader scrolls
// up, holds the place then, and a button leads back.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import type { Terminal } from "@xterm/xterm";
import { ArrowDownIcon } from "lucide-react";
import { useCallback, useEffect, useRef } from "react";
import { Button } from "@/components/ui/button";
import { type TerminalSink, TerminalView } from "@/features/console/terminal-view";
import { useConsoleView } from "@/features/console/use-console-view";
import { useTerminalStream } from "@/features/console/use-terminal-stream";
import { logLine, transferLogTexts } from "@/features/transfers/transfer-log";
import type { Transfer } from "@/features/transfers/transfer-model";

/** The view counts as settled after so many frames in a row at the end. */
const SETTLED_FRAMES = 6;
/** Give up after about two seconds: a view that cannot settle must not run on. */
const HOLD_FRAMES_MAX = 120;
/** What the reader moves the output with. */
const READER_EVENTS = ["wheel", "pointerdown", "touchstart", "keydown"] as const;

/**
 * Another size wraps the lines anew, and xterm brings its own position up to
 * date only some frames later, which can move the view off the end again. This
 * leads it back until it stays there, or until the reader takes over.
 */
function holdEndOnResize(terminal: Terminal, isFollowed: () => boolean, toEnd: () => void) {
  // The unit tests' stand-in of a terminal has no sizes.
  if (typeof terminal.onResize !== "function") return () => undefined;
  let frame = 0;
  let holding = false;
  const stop = () => {
    cancelAnimationFrame(frame);
    holding = false;
  };
  const resize = terminal.onResize(() => {
    if (!holding && !isFollowed()) return;
    stop();
    holding = true;
    let settled = 0;
    let frames = 0;
    const look = () => {
      const { viewportY, baseY } = terminal.buffer.active;
      settled = viewportY >= baseY ? settled + 1 : 0;
      frames += 1;
      if (settled >= SETTLED_FRAMES || frames >= HOLD_FRAMES_MAX) {
        holding = false;
        return;
      }
      if (settled === 0) toEnd();
      frame = requestAnimationFrame(look);
    };
    look();
  });
  // The region around the terminal takes the keys.
  const region = terminal.element?.closest("section");
  for (const name of READER_EVENTS) region?.addEventListener(name, stop, { passive: true });
  return () => {
    stop();
    resize.dispose();
    for (const name of READER_EVENTS) region?.removeEventListener(name, stop);
  };
}

/** Give it the transfer's ID as its key: another transfer is another log. */
export function TransferLog({ transfer }: { transfer: Transfer }) {
  const { t, i18n } = useLingui();
  const stream = useTerminalStream();
  const view = useConsoleView(stream.attach);
  const { onTerminal, setFollow, following } = view;
  const followed = useRef(true);
  useEffect(() => {
    followed.current = following;
  }, [following]);
  // Only the reader ends the following: a log that was followed when the window
  // changed its size returns to the end.
  const onReady = useCallback(
    (sink: TerminalSink | undefined, terminal: Terminal | undefined) => {
      const cleanup = onTerminal(sink, terminal);
      const release =
        terminal !== undefined
          ? holdEndOnResize(
              terminal,
              () => followed.current,
              () => setFollow(true),
            )
          : undefined;
      return () => {
        release?.();
        cleanup();
      };
    },
    [onTerminal, setFollow],
  );
  const seen = useRef<Transfer | undefined>(undefined);
  useEffect(() => {
    const texts = transferLogTexts(i18n, seen.current, transfer);
    seen.current = transfer;
    const now = new Date();
    if (texts.length > 0) {
      stream.writeLines(texts.map((text) => logLine(text, now, i18n.locale)));
    }
  }, [transfer, stream, i18n]);

  return (
    // No landmark of its own: the terminal below is one with the same name.
    <div className="flex min-w-0 flex-col gap-2" data-transfer-log="">
      <h3 className="font-semibold">
        <Trans>Transfer log</Trans>
      </h3>
      <p className="text-sm break-words text-muted-foreground">
        <Trans>
          What the panel reports about the transfer since you opened this page. The nodes do not
          send their own output yet.
        </Trans>
      </p>
      <div className="flex h-64 max-h-[60svh] min-w-0 flex-col overflow-hidden rounded-lg">
        <TerminalView label={t`Transfer log`} onReady={onReady}>
          {!following && (
            <div className="pointer-events-none absolute inset-x-0 bottom-3 flex justify-center">
              <Button
                variant="outline"
                size="sm"
                className="pointer-events-auto h-8 shadow-md"
                onClick={() => setFollow(true)}
                data-new-lines={view.newLines}
              >
                <ArrowDownIcon aria-hidden="true" />
                {view.newLines > 0 ? (
                  <Plural value={view.newLines} one="# new line" other="# new lines" />
                ) : (
                  <Trans>To the end</Trans>
                )}
              </Button>
            </div>
          )}
        </TerminalView>
      </div>
    </div>
  );
}
