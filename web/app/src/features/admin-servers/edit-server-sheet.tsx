// TASK-0321 AC-01: "Edit" from a row of /admin/servers. The same DetailsForm
// as the admin server page (name, description, external ID, owner), in a side
// sheet (patterns.md "Edit flow": a sheet asks before it drops unsaved
// changes; a dialog would not). The AdminServer carries hidden variable values
// (S-13), so it is read here while the sheet is open and never enters the
// shared query cache.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import {
  SideSheet,
  SideSheetBody,
  SideSheetContent,
  SideSheetDescription,
  SideSheetHeader,
  SideSheetTitle,
} from "@/components/ui/side-sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { DetailsForm } from "@/features/admin-servers/details-form";
import { type AdminServer, api, unwrap } from "@/lib/api";

type Loaded =
  | { status: "pending" }
  | { status: "error"; error: unknown }
  | { status: "success"; data: AdminServer };

/** Reads the AdminServer while `enabled`; answers of an older request are dropped. */
function useSheetAdminServer(serverId: string, enabled: boolean) {
  const [state, setState] = useState<Loaded>({ status: "pending" });
  const generation = useRef(0);
  const load = useCallback(async () => {
    generation.current += 1;
    const mine = generation.current;
    try {
      const data = await unwrap(
        api.GET("/api/application/servers/{server_id}", {
          params: { path: { server_id: serverId } },
        }),
      );
      if (mine === generation.current) setState({ status: "success", data });
    } catch (error) {
      if (mine === generation.current) setState({ status: "error", error });
    }
  }, [serverId]);
  useEffect(() => {
    if (!enabled) return;
    setState({ status: "pending" });
    void load();
    return () => {
      generation.current += 1;
    };
  }, [enabled, load]);
  return { state, reload: load };
}

export function EditServerSheet({
  serverId,
  serverName,
  open,
  onOpenChange,
  finalFocus,
}: {
  serverId: string;
  serverName: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** The row's menu button: the focus goes back there. */
  finalFocus: RefObject<HTMLButtonElement | null>;
}) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const { state, reload } = useSheetAdminServer(serverId, open);
  const header = (
    <SideSheetHeader>
      <SideSheetTitle>{t`Edit ${serverName}`}</SideSheetTitle>
      <SideSheetDescription>
        <Trans>The same details as on the server's admin page.</Trans>
      </SideSheetDescription>
    </SideSheetHeader>
  );

  async function changed() {
    await reload();
    // The list shows the new name; the admin page reads its own copy.
    await queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
  }

  return (
    <SideSheet open={open} onOpenChange={onOpenChange}>
      <SideSheetContent size="md" finalFocus={finalFocus} data-edit-server={serverId}>
        {state.status === "success" ? (
          <DetailsForm
            key={state.data.server.id}
            admin={state.data}
            onChanged={changed}
            surface="sheet"
            header={header}
          />
        ) : (
          <>
            {header}
            <SideSheetBody>
              {state.status === "pending" ? (
                <div aria-busy="true" className="flex flex-col gap-4">
                  <p role="status" className="sr-only">
                    {t`Loading the server…`}
                  </p>
                  <Skeleton className="h-10 w-full" />
                  <Skeleton className="h-10 w-full" />
                  <Skeleton className="h-20 w-full" />
                </div>
              ) : (
                <LoadError
                  title={<Trans>The server could not be loaded</Trans>}
                  error={state.error}
                  onRetry={() => void reload()}
                />
              )}
            </SideSheetBody>
          </>
        )}
      </SideSheetContent>
    </SideSheet>
  );
}
