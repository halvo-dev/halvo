// Fetches an egg's source again (refreshEgg) and opens the result as an import
// preview: nothing is saved before the admin confirms it there.
import { Trans } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { RefreshCwIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { Button } from "@/components/ui/button";
import { eggKeys } from "@/features/eggs/egg-queries";
import { useImportErrorText } from "@/features/eggs/import-errors";
import { api, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";

export function RefreshEggButton({
  eggId,
  variant,
  label,
  children,
}: {
  eggId: string;
  variant?: "outline" | "default";
  /** Accessible name when the content alone is not enough, e.g. in a list. */
  label?: string;
  children: ReactNode;
}) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const errorText = useImportErrorText();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);

  async function refresh() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    await attempt(
      async () => {
        const preview = await unwrap(
          api.POST("/api/application/eggs/{egg_id}/refresh", {
            params: { path: { egg_id: eggId } },
          }),
        );
        queryClient.setQueryData(eggKeys.preview(preview.id), preview);
        await navigate({ to: "/admin/eggs/import", search: { preview: preview.id, egg: eggId } });
      },
      {
        onError: (failure) => setError(errorText(failure)),
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <div className="flex max-w-sm flex-col gap-2">
      <Button
        variant={variant ?? "outline"}
        aria-label={label}
        aria-busy={pending}
        aria-disabled={pending}
        onClick={() => void refresh()}
      >
        <RefreshCwIcon aria-hidden="true" />
        {pending ? <Trans>Fetching the source…</Trans> : children}
      </Button>
      {error !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}
