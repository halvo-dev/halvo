// SPEC-0013 D10–D12, D34, D35 (TASK-0125, TASK-0572, P-UI-04): the egg feature dialogs.
// The daemon only reports that a console line matched a fixed pattern
// (`feature_detected`, never the line); every action here is an ordinary API
// call with the viewer's own permissions, started only by an explicit click
// (T-E01). Without the permissions a dialog explains whom to ask.
import type { ServerFeatureDetectedFeature, ServerStatusState } from "@halvo/ws-types";
import type { I18n } from "@lingui/core";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, PuzzleIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { isDaemonError } from "@/features/files/daemon";
import { fileErrorMessage } from "@/features/files/file-messages";
import { FilesApi } from "@/features/files/files-api";
import { type FilesAccess, FilesTokenSource } from "@/features/files/files-token";
import { sendPower } from "@/features/servers/power-request";
import { serverKeys } from "@/features/servers/server-queries";
import { startupKeys } from "@/features/startup/startup-page";
import { api, type Server, type ServerStartup, unwrap } from "@/lib/api";
import { selectContents } from "@/lib/copy";
import { failureText } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export type EggFeature = ServerFeatureDetectedFeature;

/** The Minecraft EULA (D12); opened in a new tab, never fetched. */
export const MINECRAFT_EULA_URL = "https://aka.ms/MinecraftEULA";
/** Where a Game Server Login Token is created (D12). */
export const STEAM_GSLT_URL = "https://steamcommunity.com/dev/managegameservers";
/**
 * The Hytale device page (D35, T-E02). The link is this constant plus the
 * encoded code; a URL from the console is never opened.
 */
export const HYTALE_VERIFY_URL =
  "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=";
/** The variables a GSLT dialog may set (D12). */
const GSLT_VARIABLES = ["STEAM_ACC", "GSLT"];

const radioClass = "size-4 shrink-0 accent-primary";

function useFeatureTitle(): (feature: EggFeature) => string {
  const { t } = useLingui();
  return (feature) => {
    switch (feature) {
      case "eula":
        return t`The Minecraft EULA needs to be accepted`;
      case "java_version":
        return t`The server needs a different Java version`;
      case "gsl_token":
        return t`The server needs a Steam Game Server Login Token`;
      case "pid_limit":
        return t`The server reached its process limit`;
      case "steam_disk_space":
        return t`SteamCMD ran out of disk space`;
      case "hytale_oauth":
        return t`The Hytale server needs an account sign-in`;
    }
  };
}

/** Text of a finished action, announced in the notice area. */
export type FeatureOutcome = { feature: EggFeature; text: string };

/**
 * Who may see the Hytale sign-in code (D35(4), T-E02): the owner and subusers
 * with `server.console.command`, so that a tenant's server cannot ask an admin
 * to sign in for it. Admin access is therefore not enough, and neither is
 * being a subuser for someone who holds admin rights: a tenant can add anyone
 * as a subuser by email, without their consent. Until the admin grants are
 * known a subuser counts as an admin.
 */
function maySignIn(user: ReturnType<typeof useCurrentUser>, server: Server): boolean {
  if (!canPerform(user, "server.console.command", server)) return false;
  if (server.access === "owner") return true;
  const grants = user?.adminGrants;
  return (
    server.access === "subuser" &&
    user?.root_admin === false &&
    grants?.root === false &&
    grants.grants.length === 0
  );
}

/**
 * The detected features above the console: each one a notice with a button
 * that opens its dialog, and a button that hides it until the next start (the
 * Hytale sign-in of a viewer who may sign in: until the next code).
 */
