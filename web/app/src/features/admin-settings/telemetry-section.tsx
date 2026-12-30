// Telemetry (SPEC-0010 D59): the panel sends one payload a day to an address
// the operator enters. The switch is no setting to save: turning it on needs
// the SHA-256 of the payload the admin just saw, so the dialog shows that
// payload in full, exactly as the panel would send it, and a payload that
// changed meanwhile is shown again instead of sent (409 preview_stale).
import { Trans, useLingui } from "@lingui/react/macro";
import { useIsFetching, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useRef, useState } from "react";
import { SettingsRow } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { StateLabel } from "@/components/ui/state-mark";
import { changeFailureText, SudoConfirmDialog } from "@/features/account/account-ui";
import { AdminQueryFrame, Disclosure } from "@/features/admin/admin-ui";
import { DataNotice } from "@/features/admin-settings/setting-notices";
import { EnvLockNote, SettingPills, SettingsForm } from "@/features/admin-settings/settings-form";
import { useDirtyForms } from "@/features/admin-settings/settings-frame";
import { sectionKeys } from "@/features/admin-settings/settings-groups";
import {
  catalogEntry,
  currentValue,
  findSetting,
  type SettingsList,
  settingsKeys,
} from "@/features/admin-settings/settings-model";
import { useSettingText } from "@/features/admin-settings/settings-text";
import { useSudo } from "@/features/auth/sudo";
import { api, isApiError, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

type TelemetryPreview = Schemas["TelemetryPreview"];

const SWITCH_KEY = "integrations.telemetry.enabled";
const URL_KEY = "integrations.telemetry.url";

const previewQueryOptions = {
  queryKey: ["admin", "telemetry-preview"] as const,
  queryFn: () => unwrap(api.GET("/api/application/telemetry/preview")),
  retry: false,
} as const;

/** On or off, as every integration card shows it next to its title. */
export function IntegrationState({ on }: { on: boolean }) {
  const { t } = useLingui();
  return (
    <span data-integration-state={on ? "on" : "off"}>
      <StateLabel state={on ? "running" : "offline"}>{on ? t`On` : t`Off (default)`}</StateLabel>
    </span>
  );
}

/** The payload, value for value, indented so that a person can read it. */
function Payload({ preview, className }: { preview: TelemetryPreview; className?: string }) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-2 text-sm">
      <section
        aria-label={t`Telemetry payload`}
        // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrollable block must be reachable by keyboard (WCAG 2.1.1).
        tabIndex={0}
        className={cn(
          "min-w-0 overflow-auto rounded-md border bg-subtle p-2.5 outline-none focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring",
          className,
        )}
      >
        <pre
          translate="no"
          className="font-mono text-xs break-all whitespace-pre-wrap"
          data-telemetry-payload=""
        >
          {JSON.stringify(preview.payload, null, 2)}
        </pre>
      </section>
      <p className="break-words text-muted-foreground">
        <Trans>
          instance_id and sent_at are empty until the panel sends: then they hold a random ID, drawn
          anew each time telemetry is turned on, and the hour of sending.
        </Trans>
      </p>
    </div>
  );
}

function LastSend({ preview }: { preview: TelemetryPreview }) {
  const { i18n } = useLingui();
  if (preview.last_sent_at === null) return <Trans>Nothing was sent so far.</Trans>;
  const at = formatDateTime(preview.last_sent_at, i18n.locale);
  return preview.last_status === "failed" ? (
    <Trans>The last send failed ({at}). The panel tries again the next day.</Trans>
  ) : (
    <Trans>Last sent: {at}</Trans>
  );
}

