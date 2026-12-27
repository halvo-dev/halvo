import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { ApiError } from "@/lib/api";
import { formatWait } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

/**
 * Field errors of a 422 by JSON Pointer (AC-6 of TASK-0045): every pointer the
 * form knows gets its own text; the rest is reported as unmapped so the form
 * can show a general message instead of dropping it.
 */
export function pointerErrors(
  error: unknown,
  textFor: (pointer: string, code: string) => string | undefined,
): { errors: Map<string, string>; unmapped: boolean } {
  const errors = new Map<string, string>();
  let unmapped = false;
  if (!(error instanceof ApiError)) return { errors, unmapped };
  for (const fieldError of error.fieldErrors) {
    const text = textFor(fieldError.pointer, fieldError.code);
    if (text === undefined) unmapped = true;
    else if (!errors.has(fieldError.pointer)) errors.set(fieldError.pointer, text);
  }
  return { errors, unmapped };
}

/**
 * The message for a failed request: the catalog text of the problem code, the
 * wait of a 429, or `fallback` for a network failure (no ApiError).
 */
export function failureText(i18n: I18n, error: unknown, fallback: string): string {
  if (!(error instanceof ApiError) || error.code === undefined) return fallback;
  if (error.code === "rate_limited" && error.retryAfterSeconds !== undefined) {
    const wait = formatWait(error.retryAfterSeconds, i18n.locale);
    return i18n._(msg`Too many requests. Try again in ${wait}.`);
  }
  return problemMessage(i18n, error.code);
}

/**
 * Whether the panel may have done the work although the request failed: the
 * connection broke, or a gateway answered in its place. A problem document, or
 * a refusal of any kind, is an answer.
 */
export function outcomeUnknown(error: unknown): boolean {
  return !(error instanceof ApiError) || (error.code === undefined && error.status >= 500);
}

/** A new Idempotency-Key unless the same body is sent again (SPEC-0001; SPEC-0005 § 7.3). */
export function idempotencyKey(
  last: { current: { key: string; body: string } | undefined },
  body: unknown,
): string {
  const serialized = JSON.stringify(body);
  if (last.current?.body === serialized) return last.current.key;
  const key = crypto.randomUUID();
  last.current = { key, body: serialized };
  return key;
}
