// One power request per server at a time, wherever it was sent from. Every
// server tab mounts its own header, and the server list has its own toggle, so
// "a command is on its way" cannot live in one of them: it is a mutation in the
// query client, found by the server's ID.
import { type QueryClient, useMutationState } from "@tanstack/react-query";
import { api, unwrap } from "@/lib/api";

export type PowerAction = "start" | "stop" | "restart" | "kill";

const powerKey = (serverId: string) => ["server-power", serverId] as const;

export interface PowerRequest {
  action: PowerAction;
  status: "pending" | "success" | "error" | "idle";
  /** Tells two requests of the same server apart. */
  submittedAt: number;
  error: unknown;
  /** Sent by the server page's own power group, whose refusals `PowerFailure` shows. */
  header: boolean;
  /** The server's last command when this one was sent. */
  previousId: string | null | undefined;
}

/** Who sent a request; places that say a refusal themselves leave it out. */
interface PowerOrigin {
  header: boolean;
  previousId: string | null;
}

/** Whether a power request for this server is still unanswered. */
export function isPowerPending(queryClient: QueryClient, serverId: string): boolean {
  return queryClient.isMutating({ mutationKey: powerKey(serverId), exact: true }) > 0;
}

/** Forgets this server's answered requests, so a refusal is no longer shown. */
export function dropPowerRequests(queryClient: QueryClient, serverId: string): void {
  const cache = queryClient.getMutationCache();
  for (const request of cache.findAll({ mutationKey: powerKey(serverId), exact: true })) {
    if (request.state.status !== "pending") cache.remove(request);
  }
}

/** Sends one power command; the caller checks `isPowerPending` first. */
export function sendPower(
  queryClient: QueryClient,
  serverId: string,
  action: PowerAction,
  origin?: PowerOrigin,
) {
  // The newest request replaces the ones before it.
  dropPowerRequests(queryClient, serverId);
  return queryClient
    .getMutationCache()
    .build(queryClient, {
      mutationKey: powerKey(serverId),
      ...(origin !== undefined ? { meta: { ...origin } } : {}),
      // A refusal stays until it is dismissed or replaced; one entry per server.
      gcTime: Number.POSITIVE_INFINITY,
      mutationFn: (chosen: PowerAction) =>
        unwrap(
          api.POST("/api/client/servers/{server_id}/power", {
            params: { path: { server_id: serverId } },
            body: { action: chosen },
          }),
        ),
      // Offline it fails at once, like every other command, instead of waiting
      // for the network and starting the server at some later time.
      networkMode: "always",
      retry: false,
    })
    .execute(action);
}

/** The newest power request for this server, sent by whatever part of the app. */
export function usePowerRequest(serverId: string): PowerRequest | undefined {
  const requests = useMutationState<PowerRequest>({
    filters: { mutationKey: powerKey(serverId), exact: true },
    select: ({ state, meta }) => ({
      action: state.variables as PowerAction,
      status: state.status,
      submittedAt: state.submittedAt,
      error: state.error,
      header: meta?.header === true,
      previousId: meta?.previousId as string | null | undefined,
    }),
  });
  return requests.at(-1);
}
