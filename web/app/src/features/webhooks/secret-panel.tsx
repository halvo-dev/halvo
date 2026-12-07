// The signing secret, shown once (D25, D50, D59; T-B07, S-13): it lives only in
// the state of the component that received it from the create or rotate
// response, never in the query cache, storage or a URL, and is gone when the
// panel is closed or the page is left. The text says how receivers verify.
import { Trans, useLingui } from "@lingui/react/macro";
import { KeyRoundIcon } from "lucide-react";
import { useEffect, useId, useRef } from "react";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

// Passed as a value: angle brackets in a message would be parsed as tags.
const signatureHeader = "X-Halvo-Signature: v1=<hex>; kid=<version>";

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
  const headingRef = useRef<HTMLHeadingElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const kid = new Intl.NumberFormat(i18n.locale).format(version);
  useEffect(() => {
    // After the frame in which a closing dialog returns the focus to its trigger.
    const frame = requestAnimationFrame(() => headingRef.current?.focus());
    return () => cancelAnimationFrame(frame);
  }, []);

  return (
    <section
      aria-labelledby={`${id}-heading`}
      className="flex min-w-0 flex-col gap-4 rounded-xl border border-warning-solid/50 bg-warning-soft p-4"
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
      <details className="text-sm">
        <summary className="cursor-pointer font-medium">{t`How receivers check the signature`}</summary>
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
      </details>
      {/* Long German labels wrap instead of widening the page at 320 px. */}
      <Button
        size="wrap"
        type="button"
        className="max-w-full self-start text-left"
        onClick={onDone}
      >
        {doneLabel}
      </Button>
    </section>
  );
}
