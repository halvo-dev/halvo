// The live log of a transfer, in the terminal view of the install log and with
// the follow rules of the console: it stays at the end until the reader scrolls
// up, holds the place then, and a button leads back.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { ArrowDownIcon } from "lucide-react";
import { useEffect, useId, useRef } from "react";
import { Button } from "@/components/ui/button";
import { TerminalView } from "@/features/console/terminal-view";
import { useConsoleView } from "@/features/console/use-console-view";
import { useTerminalStream } from "@/features/console/use-terminal-stream";
import { logLine, transferLogTexts } from "@/features/transfers/transfer-log";
import type { Transfer } from "@/features/transfers/transfer-model";

/** Give it the transfer's ID as its key: another transfer is another log. */
export function TransferLog({ transfer }: { transfer: Transfer }) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  const stream = useTerminalStream();
  const view = useConsoleView(stream.attach);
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
    <section
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col gap-2"
      data-transfer-log=""
    >
      <h3 id={headingId} className="font-semibold">
        <Trans>Transfer log</Trans>
      </h3>
      <p className="text-sm break-words text-muted-foreground">
        <Trans>
          What the panel reports about the transfer since you opened this page. The nodes do not
          send their own output yet.
        </Trans>
      </p>
      <div className="flex h-64 max-h-[60svh] min-w-0 flex-col overflow-hidden rounded-lg">
        <TerminalView label={t`Transfer log`} onReady={view.onTerminal}>
          {!view.following && (
            <div className="pointer-events-none absolute inset-x-0 bottom-3 flex justify-center">
              <Button
                variant="outline"
                size="sm"
                className="pointer-events-auto h-8 shadow-md"
                onClick={() => view.setFollow(true)}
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
    </section>
  );
}
