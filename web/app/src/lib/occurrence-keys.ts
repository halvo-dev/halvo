/** Stable keys for read-only lists that may repeat values: the value plus its occurrence. */
export function occurrenceKeys(values: readonly string[]): string[] {
  const seen = new Map<string, number>();
  return values.map((value) => {
    const count = (seen.get(value) ?? 0) + 1;
    seen.set(value, count);
    return `${count}:${value}`;
  });
}
