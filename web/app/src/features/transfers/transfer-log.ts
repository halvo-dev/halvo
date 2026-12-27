// The lines of the transfer log (TASK-0589). The nodes do not send their own
// output for a transfer yet, so a line says what the panel reported: every
// change of state, step and attempt, the copied bytes at each whole percent,
// and why it failed. The view takes plain lines; real node output can join them.
import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { visibleName } from "@/features/files/paths";
import {
  PHASE_LABELS,
  progressPercent,
  STATE_LABELS,
  type Transfer,
} from "@/features/transfers/transfer-model";
import { formatBytes } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

/**
 * What changed between two reads, as text without times. Without an earlier
 * read it is the present state. A read without news gives no line.
 */
export function transferLogTexts(i18n: I18n, before: Transfer | undefined, now: Transfer) {
  const lines: string[] = [];
  if (now.attempt > 1 && now.attempt !== before?.attempt) {
    lines.push(i18n._(msg`Attempt ${now.attempt} started.`));
  }
  if (now.state !== before?.state) lines.push(i18n._(STATE_LABELS[now.state]));
  if (now.phase !== null && now.phase !== before?.phase) {
    lines.push(i18n._(PHASE_LABELS[now.phase]));
  }
  const percent = progressPercent(now);
  if (percent !== undefined) {
    const same =
      before !== undefined && before.attempt === now.attempt && progressPercent(before) === percent;
    if (!same) {
      const done = formatBytes(now.bytes_done, i18n.locale);
      const total = formatBytes(now.bytes_total, i18n.locale);
      lines.push(i18n._(msg`${done} of ${total} copied (${percent} %)`));
    }
  }
  if (now.error_code !== null && now.error_code !== before?.error_code) {
    const reason = problemMessage(i18n, now.error_code);
    lines.push(i18n._(msg`Failure: ${reason}`));
  }
  return lines;
}

/**
 * One terminal line. The terminal obeys control characters, and names or
 * output of a server can hold them (T-B07), so they are written as visible
 * marks: no line moves the cursor, clears the screen or changes a colour.
 */
export function logLine(text: string, at: Date, locale: string): string {
  const time = new Intl.DateTimeFormat(locale, {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  }).format(at);
  return `${time}  ${visibleName(text)}`;
}
