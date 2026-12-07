// TASK-0458: the upload tray (TASK-0444) and its three-choice leave dialog
// are loaded only when needed: on a server's files page, where uploads start,
// or with the first upload. Other pages load none of their chunks. Everything
// that keeps uploads safe (the leave question, the reload warning, the reset
// on sign-out) is in the static `UploadGuard` and works without this chunk.
import { useRouterState } from "@tanstack/react-router";
import {
  type ComponentType,
  lazy,
  Suspense,
  useEffect,
  useState,
  useSyncExternalStore,
} from "react";
import { subscribeUploadSession, trayRequested } from "@/features/files/upload-session";

type TrayModule = typeof import("@/components/upload-tray/upload-tray");

let loaded: TrayModule | undefined;
let loading: Promise<TrayModule> | undefined;

/** Loads the tray's chunk once; a failed load can be tried again. */
export function loadTrayModule(): Promise<TrayModule> {
  loading ??= import("@/components/upload-tray/upload-tray").then(
    (module) => {
      loaded = module;
      return module;
    },
    (error: unknown) => {
      loading = undefined;
      throw error;
    },
  );
  return loading;
}

/** The tray's module once its chunk is in, for the guard's full dialog. */
export function loadedTrayModule(): TrayModule | undefined {
  return loaded;
}

/** Without its chunk the tray stays away; the guard still protects the uploads. */
function NoTray() {
  return null;
}

const UploadTray = lazy(() =>
  loadTrayModule().then(
    (module) => ({ default: module.UploadTray }),
    () => ({ default: NoTray }),
  ),
);

/** Uploads start only on a server's files page (not in the editor below it). */
const FILES_PAGE = /^\/servers\/[^/]+\/files\/?$/;

export function LazyUploadTray() {
  const wanted = useSyncExternalStore(subscribeUploadSession, trayRequested, () => false);
  const onFilesPage = useRouterState({
    select: (state) => FILES_PAGE.test(state.location.pathname),
  });
  // Fetched ahead on the files page, so the tray shows with the first item.
  useEffect(() => {
    if (onFilesPage) void loadTrayModule().catch(() => undefined);
  }, [onFilesPage]);
  return wanted ? <PresentTray /> : null;
}

/**
 * Mounted from the first upload on. A preloaded chunk renders at once (the
 * page makes room for the tray in the same frame); the choice is fixed for the
 * mount, so the tray never remounts and loses its state.
 */
function PresentTray() {
  const [Tray] = useState<ComponentType>(() => loadedTrayModule()?.UploadTray ?? UploadTray);
  return (
    <Suspense fallback={null}>
      <Tray />
    </Suspense>
  );
}