export function FeatureNotices({
  server,
  state,
  features,
  userCode,
  onDismiss,
}: {
  server: Server;
  state: ServerStatusState | undefined;
  features: readonly EggFeature[];
  /** The code of `hytale_oauth` (D35). */
  userCode?: string | undefined;
  onDismiss: (feature: EggFeature, untilNextCode?: boolean) => void;
}) {
  const title = useFeatureTitle();
  const signIn = maySignIn(useCurrentUser(), server);
  const noticeText = useNoticeText(signIn);
  /** A viewer who may not sign in gets the Hytale notice only (D35(4)). */
  const hasDialog = (feature: EggFeature) => feature !== "hytale_oauth" || signIn;
  /** Only who may sign in needs a new code; nobody else is disturbed by it. */
  const untilNextCode = (feature: EggFeature) => feature === "hytale_oauth" && signIn;
  // `shown` keeps the content during the closing animation.
  const [open, setOpen] = useState<EggFeature | undefined>(undefined);
  const [shown, setShown] = useState<EggFeature | undefined>(undefined);
  const [outcome, setOutcome] = useState<FeatureOutcome | undefined>(undefined);
  const reviewButtons = useRef(new Map<EggFeature, HTMLButtonElement>());
  // A notice that went away (a reconnect or a new start) closes its dialog:
  // a stale notice never offers an action.
  useEffect(() => {
    if (open === undefined) return;
    if (!features.includes(open) || (open === "hytale_oauth" && !signIn)) setOpen(undefined);
  }, [open, features, signIn]);
  const outcomeRef = useRef<HTMLParagraphElement>(null);
  const finished = useRef(false);
  // rv0125 N1: the notice area is the focus target when the dialog closes
  // because its notice went away (a new start during an in-flight action),
  // so focus never drops to the page; an action that finishes after that
  // moves focus to its outcome.
  const areaRef = useRef<HTMLDivElement>(null);
  const openRef = useRef(open);
  openRef.current = open;
  const [focusOutcome, setFocusOutcome] = useState(0);
  useEffect(() => {
    if (focusOutcome > 0) outcomeRef.current?.focus();
  }, [focusOutcome]);

  return (
    <div className="flex flex-col gap-3">
      {/* Announces a new notice and the outcome of an action (never console text). */}
      <div
        ref={areaRef}
        tabIndex={-1}
        aria-live="polite"
        className="flex flex-col gap-2 outline-none"
        data-feature-area=""
      >
        {features.map((feature) => (
          <Alert key={feature} className="rounded-xl bg-panel px-4 py-3" data-feature={feature}>
            <PuzzleIcon aria-hidden="true" />
            <AlertTitle>{title(feature)}</AlertTitle>
            <AlertDescription className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
              <p>{noticeText(feature)}</p>
              {/* The buttons are shrink-0; max-w-full lets a long label wrap at 320 px. */}
              <div className="flex max-w-full flex-wrap gap-2">
                {/* Outline: the header's power action is the page's one filled button. */}
                {hasDialog(feature) && (
                  <Button
                    size="wrap"
                    variant="outline"
                    className="max-w-full"
                    ref={(element) => {
                      if (element === null) reviewButtons.current.delete(feature);
                      else reviewButtons.current.set(feature, element);
                    }}
                    onClick={() => {
                      finished.current = false;
                      setShown(feature);
                      setOpen(feature);
                    }}
                  >
                    <Trans>Review</Trans>
                  </Button>
                )}
                <Button
                  size="wrap"
                  variant={hasDialog(feature) ? "ghost" : "outline"}
                  className="max-w-full"
                  onClick={() => onDismiss(feature, untilNextCode(feature))}
                >
                  {untilNextCode(feature) ? (
                    <Trans>Hide until the next code</Trans>
                  ) : (
                    <Trans>Hide until the next start</Trans>
                  )}
                </Button>
              </div>
            </AlertDescription>
          </Alert>
        ))}
        {outcome !== undefined && (
          <p
            ref={outcomeRef}
            tabIndex={-1}
            className="text-sm outline-none"
            data-feature-outcome={outcome.feature}
          >
            {outcome.text}
          </p>
        )}
      </div>
      <Dialog
        open={open !== undefined}
        onOpenChange={(next) => {
          if (!next) setOpen(undefined);
        }}
      >
        {shown !== undefined && (
          <FeatureDialog
            server={server}
            state={state}
            feature={shown}
            userCode={signIn ? userCode : undefined}
            title={title(shown)}
            // After an action the notice is gone: focus moves to its outcome.
            finalFocus={() =>
              finished.current
                ? outcomeRef.current
                : (reviewButtons.current.get(shown) ?? areaRef.current ?? true)
            }
            onDone={(text) => {
              const alreadyClosed = openRef.current === undefined;
              finished.current = true;
              setOutcome({ feature: shown, text });
              onDismiss(shown);
              setOpen(undefined);
              if (alreadyClosed) setFocusOutcome((count) => count + 1);
            }}
          />
        )}
      </Dialog>
    </div>
  );
}

