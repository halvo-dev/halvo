// The one "Try again" of a failed load (TASK-0760, docs/design/patterns.md
// "Empty, loading and error states"). While the next try runs, the button
// says so and keeps the focus; a second press does nothing. If the try fails,
// the message is still there and so is the focus. If it succeeds, the message
// goes away with its button, and the focus moves to what replaced it, but only
// from the button and only after a press: a reload in the background moves no
// focus. Pages use `LoadError`; the button on its own is for the few messages
// with a shape of their own (listed in src/test/patterns.test.ts).
import { Trans } from "@lingui/react/macro";
import { notifyManager, type Query, useQueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  type MouseEvent,
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { Button } from "@/components/ui/button";
import { focusReplacement } from "@/lib/focus-replacement";

type Reads = readonly Query[];

const NO_READS: Reads = [];

const isLoading = (read: Query) => read.state.fetchStatus !== "idle";

export function RetryButton({
  onRetry,
  retrying,
  icon,
  ...button
}: {
  /**
   * Starts the next try. The button finds the reads this starts by itself; a
   * load outside the query client returns its promise or sets `retrying`.
   */
  onRetry: () => unknown;
  /** The next try runs, for a load the button cannot see. */
  retrying?: boolean | undefined;
  icon?: ReactNode;
} & Pick<ComponentProps<typeof Button>, "variant" | "size" | "className">) {
  const cache = useQueryClient().getQueryCache();
  const [reads, setReads] = useState(NO_READS);
  const [running, setRunning] = useState(false);
  const loading = useSyncExternalStore(
    // In one batch with the page's own reads, so that the message goes away
    // while this button still waits.
    useCallback((changed) => cache.subscribe(notifyManager.batchCalls(changed)), [cache]),
    () => reads.some(isLoading),
  );
  // Over, and the message is still here: a later reload is not this button's.
  if (!loading && reads.length > 0) setReads(NO_READS);
  const waiting = loading || running || retrying === true;

  /** The button from its press until that try is over. */
  const pressed = useRef<HTMLElement | undefined>(undefined);
  useLayoutEffect(() => {
    if (!waiting) pressed.current = undefined;
  }, [waiting]);
  useLayoutEffect(
    () => () => {
      const lost = pressed.current;
      if (lost !== undefined && lost === document.activeElement) focusReplacement(lost);
    },
    [],
  );

  function press(event: MouseEvent<HTMLElement>) {
    if (waiting) return;
    pressed.current = event.currentTarget;
    const before = new Set(cache.getAll().filter(isLoading));
    const result = onRetry();
    const now = cache.getAll().filter(isLoading);
    const started = now.filter((read) => !before.has(read));
    // Nothing started: the failed read was already on its way again.
    const own = started.length > 0 ? started : now.filter((read) => read.state.status === "error");
    if (own.length > 0) {
      setReads(own);
    } else if (result instanceof Promise) {
      setRunning(true);
      void result.finally(() => setRunning(false));
    }
  }

  return (
    <Button
      variant="outline"
      {...button}
      type="button"
      aria-busy={waiting}
      aria-disabled={waiting}
      onClick={press}
    >
      {icon}
      {waiting ? <Trans>Trying again…</Trans> : <Trans>Try again</Trans>}
    </Button>
  );
}
