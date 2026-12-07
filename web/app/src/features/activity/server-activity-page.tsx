// `/servers/$serverId/activity` (SPEC-0008 D4, AC-14, P-UI-14): the server's
// `server:*` events with an event filter. The panel applies the D4 projection:
// subusers appear as `sub_…` membership IDs, the owner as the owner marker,
// IPs and admin actions only where the caller may see them. The filter is part
// of the URL, so a filtered view can be linked.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { CircleAlertIcon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { ACTIVITY_PAGE_SIZE, ActivityFeed, eventOptions } from "@/features/activity/activity-feed";
import { activityLabel, catalogEventNames, isKnownEvent } from "@/features/activity/activity-model";
import {
  parseServerActivitySearch,
  type ServerActivitySearch,
} from "@/features/activity/activity-search";
import { selectClass } from "@/features/eggs/form-fields";
import { ServerFrame } from "@/features/servers/server-frame";
import { serverKeys } from "@/features/servers/server-queries";
import { api, type Server, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const FILTER_DELAY_MS = 400;

export type { ServerActivitySearch };

/** Only well-formed `server:*` names the catalog knows survive in the URL. */
export function validateServerActivitySearch(
  search: Record<string, unknown>,
): ServerActivitySearch {
  const parsed = parseServerActivitySearch(search);
  return parsed.event !== undefined && isKnownEvent(parsed.event) ? parsed : {};
}

export const serverActivityKeys = {
  list: (serverId: string, event: string | undefined) =>
    ["servers", serverId, "activity", event ?? null] as const,
};

export function ServerActivityPage({
  serverId,
  search,
  onSearch,
}: {
  serverId: string;
  search: ServerActivitySearch;
  onSearch: (search: ServerActivitySearch) => void;
}) {
  return (
    <ServerFrame serverId={serverId}>
      {(server) => <ServerActivity server={server} search={search} onSearch={onSearch} />}
    </ServerFrame>
  );
}

function ServerActivity({
  server,
  search,
  onSearch,
}: {
  server: Server;
  search: ServerActivitySearch;
  onSearch: (search: ServerActivitySearch) => void;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const id = useId();
  // The filter applies shortly after the last change, so stepping through a
  // closed select with the arrow keys does not send one request per step.
  const [selected, setSelected] = useState(search.event ?? "");
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => setSelected(search.event ?? ""), [search.event]);
  useEffect(() => () => window.clearTimeout(timer.current), []);
  // TASK-0438: the projection sends subusers as `sub_…` only; with the right
  // to read them, the timeline names them by e-mail (the subusers tab's query).
  const canReadSubusers = canPerform(user, "server.subusers.read", server);
  const subusers = useQuery({
    // The key of `subuserKeys.server` (subusers-page.tsx), so both share the cache.
    queryKey: [...serverKeys.detail(server.id), "subusers"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/subusers", {
          params: { path: { server_id: server.id } },
        }),
      ),
    enabled: canReadSubusers,
    retry: false,
  });
  const subuserNames =
    subusers.data !== undefined
      ? new Map(subusers.data.data.map((subuser) => [subuser.id, subuser.email]))
      : undefined;
  function choose(value: string, delay = FILTER_DELAY_MS) {
    setSelected(value);
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => onSearch(value === "" ? {} : { event: value }), delay);
  }
  if (!canPerform(user, "server.activity.read", server)) {
    return (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to see the activity of this server.</Trans>
        </AlertDescription>
      </Alert>
    );
  }
  const options = eventOptions(
    catalogEventNames(["server"]),
    (name) => activityLabel(name, i18n.locale),
    i18n.locale,
  );
  const event = search.event;
  return (
    <section aria-labelledby={`${id}-heading`} className="flex flex-col gap-4">
      <div className="flex flex-col gap-4 md:flex-row md:items-end md:justify-between">
        <div className="flex min-w-0 flex-col gap-1">
          <h2 id={`${id}-heading`} className="text-section">
            {t`Activity`}
          </h2>
          <p className="max-w-prose text-sm text-muted-foreground">
            <Trans>
              What happened on this server and who did it, newest first: power actions, file
              changes, backups, schedules, subusers and more.
            </Trans>
          </p>
        </div>
        <search className="w-full md:max-w-xs">
          <form
            aria-label={t`Filter the activity`}
            className="flex flex-col gap-1.5"
            onSubmit={(formEvent: FormEvent) => formEvent.preventDefault()}
          >
            <Label htmlFor={`${id}-event`}>{t`Event`}</Label>
            <select
              id={`${id}-event`}
              className={selectClass}
              value={selected}
              onChange={(change) => choose(change.currentTarget.value)}
            >
              <option value="">{t`All events`}</option>
              {options.map((option) => (
                <option key={option.value} value={option.value}>
                  {option.label}
                </option>
              ))}
            </select>
          </form>
        </search>
      </div>
      <ActivityFeed
        queryKey={serverActivityKeys.list(server.id, event)}
        fetchPage={(cursor) =>
          unwrap(
            api.GET("/api/client/servers/{server_id}/activity", {
              params: {
                path: { server_id: server.id },
                query: {
                  limit: ACTIVITY_PAGE_SIZE,
                  ...(event !== undefined ? { event } : {}),
                  ...(cursor !== undefined ? { cursor } : {}),
                },
              },
            }),
          )
        }
        label={t`Activity of ${server.name}`}
        subuserNames={subuserNames}
        headingLevel={3}
        loadingText={t`Loading the activity…`}
        errorTitle={t`The activity could not be loaded`}
        filtered={event !== undefined}
        empty={
          event !== undefined ? (
            <Trans>No events of this kind yet</Trans>
          ) : (
            <Trans>No activity recorded yet</Trans>
          )
        }
        emptyDescription={
          event !== undefined ? (
            <Trans>Choose “All events” to see everything that happened on this server.</Trans>
          ) : (
            <Trans>
              Power actions, file changes, backups and other actions on this server appear here.
            </Trans>
          )
        }
        emptyAction={
          event !== undefined ? (
            <Button variant="outline" onClick={() => choose("", 0)}>
              <Trans>Show all events</Trans>
            </Button>
          ) : undefined
        }
      />
    </section>
  );
}