function useNoticeText(signIn: boolean): (feature: EggFeature) => string {
  const { t } = useLingui();
  return (feature) => {
    switch (feature) {
      case "eula":
        return t`The server stopped because the Minecraft EULA is not accepted yet.`;
      case "java_version":
        return t`The server software needs a newer Java version than the current image provides.`;
      case "gsl_token":
        return t`The server reported a missing or invalid Steam Game Server Login Token.`;
      case "pid_limit":
        return t`The server could not create more processes or threads.`;
      case "steam_disk_space":
        return t`SteamCMD reported that there is not enough disk space for the game files.`;
      case "hytale_oauth":
        return signIn
          ? t`The server is waiting for a Hytale account sign-in.`
          : t`The server is waiting for its operator to sign in to Hytale. Only the owner and subusers who may send console commands can do that.`;
    }
  };
}

/**
 * The power action that applies a change: a start for a stopped (or stopping) server, else
 * a restart, each with its own permission (D12).
 */
function usePowerAfterChange(server: Server, state: ServerStatusState | undefined) {
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const live = state ?? server.runtime_state;
  // A stopping server is about to be offline: a start applies the change (a
  // restart could be refused while it stops).
  const action: "start" | "restart" =
    live === "offline" || live === "stopping" ? "start" : "restart";
  const allowed = canPerform(
    user,
    action === "start" ? "server.power.start" : "server.power.restart",
    server,
  );
  async function run(): Promise<void> {
    try {
      await sendPower(queryClient, server.id, action);
    } finally {
      await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
    }
  }
  return { action, allowed, run };
}

function FeatureDialog({
  server,
  state,
  feature,
  userCode,
  title,
  finalFocus,
  onDone,
}: {
  server: Server;
  state: ServerStatusState | undefined;
  feature: EggFeature;
  userCode: string | undefined;
  title: string;
  finalFocus: () => HTMLElement | boolean | null;
  onDone: (outcome: string) => void;
}) {
  return (
    <DialogContent size="md" data-feature-dialog={feature} finalFocus={finalFocus}>
      <DialogTitle>{title}</DialogTitle>
      {feature === "eula" && <EulaBody server={server} state={state} onDone={onDone} />}
      {feature === "java_version" && (
        <JavaVersionBody server={server} state={state} onDone={onDone} />
      )}
      {feature === "gsl_token" && <GslTokenBody server={server} state={state} onDone={onDone} />}
      {feature === "pid_limit" && <PidLimitBody server={server} />}
      {feature === "steam_disk_space" && <DiskSpaceBody server={server} />}
      {feature === "hytale_oauth" && <HytaleBody server={server} userCode={userCode} />}
    </DialogContent>
  );
}

function CloseButton({ primary = false }: { primary?: boolean }) {
  return (
    <DialogClose
      render={<Button size="wrap" type="button" variant={primary ? "default" : "outline"} />}
    >
      <Trans>Close</Trans>
    </DialogClose>
  );
}

function ErrorText({ id, text }: { id: string; text: string | undefined }) {
  if (text === undefined) return null;
  return (
    <p id={id} role="alert" className="flex items-start gap-2 text-destructive">
      <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
      <span className="min-w-0 break-words">{text}</span>
    </p>
  );
}

/** Asking someone else: the owner, or an admin (subusers cannot grant themselves rights). */
function AskText({ children }: { children: ReactNode }) {
  return <p className="break-words">{children}</p>;
}

function issueFilesToken(serverId: string) {
  return (access: FilesAccess) =>
    unwrap(
      api.POST("/api/client/servers/{server_id}/files-token", {
        params: { path: { server_id: serverId } },
        body: { access },
      }),
    );
}

/** Which modes of the File API the viewer may use for `eula.txt` (D12, daemon `fs/content`). */
interface EulaRights {
  /** `mode=replace` (server.files.update). */
  update: boolean;
  /** `mode=create` (server.files.create). */
  create: boolean;
}

