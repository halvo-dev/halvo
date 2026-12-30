// TASK-0292 (P-02) built the overview's SFTP ("Verbinden") block from these
// pieces; TASK-0433 moved the SFTP connection to Settings > About this server
// (the overview links there), which uses the copy rows, the sign-in hint and
// the facts below. The quiet disclosure serves the overview's usage block.
import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon } from "lucide-react";
import type { ReactNode } from "react";
import { CopyButton } from "@/components/ui/copy-button";
import { type SftpDetails, sftpAddress } from "@/features/files/sftp-panel";
import { cn } from "@/lib/utils";

/** One row of a compact copy list: term above, the value in mono with its copy button. */
export function CopyRow({
  term,
  value,
  copyLabel,
  className,
}: {
  term: string;
  value: string;
  copyLabel: string;
  className?: string | undefined;
}) {
  return (
    <div className={cn("flex min-w-0 flex-col gap-0.5", className)}>
      <dt className="text-xs text-muted-foreground">{term}</dt>
      <dd className="flex min-w-0 items-center gap-1.5">
        <code translate="no" className="min-w-0 font-mono text-sm break-all">
          {value}
        </code>
        <CopyButton iconOnly value={value} label={copyLabel} />
      </dd>
    </div>
  );
}

/** A quiet disclosure for details read once (fingerprints, raw values). */
export function OverviewDisclosure({
  summary,
  children,
  className,
  onToggle,
  ...rest
}: {
  summary: ReactNode;
  children: ReactNode;
  className?: string;
  /** Called with the new open state (TASK-0433: the history loads when first opened). */
  onToggle?: (open: boolean) => void;
  [data: `data-${string}`]: string | undefined;
}) {
  return (
    <details
      className={cn("group min-w-0", className)}
      onToggle={
        onToggle === undefined
          ? undefined
          : (event) => onToggle((event.currentTarget as HTMLDetailsElement).open)
      }
      {...rest}
    >
      <summary className="flex -my-0.5 min-h-6 w-fit cursor-pointer list-none items-center gap-1 rounded-sm text-sm pointer-coarse:-my-1.5 pointer-coarse:min-h-11 text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
        <ChevronRightIcon
          aria-hidden="true"
          className="size-4 transition-transform group-open:rotate-90 motion-reduce:transition-none"
        />
        {summary}
      </summary>
      <div className="pt-2">{children}</div>
    </details>
  );
}

const hintLinkClass =
  "rounded-sm underline underline-offset-3 hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

/**
 * TASK-0322: how to sign in over SFTP, one sentence shared by the Connect
 * block and "About this server", with a link to where the panel password is
 * changed (the account page).
 */
export function SftpSignInHint({ className }: { className?: string }) {
  return (
    <p className={cn("text-xs text-muted-foreground", className)} data-sftp-hint="">
      <Trans>
        Sign in with one of your SSH keys, or with your panel password if the node and your account
        allow it.
      </Trans>{" "}
      <Link to="/account" className={hintLinkClass}>
        <Trans>Change password</Trans>
      </Link>
    </p>
  );
}

type SftpFact = "address" | "host" | "port" | "username";

/**
 * TASK-0322: the SFTP connection as copy rows, one component for the Connect
 * block (address and username, host and port behind a disclosure) and "About
 * this server" (all four in the facts grid). Terms and copy labels live here.
 */
export function SftpConnectionFacts({
  details,
  facts,
  className,
  rowClassName,
}: {
  details: SftpDetails & { host: string; port: number };
  facts: readonly SftpFact[];
  className?: string;
  rowClassName?: string;
}) {
  const { t } = useLingui();
  const rows: Record<SftpFact, { term: string; value: string; copyLabel: string }> = {
    address: {
      term: t`SFTP address`,
      value: sftpAddress(details.host, details.port),
      copyLabel: t`Copy the SFTP address`,
    },
    host: { term: t`Host`, value: details.host, copyLabel: t`Copy the SFTP host` },
    port: { term: t`Port`, value: String(details.port), copyLabel: t`Copy the SFTP port` },
    username: { term: t`Username`, value: details.username, copyLabel: t`Copy username` },
  };
  return (
    <dl className={className} data-sftp-facts="">
      {facts.map((fact) => (
        <CopyRow key={fact} className={rowClassName} {...rows[fact]} />
      ))}
    </dl>
  );
}

/** Usable SFTP details: enabled, with a host and a port. */
export function usableSftp(
  details: SftpDetails,
): (SftpDetails & { host: string; port: number }) | undefined {
  if (!details.enabled || details.host === null || details.port === null) return undefined;
  return { ...details, host: details.host, port: details.port };
}
