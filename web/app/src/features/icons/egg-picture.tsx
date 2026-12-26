// TASK-0571: the pictures of eggs: a side sheet on the egg page, and on the
// egg list one step that gives every known game without a picture its own.
import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { BoxIcon, ImageIcon } from "lucide-react";
import { type ReactNode, useRef, useState } from "react";
import { SettingsPanel } from "@/components/layout/settings-layout";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import {
  SideSheet,
  SideSheetBody,
  SideSheetContent,
  SideSheetDescription,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { gamePictureFor } from "@/features/icons/game-pictures";
import { fetchIcon, iconSrc } from "@/features/icons/icon-api";
import { PictureField } from "@/features/icons/picture-field";
import { useRefreshPictures } from "@/features/icons/use-refresh-pictures";
import { useFocusKeeper } from "@/lib/action-focus";
import { type EggRecord, type EggSummary, isApiError } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { useLoadedPicture } from "@/lib/loaded-picture";
import { cn } from "@/lib/utils";

/** The panel accepts this many downloads per person in ten minutes. */
export const PICTURES_AT_ONCE = 10;

/** The picture of an egg in a list row; without one the symbol all eggs share. */
export function EggPicture({ egg }: { egg: Pick<EggSummary, "id" | "icon_updated_at"> }) {
  const src = iconSrc({ kind: "egg", id: egg.id }, egg.icon_updated_at);
  const { picture, onError } = useLoadedPicture(src);
  if (picture === undefined) {
    return (
      <span
        aria-hidden="true"
        className="mt-0.5 grid size-[38px] shrink-0 place-items-center rounded-lg bg-primary/10 text-primary"
      >
        <BoxIcon className="size-4" />
      </span>
    );
  }
  return (
    <img
      data-slot="egg-picture"
      src={picture}
      alt=""
      width={38}
      height={38}
      decoding="async"
      draggable={false}
      onError={onError}
      className="mt-0.5 size-[38px] shrink-0 rounded-lg bg-secondary object-cover object-top outline-1 -outline-offset-1 outline-foreground/10 select-none"
    />
  );
}

/** "Picture" in the header of the egg page. */
export function EggPictureSheet({ record }: { record: EggRecord }) {
  const { t } = useLingui();
  const refresh = useRefreshPictures();
  const name = record.definition.name;
  const src = iconSrc({ kind: "egg", id: record.id }, record.icon_updated_at);
  return (
    // Every step inside saves at once, so there is nothing to discard.
    <SideSheet dirty={false}>
      <SideSheetTrigger className={buttonVariants({ variant: "outline" })}>
        <ImageIcon aria-hidden="true" />
        <Trans>Picture</Trans>
      </SideSheetTrigger>
      <SideSheetContent size="md">
        <SideSheetHeader>
          <SideSheetTitle>{t`Picture of ${name}`}</SideSheetTitle>
          <SideSheetDescription>
            <Trans>Every server of this egg shows it, unless it has a picture of its own.</Trans>
          </SideSheetDescription>
        </SideSheetHeader>
        <SideSheetBody>
          <SettingsPanel>
            <PictureField
              target={{ kind: "egg", id: record.id }}
              src={src}
              own={src !== undefined}
              suggestion={gamePictureFor({ name, tags: record.definition.tags })}
              state={
                src === undefined
                  ? t`No picture yet; its servers show a drawn tile.`
                  : t`This is how lists show it.`
              }
              onChanged={refresh}
            />
          </SettingsPanel>
        </SideSheetBody>
      </SideSheetContent>
    </SideSheet>
  );
}

/** Offers the pictures of all known games at once; gone when there is nothing to offer. */
export function MissingPictures({ eggs }: { eggs: readonly EggSummary[] }) {
  const { t } = useLingui();
  const refresh = useRefreshPictures();
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<ReactNode>(undefined);
  // The offer goes away together with its button once every picture is there.
  const resultRef = useRef<HTMLParagraphElement>(null);
  const keeper = useFocusKeeper(resultRef);
  const open = eggs.flatMap((egg) => {
    const picture = iconSrc({ kind: "egg", id: egg.id }, egg.icon_updated_at);
    const game = picture === undefined ? gamePictureFor(egg) : undefined;
    return game === undefined ? [] : [{ egg, game }];
  });
  if (open.length === 0 && result === undefined && !busy) return null;

  async function fetchAll() {
    if (busy) return;
    setBusy(true);
    setResult(undefined);
    let saved = 0;
    let limited = false;
    const failed: string[] = [];
    // One after the other: the panel decodes at most two pictures at a time.
    for (const { egg, game } of open.slice(0, PICTURES_AT_ONCE)) {
      try {
        await fetchIcon({ kind: "egg", id: egg.id }, game.url);
        saved += 1;
      } catch (error) {
        if (isApiError(error, "rate_limited")) {
          limited = true;
          break;
        }
        failed.push(egg.name);
      }
    }
    await refresh();
    const names = failed.join(", ");
    setResult(
      <>
        {t`${plural(saved, { one: "# picture was saved.", other: "# pictures were saved." })}`}
        {failed.length > 0 && <> {t`Not downloaded: ${names}.`}</>}
        {(limited || open.length > PICTURES_AT_ONCE) && (
          <> {t`The rest can follow in ten minutes.`}</>
        )}
      </>,
    );
    setBusy(false);
  }

  const count = open.length;
  return (
    <div data-missing-pictures={count} className="flex min-w-0 flex-col gap-2" {...keeper}>
      {count > 0 && (
        <Callout
          variant="info"
          icon={<ImageIcon aria-hidden="true" />}
          title={t`${plural(count, {
            one: "There is a game picture for # egg",
            other: "There are game pictures for # eggs",
          })}`}
          description={
            <Trans>
              The panel downloads the official pictures once, from Steam, Microsoft or GitHub, and
              keeps its own copy. Servers of these eggs then show them.
            </Trans>
          }
          actions={
            <Button
              variant="outline"
              aria-busy={busy}
              aria-disabled={busy || undefined}
              onClick={() => void fetchAll()}
            >
              {busy ? <Trans>Downloading…</Trans> : <Trans>Use the pictures</Trans>}
            </Button>
          }
        />
      )}
      <p
        ref={resultRef}
        role="status"
        tabIndex={-1}
        className={cn("text-sm break-words text-muted-foreground empty:sr-only", headingFocusClass)}
      >
        {result}
      </p>
    </div>
  );
}