/**
 * Writes `eula.txt` with `eula=true` through the File API (D12): it replaces
 * the file the server wrote, or creates it, using only the modes `rights`
 * allow. "needs_create" or "needs_update" when the other mode would be
 * needed. The tokens live only for this write (S-13).
 */
async function writeEula(
  serverId: string,
  rights: EulaRights,
): Promise<"done" | "needs_create" | "needs_update"> {
  const fetchToken = issueFilesToken(serverId);
  const read = new FilesTokenSource({ access: "read", fetchToken });
  const write = new FilesTokenSource({ access: "write", fetchToken });
  try {
    await Promise.all([read.renew(), write.renew()]);
    const files = new FilesApi(serverId, read, write, () => fetchToken("read"));
    const body = "eula=true\n";
    if (rights.update) {
      try {
        await files.writeContent({ path: "eula.txt", mode: "replace", body });
        return "done";
      } catch (error) {
        if (!isDaemonError(error, "not_found")) throw error;
        if (!rights.create) return "needs_create";
      }
    }
    try {
      await files.writeContent({ path: "eula.txt", mode: "create", body });
      return "done";
    } catch (error) {
      if (!rights.update && isDaemonError(error, "file_exists")) return "needs_update";
      throw error;
    }
  } finally {
    read.dispose();
    write.dispose();
  }
}

/** A File API failure in the file texts, a panel failure in the problem texts. */
function eulaFailure(i18n: I18n, failure: unknown, fallback: string): string {
  return isDaemonError(failure)
    ? fileErrorMessage(i18n, failure)
    : failureText(i18n, failure, fallback);
}

function EulaBody({
  server,
  state,
  onDone,
}: {
  server: Server;
  state: ServerStatusState | undefined;
  onDone: (outcome: string) => void;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const errorId = useId();
  const power = usePowerAfterChange(server, state);
  // The files token needs server.files.read; the write replaces (update) or
  // creates (create) eula.txt.
  const rights: EulaRights = {
    update: canPerform(user, "server.files.update", server),
    create: canPerform(user, "server.files.create", server),
  };
  const [missing, setMissing] = useState<"create" | "update" | undefined>(undefined);
  const canWrite =
    canPerform(user, "server.files.read", server) &&
    (rights.update || rights.create) &&
    missing === undefined;
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);

  async function accept() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    try {
      const result = await writeEula(server.id, rights);
      if (result !== "done") {
        setMissing(result === "needs_create" ? "create" : "update");
        setPending(false);
        return;
      }
    } catch (failure) {
      setError(eulaFailure(i18n, failure, t`The EULA could not be accepted. Try again.`));
      setPending(false);
      return;
    }
    if (!power.allowed) {
      setPending(false);
      onDone(t`The EULA was accepted. It applies at the next start of the server.`);
      return;
    }
    try {
      await power.run();
      onDone(
        power.action === "start"
          ? t`The EULA was accepted and the server is starting.`
          : t`The EULA was accepted and the server is restarting.`,
      );
    } catch (failure) {
      setError(
        failureText(
          i18n,
          failure,
          power.action === "start"
            ? t`The EULA was accepted, but the server could not be started. Start it yourself.`
            : t`The EULA was accepted, but the server could not be restarted. Restart it yourself.`,
        ),
      );
    } finally {
      setPending(false);
    }
  }

  return (
    <>
      <DialogDescription>
        <Trans>
          Minecraft servers start only after their operator agrees to the Minecraft End User License
          Agreement (EULA).
        </Trans>
      </DialogDescription>
      <p>
        <a
          href={MINECRAFT_EULA_URL}
          target="_blank"
          rel="noopener noreferrer"
          className="font-medium underline underline-offset-4"
        >
          <Trans>Read the Minecraft EULA (opens in a new tab)</Trans>
        </a>
      </p>
      {canWrite ? (
        <p className="break-words">
          {power.allowed
            ? power.action === "start"
              ? t`Accepting writes eula=true to eula.txt and starts the server.`
              : t`Accepting writes eula=true to eula.txt and restarts the server.`
            : power.action === "start"
              ? t`Accepting writes eula=true to eula.txt. You cannot start the server, so it applies at its next start.`
              : t`Accepting writes eula=true to eula.txt. You cannot restart the server, so it applies at its next start.`}
        </p>
      ) : (
        <AskText>
          {missing === "create" ? (
            <Trans>
              eula.txt does not exist yet, and you cannot create files on this server. Ask the
              server's owner or an admin to accept the EULA.
            </Trans>
          ) : missing === "update" ? (
            <Trans>
              eula.txt already exists, and you cannot change existing files on this server. Ask the
              server's owner or an admin to accept the EULA.
            </Trans>
          ) : (
            <Trans>
              You cannot change files of this server. Ask the server's owner or an admin to accept
              the EULA.
            </Trans>
          )}
        </AskText>
      )}
      <ErrorText id={errorId} text={error} />
      <DialogFooter>
        <CloseButton primary={!canWrite} />
        {canWrite && (
          <Button
            size="wrap"
            type="button"
            aria-busy={pending}
            aria-disabled={pending}
            aria-describedby={error !== undefined ? errorId : undefined}
            onClick={() => void accept()}
          >
            {power.allowed ? (
              power.action === "start" ? (
                <Trans>I accept the EULA, start the server</Trans>
              ) : (
                <Trans>I accept the EULA, restart the server</Trans>
              )
            ) : (
              <Trans>I accept the EULA</Trans>
            )}
          </Button>
        )}
      </DialogFooter>
    </>
  );
}

