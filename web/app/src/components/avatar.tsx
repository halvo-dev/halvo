// The picture of an account (TASK-0601): in the shell, the account page, the
// user page, the subusers and the activity. The panel names the address
// (`avatar_url`), the app never builds one. Without a picture, and for one that
// does not load, the initials show in the same circle, so nothing moves.
// Decorative: the name always stands beside it.
import { useState } from "react";
import { useLoadedPicture } from "@/lib/loaded-picture";
import { cn } from "@/lib/utils";

/** One size per place. */
const SIZES = {
  /** 20 px: the actor inside a sentence or a detail line. */
  xs: { pixels: 20, className: "size-5 text-[0.5625rem]" },
  /** 28 px: the account button in the header. */
  sm: { pixels: 28, className: "size-7 text-[0.6875rem]" },
  /** 36 px: list rows and the account block of the sidebar. */
  md: { pixels: 36, className: "size-9 text-xs" },
  /** 40 px: beside a page title. */
  lg: { pixels: 40, className: "size-10 text-sm" },
  /** 56 px: the head of the account page. */
  xl: { pixels: 56, className: "size-14 text-lg" },
} as const;

export type AvatarSize = keyof typeof SIZES;

/** Up to two letters of a username or an email address ("anna.berg@…" → "AB"). */
export function avatarInitials(name: string): string {
  const local = name.split("@")[0] ?? name;
  const parts = local.split(/[._\-+\s]+/).filter((part) => part !== "");
  const letters =
    parts.length >= 2
      ? parts.slice(0, 2).map((part) => [...part][0])
      : [...(parts[0] ?? "")].slice(0, 2);
  return letters.join("").toLocaleUpperCase() || "?";
}

export function Avatar({
  name,
  src,
  size: sizeProp,
  own,
  className,
}: {
  /** Username or email address; nothing yet while the session loads. */
  name: string | undefined;
  /** `avatar_url` as the panel delivered it. */
  src: string | null | undefined;
  size?: AvatarSize;
  /** The signed-in account in the shell: initials on the accent colour. */
  own?: boolean;
  className?: string;
}) {
  const size = SIZES[sizeProp ?? "md"];
  const { picture, onError } = useLoadedPicture(src ?? undefined);
  // The initials stay until the picture is there; a transparent one covers them.
  const [loaded, setLoaded] = useState<string | undefined>(undefined);
  const shown = picture !== undefined && loaded === picture;
  return (
    <span
      data-slot="avatar"
      data-picture={shown ? "" : undefined}
      aria-hidden="true"
      translate="no"
      className={cn(
        "relative inline-grid shrink-0 place-items-center overflow-hidden rounded-full leading-none font-semibold select-none",
        own === true
          ? "bg-linear-135 from-cta-hover to-cta font-bold text-cta-foreground forced-colors:border forced-colors:text-[CanvasText]"
          : "border border-border-strong bg-secondary text-foreground",
        size.className,
        className,
      )}
    >
      {name === undefined ? "" : avatarInitials(name)}
      {picture !== undefined && (
        <img
          key={picture}
          src={picture}
          alt=""
          width={size.pixels}
          height={size.pixels}
          decoding="async"
          draggable={false}
          onLoad={() => setLoaded(picture)}
          onError={onError}
          className={cn(
            "absolute inset-0 size-full bg-secondary object-cover",
            !shown && "opacity-0",
          )}
        />
      )}
    </span>
  );
}
