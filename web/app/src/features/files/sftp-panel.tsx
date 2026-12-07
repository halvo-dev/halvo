import { queryOptions } from "@tanstack/react-query";
import { api, type Schemas, unwrap } from "@/lib/api";

export type SftpDetails = Schemas["SftpDetails"];

export function sftpQueryOptions(serverId: string) {
  return queryOptions({
    queryKey: ["servers", "detail", serverId, "sftp"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/sftp", {
          params: { path: { server_id: serverId } },
        }),
      ),
    retry: false,
  });
}

/** `host:port`, with an IPv6 literal in brackets (D37). */
export function sftpAddress(host: string, port: number): string {
  return host.includes(":") ? `[${host}]:${port}` : `${host}:${port}`;
}