function TelemetrySwitch({ settings }: { settings: SettingsList }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const settingText = useSettingText();
  const sudo = useSudo();
  const user = useCurrentUser();
  const { dirty } = useDirtyForms();
  const preview = useQuery(previewQueryOptions);
  const button = useRef<HTMLButtonElement>(null);
  const noticeId = useId();
  const blockedId = useId();
  // The dialog names the target too, so both must be as the panel has them now.
  const settingsLoading = useIsFetching({ queryKey: settingsKeys.all, exact: true }) > 0;
  const [confirming, setConfirming] = useState(false);
  const [pending, setPending] = useState(false);
  const [status, setStatus] = useState("");
  const [failure, setFailure] = useState<string | undefined>(undefined);

  const setting = findSetting(settings, SWITCH_KEY);
  const on = currentValue(setting) === true;
  const target = String(currentValue(findSetting(settings, URL_KEY)) ?? "").trim();
  const canManage = canPerform(user, "admin.settings.manage");
  const rootOnly = canManage && user?.root_admin !== true;
  // The environment can only force telemetry off, so a running one can always be stopped.
  const forcedOff = setting?.locked === true && !on;
  const { label, hint } = settingText.text(SWITCH_KEY);

  let blocked: ReactNode;
  if (!on && dirty.has("settings")) {
    blocked = <Trans>Save or discard your changes first.</Trans>;
  } else if (!on && target === "") {
    blocked = <Trans>Enter the address of the telemetry target below and save it first.</Trans>;
  }

  // The payload and the target as they are now. A failed payload request leaves
  // the query in error, although it still holds the last payload.
  function refresh() {
    return Promise.all([
      queryClient.invalidateQueries({ queryKey: settingsKeys.all }),
      queryClient.invalidateQueries({ queryKey: previewQueryOptions.queryKey }),
    ]);
  }

  async function turnOn() {
    if (!preview.isSuccess) return;
    const seen = preview.data;
    await attempt(
      () =>
        unwrap(
          api.POST("/api/application/telemetry/enable", { body: { preview_sha256: seen.sha256 } }),
        ),
      {
        onError: async (error) => {
          // The dialog stays open and shows the payload as it is now.
          if (isApiError(error, "preview_stale")) await refresh();
          throw error;
        },
      },
    );
    await refresh();
    setStatus(t`Telemetry is on. The panel sends once a day.`);
  }

  async function turnOff() {
    if (pending) return;
    setPending(true);
    setFailure(undefined);
    setStatus("");
    await attempt(
      async () => {
        await sudo.run(() => unwrap(api.POST("/api/application/telemetry/disable")));
        await refresh();
        setStatus(t`Telemetry is off. The panel sends nothing any more.`);
      },
      {
        onError: (error) => setFailure(changeFailureText(i18n, error)),
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <>
      <SettingsRow
        data-setting={SWITCH_KEY}
        label={
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
            <h3 className="text-sm leading-snug font-medium break-words">{label}</h3>
            <SettingPills locked={forcedOff} rootOnly={!forcedOff && rootOnly} />
          </div>
        }
        description={
          <>
            <p>{hint}</p>
            {forcedOff && <EnvLockNote variable={catalogEntry(SWITCH_KEY).env} />}
            {!forcedOff && rootOnly && (
              <p>
                <Trans>Only a root admin can change this setting.</Trans>
              </p>
            )}
          </>
        }
      >
        <DataNotice name="telemetry" id={noticeId}>
          <Trans>
            Versions, counts and features of this instance and its nodes, listed in full below. No
            names, addresses, users or email addresses. It goes to the telemetry target you enter,
            which also sees the address of the panel.
          </Trans>
        </DataNotice>
        {canManage && !rootOnly && !forcedOff && (
          <div className="flex min-w-0 flex-col items-start gap-2">
            <Button
              ref={button}
              type="button"
              variant="outline"
              size="wrap"
              aria-busy={pending}
              aria-disabled={pending || blocked !== undefined}
              aria-describedby={blocked === undefined ? noticeId : `${noticeId} ${blockedId}`}
              onClick={() => {
                if (on) void turnOff();
                else if (blocked === undefined) {
                  setStatus("");
                  setConfirming(true);
                  // The dialog shows what would be sent now and to whom, not when the page was opened.
                  void refresh();
                }
              }}
            >
              {on ? <Trans>Turn telemetry off</Trans> : <Trans>Turn telemetry on…</Trans>}
            </Button>
            {blocked !== undefined && (
              <p id={blockedId} className="text-sm break-words text-muted-foreground">
                {blocked}
              </p>
            )}
          </div>
        )}
        <p role="status" className="text-sm break-words empty:sr-only">
          {status}
        </p>
        {failure !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}
          </p>
        )}
      </SettingsRow>
      <div className="min-w-0 px-4 py-3.5 sm:px-[1.4375rem]" data-telemetry-preview="">
        <AdminQueryFrame
          query={preview}
          loadingLabel={t`Loading the telemetry payload…`}
          errorTitle={t`The telemetry payload could not be loaded`}
          noAccess={<Trans>You do not have permission to see the telemetry payload.</Trans>}
        >
          {(data) => (
            <div className="flex min-w-0 flex-col gap-1">
              <p className="text-sm break-words text-muted-foreground" data-telemetry-last-send="">
                <LastSend preview={data} />
              </p>
              <Disclosure label={<Trans>Show exactly what is sent</Trans>}>
                <div className="pt-1">
                  <Payload preview={data} className="max-h-96" />
                </div>
              </Disclosure>
            </div>
          )}
        </AdminQueryFrame>
      </div>
      <SudoConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        size="md"
        destructive={false}
        title={t`Turn telemetry on?`}
        description={
          target === "" ? (
            <Trans>The address of the telemetry target was removed. Enter one first.</Trans>
          ) : (
            <Trans>
              Once a day the panel sends exactly this to {target}. You can turn it off at any time.
            </Trans>
          )
        }
        confirmLabel={t`Turn telemetry on`}
        pendingLabel={t`Turning on…`}
        confirmDisabled={
          !preview.isSuccess || preview.isFetching || settingsLoading || target === ""
        }
        finalFocus={button}
        onConfirm={turnOn}
      >
        <AdminQueryFrame
          query={preview}
          loadingLabel={t`Loading the telemetry payload…`}
          errorTitle={t`The telemetry payload could not be loaded`}
        >
          {(data) => <Payload preview={data} className="max-h-[40dvh]" />}
        </AdminQueryFrame>
      </SudoConfirmDialog>
    </>
  );
}

/** The telemetry card: the switch with the payload, then where it goes. */
export function TelemetrySection({ title, settings }: { title: string; settings: SettingsList }) {
  return (
    <SettingsForm
      form="telemetry"
      title={title}
      description={
        <Trans>
          Tells whoever runs the target you enter how this instance is set up. Halvo names no target
          of its own.
        </Trans>
      }
      state={<IntegrationState on={currentValue(findSetting(settings, SWITCH_KEY)) === true} />}
      lead={<TelemetrySwitch settings={settings} />}
      keys={sectionKeys("telemetry").filter((key) => key !== SWITCH_KEY)}
      settings={settings}
    />
  );
}
