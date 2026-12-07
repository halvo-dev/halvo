// TASK-0435: the merged server page reads the server through the client API
// (the frame, the tabs) and, for admins, the admin view through the
// application API. Tests that drive the admin sections serve both from one
// AdminServer, as an admin who does not own the server sees it.
import type { AdminServer } from "@/lib/api";
import { json, onGet } from "@/mocks/http";

/** `GET /api/client/servers/{id}` answered with the admin server's own copy (`access: "admin"`). */
export function clientServerFor(admin: AdminServer | (() => AdminServer)) {
  return onGet("/api/client/servers/{server_id}", () => {
    const current = typeof admin === "function" ? admin() : admin;
    return json({ ...current.server, access: "admin" as const });
  });
}
