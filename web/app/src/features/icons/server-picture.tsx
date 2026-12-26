// TASK-0571: a server's own picture, on its settings page
// (server.settings.change_icon).
import { useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { PanelHead, SettingsPanel } from "@/components/layout/settings-layout";
import { serverIconSrc } from "@/features/icons/icon-api";
import { PictureField } from "@/features/icons/picture-field";
import { serverKeys } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";

export function ServerPictureSection({ server }: { server: Server }) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const src = serverIconSrc(server);
  const own = (server.icon_updated_at ?? null) !== null;
  return (
    <section
      id="server-picture"
      aria-labelledby="server-picture-title"
      className="min-w-0 scroll-mt-6"
    >
      <SettingsPanel>
        <PanelHead id="server-picture-title">{t`Picture`}</PanelHead>
        <PictureField
          target={{ kind: "server", id: server.id }}
          src={src}
          own={own}
          state={
            own
              ? t`This server has its own picture.`
              : src !== undefined
                ? t`This is the picture of its egg.`
                : t`No picture yet; the server shows a drawn tile.`
          }
          onChanged={() => queryClient.invalidateQueries({ queryKey: serverKeys.all })}
        />
      </SettingsPanel>
    </section>
  );
}