function useStartup(server: Server) {
  const user = useCurrentUser();
  const canRead = canPerform(user, "server.startup.read", server);
  const query = useQuery({
    queryKey: startupKeys.server(server.id),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/startup", {
          params: { path: { server_id: server.id } },
        }),
      ),
    enabled: canRead,
    retry: false,
  });
  return { canRead, query };
}

function StartupLoading() {
  const { t } = useLingui();
  return (
    <div aria-busy="true" className="flex flex-col gap-2">
      <p role="status" className="sr-only">
        {t`Loading the startup settings…`}
      </p>
      <Skeleton className="h-16 w-full" />
    </div>
  );
}

function StartupFailed({ error }: { error: unknown }) {
  const { t, i18n } = useLingui();
  return (
    <ErrorText
      id="startup-failed"
      text={failureText(i18n, error, t`The startup settings could not be loaded. Try again.`)}
    />
  );
}

/** Saves a startup change, then applies it with a start or restart when allowed. */
function useStartupChange(server: Server, state: ServerStatusState | undefined) {
  const queryClient = useQueryClient();
  const power = usePowerAfterChange(server, state);
  async function save(body: { image_label?: string; variables?: Record<string, string> }) {
    await unwrap(
      api.PATCH("/api/client/servers/{server_id}/startup", {
        params: { path: { server_id: server.id } },
        body,
      }),
    );
    await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
  }
  return { power, save };
}

function JavaVersionBody({
  server,
  state,
  onDone,
}: {
  server: Server;
  state: ServerStatusState | undefined;
  onDone: (outcome: string) => void;
}) {
  const user = useCurrentUser();
  const { canRead, query } = useStartup(server);
  const canImage = canPerform(user, "server.startup.image", server);
  return (
    <>
      <DialogDescription>
        <Trans>
          The server software was built for a newer Java version than the one in its current image.
          Choose an image of the egg with a newer Java version.
        </Trans>
      </DialogDescription>
      {!canRead || !canImage ? (
        <>
          <AskText>
            <Trans>
              You cannot change the image of this server. Ask the server's owner or an admin to
              switch it to an image with a newer Java version.
            </Trans>
          </AskText>
          <DialogFooter>
            <CloseButton primary />
          </DialogFooter>
        </>
      ) : query.isPending ? (
        <StartupLoading />
      ) : query.isError ? (
        <>
          <StartupFailed error={query.error} />
          <DialogFooter>
            <CloseButton primary />
          </DialogFooter>
        </>
      ) : query.data.custom_image ? (
        <>
          <AskText>
            <Trans>
              An admin set a custom image for this server, so the egg's images cannot be chosen
              here. Ask an admin to change the image.
            </Trans>
          </AskText>
          <DialogFooter>
            <CloseButton primary />
          </DialogFooter>
        </>
      ) : (
        <ImageChoice server={server} state={state} startup={query.data} onDone={onDone} />
      )}
    </>
  );
}

