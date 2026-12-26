import { useEffect, useState } from "react";

/**
 * A picture that may not load: `src` until it fails, then undefined for the
 * fallback. It is tried again when the browser is back online, and at once
 * when the address changes.
 */
export function useLoadedPicture(src: string | undefined): {
  picture: string | undefined;
  onError: () => void;
} {
  const [failed, setFailed] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (failed === undefined) return undefined;
    const retry = () => setFailed(undefined);
    window.addEventListener("online", retry);
    return () => window.removeEventListener("online", retry);
  }, [failed]);
  return { picture: src === failed ? undefined : src, onError: () => setFailed(src) };
}
