// Admin build allocations (SPEC-0005 D9, D10, AC-33): add from the free
// allocations of the server's node, remove, choose the primary, the
// self-service limit and "force outgoing IP". One PATCH expresses the whole
// change with expected_generation, so there is no state without a primary.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { type FormEvent, useId, useState } from "react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { nodeAllocationsQueryOptions } from "@/features/admin-servers/admin-queries";
import {
  AdminServerSaveRow,
  useSectionDirty,
} from "@/features/admin-servers/admin-server-sections";
import { forcedIpRefusal } from "@/features/admin-servers/lifecycle-model";
import { useServerNode } from "@/features/admin-servers/server-node";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { checkboxClass } from "@/features/eggs/form-fields";
import { formatAddress, MacvlanBadge } from "@/features/servers/server-ui";
import { type AdminServer, ApiError, api, unwrap } from "@/lib/api";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** D10: egress SNAT needs a concrete, non-loopback primary. */
export function canForceOutgoingIp(ip: string | undefined): boolean {
  if (ip === undefined) return false;
  if (ip === "0.0.0.0" || ip === "::") return false;
  return !ip.startsWith("127.");
}

export function AllocationsEditor({
  admin,
  onChanged,
}: {
  admin: AdminServer;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const formId = useId();
  const server = admin.server;
  const current = admin.allocations ?? [];
  const currentPrimary = current.find((allocation) => allocation.primary)?.id ?? null;
  const [remove, setRemove] = useState<Set<string>>(new Set());
  const [add, setAdd] = useState<Set<string>>(new Set());
  const [primary, setPrimary] = useState<string | null>(currentPrimary);
  const [limit, setLimit] = useState(
    admin.allocation_limit === null || admin.allocation_limit === undefined
      ? ""
      : String(admin.allocation_limit),
  );
  const [force, setForce] = useState(admin.force_outgoing_ip === true);
  const node = useServerNode(server);
  const forceRefused = forcedIpRefusal(admin.network_mode ?? "bridge", node);
  const forceStored = admin.force_outgoing_ip === true;
  // One still set can be cleared. On a rootless node it can also stay as it is.
  const forceLocked =
    forceRefused !== undefined && !force && !(forceRefused === "rootless" && forceStored);
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  // Free allocations of the node: admin.nodes.manage (the node page's operation).
  const canListFree = canPerform(user, "admin.nodes.manage", server);
  const free = useInfiniteQuery({
    ...nodeAllocationsQueryOptions(server.node_id, { ip: "", port: "", assigned: "free" }),
    enabled: canListFree,
  });
  const freeAllocations = (free.data?.pages.flatMap((page) => page.data) ?? []).filter(
    (allocation) => allocation.held_by_server_id === null,
  );

  const kept = current.filter((allocation) => !remove.has(allocation.id));
  const added = freeAllocations.filter((allocation) => add.has(allocation.id));
  const result = [...kept, ...added];
  const primaryIp = result.find((allocation) => allocation.id === primary)?.ip;
  // Keep the chosen primary inside the resulting set.
  const effectivePrimary = result.some((allocation) => allocation.id === primary)
    ? primary
    : (result[0]?.id ?? null);

  const limitNumber = limit.trim() === "" ? null : Number(limit);
  const limitInvalid =
    limitNumber !== null &&
    (!Number.isInteger(limitNumber) || limitNumber < 0 || limitNumber > 100);
  const forceInvalid = force && !canForceOutgoingIp(primaryIp);
  const running = server.runtime_state === "running" || server.runtime_state === "starting";
  const dirty =
    add.size > 0 ||
    remove.size > 0 ||
    effectivePrimary !== currentPrimary ||
    limitNumber !== (admin.allocation_limit ?? null) ||
    force !== (admin.force_outgoing_ip === true);
  useSectionDirty(dirty);

  function errorText(pointer: string): string | undefined {
    if (pointer === "/primary_id") return t`Choose one of the server's allocations as the primary.`;
    if (pointer === "/allocation_limit")
      return t`Enter a whole number from 0 to 100, or leave it empty.`;
    if (pointer === "/force_outgoing_ip") {
      return t`Forcing the outgoing IP needs a primary allocation on a concrete address that is not loopback, and a node whose Docker runs as root.`;
    }
    // The whole set would exceed the server maximum (100, D9).
    if (pointer === "/add_ids") return t`A server can have at most 100 allocations.`;
    if (/^\/(add_ids|remove_ids)\/\d+$/.test(pointer)) {
      return t`One of the chosen allocations cannot be used for this server.`;
    }
    return undefined;
  }

  const limitId = `${formId}-limit`;
  const forceId = `${formId}-force`;
  const assignedId = `${formId}-assigned`;
  const addId = `${formId}-add`;
  const primaryError = errors.get("/primary_id");
  const totalError = errors.get("/add_ids");
  const itemError = [...errors.keys()].some((pointer) =>
    /^\/(add_ids|remove_ids)\/\d+$/.test(pointer),
  )
    ? errorText("/add_ids/0")
    : undefined;
  const addError = [totalError, itemError].filter((text) => text !== undefined).join(" ");

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setFormError(undefined);
    const local = new Map<string, string>();
    if (limitInvalid) local.set("/allocation_limit", errorText("/allocation_limit") ?? "");
    if (forceInvalid) local.set("/force_outgoing_ip", errorText("/force_outgoing_ip") ?? "");
    setErrors(local);
    if (local.size > 0) {
      document.getElementById(limitInvalid ? limitId : forceId)?.focus();
      return;
    }
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/application/servers/{server_id}/allocations", {
          params: { path: { server_id: server.id } },
          body: {
            expected_generation: admin.generation ?? server.generation ?? 0,
            add_ids: [...add],
            remove_ids: [...remove],
            ...(effectivePrimary !== currentPrimary ? { primary_id: effectivePrimary } : {}),
            allocation_limit: limitNumber,
            force_outgoing_ip: force,
          },
        }),
      );
      setRemove(new Set());
      setAdd(new Set());
      setStatus(
        running
          ? t`Allocations saved. Restart the server to apply them.`
          : t`Allocations saved. They apply at the next start.`,
      );
      await onChanged();
      await free.refetch();
    } catch (error) {
      const mapped = pointerErrors(error, errorText);
      setErrors(mapped.errors);
      const pointers = [...mapped.errors.keys()];
      if (mapped.errors.has("/primary_id")) document.getElementById(assignedId)?.focus();
      else if (pointers.some((pointer) => /^\/(add_ids|remove_ids)(\/|$)/.test(pointer))) {
        document.getElementById(addId)?.focus();
      } else if (mapped.errors.has("/allocation_limit")) document.getElementById(limitId)?.focus();
      else if (mapped.errors.has("/force_outgoing_ip")) document.getElementById(forceId)?.focus();
      if (error instanceof ApiError && error.code === "conflict" && mapped.errors.size === 0) {
        setFormError(t`The server was changed in the meantime. Reload the page and try again.`);
      } else if (mapped.errors.size === 0 || mapped.unmapped) {
        setFormError(failureText(i18n, error, t`The allocations could not be saved. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <PreviewSection
      // Not "Ports" in any language: the server's own ports have that name on the same page.
      title={t({ message: "Allocations", context: "admin server section" })}
      className="overflow-visible"
    >
      <form className="flex flex-col gap-5" onSubmit={(event) => void submit(event)} noValidate>
        <fieldset
          id={assignedId}
          tabIndex={-1}
          aria-describedby={primaryError !== undefined ? `${assignedId}-error` : undefined}
          className="flex min-w-0 flex-col gap-2 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <legend className="mb-2 text-sm leading-none font-medium">{t`Assigned allocations`}</legend>
          {current.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              <Trans>
                None. Without allocations the server is reachable only over the node's bridge.
              </Trans>
            </p>
          ) : (
            <>
              <p className="text-sm text-muted-foreground">
                <Trans>
                  The selected radio button marks the primary allocation players connect to.
                </Trans>
              </p>
              {/* One grid for all rows, so aliases, states and "Remove" stand in columns. */}
              <ul className="divide-y border-y sm:grid sm:grid-cols-[auto_minmax(0,1fr)_auto_auto]">
                {current.map((allocation) => {
                  const address = formatAddress(allocation.ip, allocation.port);
                  const removing = remove.has(allocation.id);
                  return (
                    <li
                      key={allocation.id}
                      className="flex min-h-11 flex-wrap items-center gap-x-4 gap-y-1 py-1 sm:col-span-full sm:grid sm:grid-cols-subgrid"
                    >
                      <label className="flex min-h-8 min-w-0 items-center gap-2 text-sm pointer-coarse:min-h-11">
                        <input
                          type="radio"
                          name={`${formId}-primary`}
                          className={checkboxClass}
                          checked={effectivePrimary === allocation.id}
                          disabled={removing}
                          onChange={() => setPrimary(allocation.id)}
                        />
                        <span translate="no" className="tabular-nums font-mono break-all">
                          {address}
                        </span>
                        <span className="sr-only">{t`primary`}</span>
                      </label>
                      <span className="min-w-0 text-sm wrap-anywhere text-muted-foreground max-sm:ps-6 max-sm:empty:hidden">
                        {allocation.alias}
                      </span>
                      <span className="flex flex-wrap items-center gap-2 max-sm:empty:hidden">
                        <MacvlanBadge kind={allocation.kind} />
                        {/* What the node said last is not what is true now (network-page.tsx). */}
                        {allocation.running &&
                          (server.node_online ? (
                            <Badge dot tone="success">{t`In use by the running server`}</Badge>
                          ) : (
                            <Badge dot tone="neutral">{t`Use unknown`}</Badge>
                          ))}
                      </span>
                      <label className="flex min-h-8 items-center gap-2 text-sm max-sm:ms-auto pointer-coarse:min-h-11">
                        <input
                          type="checkbox"
                          className={checkboxClass}
                          checked={removing}
                          onChange={(event) => {
                            const next = new Set(remove);
                            if (event.currentTarget.checked) next.add(allocation.id);
                            else next.delete(allocation.id);
                            setRemove(next);
                          }}
                          aria-label={t`Remove ${address}`}
                        />
                        <Trans>Remove</Trans>
                      </label>
                    </li>
                  );
                })}
              </ul>
            </>
          )}
          {primaryError !== undefined && (
            <p id={`${assignedId}-error`} className="text-sm break-words text-destructive">
              {primaryError}
            </p>
          )}
        </fieldset>

        <fieldset
          id={addId}
          tabIndex={-1}
          aria-describedby={addError !== "" ? `${addId}-error` : undefined}
          className="flex min-w-0 flex-col gap-2 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <legend className="mb-2 text-sm leading-none font-medium">{t`Add free allocations of the node`}</legend>
          {!canListFree ? (
            <p className="text-sm text-muted-foreground">
              <Trans>You need permission to manage nodes to see their free allocations.</Trans>
            </p>
          ) : free.isPending ? (
            <p role="status" className="text-sm text-muted-foreground">
              {t`Loading the free allocations…`}
            </p>
          ) : free.isError && free.data === undefined ? (
            <p className="text-sm text-destructive">
              {failureText(i18n, free.error, t`The free allocations could not be loaded.`)}
            </p>
          ) : freeAllocations.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              <Trans>
                The node has no free allocations. Create some on the node's allocation page.
              </Trans>
            </p>
          ) : (
            <ul className="grid max-h-72 gap-x-6 gap-y-1 overflow-y-auto overscroll-contain rounded-lg border px-3 py-2 sm:grid-cols-2">
              {freeAllocations.map((allocation) => {
                const address = formatAddress(allocation.ip, allocation.port);
                return (
                  <li key={allocation.id}>
                    <label className="flex min-h-7 min-w-0 items-center gap-2 text-sm pointer-coarse:min-h-11">
                      <input
                        type="checkbox"
                        className={checkboxClass}
                        checked={add.has(allocation.id)}
                        onChange={(event) => {
                          const next = new Set(add);
                          if (event.currentTarget.checked) next.add(allocation.id);
                          else next.delete(allocation.id);
                          setAdd(next);
                        }}
                      />
                      <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">
                        <span translate="no" className="tabular-nums font-mono break-all">
                          {address}
                        </span>
                        {allocation.alias !== null && (
                          <span className="wrap-anywhere text-muted-foreground">
                            {allocation.alias}
                          </span>
                        )}
                      </span>
                    </label>
                  </li>
                );
              })}
            </ul>
          )}
          {canListFree && free.hasNextPage && (
            <LoadMoreButton pending={free.isFetchingNextPage} onLoad={free.fetchNextPage}>
              <Trans>Load more free allocations</Trans>
            </LoadMoreButton>
          )}
          {canListFree && free.isFetchNextPageError && (
            <p className="text-sm text-destructive">
              {failureText(i18n, free.error, t`The free allocations could not be loaded.`)}
            </p>
          )}
          {addError !== "" && (
            <p id={`${addId}-error`} className="text-sm break-words text-destructive">
              {addError}
            </p>
          )}
          {added.length > 0 && (
            <fieldset className="flex flex-col gap-1">
              <legend className="text-sm">{t`Make an added allocation primary`}</legend>
              {added.map((allocation) => (
                <label key={allocation.id} className="flex items-center gap-2 text-sm">
                  <input
                    type="radio"
                    name={`${formId}-primary`}
                    className={checkboxClass}
                    checked={effectivePrimary === allocation.id}
                    onChange={() => setPrimary(allocation.id)}
                  />
                  <span translate="no" className="tabular-nums font-mono break-all">
                    {formatAddress(allocation.ip, allocation.port)}
                  </span>
                </label>
              ))}
            </fieldset>
          )}
        </fieldset>

        <div className="grid min-w-0 gap-5 lg:grid-cols-2 lg:gap-x-8">
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={limitId}>{t`Allocation limit for the owner`}</Label>
            <Input
              id={limitId}
              inputMode="numeric"
              value={limit}
              onChange={(event) => setLimit(event.currentTarget.value)}
              className="h-10"
              aria-invalid={errors.has("/allocation_limit")}
              aria-describedby={`${limitId}-hint${errors.has("/allocation_limit") ? ` ${limitId}-error` : ""}`}
            />
            <p id={`${limitId}-hint`} className="text-sm text-muted-foreground">
              <Trans>
                How many allocations the owner and subusers may have in total, the primary included
                (0 to 100). Empty: they cannot add any themselves. Admin additions are not limited.
              </Trans>
            </p>
            {errors.has("/allocation_limit") && (
              <p id={`${limitId}-error`} className="text-sm text-destructive">
                {errors.get("/allocation_limit")}
              </p>
            )}
          </div>

          <div className="flex min-w-0 flex-col gap-1 lg:pt-8">
            <Label htmlFor={forceId} className="w-fit cursor-pointer leading-snug">
              <input
                id={forceId}
                type="checkbox"
                className={checkboxClass}
                checked={force}
                disabled={forceLocked}
                onChange={(event) => setForce(event.currentTarget.checked)}
                aria-invalid={errors.has("/force_outgoing_ip")}
                aria-describedby={`${forceId}-hint${errors.has("/force_outgoing_ip") ? ` ${forceId}-error` : ""}`}
              />
              {t`Force the outgoing IP`}
            </Label>
            <p id={`${forceId}-hint`} className="ps-6 text-sm text-muted-foreground">
              {forceRefused === "rootless" ? (
                forceStored ? (
                  <Trans>
                    Not available on this node, because its Docker runs without root rights. The
                    server does not start until this is off.
                  </Trans>
                ) : (
                  <Trans>
                    Not available on this node, because its Docker runs without root rights.
                  </Trans>
                )
              ) : forceRefused === "mode" ? (
                <Trans>
                  Not available with the network mode of this server. The mode is on the Startup
                  tab.
                </Trans>
              ) : (
                <Trans>
                  Traffic from the server leaves the node from the primary allocation's address.
                  Needs a primary on a concrete address that is not loopback; only that address
                  family is forced.
                </Trans>
              )}
            </p>
            {errors.has("/force_outgoing_ip") && (
              <p id={`${forceId}-error`} className="text-sm break-words text-destructive">
                {errors.get("/force_outgoing_ip")}
              </p>
            )}
          </div>
        </div>

        {formError !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {formError}
          </p>
        )}
        <AdminServerSaveRow dirty={dirty}>
          <Button
            type="submit"
            variant={dirty ? "default" : "outline"}
            aria-busy={pending}
            aria-disabled={pending}
          >
            {pending ? <Trans>Saving…</Trans> : <Trans>Save allocations</Trans>}
          </Button>
          {running && (
            <p className="text-sm text-muted-foreground">
              <Trans>The server is running: changes apply after a restart.</Trans>
            </p>
          )}
        </AdminServerSaveRow>
        <p role="status" className="text-sm empty:sr-only">
          {status}
        </p>
      </form>
    </PreviewSection>
  );
}
