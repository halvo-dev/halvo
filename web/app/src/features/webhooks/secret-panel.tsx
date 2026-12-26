// The signing secret, shown once (D25, D50, D59; T-B07, S-13): it lives only in
// the state of the component that received it from the create or rotate
// response, never in the query cache, storage or a URL, and is gone when the
// panel is closed or the page is left. The text says how receivers verify.
import { Trans, useLingui } from "@lingui/react/macro";
import { useBlocker } from "@tanstack/react-router";
import { KeyRoundIcon } from "lucide-react";
import { useId, useRef } from "react";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Disclosure } from "@/features/admin/admin-ui";
import { headingFocusClass, useDeferredHeadingFocus } from "@/lib/focus";
import { cn } from "@/lib/utils";

// Passed as a value: angle brackets in a message would be parsed as tags.
const signatureHeader = "X-Halvo-Signature: v1=<hex>; kid=<version>";

/**
 * Asks before the page is left while the secret is still on it: it cannot be
 * shown again. Like the guard of an unsaved form (`useUnsavedChangesGuard`):
 * a question on a navigation, the browser's own prompt on reload or close. A
 * navigation that only changes the search (the filter of the deliveries below)
 * keeps the panel and does not ask. The guard knows only that a secret is
 * shown, never the secret.
 */
function useSecretGuard(): { release: () => void } {
  const { t } = useLingui();
  const shown = useRef(true);
  useBlocker({
    shouldBlockFn: ({ current, next }) => {
      if (!shown.current || current.pathname === next.pathname) return false;
      return !window.confirm(
        t`Leave without storing the signing secret? It cannot be shown again.`,
      );
    },
    enableBeforeUnload: () => shown.current,
  });
  return {
    release: () => {
      shown.current = false;
    },
  };
}

export function SecretPanel({
  secret,
  version,
  rotated,
  onDone,
  doneLabel,
}: {
  secret: string;
  version: number;
  /** After a rotation (the old secret stopped working) instead of a creation. */
  rotated: boolean;
  onDone: () => void;
  doneLabel: string;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const panelRef = useRef<HTMLElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const kid = new Intl.NumberFormat(i18n.locale).format(version);
  useDeferredHeadingFocus(headingRef, panelRef);
  const guard = useSecretGuard();

  return (
    <section
      ref={panelRef}
      aria-labelledby={`${id}-heading`}
      className="flex min-w-0 flex-col gap-4 rounded-xl border border-warning-solid/50 bg-warning-soft px-4 py-4 sm:px-[23px] sm:py-5"
      data-secret-panel=""
    >
      <h2
        id={`${id}-heading`}
        ref={headingRef}
        tabIndex={-1}
        className={cn("flex items-center gap-2 text-lg font-semibold", headingFocusClass)}
      >
        <KeyRoundIcon aria-hidden="true" className="size-5 shrink-0" />
        {rotated ? t`New signing secret` : t`Signing secret`}
      </h2>
      <p className="text-sm">
        {rotated ? (
          <Trans>
            The old secret no longer works: every delivery from now on, including retries, is signed
            with this one. Copy it now; it is shown only this once.
          </Trans>
        ) : (
          <Trans>
            Copy the secret now and store it with the receiver. It is shown only this once; Halvo
            keeps it encrypted and cannot show it again.
          </Trans>
        )}
      </p>
      <div className="flex min-w-0 flex-col gap-1.5">
        <Label htmlFor={`${id}-secret`}>{t`Secret (version ${kid})`}</Label>
        <div className="flex min-w-0 flex-col gap-2 sm:flex-row">
          <Input
            ref={inputRef}
            id={`${id}-secret`}
            readOnly
            value={secret}
            autoComplete="off"
            spellCheck={false}
            translate="no"
            className="h-10 min-w-0 font-mono"
            onFocus={(event) => event.currentTarget.select()}
          />
          <CopyButton
            value={secret}
            className="shrink-0"
            onFailed={() => inputRef.current?.select()}
          />
        </div>
      </div>
      <Disclosure className="text-sm" label={t`How receivers check the signature`}>
        <div className="mt-2 flex flex-col gap-2 text-muted-foreground">
          <p>
            <Trans>
              Every delivery carries{" "}
              <code translate="no" className="font-mono">
                X-Halvo-Timestamp
              </code>{" "}
              (Unix seconds) and{" "}
              <code translate="no" className="font-mono break-all">
                {signatureHeader}
              </code>
              . The signature is HMAC-SHA256 of the timestamp, a period and the exact body, keyed
              with the 32 bytes this base64url secret decodes to.
            </Trans>
          </p>
        </div>
      </Disclosure>
      {/* Long German labels wrap instead of widening the page at 320 px. */}
      <Button
        size="wrap"
        type="button"
        className="max-w-full self-start text-left"
        onClick={() => {
          guard.release();
          onDone();
        }}
      >
        {doneLabel}
      </Button>
    </section>
  );
}
