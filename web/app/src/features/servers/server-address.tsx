// Alpenglow: the game address of a server, one control everywhere (server
// lists, cards, dashboard, server header). The address itself is the copy
// button. Only what the allocation says is shown: the alias is free text, so
// it stands beside the address as a label and is never offered as a host name,
// and a wildcard bind address (0.0.0.0, ::) is no address to connect to.
import { useLingui } from "@lingui/react/macro";
import { CheckIcon, CopyIcon } from "lucide-react";
import { useRef } from "react";
import { formatAddress } from "@/features/servers/server-ui";
import { selectContents, useCopyFeedback } from "@/lib/copy";
import { cn } from "@/lib/utils";

/** What the address needs of an allocation; every allocation type of the API fits. */
export interface AddressAllocation {
  ip: string;
  port: number;
  alias?: string | null | undefined;
  /** False: the port stays out of the shown and the copied address. */
  show_port?: boolean | undefined;
}

export type GameAddress =
  | { kind: "address"; text: string }
  /** Bound to every interface: the panel does not know a public address. */
  | { kind: "wildcard" }
  | { kind: "none" };

/** 0.0.0.0 and every spelling of :: (also IPv4-mapped). */
export function isWildcardIp(ip: string): boolean {
  return /^0+(\.0+){3}$/.test(ip) || (ip.includes(":") && /^[0:]+(ffff:0+(\.0+){3})?$/i.test(ip));
}

/** The address players use, as shown and copied; IPv6 in brackets before a port. */
export function gameAddress(allocation: AddressAllocation | null | undefined): GameAddress {
  if (allocation === null || allocation === undefined) return { kind: "none" };
  if (isWildcardIp(allocation.ip)) return { kind: "wildcard" };
  return {
    kind: "address",
    text:
      allocation.show_port === false
        ? allocation.ip
        : formatAddress(allocation.ip, allocation.port),
  };
}

export function ServerAddress({
  allocation,
  serverName,
  className,
}: {
  allocation: AddressAllocation | null | undefined;
  /** Names the server in the button's accessible name, for lists with many addresses. */
  serverName?: string | undefined;
  /** The text size and place; 12 px by default. */
  className?: string | undefined;
}) {
  const { t } = useLingui();
  const text = useRef<HTMLSpanElement>(null);
  const { state, message, copy } = useCopyFeedback({
    copied: t`Copied`,
    failed: t`Copying failed. The text is selected: copy it with your keyboard.`,
  });
  const address = gameAddress(allocation);
  const alias = allocation?.alias ?? "";
  const label =
    serverName === undefined ? t`Copy the server address` : t`Copy the address of ${serverName}`;
  return (
    <span
      data-server-address={address.kind}
      className={cn(
        "flex min-w-0 flex-wrap items-center gap-x-2 text-xs text-muted-foreground tabular-nums",
        className,
      )}
    >
      {address.kind === "address" ? (
        <button
          type="button"
          aria-label={`${label}: ${address.text}`}
          // Above a row's or card's link overlay.
          className="relative z-10 inline-flex min-h-6 min-w-0 items-center gap-1.5 rounded-sm text-left transition-colors select-text hover:text-foreground pointer-coarse:min-h-11 motion-reduce:transition-none"
          onClick={async () => {
            if ((await copy(address.text)) === "failed") selectContents(text.current);
          }}
        >
          <span ref={text} translate="no" className="min-w-0 break-all">
            {address.text}
          </span>
          {state === "copied" ? (
            <CheckIcon aria-hidden="true" className="size-[13px] shrink-0 text-success" />
          ) : (
            <CopyIcon aria-hidden="true" className="size-[13px] shrink-0" />
          )}
        </button>
      ) : (
        <span className="inline-flex min-h-6 items-center">
          {address.kind === "wildcard" ? t`No public address set` : t`No address assigned`}
        </span>
      )}
      {alias !== "" && (
        <span translate="no" className="min-w-0 break-all" data-address-alias="">
          {alias}
        </span>
      )}
      <span role="status" className="relative z-10 empty:sr-only" data-copy-status="">
        {message}
      </span>
    </span>
  );
}
