import { useQueryClient } from "@tanstack/react-query";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { eggKeys } from "@/features/eggs/egg-queries";
import { serverKeys } from "@/features/servers/server-queries";

/** After a change of a picture: the eggs, and every list that shows servers. */
export function useRefreshPictures(): () => Promise<unknown> {
  const queryClient = useQueryClient();
  return () =>
    Promise.all(
      [eggKeys.all, serverKeys.all, adminKeys.allServers].map((queryKey) =>
        queryClient.invalidateQueries({ queryKey }),
      ),
    );
}
