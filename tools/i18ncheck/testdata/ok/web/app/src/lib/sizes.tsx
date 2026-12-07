// A comment that says 5 MB is not a literal.
const pattern = /\d+ MB/;
export const bandwidth = "Up to 100 Mbit/s";
export const label = t`Decimal (MB, GB)`;
export function quoted(a: string) {
  return /'/.test(a) ? "plain" : "x";
}
export function Size({ mib, size }: { mib: number; size: string }) {
  return (
    <p title={`${mib}`}>
      {formatBytes(mib, "en")}
      <span>{size} free</span>
    </p>
  );
}
