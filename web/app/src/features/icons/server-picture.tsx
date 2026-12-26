// TASK-0571: a server's own picture, on its settings page
// (server.settings.change_icon).
import { useLingui } from "@lingui/react/macro";
import { PanelHead, SettingsPanel } from "@/components/layout/settings-layout";
import { serverIconSrc } from "@/features/icons/icon-api";
import { PictureField } from "@/features/icons/picture-field";
import { useRefreshPictures } from "@/features/icons/use-refresh-pictures";
import type { Server } from "@/lib/api";

export function ServerPictureSection({ server }: { server: Server }) {
  const { t } = useLingui();
  const refresh = useRefreshPictures();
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
          onChanged={refresh}
        />
      </SettingsPanel>
    </section>
  );
}
