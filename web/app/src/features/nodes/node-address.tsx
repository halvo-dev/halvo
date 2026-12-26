import { Fragment } from "react";

/**
 * The address of a node. In a narrow place it breaks after a dot, a slash or a
 * hyphen first; only a part that is still too long breaks anywhere.
 */
export function NodeAddress({ address }: { address: string }) {
  // Each part ends with its separators ("https://", "node-", "example.").
  const parts = [...address.matchAll(/[^./-]+[./-]*|[./-]+/g)];
  return (
    <span translate="no" className="min-w-0 hyphens-none wrap-anywhere">
      {parts.map((part) => (
        <Fragment key={part.index}>
          {part.index > 0 && <wbr />}
          {part[0]}
        </Fragment>
      ))}
    </span>
  );
}
