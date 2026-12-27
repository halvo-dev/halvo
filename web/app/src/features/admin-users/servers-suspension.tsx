// TASK-0594: suspend every server of a user, or lift every suspension
// (`admin.users.servers_suspension` and `admin.servers.suspend` on every node).
// The panel changes all servers or none. The servers are read again before the
// question, so it names the real number; the answer of a refusal names the
// server that was in the way.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { SudoConfirmDialog } from "@/features/account/account-ui";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { allOwned, useOwnedServers } from "@/features/admin-users/owned-servers";
import type { AdminUser } from "@/features/admin-users/user-queries";
import { ActionRow, ActionStatus } from "@/features/admin-users/user-ui";
import { serverKeys } from "@/features/servers/server-queries";
import { useFocusKeeper, useFocusTarget } from "@/lib/action-focus";
import { type AdminServerListItem, ApiError, api, isApiError, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";

/** Servers named in the question; the rest is a number. */
const NAMED = 5;

interface Plan {
  suspend: boolean;
  /** The servers the change is about. */
  servers: AdminServerListItem[];
  /** Those that already are in the wanted state. */
  already: number;
}

/** The server a refusal is about: its detail starts with the ID (`srv_…: …`). */
export function refusedServer(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  return /^(srv_[0-9a-z]{26}): /.exec(error.detail ?? "")?.[1];
}

export function ServersSuspensionRow({ target }: { target: AdminUser }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const { enabled, query, servers, everyNode, complete } = useOwnedServers(target.id);
  const [counting, setCounting] = useState(false);
  const [plan, setPlan] = useState<Plan | undefined>(undefined);
  const [open, setOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const opener = useRef<HTMLButtonElement | null>(null);
  const rowRef = useRef<HTMLDivElement>(null);
  // The button that asked may be gone afterwards, also a moment after the
  // question closed: then the focus goes to the one that is left.
  const left = useFocusTarget(() => rowRef.current?.querySelector("button") ?? null);
  const finalFocus = useFocusTarget(() =>
    opener.current?.isConnected === true ? opener.current : left.current,
  );
  const keepFocus = useFocusKeeper(left);
  const name = target.username;
  // Until the servers are read nothing is offered, so no button comes and goes.
  const reading = enabled && query.isPending;
  const count = servers?.length ?? 0;
  const suspended = servers?.filter((server) => server.suspended).length ?? 0;
  const none = complete && count === 0;
  const offerSuspend = !complete || suspended < count;
  const offerLift = !complete || suspended > 0;

  async function prepare(suspend: boolean, button: HTMLButtonElement) {
    if (counting) return;
    opener.current = button;
    setCounting(true);
    setFailure(undefined);
    setNotice("");
    await attempt(
      async () => {
        const owned = await allOwned(target.id);
        const affected = owned.filter((server) => server.suspended !== suspend);
        // On other nodes there may be some that this admin cannot see.
        if (affected.length === 0 && everyNode) {
          setNotice(
            suspend
              ? t`${name} has no server that is not suspended.`
              : t`${name} has no suspended server.`,
          );
          await queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
          return;
        }
        setPlan({ suspend, servers: affected, already: owned.length - affected.length });
        setOpen(true);
      },
      {
        onError: (error) =>
          setFailure(
            failureText(i18n, error, t`The servers of ${name} could not be read. Try again.`),
          ),
        onSettled: () => setCounting(false),
      },
    );
  }

  async function change() {
    if (plan === undefined) return;
    await unwrap(
      api.PUT("/api/application/users/{user_id}/servers/suspension", {
        params: { path: { user_id: target.id } },
        body: { suspended: plan.suspend },
      }),
    );
    setNotice(
      plan.suspend
        ? t`Every server of ${name} is suspended.`
        : t`No server of ${name} is suspended any more. None was started.`,
    );
    await queryClient.invalidateQueries({ queryKey: serverKeys.all });
    await queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
  }

  function refusal(error: unknown): string {
    const serverId = refusedServer(error);
    if (error instanceof ApiError && error.code !== undefined && serverId !== undefined) {
      const server = plan?.servers.find((candidate) => candidate.id === serverId)?.name ?? serverId;
      const reason =
        error.code === "server_busy"
          ? t`A change of its resources is still running. Try again when it has finished.`
          : problemMessage(i18n, error.code);
      return t`No server was changed, because of ${server}: ${reason}`;
    }
    if (isApiError(error, "forbidden")) {
      return t`No server was changed: you need the right to suspend servers on every node where ${name} has servers. An admin with this right can do it.`;
    }
    if (isApiError(error, "conflict")) {
      return t`No server was changed: the servers of ${name} changed in the meantime, or there are more than 1,000. Close this question and try again.`;
    }
    return failureText(i18n, error, t`The servers could not be changed. Try again.`);
  }

  const total = plan?.servers.length ?? 0;
  const names = plan?.servers.slice(0, NAMED).map((server) => server.name) ?? [];
  const rest = total - names.length;
  return (
    <div
      ref={rowRef}
      className="flex min-w-0 flex-col gap-2 not-first:border-t not-first:pt-4"
      {...keepFocus}
    >
      <ActionRow
        title={t`Servers of this user`}
        text={
          none
            ? t`${name} owns no server.`
            : t`Suspending stops every server the user owns and locks out the owner and all subusers. The account itself stays as it is.`
        }
      >
        {!none && !reading && (
          <>
            {offerSuspend && (
              <Button
                key="suspend"
                variant="destructive"
                aria-disabled={counting}
                onClick={(event) => void prepare(true, event.currentTarget)}
              >
                <Trans>Suspend all servers</Trans>
              </Button>
            )}
            {offerLift && (
              <Button
                key="lift"
                variant="outline"
                aria-disabled={counting}
                onClick={(event) => void prepare(false, event.currentTarget)}
              >
                <Trans>Unsuspend all servers</Trans>
              </Button>
            )}
          </>
        )}
      </ActionRow>
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      <ActionStatus>{counting ? t`Reading the servers…` : notice}</ActionStatus>
      <SudoConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={
          plan?.suspend === false
            ? t`Unsuspend all servers of ${name}?`
            : t`Suspend all servers of ${name}?`
        }
        description={
          <>
            <p className="text-foreground" data-affected={total}>
              {everyNode ? (
                <Plural value={total} one="# server is affected:" other="# servers are affected:" />
              ) : (
                <Plural
                  value={total}
                  _0="Every server of the user is affected, also on nodes you cannot see."
                  one="Every server of the user is affected, also on nodes you cannot see. You can see #:"
                  other="Every server of the user is affected, also on nodes you cannot see. You can see #:"
                />
              )}{" "}
              {names.join(", ")}
              {rest > 0 && (
                <>
                  {" "}
                  <Plural value={rest} one="and # more" other="and # more" />
                </>
              )}
            </p>
            {plan?.suspend === false ? (
              <p>
                <Trans>
                  This also lifts suspensions that were set for a single server. Owners and subusers
                  get their access back; no server is started.
                </Trans>
              </p>
            ) : (
              <p>
                <Trans>
                  Running servers are stopped, and every console, file and SFTP session on them ends
                  at once. The owner and subusers can only look at the servers until you unsuspend
                  them.
                </Trans>
              </p>
            )}
            {plan?.suspend === true && plan.already > 0 && (
              <p>
                <Plural
                  value={plan.already}
                  one="# other server is already suspended and stays so."
                  other="# other servers are already suspended and stay so."
                />
              </p>
            )}
            <p>
              <Trans>Either all servers are changed or none.</Trans>
            </p>
          </>
        }
        confirmLabel={plan?.suspend === false ? t`Unsuspend all servers` : t`Suspend all servers`}
        pendingLabel={t`Working…`}
        destructive={plan?.suspend !== false}
        finalFocus={finalFocus}
        failureText={refusal}
        onConfirm={change}
      />
    </div>
  );
}
