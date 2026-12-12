// Admin export of another user's account data (TASK-0490 AC-04; FT-P1 admin
// part, PRIV-NC). Offered with admin.users.export only, like the own export on
// `/account` (export-account-section.tsx): the sudo confirmation (D9,
// `sudo.run`), then GET /api/application/users/{user_id}/export and a local
// JSON file. The export is never kept in React Query, state or storage. The
// panel decides every request (permission, sudo, the shared hourly budget,
// dominance). A target the visible grants prove not dominated (D25, D52;
// dominance.ts) gets the action unavailable with its reason before sudo, so
// no attempt is spent on a sure refusal; the panel's 403 is still explained.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, DownloadIcon, InfoIcon } from "lucide-react";
import { type ReactNode, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { SectionCard } from "@/features/account/account-ui";
import { roleListQueryOptions } from "@/features/admin-roles/role-queries";
import { provablyNotDominated } from "@/features/admin-users/dominance";
import { useOwnedServers } from "@/features/admin-users/owned-servers";
import type { AdminUser } from "@/features/admin-users/user-queries";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { ApiError, api, type Schemas, unwrap } from "@/lib/api";
import { saveTextFile } from "@/lib/download";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/**
 * The saved file's name: the user name and the export's UTC date, so exports
 * of several users stay apart (the panel's Content-Disposition names only the
 * date). The user name pattern allows nothing unsafe; the replace is a guard.
 */
export function adminExportFileName(username: string, data: Schemas["AccountExport"]): string {
  const day = /^\d{4}-\d{2}-\d{2}/.exec(data.exported_at)?.[0] ?? "export";
  const name = username.replace(/[^A-Za-z0-9_.-]/g, "_");
  return `halvo-account-export-${name}-${day}.json`;
}

type Fetched =
  | { kind: "ok"; data: Schemas["AccountExport"] }
  | { kind: "cancelled" }
  | { kind: "error"; error: unknown };

/** The export after the sudo confirmation (D9); never throws. */
async function fetchExport(sudo: ReturnType<typeof useSudo>, userId: string): Promise<Fetched> {
  try {
    const data = await sudo.run(() =>
      unwrap(
        api.GET("/api/application/users/{user_id}/export", {
          params: { path: { user_id: userId } },
        }),
      ),
    );
    return { kind: "ok", data };
  } catch (error) {
    // A closed confirmation exports nothing and is no failure.
    return error instanceof SudoCancelled ? { kind: "cancelled" } : { kind: "error", error };
  }
}

type Outcome =
  | { kind: "done"; redacted: boolean }
  | { kind: "failed"; message: ReactNode }
  | undefined;

export function ExportUserSection({ target }: { target: AdminUser }) {
  const { t, i18n } = useLingui();
  const current = useCurrentUser();
  const sudo = useSudo();
  const reasonId = useId();
  const buttonRef = useRef<HTMLButtonElement>(null);
  const [pending, setPending] = useState(false);
  const [outcome, setOutcome] = useState<Outcome>(undefined);
  // What the dominance check can see: the roles (admin.roles.read) and the
  // target's servers in the caller's node scope (admin.servers.read).
  const roles = useQuery({
    ...roleListQueryOptions,
    enabled: target.roles.length > 0 && canPerform(current, "admin.roles.read"),
  });
  const owned = useOwnedServers(target.id);

  // SPEC-0010 D53: offered with the grant only; the own data is exported in
  // the account settings, where the page already sends the own account.
  if (!canPerform(current, "admin.users.export") || current?.id === target.id) return null;
  const seesIps = canPerform(current, "admin.activity.ips");
  const username = target.username;
  const refused = provablyNotDominated({
    actor:
      current?.root_admin === true
        ? { root: true, grants: [], auth_version: 0 }
        : current?.adminGrants,
    target,
    roles: roles.data,
    serverNodes: owned.servers?.map((server) => server.node_id),
    serverKey: "admin.servers.delete",
  });

  async function download() {
    if (pending || refused) return;
    setPending(true);
    setOutcome(undefined);
    const result = await fetchExport(sudo, target.id);
    if (result.kind === "ok") {
      saveTextFile(
        adminExportFileName(username, result.data),
        JSON.stringify(result.data, null, 2),
        "application/json;charset=utf-8",
      );
      setOutcome({ kind: "done", redacted: result.data.ip_redacted === true });
    } else if (result.kind === "error") {
      setOutcome({ kind: "failed", message: failure(result.error) });
    }
    setPending(false);
    // Back to the button after the sudo dialog (WCAG 2.4.3).
    buttonRef.current?.focus();
  }

  function failure(error: unknown): ReactNode {
    if (error instanceof ApiError) {
      switch (error.code) {
        case "target_not_dominated":
          return t`You cannot export the data of ${username}: this user holds rights that you do not hold (on some node or server). Only an admin with at least the same rights can export this user.`;
        case "rate_limited": {
          if (error.retryAfterSeconds === undefined) {
            return t`You have used your data exports for this hour (at most 5, your own export included). Try again later.`;
          }
          const wait = formatWait(error.retryAfterSeconds, i18n.locale);
          return t`You have used your data exports for this hour (at most 5, your own export included). Try again in ${wait}.`;
        }
        case "not_found":
          return (
            <Trans>
              This user does not exist (any more).{" "}
              <Link to="/admin/users" className="underline underline-offset-3">
                Back to all users
              </Link>
            </Trans>
          );
      }
    }
    return failureText(
      i18n,
      error,
      t`The data could not be exported. Check your connection and try again.`,
    );
  }

  return (
    <SectionCard
      title={t`Export data`}
      description={
        <>
          <Trans>
            Download a copy of the data the panel stores about this user as a JSON file, for example
            to answer a request for access to personal data. Passwords, keys and other secrets are
            never part of it. Every export is recorded in the activity log.
          </Trans>
          {!seesIps && !refused && (
            <>
              {" "}
              <Trans>
                You do not have permission to see IP addresses, so the export hides the IP addresses
                of sessions, activity and API keys (including their allowlists). Addresses of server
                allocations in activity events stay.
              </Trans>
            </>
          )}
        </>
      }
    >
      <div role="status" aria-live="polite" className="flex flex-col gap-2 empty:sr-only">
        {outcome?.kind === "done" && (
          <p className="text-sm break-words">
            <Trans>
              The data of {username} was exported. Keep the file safe: it contains personal data.
            </Trans>
          </p>
        )}
        {outcome?.kind === "done" && outcome.redacted && (
          <p className="flex items-start gap-2 text-sm break-words">
            <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-info" />
            <span className="min-w-0">
              <Trans>
                The export hides the IP addresses of sessions, activity and API keys (including
                their allowlists) because you do not have permission to see them. Addresses of
                server allocations in activity events stay in the file.
              </Trans>
            </span>
          </p>
        )}
      </div>
      {outcome?.kind === "failed" && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription className="break-words">{outcome.message}</AlertDescription>
        </Alert>
      )}
      {refused && (
        // D25, D52: the panel would refuse; said before any sudo or attempt.
        <p id={reasonId} className="text-sm break-words">
          {target.root_admin ? (
            <Trans>This user is a root admin. Only root admins can export their data.</Trans>
          ) : (
            <Trans>
              You cannot export the data of this user: they hold rights that you do not hold (on
              some node or server).
            </Trans>
          )}
        </p>
      )}
      {/* aria-disabled, not disabled: a disabled button would drop the focus
          and hide the reason from keyboard users (DESIGN.md, Button). */}
      <Button
        ref={buttonRef}
        type="button"
        variant="outline"
        className="self-start"
        aria-busy={pending}
        aria-disabled={pending || refused}
        aria-describedby={refused ? reasonId : undefined}
        onClick={() => void download()}
      >
        <DownloadIcon aria-hidden="true" />
        {pending ? <Trans>Preparing the export…</Trans> : <Trans>Export data</Trans>}
      </Button>
    </SectionCard>
  );
}
