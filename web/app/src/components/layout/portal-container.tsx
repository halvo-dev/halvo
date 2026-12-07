import { createContext, type RefObject, useContext } from "react";

/**
 * Where floating popups (menus) are portaled to. The app shell points this at an
 * element inside the banner landmark, so open menus are not content outside any
 * landmark (axe `region`). Without a provider, Base UI falls back to <body>.
 */
export const PortalContainerContext = createContext<RefObject<HTMLElement | null> | undefined>(
  undefined,
);

export function usePortalContainer(): RefObject<HTMLElement | null> | undefined {
  return useContext(PortalContainerContext);
}