function ImageChoice({
  server,
  state,
  startup,
  onDone,
}: {
  server: Server;
  state: ServerStatusState | undefined;
  startup: ServerStartup;
  onDone: (outcome: string) => void;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const { power, save } = useStartupChange(server, state);
  const current = startup.image_label ?? "";
  const currentLabel = (label: string) => t`${label} (current)`;
  const [image, setImage] = useState(current);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    if (image === current) {
      setError(t`Choose an image other than the current one.`);
      return;
    }
    setPending(true);
    setError(undefined);
    try {
      await save({ image_label: image });
    } catch (failure) {
      setError(failureText(i18n, failure, t`The image could not be changed. Try again.`));
      setPending(false);
      return;
    }
    if (!power.allowed) {
      setPending(false);
      onDone(t`The image was changed. It applies at the next start of the server.`);
      return;
    }
    try {
      await power.run();
      onDone(
        power.action === "start"
          ? t`The image was changed and the server is starting.`
          : t`The image was changed and the server is restarting.`,
      );
    } catch (failure) {
      setError(
        failureText(
          i18n,
          failure,
          power.action === "start"
            ? t`The image was changed, but the server could not be started. Start it yourself.`
            : t`The image was changed, but the server could not be restarted. Restart it yourself.`,
        ),
      );
    } finally {
      setPending(false);
    }
  }

  return (
    <form className="flex flex-col gap-4" noValidate onSubmit={(event) => void submit(event)}>
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-2 font-medium">
          <Trans>Image</Trans>
        </legend>
        {startup.images.map((option) => {
          const id = `${formId}-${option.label}`;
          return (
            <div key={option.label} className="flex min-h-10 items-center gap-3">
              <input
                id={id}
                type="radio"
                name={`${formId}-image`}
                value={option.label}
                checked={image === option.label}
                onChange={() => setImage(option.label)}
                className={radioClass}
              />
              <Label htmlFor={id} className="min-w-0 break-all font-normal">
                {option.label === current ? currentLabel(option.label) : option.label}
              </Label>
            </div>
          );
        })}
      </fieldset>
      <ErrorText id={`${formId}-error`} text={error} />
      <DialogFooter>
        <CloseButton />
        <Button size="wrap" type="submit" aria-busy={pending} aria-disabled={pending}>
          {power.allowed ? (
            power.action === "start" ? (
              <Trans>Switch the image and start</Trans>
            ) : (
              <Trans>Switch the image and restart</Trans>
            )
          ) : (
            <Trans>Switch the image</Trans>
          )}
        </Button>
      </DialogFooter>
    </form>
  );
}

function GslTokenBody({
  server,
  state,
  onDone,
}: {
  server: Server;
  state: ServerStatusState | undefined;
  onDone: (outcome: string) => void;
}) {
  const user = useCurrentUser();
  const { canRead, query } = useStartup(server);
  const canUpdate = canPerform(user, "server.startup.update", server);
  const variable =
    query.data?.variables.find(
      (candidate) =>
        GSLT_VARIABLES.includes(candidate.env_name) && candidate.user_access === "write",
    ) ?? undefined;
  const instructions = (
    <p className="break-words">
      <Trans>
        Create a token for the game's app ID on the Steam page for game server accounts, then enter
        it in the server's startup variables.
      </Trans>{" "}
      <a
        href={STEAM_GSLT_URL}
        target="_blank"
        rel="noopener noreferrer"
        className="font-medium underline underline-offset-4"
      >
        <Trans>Open the Steam page (opens in a new tab)</Trans>
      </a>
    </p>
  );
  return (
    <>
      <DialogDescription>
        <Trans>
          Steam game servers need a Game Server Login Token (GSLT) to be listed publicly.
        </Trans>
      </DialogDescription>
      {instructions}
      {canRead && canUpdate && query.isPending ? (
        <StartupLoading />
      ) : canRead && canUpdate && variable !== undefined ? (
        <TokenForm
          server={server}
          state={state}
          envName={variable.env_name}
          label={variable.name}
          onDone={onDone}
        />
      ) : (
        <>
          {canRead && query.isError ? (
            <StartupFailed error={query.error} />
          ) : (
            <AskText>
              {canRead && canUpdate ? (
                <Trans>
                  The egg of this server has no token variable you can change. Ask an admin to set
                  the token.
                </Trans>
              ) : (
                <Trans>
                  You cannot change the startup variables of this server. Ask the server's owner or
                  an admin to set the token.
                </Trans>
              )}
            </AskText>
          )}
          <DialogFooter>
            <CloseButton primary />
          </DialogFooter>
        </>
      )}
    </>
  );
}

