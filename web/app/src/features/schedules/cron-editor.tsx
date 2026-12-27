// The cron editor of the schedule dialog (SPEC-0007 AC-15, AC-26 W part, D42):
// presets, the five-field expression, the time zone and the next five runs of
// the unsaved values from `POST /api/client/cron/preview`. The app never
// evaluates cron itself; it only formats the instants the panel returns.
import { Trans, useLingui } from "@lingui/react/macro";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { CalendarClockIcon, CircleAlertIcon } from "lucide-react";
import { type ReactNode, useEffect, useId, useState } from "react";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { selectClass } from "@/features/eggs/form-fields";
import {
  CRON_BYTES_MAX,
  CRON_PRESETS,
  type CronPresetId,
  formatInZone,
  PREVIEW_DEBOUNCE_MS,
  presetOf,
  scheduleKeys,
  timeZones,
  utf8Length,
} from "@/features/schedules/schedule-model";
import { ApiError, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

/** `value` once it has not changed for `delay` ms. */
function useDebounced<T>(value: T, delay: number): T {
  const [settled, setSettled] = useState(value);
  useEffect(() => {
    const timer = window.setTimeout(() => setSettled(value), delay);
    return () => window.clearTimeout(timer);
  }, [value, delay]);
  return settled;
}

export function useCronPresetLabel() {
  const { t } = useLingui();
  return (id: CronPresetId): string => {
    switch (id) {
      case "every-minute":
        return t`Every minute`;
      case "every-5-minutes":
        return t`Every 5 minutes`;
      case "every-15-minutes":
        return t`Every 15 minutes`;
      case "hourly":
        return t`Every hour (at minute 0)`;
      case "daily":
        return t`Every day at 04:00`;
      case "weekly":
        return t`Every Monday at 04:00`;
      case "monthly":
        return t`On the 1st of every month at 04:00`;
      case "custom":
        return t`Custom expression`;
    }
  };
}

export function CronEditor({
  formId,
  cron,
  timezone,
  onCronChange,
  onTimezoneChange,
  cronError,
  timezoneError,
}: {
  formId: string;
  cron: string;
  timezone: string;
  onCronChange: (cron: string) => void;
  onTimezoneChange: (timezone: string) => void;
  cronError: string | undefined;
  timezoneError: string | undefined;
}) {
  const presetLabel = useCronPresetLabel();
  const [zones] = useState(() => timeZones(timezone));
  const preset = presetOf(cron);
  const describedCron = [`${formId}-cron-hint`, cronError ? `${formId}-cron-error` : undefined]
    .filter(Boolean)
    .join(" ");
  return (
    <fieldset className="flex min-w-0 flex-col gap-3">
      <legend className="mb-2 font-semibold">
        <Trans>When it runs</Trans>
      </legend>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${formId}-preset`}>
          <Trans>Preset</Trans>
        </Label>
        <select
          id={`${formId}-preset`}
          className={selectClass}
          value={preset}
          onChange={(event) => {
            const chosen = CRON_PRESETS.find((p) => p.id === event.currentTarget.value);
            if (chosen !== undefined) onCronChange(chosen.cron);
          }}
        >
          {CRON_PRESETS.map((option) => (
            <option key={option.id} value={option.id}>
              {presetLabel(option.id)}
            </option>
          ))}
          <option value="custom">{presetLabel("custom")}</option>
        </select>
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${formId}-cron`}>
          <Trans>Cron expression</Trans>
        </Label>
        <Input
          id={`${formId}-cron`}
          name="cron"
          value={cron}
          onChange={(event) => onCronChange(event.currentTarget.value)}
          autoComplete="off"
          spellCheck={false}
          translate="no"
          className="h-10 font-mono"
          aria-invalid={cronError !== undefined}
          aria-describedby={describedCron}
        />
        <p id={`${formId}-cron-hint`} className="text-sm break-words text-muted-foreground">
          <Trans>
            Five fields: minute, hour, day of the month, month, day of the week. For example “30 4 *
            * 1-5” runs at 04:30 on weekdays.
          </Trans>
        </p>
        {cronError !== undefined && (
          <p id={`${formId}-cron-error`} className="text-sm text-destructive">
            {cronError}
          </p>
        )}
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${formId}-timezone`}>
          <Trans>Time zone</Trans>
        </Label>
        <select
          id={`${formId}-timezone`}
          name="timezone"
          className={selectClass}
          value={timezone}
          onChange={(event) => onTimezoneChange(event.currentTarget.value)}
          aria-invalid={timezoneError !== undefined}
          aria-describedby={
            [`${formId}-timezone-hint`, timezoneError ? `${formId}-timezone-error` : undefined]
              .filter(Boolean)
              .join(" ") || undefined
          }
        >
          {zones.map((zone) => (
            <option key={zone} value={zone}>
              {zone}
            </option>
          ))}
        </select>
        <p id={`${formId}-timezone-hint`} className="text-sm text-muted-foreground">
          <Trans>
            The times above are read in this zone, including daylight saving time changes.
          </Trans>
        </p>
        {timezoneError !== undefined && (
          <p id={`${formId}-timezone-error`} className="text-sm text-destructive">
            {timezoneError}
          </p>
        )}
      </div>
      <CronPreviewList cron={cron} timezone={timezone} />
    </fieldset>
  );
}

/** The panel's answer for one expression in one zone: its next runs, or why it is not valid. */
export function cronPreviewQueryOptions(cron: string, timezone: string) {
  return queryOptions({
    queryKey: scheduleKeys.preview(cron, timezone),
    queryFn: () => unwrap(api.POST("/api/client/cron/preview", { body: { cron, timezone } })),
    retry: false,
    staleTime: 60_000,
  });
}

/** The next five runs of the unsaved expression, from the panel (D42). */
export function CronPreviewList({ cron, timezone }: { cron: string; timezone: string }) {
  const { t, i18n } = useLingui();
  const settledCron = useDebounced(cron.trim(), PREVIEW_DEBOUNCE_MS);
  const settledZone = useDebounced(timezone, PREVIEW_DEBOUNCE_MS);
  const tooLong = utf8Length(settledCron) > CRON_BYTES_MAX;
  const enabled = settledCron !== "" && !tooLong;
  const query = useQuery({ ...cronPreviewQueryOptions(settledCron, settledZone), enabled });
  const typing = settledCron !== cron.trim() || settledZone !== timezone;
  const headingId = useId();

  let body: ReactNode;
  if (!enabled) {
    body = (
      <p className="text-muted-foreground">
        {tooLong ? (
          <Trans>The expression is too long for a preview.</Trans>
        ) : (
          <Trans>Enter an expression to see when it runs.</Trans>
        )}
      </p>
    );
  } else if (query.isPending || typing) {
    body = <p className="text-muted-foreground">{t`Calculating the next runs…`}</p>;
  } else if (query.isError) {
    const invalid = query.error instanceof ApiError && query.error.code === "cron_invalid";
    const badZone =
      query.error instanceof ApiError &&
      query.error.fieldErrors.some((fieldError) => fieldError.pointer === "/timezone");
    body = (
      <p className="flex items-start gap-2 text-destructive" data-preview="error">
        <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        <span className="min-w-0 break-words">
          {badZone
            ? t`The time zone is not known to the panel.`
            : invalid
              ? t`This expression is not valid or never matches. Check the five fields.`
              : failureText(i18n, query.error, t`The preview could not be loaded. Try again.`)}
        </span>
      </p>
    );
  } else {
    body = (
      <ol className="flex flex-col gap-1 tabular-nums" data-preview="runs">
        {query.data.next.map((instant) => (
          <li key={instant}>
            <time dateTime={instant}>
              {formatInZone(instant, query.data.timezone, i18n.locale)}
            </time>
          </li>
        ))}
      </ol>
    );
  }

  return (
    <section
      aria-labelledby={headingId}
      className="flex flex-col gap-2 rounded-lg border p-3 text-sm"
      data-preview-section=""
    >
      <h3 id={headingId} className="flex items-center gap-2 font-medium">
        <CalendarClockIcon aria-hidden="true" className="size-4 shrink-0" />
        <Trans>Next 5 runs</Trans>
      </h3>
      <div aria-live="polite">{body}</div>
    </section>
  );
}