function TokenForm({
  server,
  state,
  envName,
  label,
  onDone,
}: {
  server: Server;
  state: ServerStatusState | undefined;
  envName: string;
  label: string;
  onDone: (outcome: string) => void;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const { power, save } = useStartupChange(server, state);
  const [value, setValue] = useState("");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const inputId = `${formId}-token`;
  const errorId = `${formId}-error`;

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    const token = value.trim();
    if (token === "") {
      setError(t`Enter the token.`);
      document.getElementById(inputId)?.focus();
      return;
    }
    setPending(true);
    setError(undefined);
    try {
      await save({ variables: { [envName]: token } });
    } catch (failure) {
      setError(failureText(i18n, failure, t`The token could not be saved. Try again.`));
      setPending(false);
      document.getElementById(inputId)?.focus();
      return;
    }
    setValue("");
    if (!power.allowed) {
      setPending(false);
      onDone(t`The token was saved. It applies at the next start of the server.`);
      return;
    }
    try {
      await power.run();
      onDone(
        power.action === "start"
          ? t`The token was saved and the server is starting.`
          : t`The token was saved and the server is restarting.`,
      );
    } catch (failure) {
      setError(
        failureText(
          i18n,
          failure,
          power.action === "start"
            ? t`The token was saved, but the server could not be started. Start it yourself.`
            : t`The token was saved, but the server could not be restarted. Restart it yourself.`,
        ),
      );
    } finally {
      setPending(false);
    }
  }

  return (
    <form className="flex flex-col gap-4" noValidate onSubmit={(event) => void submit(event)}>
      <div className="flex flex-col gap-2">
        <Label htmlFor={inputId} className="break-words">
          {label}
        </Label>
        <Input
          id={inputId}
          type="password"
          autoComplete="off"
          spellCheck={false}
          value={value}
          onChange={(event) => setValue(event.currentTarget.value)}
          aria-invalid={error !== undefined}
          aria-describedby={error !== undefined ? errorId : undefined}
          className="h-10"
        />
      </div>
      <ErrorText id={errorId} text={error} />
      <DialogFooter>
        <CloseButton />
        <Button size="wrap" type="submit" aria-busy={pending} aria-disabled={pending}>
          {power.allowed ? (
            power.action === "start" ? (
              <Trans>Save the token and start</Trans>
            ) : (
              <Trans>Save the token and restart</Trans>
            )
          ) : (
            <Trans>Save the token</Trans>
          )}
        </Button>
      </DialogFooter>
    </form>
  );
}

/** For admins with `admin.servers.details`: the server's resources in the admin view (D12). */
function AdminResourcesLink({ server }: { server: Server }) {
  const user = useCurrentUser();
  if (!canPerform(user, "admin.servers.details", server)) {
    return (
      <AskText>
        <Trans>Only an admin can change the limits of this server. Ask an admin for help.</Trans>
      </AskText>
    );
  }
  return (
    <p>
      <Link
        to="/admin/servers/$serverId"
        params={{ serverId: server.id }}
        className={buttonVariants({ variant: "outline" })}
      >
        <Trans>Open the server's resources</Trans>
      </Link>
    </p>
  );
}

/**
 * TASK-0592: a server without its own limit follows its node, whose limit a
 * normal user cannot read, so the text names a number only for its own one.
 */
function PidLimitBody({ server }: { server: Server }) {
  const { i18n } = useLingui();
  const { pids } = server.limits;
  const limit = pids === undefined ? "" : new Intl.NumberFormat(i18n.locale).format(pids);
  return (
    <>
      <DialogDescription>
        {pids === undefined ? (
          <Trans>
            The number of processes and threads a server may run at once is limited. The server
            tried to start more, usually because of a plugin or mod that creates many threads.
          </Trans>
        ) : (
          <Trans>
            This server may run at most {limit} processes and threads at once. The server tried to
            start more, usually because of a plugin or mod that creates many threads.
          </Trans>
        )}
      </DialogDescription>
      <AdminResourcesLink server={server} />
      <DialogFooter>
        <CloseButton primary />
      </DialogFooter>
    </>
  );
}

function DiskSpaceBody({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const used = server.resources?.disk_used_bytes ?? null;
  const unlimited = server.limits.unlimited?.disk === true;
  const limit = formatBytes(server.limits.disk_mib * 1024 * 1024, i18n.locale);
  const usedText = used === null ? "" : formatBytes(used, i18n.locale);
  const usage =
    used === null
      ? t`The current disk usage is not known yet.`
      : unlimited
        ? t`The server uses ${usedText} and has no disk limit.`
        : t`The server uses ${usedText} of its ${limit} disk limit.`;
  return (
    <>
      <DialogDescription>
        <Trans>
          SteamCMD could not download or update the game files because the disk space ran out.
          Delete files the server no longer needs, or ask for a higher disk limit.
        </Trans>
      </DialogDescription>
      <p className="break-words">{usage}</p>
      <AdminResourcesLink server={server} />
      <DialogFooter>
        <CloseButton primary />
      </DialogFooter>
    </>
  );
}

/**
 * The Hytale device sign-in (D35): the code and a link to the Hytale page. It
 * calls no API and stores nothing. A newer code replaces the shown one.
 */
function HytaleBody({ server, userCode }: { server: Server; userCode: string | undefined }) {
  const { t } = useLingui();
  // Keeps the code during the closing animation (the daemon dropped it).
  const [code, setCode] = useState(userCode);
  if (userCode !== undefined && userCode !== code) setCode(userCode);
  const labelId = useId();
  const codeRef = useRef<HTMLElement>(null);
  const { name } = server;
  if (code === undefined) {
    return (
      <>
        <DialogDescription className="wrap-anywhere">
          <Trans>
            The server “{name}” asks for a Hytale sign-in, but its code did not arrive. Follow the
            instructions in the console output.
          </Trans>
        </DialogDescription>
        <DialogFooter>
          <CloseButton primary />
        </DialogFooter>
      </>
    );
  }
  return (
    <>
      <DialogDescription className="wrap-anywhere">
        <Trans>
          The server “{name}” needs a Hytale account. Open the Hytale page, sign in and check that
          it shows this code.
        </Trans>
      </DialogDescription>
      <div className="flex flex-col gap-2">
        <p id={labelId} className="font-medium">
          <Trans>Sign-in code</Trans>
        </p>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-lg border bg-muted p-3">
          {/* A newer code of the server replaces this one: it is announced. */}
          <output aria-labelledby={labelId} className="min-w-0">
            <code
              ref={codeRef}
              translate="no"
              className="font-mono text-xl font-semibold break-all select-all"
              data-user-code=""
            >
              {code}
            </code>
          </output>
          <CopyButton value={code} onFailed={() => selectContents(codeRef.current)}>
            {t`Copy code`}
          </CopyButton>
        </div>
      </div>
      <p className="break-words">
        <Trans>
          Continue only if you expect this sign-in: the server then runs with the Hytale account you
          use.
        </Trans>
      </p>
      <DialogFooter>
        <DialogClose render={<Button size="wrap" type="button" variant="outline" />}>
          <Trans>Later</Trans>
        </DialogClose>
        <a
          href={`${HYTALE_VERIFY_URL}${encodeURIComponent(code)}`}
          target="_blank"
          rel="noopener noreferrer"
          className={buttonVariants({ size: "wrap" })}
        >
          <Trans>Open the Hytale page (opens in a new tab)</Trans>
        </a>
      </DialogFooter>
    </>
  );
}
